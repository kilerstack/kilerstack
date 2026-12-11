package plugin

// The component catalog, version 1 (docs/plugins.md, "Component catalog").
// A UI function answers a tree of blocks; ValidateAnswer checks it against a
// strict schema per component. A block with an unknown type, an unknown key or
// a value of the wrong type becomes an "invalid" block that names the reason;
// the rest of the tree still renders. A broken top level is an error.
//
// No check here makes a string safe for HTML: the panel escapes every string
// it draws. These checks keep the tree small and well formed, and keep links
// on panel paths and allow-listed https hosts.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
)

const (
	// MaxUIDepth is how deep blocks may nest (a top-level block has depth 1).
	MaxUIDepth = 12
	// MaxUIBlocks caps the blocks of one answer.
	MaxUIBlocks = 2000
	// MaxUIState caps the state a function keeps in the page (JSON bytes).
	MaxUIState = 8 << 10
	// MaxUIDownload caps the text of a download.
	MaxUIDownload = 1 << 20

	maxLabel    = 200
	maxText     = 4000
	maxMarkdown = 16 << 10
	maxCode     = 64 << 10
	maxJSONVal  = 64 << 10
	maxValues   = 4 << 10
	maxRows     = 500
	maxPoints   = 1000
	maxLogLines = 1000
)

// UINameRe is the format of ids, action names and field names.
var UINameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

var (
	downloadNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	panelPathRe    = regexp.MustCompile(`^/[A-Za-z0-9._~!$&'()*+,;=:@%/?#-]*$`)
	downloadMimes  = []string{"text/plain", "text/csv", "application/json"}
)

// kind is the type of one key of a component.
type kind int

const (
	kStr     kind = iota // string up to max characters
	kInt                 // whole number in [min, max]
	kNum                 // number in [min, max] (no bounds when min == max == 0)
	kBool                // true or false
	kEnum                // one of enum
	kName                // [A-Za-z0-9_-]{1,64}
	kBlocks              // list of blocks (only: allowed types)
	kBlock               // one block (only: allowed types)
	kAny                 // any JSON up to max bytes
	kValues              // object of name -> any JSON, up to max bytes
	kScalar              // string, number, boolean or null
	kStrList             // list of strings, each up to 200 characters
	kList                // list of objects with the keys of sub
	kObj                 // object with the keys of sub
	kOptions             // select options: strings or {value, label}
)

type prop struct {
	k        kind
	max      int
	min, top float64
	enum     []string
	only     []string
	sub      map[string]prop
	req      bool
}

func str(max int) prop           { return prop{k: kStr, max: max} }
func reqStr(max int) prop        { return prop{k: kStr, max: max, req: true} }
func enum(e ...string) prop      { return prop{k: kEnum, enum: e} }
func blocks(only ...string) prop { return prop{k: kBlocks, only: only} }

var (
	pName        = prop{k: kName}
	pReqName     = prop{k: kName, req: true}
	pBool        = prop{k: kBool}
	pTone        = enum("default", "info", "ok", "warn", "danger")
	pBtnTone     = enum("primary", "default", "danger")
	pValues      = prop{k: kValues, max: maxValues}
	pChildren    = blocks()
	actionBlocks = []string{"button", "link", "download"}
	pActionItem  = map[string]prop{"label": reqStr(maxLabel), "action": pReqName, "tone": pBtnTone, "confirm": str(maxText)}
)

// fieldTypesUI are the field types of a form.
var fieldTypesUI = []string{"text", "textarea", "number", "select", "toggle", "date", "datetime", "user", "secret", "json"}

// fieldOnly lists keys that only some field types take.
var fieldOnly = map[string][]string{
	"min": {"number"}, "max": {"number"}, "step": {"number"},
	"options": {"select"}, "multiple": {"select"},
	"rows":       {"textarea", "json"},
	"max_length": {"text", "textarea"},
}

var fieldProps = map[string]prop{
	"name": pReqName, "type": {k: kEnum, enum: fieldTypesUI, req: true}, "label": reqStr(maxLabel), "help": str(maxText),
	"required": pBool, "default": {k: kAny, max: maxJSONVal}, "placeholder": str(maxLabel), "disabled": pBool,
	"min": {k: kNum}, "max": {k: kNum}, "step": {k: kNum, min: 0, top: 1e9},
	"options": {k: kOptions, max: 200}, "multiple": pBool,
	"rows": {k: kInt, min: 2, top: 30}, "max_length": {k: kInt, min: 1, top: 100000},
}

// components maps a component type to its keys. Every block may also have "type" and "id".
var components = map[string]map[string]prop{
	// layout
	"page":    {"title": reqStr(maxLabel), "description": str(maxText), "actions": blocks(actionBlocks...), "blocks": pChildren},
	"section": {"title": str(maxLabel), "description": str(maxText), "collapsible": pBool, "collapsed": pBool, "blocks": pChildren},
	"stack":   {"direction": enum("row", "column"), "gap": enum("sm", "md", "lg"), "blocks": pChildren},
	"grid":    {"columns": {k: kInt, min: 1, top: 6}, "blocks": pChildren},
	"tabs": {"tabs": {k: kList, max: 20, req: true, sub: map[string]prop{"id": pReqName, "label": reqStr(100), "blocks": pChildren}},
		"active": pName, "action": pName},
	"modal":   {"title": reqStr(maxLabel), "open": pBool, "blocks": pChildren},
	"divider": {},
	// display
	"stat":     {"label": reqStr(maxLabel), "value": {k: kScalar}, "help": str(maxText), "tone": pTone},
	"stats":    {"items": {k: kList, max: 24, req: true, sub: map[string]prop{"label": reqStr(maxLabel), "value": {k: kScalar}, "help": str(maxText), "tone": pTone}}},
	"card":     {"title": str(maxLabel), "text": str(maxText), "blocks": pChildren, "actions": blocks(actionBlocks...)},
	"badge":    {"text": reqStr(maxLabel), "tone": pTone},
	"alert":    {"text": reqStr(maxText), "title": str(maxLabel), "level": enum("info", "warn", "danger", "ok")},
	"markdown": {"text": reqStr(maxMarkdown)},
	"code":     {"text": reqStr(maxCode), "language": str(40), "copy": pBool},
	"json":     {"value": {k: kAny, max: maxJSONVal, req: true}, "title": str(maxLabel), "collapsed": pBool},
	"empty":    {"title": reqStr(maxLabel), "text": str(maxText), "action": {k: kBlock, only: []string{"button", "link"}}},
	// data
	"table": {
		"title": str(maxLabel),
		"columns": {k: kList, max: 30, req: true, sub: map[string]prop{
			"key": pReqName, "label": str(maxLabel), "type": enum("text", "number", "date", "badge", "boolean", "code"),
			"editable": pBool, "editor": enum("text", "number", "toggle", "select"), "options": {k: kOptions, max: 200},
			"min": {k: kNum}, "max": {k: kNum}, "step": {k: kNum, min: 0, top: 1e9}}},
		"rows": {k: kAny, max: 1 << 30}, // checked by checkTable
		"paging": {k: kObj, sub: map[string]prop{"page": {k: kInt, min: 1, top: 1e9, req: true}, "page_size": {k: kInt, min: 1, top: 500},
			"total": {k: kInt, min: 0, top: 1e15}, "has_more": pBool, "action": pReqName}},
		"row_actions":  {k: kList, max: 8, sub: pActionItem},
		"edit_action":  pName,
		"selectable":   pBool,
		"bulk_actions": {k: kList, max: 8, sub: pActionItem},
		"empty":        str(maxLabel),
	},
	"chart": {"kind": {k: kEnum, enum: []string{"line", "bar"}, req: true}, "title": reqStr(maxLabel),
		"series": {k: kList, max: 6, req: true, sub: map[string]prop{"name": reqStr(maxLabel),
			"points": {k: kList, max: maxPoints, req: true, sub: map[string]prop{"x": {k: kScalar, req: true}, "y": {k: kNum, req: true}}}}},
		"x_label": str(maxLabel), "y_label": str(maxLabel)},
	"log": {"title": str(maxLabel), "lines": {k: kList, max: maxLogLines, req: true, sub: map[string]prop{
		"time": str(64), "text": reqStr(maxText), "level": enum("debug", "info", "warn", "error")}}},
	// form
	"form": {"action": pReqName, "submit": str(maxLabel), "cancel": str(maxLabel), "values": pValues,
		"fields": {k: kList, max: 50, req: true, sub: fieldProps}},
	// action
	"button": {"label": reqStr(maxLabel), "action": pName, "values": pValues, "tone": pBtnTone, "confirm": str(maxText),
		"opens": pName, "disabled": pBool},
	"confirm": {"title": reqStr(maxLabel), "text": str(maxText), "action": pReqName, "values": pValues,
		"confirm_label": str(maxLabel), "tone": pBtnTone},
	"link":     {"label": reqStr(maxLabel), "href": str(2000), "page": pName},
	"download": {"label": reqStr(maxLabel), "action": pReqName, "values": pValues},
}

// needID are the components whose id is required.
var needID = map[string]bool{"modal": true, "form": true, "confirm": true, "tabs": true}

// ComponentTypes lists the catalog (sorted), for docs and tests.
func ComponentTypes() []string {
	out := make([]string, 0, len(components))
	for t := range components {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// UIToast is a short message the panel shows after an action.
type UIToast struct {
	Tone string `json:"tone"`
	Text string `json:"text"`
}

// UIDownload is a file the panel offers to the browser.
type UIDownload struct {
	Filename string `json:"filename"`
	Mime     string `json:"mime"`
	Text     string `json:"text"`
}

// UIAnswer is a validated answer of a UI function. State is the raw state
// JSON; the route signs it before it leaves the server.
type UIAnswer struct {
	Blocks   []any             `json:"blocks"`
	State    json.RawMessage   `json:"-"`
	Toast    *UIToast          `json:"toast,omitempty"`
	Refresh  int               `json:"refresh,omitempty"`
	Redirect string            `json:"redirect,omitempty"`
	Close    bool              `json:"close,omitempty"`
	Errors   map[string]string `json:"errors,omitempty"`
	Download *UIDownload       `json:"download,omitempty"`
}

// uiCheck holds what one validation needs.
type uiCheck struct {
	pages      []string // page ids of the plugin (redirect, link.page)
	allowLinks []string // https hosts links may go to
	count      int
}

var topKeys = []string{"ui", "blocks", "state", "toast", "refresh", "redirect", "close", "errors", "download"}

// ValidateAnswer checks the answer of a UI function. An error means the top
// level is broken; problems inside blocks become invalid blocks.
func ValidateAnswer(raw []byte, m *Manifest) (*UIAnswer, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("the answer is not JSON: %v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the answer has more than one JSON value")
	}
	top, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("the answer must be a JSON object {ui: 1, blocks: [...]}")
	}
	for k := range top {
		if !slices.Contains(topKeys, k) {
			return nil, fmt.Errorf("unknown key %q in the answer (known: %s)", k, strings.Join(topKeys, ", "))
		}
	}
	if n, ok := top["ui"].(json.Number); !ok || n.String() != "1" {
		return nil, errors.New(`the answer needs "ui": 1 (the catalog version)`)
	}
	c := &uiCheck{}
	if m != nil {
		if m.UI != nil {
			c.allowLinks = m.UI.AllowLinks
			for _, p := range m.UI.Pages {
				c.pages = append(c.pages, p.ID)
			}
		}
	}
	out := &UIAnswer{Blocks: []any{}}
	if b, ok := top["blocks"]; ok {
		list, ok := b.([]any)
		if !ok {
			return nil, errors.New("blocks must be a list")
		}
		out.Blocks = c.blockList(list, 1, nil)
		if c.count > MaxUIBlocks {
			return nil, fmt.Errorf("the answer has more than %d blocks", MaxUIBlocks)
		}
	}
	if st, ok := top["state"]; ok && st != nil {
		b, _ := json.Marshal(st)
		if len(b) > MaxUIState {
			return nil, fmt.Errorf("state is larger than %d KB", MaxUIState>>10)
		}
		out.State = b
	}
	if t, ok := top["toast"]; ok && t != nil {
		o, ok := t.(map[string]any)
		if !ok {
			return nil, errors.New("toast must be {tone, text}")
		}
		if msg := c.props(o, map[string]prop{"tone": pTone, "text": reqStr(500)}, 1); msg != "" {
			return nil, errors.New("toast: " + msg)
		}
		out.Toast = &UIToast{Tone: strOf(o["tone"]), Text: strOf(o["text"])}
		if out.Toast.Tone == "" {
			out.Toast.Tone = "ok"
		}
	}
	if r, ok := top["refresh"]; ok && r != nil {
		if msg := checkProp(c, r, prop{k: kInt, min: 3, top: 300}, 1); msg != "" {
			return nil, errors.New("refresh: " + msg + " (seconds, 3 to 300)")
		}
		n, _ := r.(json.Number).Int64()
		out.Refresh = int(n)
	}
	if r, ok := top["redirect"]; ok && r != nil {
		s, ok := r.(string)
		if !ok || !slices.Contains(c.pages, s) {
			return nil, fmt.Errorf("redirect must be a page id of this plugin (%s)", strings.Join(c.pages, ", "))
		}
		out.Redirect = s
	}
	if r, ok := top["close"]; ok && r != nil {
		b, ok := r.(bool)
		if !ok {
			return nil, errors.New("close must be true or false")
		}
		out.Close = b
	}
	if r, ok := top["errors"]; ok && r != nil {
		o, ok := r.(map[string]any)
		if !ok || len(o) > 100 {
			return nil, errors.New("errors must be an object {field: message} with at most 100 fields")
		}
		out.Errors = map[string]string{}
		for k, v := range o {
			s, ok := v.(string)
			if !UINameRe.MatchString(k) || !ok || len(s) > 500 {
				return nil, fmt.Errorf("errors.%s: a field name ([A-Za-z0-9_-]{1,64}) and a message of at most 500 characters", k)
			}
			out.Errors[k] = s
		}
	}
	if r, ok := top["download"]; ok && r != nil {
		o, ok := r.(map[string]any)
		if !ok {
			return nil, errors.New("download must be {filename, mime, text}")
		}
		if msg := c.props(o, map[string]prop{"filename": reqStr(100), "mime": {k: kEnum, enum: downloadMimes, req: true},
			"text": reqStr(MaxUIDownload)}, 1); msg != "" {
			return nil, errors.New("download: " + msg)
		}
		d := &UIDownload{Filename: strOf(o["filename"]), Mime: strOf(o["mime"]), Text: strOf(o["text"])}
		if !downloadNameRe.MatchString(d.Filename) {
			return nil, errors.New("download.filename: use [A-Za-z0-9._-], at most 100 characters, starting with a letter or digit")
		}
		if len(d.Text) > MaxUIDownload {
			return nil, fmt.Errorf("download.text is larger than %d MB", MaxUIDownload>>20)
		}
		out.Download = d
	}
	return out, nil
}

// invalid is the block that stands in for one that failed its schema.
func invalid(typ, reason string) map[string]any {
	b := map[string]any{"type": "invalid", "reason": reason}
	if typ != "" {
		b["component"] = typ
	}
	return b
}

// blockList checks a list of blocks. only limits the types (nil: any).
func (c *uiCheck) blockList(list []any, depth int, only []string) []any {
	out := make([]any, 0, len(list))
	for _, raw := range list {
		out = append(out, c.block(raw, depth, only))
	}
	return out
}

// block checks one block and returns it, or an invalid block.
func (c *uiCheck) block(raw any, depth int, only []string) any {
	c.count++
	if c.count > MaxUIBlocks {
		return invalid("", "too many blocks")
	}
	o, ok := raw.(map[string]any)
	if !ok {
		return invalid("", "a block must be an object with a type")
	}
	typ, _ := o["type"].(string)
	spec, known := components[typ]
	switch {
	case typ == "":
		return invalid("", "a block needs a type")
	case !known:
		return invalid(typ, fmt.Sprintf("unknown component %q", cut(typ, 40)))
	case only != nil && !slices.Contains(only, typ):
		return invalid(typ, fmt.Sprintf("%s is not allowed here (%s)", typ, strings.Join(only, ", ")))
	case depth > MaxUIDepth:
		return invalid(typ, fmt.Sprintf("blocks nest deeper than %d", MaxUIDepth))
	}
	if id, ok := o["id"]; ok {
		if s, ok := id.(string); !ok || !UINameRe.MatchString(s) {
			return invalid(typ, "id must match [A-Za-z0-9_-]{1,64}")
		}
	} else if needID[typ] {
		return invalid(typ, typ+" needs an id")
	}
	rest := make(map[string]any, len(o))
	for k, v := range o {
		if k != "type" && k != "id" {
			rest[k] = v
		}
	}
	if msg := c.props(rest, spec, depth); msg != "" {
		return invalid(typ, typ+": "+msg)
	}
	if msg := c.extra(typ, o); msg != "" {
		return invalid(typ, typ+": "+msg)
	}
	// Children were checked in place: put the checked lists back.
	for k, p := range spec {
		switch p.k {
		case kBlocks:
			if l, ok := o[k].([]any); ok {
				o[k] = c.blockList(l, depth+1, p.only)
			}
		case kBlock:
			if b, ok := o[k]; ok && b != nil {
				o[k] = c.block(b, depth+1, p.only)
			}
		case kList:
			if l, ok := o[k].([]any); ok {
				for _, it := range l {
					if m, ok := it.(map[string]any); ok {
						for sk, sp := range p.sub {
							if sp.k == kBlocks {
								if bl, ok := m[sk].([]any); ok {
									m[sk] = c.blockList(bl, depth+1, sp.only)
								}
							}
						}
					}
				}
			}
		}
	}
	return o
}

// props checks the keys of an object against spec (children not yet).
func (c *uiCheck) props(o map[string]any, spec map[string]prop, depth int) string {
	keys := make([]string, 0, len(o))
	for k := range o {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		p, ok := spec[k]
		if !ok {
			return fmt.Sprintf("unknown key %q", cut(k, 40))
		}
		if o[k] == nil {
			if p.req {
				return k + " is required"
			}
			continue
		}
		if msg := checkProp(c, o[k], p, depth); msg != "" {
			return k + ": " + msg
		}
	}
	for k, p := range spec {
		if _, ok := o[k]; !ok && p.req {
			return k + " is required"
		}
	}
	return ""
}

// checkProp checks one value. Lists of blocks are only checked for being lists here.
func checkProp(c *uiCheck, v any, p prop, depth int) string {
	switch p.k {
	case kStr:
		s, ok := v.(string)
		if !ok {
			return "must be text"
		}
		if n := len([]rune(s)); n > p.max {
			return fmt.Sprintf("at most %d characters", p.max)
		}
	case kInt, kNum:
		n, ok := v.(json.Number)
		if !ok {
			return "must be a number"
		}
		f, err := n.Float64()
		if err != nil {
			return "must be a number"
		}
		if p.k == kInt {
			if _, err := n.Int64(); err != nil {
				return "must be a whole number"
			}
		}
		if (p.min != 0 || p.top != 0) && (f < p.min || f > p.top) {
			return fmt.Sprintf("must be from %g to %g", p.min, p.top)
		}
	case kBool:
		if _, ok := v.(bool); !ok {
			return "must be true or false"
		}
	case kEnum:
		s, ok := v.(string)
		if !ok || !slices.Contains(p.enum, s) {
			return "must be one of " + strings.Join(p.enum, ", ")
		}
	case kName:
		s, ok := v.(string)
		if !ok || !UINameRe.MatchString(s) {
			return "must match [A-Za-z0-9_-]{1,64}"
		}
	case kBlocks:
		if _, ok := v.([]any); !ok {
			return "must be a list of blocks"
		}
	case kBlock:
		if _, ok := v.(map[string]any); !ok {
			return "must be a block"
		}
	case kAny:
		b, _ := json.Marshal(v)
		if len(b) > p.max {
			return fmt.Sprintf("is larger than %d KB", p.max>>10)
		}
	case kValues:
		o, ok := v.(map[string]any)
		if !ok {
			return "must be an object"
		}
		for k := range o {
			if !UINameRe.MatchString(k) {
				return fmt.Sprintf("key %q must match [A-Za-z0-9_-]{1,64}", cut(k, 40))
			}
		}
		if b, _ := json.Marshal(v); len(b) > p.max {
			return fmt.Sprintf("is larger than %d KB", p.max>>10)
		}
	case kScalar:
		switch v.(type) {
		case string, json.Number, bool:
			if s, ok := v.(string); ok && len([]rune(s)) > maxText {
				return fmt.Sprintf("at most %d characters", maxText)
			}
		default:
			return "must be text, a number, true or false"
		}
	case kStrList:
		l, ok := v.([]any)
		if !ok {
			return "must be a list of text"
		}
		for _, x := range l {
			if s, ok := x.(string); !ok || len(s) > maxLabel {
				return "must be a list of text"
			}
		}
	case kOptions:
		l, ok := v.([]any)
		if !ok || len(l) > p.max {
			return fmt.Sprintf("must be a list of at most %d options", p.max)
		}
		for i, x := range l {
			switch o := x.(type) {
			case string:
				if len(o) > maxLabel {
					return fmt.Sprintf("[%d]: at most %d characters", i, maxLabel)
				}
			case map[string]any:
				if msg := c.props(o, map[string]prop{"value": reqStr(maxLabel), "label": str(maxLabel)}, depth); msg != "" {
					return fmt.Sprintf("[%d]: %s", i, msg)
				}
			default:
				return fmt.Sprintf("[%d]: an option is text or {value, label}", i)
			}
		}
	case kList:
		l, ok := v.([]any)
		if !ok {
			return "must be a list"
		}
		if p.max > 0 && len(l) > p.max {
			return fmt.Sprintf("at most %d items", p.max)
		}
		for i, x := range l {
			o, ok := x.(map[string]any)
			if !ok {
				return fmt.Sprintf("[%d] must be an object", i)
			}
			if msg := c.props(o, p.sub, depth); msg != "" {
				return fmt.Sprintf("[%d].%s", i, msg)
			}
		}
	case kObj:
		o, ok := v.(map[string]any)
		if !ok {
			return "must be an object"
		}
		return c.props(o, p.sub, depth)
	}
	return ""
}

// extra holds the checks that span keys.
func (c *uiCheck) extra(typ string, o map[string]any) string {
	switch typ {
	case "tabs":
		seen := map[string]bool{}
		for _, t := range listOf(o["tabs"]) {
			id := strOf(t["id"])
			if seen[id] {
				return "tab id " + id + " is listed twice"
			}
			seen[id] = true
		}
		if a := strOf(o["active"]); a != "" && !seen[a] {
			return "active names no tab"
		}
	case "form":
		seen := map[string]bool{}
		for i, f := range listOf(o["fields"]) {
			name, typ := strOf(f["name"]), strOf(f["type"])
			if seen[name] {
				return fmt.Sprintf("fields[%d]: name %s is used twice", i, name)
			}
			seen[name] = true
			for k, types := range fieldOnly {
				if _, ok := f[k]; ok && !slices.Contains(types, typ) {
					return fmt.Sprintf("fields[%d]: %s applies to %s fields only", i, k, strings.Join(types, ", "))
				}
			}
			if typ == "select" && f["options"] == nil {
				return fmt.Sprintf("fields[%d]: a select needs options", i)
			}
		}
	case "button":
		if o["action"] == nil && o["opens"] == nil {
			return "a button needs action or opens"
		}
	case "link":
		href, page := strOf(o["href"]), strOf(o["page"])
		switch {
		case (href == "") == (page == ""):
			return "a link needs href or page (one of them)"
		case page != "":
			if !slices.Contains(c.pages, page) {
				return "page names no page of this plugin"
			}
		default:
			if msg := c.checkHref(href); msg != "" {
				return msg
			}
		}
	case "table":
		return c.checkTable(o)
	}
	return ""
}

// checkHref allows panel paths and https links to the hosts of ui.allow_links.
func (c *uiCheck) checkHref(href string) string {
	if strings.HasPrefix(href, "/") {
		if strings.HasPrefix(href, "//") || strings.Contains(href, `\`) || !panelPathRe.MatchString(href) {
			return "href must be a panel path (/...) or an https link to a host in ui.allow_links"
		}
		return ""
	}
	u, err := url.Parse(href)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || u.Opaque != "" {
		return "href must be a panel path (/...) or an https link to a host in ui.allow_links"
	}
	if !slices.Contains(c.allowLinks, strings.ToLower(u.Hostname())) || u.Port() != "" {
		return fmt.Sprintf("the host %s is not in ui.allow_links of the manifest", cut(u.Host, 100))
	}
	return ""
}

// checkTable checks rows against the columns and the row id rules.
func (c *uiCheck) checkTable(o map[string]any) string {
	cols := map[string]map[string]any{}
	editable := false
	for _, col := range listOf(o["columns"]) {
		key := strOf(col["key"]) // a column "id" shows the row id
		if _, dup := cols[key]; dup {
			return "column " + key + " is listed twice"
		}
		cols[key] = col
		if b, _ := col["editable"].(bool); b {
			editable = true
			ed := strOf(col["editor"])
			if ed == "select" && col["options"] == nil {
				return "column " + key + ": a select editor needs options"
			}
		}
	}
	if editable && o["edit_action"] == nil {
		return "editable columns need edit_action"
	}
	sel, _ := o["selectable"].(bool)
	if o["bulk_actions"] != nil && !sel {
		return "bulk_actions need selectable: true"
	}
	needRowID := editable || sel || o["row_actions"] != nil
	rows := o["rows"]
	if rows == nil {
		o["rows"] = []any{}
		return ""
	}
	list, ok := rows.([]any)
	if !ok {
		return "rows must be a list of objects"
	}
	if len(list) > maxRows {
		return fmt.Sprintf("at most %d rows (use paging)", maxRows)
	}
	ids := map[string]bool{}
	for i, r := range list {
		row, ok := r.(map[string]any)
		if !ok {
			return fmt.Sprintf("rows[%d] must be an object", i)
		}
		for k, v := range row {
			if k == "id" {
				switch x := v.(type) {
				case string:
					if x == "" || len(x) > 200 {
						return fmt.Sprintf("rows[%d].id: 1-200 characters", i)
					}
				case json.Number:
				default:
					return fmt.Sprintf("rows[%d].id must be text or a number", i)
				}
				id := fmt.Sprint(v)
				if ids[id] {
					return fmt.Sprintf("rows[%d].id %s is used twice", i, cut(id, 40))
				}
				ids[id] = true
				continue
			}
			col, ok := cols[k]
			if !ok {
				return fmt.Sprintf("rows[%d]: %q is not a column", i, cut(k, 40))
			}
			if v == nil {
				continue
			}
			if strOf(col["type"]) == "badge" {
				if b, ok := v.(map[string]any); ok {
					if msg := c.props(b, map[string]prop{"text": reqStr(maxLabel), "tone": pTone}, 1); msg != "" {
						return fmt.Sprintf("rows[%d].%s: %s", i, k, msg)
					}
					continue
				}
			}
			if msg := checkProp(c, v, prop{k: kScalar}, 1); msg != "" {
				return fmt.Sprintf("rows[%d].%s: %s", i, k, msg)
			}
		}
		if needRowID {
			if _, ok := row["id"]; !ok {
				return fmt.Sprintf("rows[%d] needs an id (the table has row actions, editable columns or selection)", i)
			}
		}
	}
	return ""
}

func listOf(v any) []map[string]any {
	l, _ := v.([]any)
	out := make([]map[string]any, 0, len(l))
	for _, x := range l {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func strOf(v any) string {
	s, _ := v.(string)
	return s
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
