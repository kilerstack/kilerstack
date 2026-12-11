package panel

// The component catalog of plugin pages (docs/plugins.md, "UI"). One renderer
// draws declarative pages (plugins_pages.go) and the answers of ui functions:
// both become a tree of uiNode, and templates/shared_plugins_ui.html draws it.
// Every string goes through html/template; markdown through the safe subset.
// The tree came validated from the admin API (internal/plugin/uischema.go);
// this code still treats every value as untrusted and skips what it cannot read.

import (
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// uiCtx is what every node of one page shares.
type uiCtx struct {
	Root      string // id of the plugin content region
	Post      string // panel route that runs an action
	Download  string // panel route that answers a download
	Users     string // panel route of the user picker ("" when the plugin cannot read auth.users)
	Emails    bool   // the picker can search e-mails
	CSRF      string
	State     string // the signed state of the page
	Errors    map[string]string
	Form      string     // id of the form that was sent (its values are shown again)
	Sent      url.Values // the fields that were sent
	Close     bool       // close modals (answer close: true)
	PageURL   func(id string) string
	seq       int
	Decl      bool // a declarative page: tables page with links
	declLinks func(i, page int, sort string, desc bool) string
}

// newID makes a DOM id for a node without its own id.
func (u *uiCtx) newID() string {
	u.seq++
	return "ui-g" + strconv.Itoa(u.seq)
}

// uiNode is one block ready for the template. Which fields are set depends on Type.
type uiNode struct {
	U        *uiCtx
	Type     string
	ID       string // DOM id (ui-<block id> or generated)
	BlockID  string // the id of the block, sent as target
	Title    string
	Desc     string
	Text     string
	Label    string
	Help     string
	Tone     string
	Value    string
	Num      bool
	Children []*uiNode
	Actions  []*uiNode
	Open     bool
	Flag     bool // section: collapsible; json: collapsed; code: copy
	Flag2    bool // section: collapsed
	Markdown template.HTML
	Lang     string
	Dir, Gap string
	Columns  int
	Tabs     []uiTab
	Stats    []uiStat
	Table    *uiTable
	Chart    *uiChart
	Lines    []uiLine
	Form     *uiForm
	Href     string
	External bool
	Vals     string // hx-vals of a button, confirm, download
	Action   string
	Confirm  string
	Opens    string // DOM id of the dialog a button opens
	Disabled bool
	Values   string // _values of a download form
	Error    string // a declarative block that failed
}

type uiTab struct {
	ID, DOM, Label string
	Active         bool
	Vals           string // hx-vals when the tab runs an action
	Children       []*uiNode
}

type uiStat struct {
	Label, Value, Help, Tone, Error string
	Num                             bool
}

type uiCol struct {
	Key, Label, Type string
	Num              bool
	Editable         bool
	Editor           string
	Options          []uiOption
	Min, Max, Step   string
	Href             string // declarative: sort link
	Sorted, Desc     bool
}

type uiCell struct {
	Text, Full, Sort string
	Null, Num        bool
	Code             bool   // a code column: monospace
	Tone             string // badge
	Bool             int    // boolean column: 1 yes, -1 no, 0 none
	Edit             *uiCellEdit
}

type uiCellEdit struct {
	Name, Kind, Value, Label, Vals string
	Checked                        bool
	Options                        []uiOption
	Min, Max, Step                 string
}

type uiRow struct {
	ID      string
	Cells   []uiCell
	Actions []uiRowAction
}

type uiRowAction struct {
	Label, Tone, Confirm, Vals string
}

type uiTable struct {
	Title      string
	Cols       []uiCol
	Rows       []uiRow
	Empty      string
	Selectable bool
	Bulk       []uiRowAction
	SelName    string // data-ui-sel value of the row checkboxes
	HasRowAct  bool
	// paging
	Paged              bool
	Page, Size         int
	Total              int
	HasMore            bool
	First, Last        int
	PrevVals, NextVals string // function tables
	Prev, Next         string // declarative tables (links)
	Truncated          bool
	Swap               string // declarative tables: id of the element paging replaces
}

// Span is the number of columns of the table, for the "no rows" cell.
func (t *uiTable) Span() int {
	n := len(t.Cols)
	if t.Selectable {
		n++
	}
	if t.HasRowAct {
		n++
	}
	return max(n, 1)
}

type uiOption struct {
	Value, Label string
	Selected     bool
}

type uiField struct {
	ID, Name, Input, Type, Label, Help, Placeholder, Error string
	Value                                                  string
	Checked, Required, Disabled, Multiple                  bool
	Options                                                []uiOption
	Min, Max, Step, MaxLen                                 string
	Rows                                                   int
	Picker                                                 bool   // user: search list
	List                                                   string // id of the datalist
	Users                                                  string // the picker route
}

type uiForm struct {
	Fields  []uiField
	Submit  string
	Cancel  string
	Vals    string
	InModal bool
}

type uiLine struct {
	Time, Text, Level string
}

// ---- reading the JSON of a block ----

type jmap map[string]any

func (m jmap) s(k string) string {
	v, _ := m[k].(string)
	return v
}

func (m jmap) b(k string) bool {
	v, _ := m[k].(bool)
	return v
}

func (m jmap) n(k string) (float64, bool) {
	switch x := m[k].(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	}
	return 0, false
}

func (m jmap) i(k string, def int) int {
	if f, ok := m.n(k); ok {
		return int(f)
	}
	return def
}

func (m jmap) list(k string) []jmap {
	l, _ := m[k].([]any)
	out := make([]jmap, 0, len(l))
	for _, x := range l {
		if o, ok := x.(map[string]any); ok {
			out = append(out, jmap(o))
		}
	}
	return out
}

func (m jmap) obj(k string) jmap {
	o, _ := m[k].(map[string]any)
	return jmap(o)
}

func numText(m jmap, k string) string {
	if f, ok := m.n(k); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return ""
}

// scalarText formats a scalar for display: numbers with separators.
func scalarText(v any) (string, bool) {
	if v == nil {
		return "", false
	}
	return fmtValue(v)
}

// valsJSON is the hx-vals of an action: the action, the target and the values as one JSON string.
func valsJSON(action, target string, values any) string {
	m := map[string]string{"_action": action}
	if target != "" {
		m["_target"] = target
	}
	if values != nil {
		b, _ := json.Marshal(values)
		m["_values"] = string(b)
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func merge(base map[string]any, extra map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// ---- building the tree ----

// nodes builds the nodes of a list of blocks.
func (u *uiCtx) nodes(list []any) []*uiNode {
	out := make([]*uiNode, 0, len(list))
	for _, raw := range list {
		if o, ok := raw.(map[string]any); ok {
			out = append(out, u.node(jmap(o)))
		}
	}
	return out
}

func (u *uiCtx) children(m jmap, k string) []*uiNode {
	l, _ := m[k].([]any)
	return u.nodes(l)
}

func (u *uiCtx) domID(m jmap) (string, string) {
	if id := m.s("id"); id != "" {
		return "ui-" + id, id
	}
	return u.newID(), ""
}

func (u *uiCtx) node(m jmap) *uiNode {
	n := &uiNode{U: u, Type: m.s("type")}
	n.ID, n.BlockID = u.domID(m)
	switch n.Type {
	case "page":
		n.Title, n.Desc = m.s("title"), m.s("description")
		n.Actions = u.children(m, "actions")
		n.Children = u.children(m, "blocks")
	case "section":
		n.Title, n.Desc = m.s("title"), m.s("description")
		n.Flag, n.Flag2 = m.b("collapsible"), m.b("collapsed")
		n.Children = u.children(m, "blocks")
	case "stack":
		n.Dir, n.Gap = m.s("direction"), m.s("gap")
		if n.Dir == "" {
			n.Dir = "column"
		}
		if n.Gap == "" {
			n.Gap = "md"
		}
		n.Children = u.children(m, "blocks")
	case "grid":
		n.Columns = min(max(m.i("columns", 2), 1), 6)
		n.Children = u.children(m, "blocks")
	case "tabs":
		u.tabs(n, m)
	case "modal":
		n.Title = m.s("title")
		n.Open = m.b("open") && !u.Close
		n.Children = u.children(m, "blocks")
		for _, c := range n.Children {
			if c.Form != nil {
				c.Form.InModal = true
			}
		}
	case "divider":
	case "stat":
		s := u.stat(m)
		n.Stats = []uiStat{s}
	case "stats":
		for _, it := range m.list("items") {
			n.Stats = append(n.Stats, u.stat(it))
		}
	case "card":
		n.Title, n.Text = m.s("title"), m.s("text")
		n.Children = u.children(m, "blocks")
		n.Actions = u.children(m, "actions")
	case "badge":
		n.Text, n.Tone = m.s("text"), toneOf(m.s("tone"))
	case "alert":
		n.Text, n.Title, n.Tone = m.s("text"), m.s("title"), alertKind(m.s("level"))
	case "markdown":
		n.Markdown = renderMarkdown(m.s("text"))
	case "code":
		n.Text, n.Lang = m.s("text"), m.s("language")
		n.Flag = true
		if c, ok := m["copy"].(bool); ok {
			n.Flag = c
		}
	case "json":
		b, err := json.MarshalIndent(m["value"], "", "  ")
		if err != nil {
			b = []byte("null")
		}
		n.Text, n.Title, n.Flag = string(b), m.s("title"), m.b("collapsed")
		if n.Title == "" {
			n.Title = "JSON"
		}
	case "empty":
		n.Title, n.Text = m.s("title"), m.s("text")
		if a := m.obj("action"); a != nil {
			n.Actions = []*uiNode{u.node(a)}
		}
	case "table":
		n.Table = u.table(n, m)
	case "chart":
		n.Title = m.s("title")
		n.Chart = buildChart(m)
	case "log":
		n.Title = m.s("title")
		n.Lines = uiLogLines(m.list("lines"))
	case "form":
		n.Form = u.form(n, m)
	case "button":
		n.Label, n.Tone, n.Confirm, n.Disabled = m.s("label"), btnTone(m.s("tone")), m.s("confirm"), m.b("disabled")
		if a := m.s("action"); a != "" {
			n.Action = a
			n.Vals = valsJSON(a, n.BlockID, m.obj("values"))
		}
		if o := m.s("opens"); o != "" {
			n.Opens = "ui-" + o
		}
	case "confirm":
		n.Title, n.Text, n.Label, n.Tone = m.s("title"), m.s("text"), m.s("confirm_label"), btnTone(m.s("tone"))
		if n.Label == "" {
			n.Label = "Confirm"
		}
		n.Action = m.s("action")
		n.Vals = valsJSON(n.Action, n.BlockID, m.obj("values"))
	case "link":
		n.Label = m.s("label")
		if pg := m.s("page"); pg != "" && u.PageURL != nil {
			n.Href = u.PageURL(pg)
		} else if h := m.s("href"); uiSafeHref(h) {
			n.Href, n.External = h, strings.HasPrefix(h, "https:")
		}
	case "download":
		n.Label, n.Action = m.s("label"), m.s("action")
		b, _ := json.Marshal(m.obj("values"))
		n.Values = string(b)
	case "invalid":
		n.Text = m.s("reason")
		n.Label = m.s("component")
	default:
		n.Type, n.Text = "invalid", "unknown component "+strconv.Quote(cutRunes(n.Type, 40))
	}
	return n
}

// uiSafeHref repeats the link check of the server: panel paths and https only.
func uiSafeHref(h string) bool {
	if strings.HasPrefix(h, "/") {
		return !strings.HasPrefix(h, "//") && !strings.Contains(h, `\`)
	}
	pu, err := url.Parse(h)
	return err == nil && pu.Scheme == "https" && pu.Host != "" && pu.User == nil
}

func cutRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func toneOf(t string) string {
	switch t {
	case "info", "ok", "warn", "danger":
		return t
	}
	return ""
}

func btnTone(t string) string {
	switch t {
	case "primary", "danger":
		return t
	}
	return "default"
}

func (u *uiCtx) stat(m jmap) uiStat {
	s := uiStat{Label: m.s("label"), Help: m.s("help"), Tone: toneOf(m.s("tone"))}
	s.Value, s.Num = scalarText(m["value"])
	if m["value"] == nil {
		s.Value = "-"
	}
	return s
}

func (u *uiCtx) tabs(n *uiNode, m jmap) {
	tabs := m.list("tabs")
	active := m.s("active")
	if active == "" && len(tabs) > 0 {
		active = tabs[0].s("id")
	}
	action := m.s("action")
	for _, t := range tabs {
		tb := uiTab{ID: t.s("id"), DOM: n.ID + "-" + t.s("id"), Label: t.s("label"), Active: t.s("id") == active}
		if action != "" {
			tb.Vals = valsJSON(action, n.BlockID, map[string]any{"tab": tb.ID})
		}
		l, _ := t["blocks"].([]any)
		tb.Children = u.nodes(l)
		n.Tabs = append(n.Tabs, tb)
	}
}

func (u *uiCtx) table(n *uiNode, m jmap) *uiTable {
	t := &uiTable{Title: m.s("title"), Empty: m.s("empty"), Selectable: m.b("selectable"), SelName: n.ID}
	if t.Empty == "" {
		t.Empty = "No rows."
	}
	editAction := m.s("edit_action")
	for _, c := range m.list("columns") {
		col := uiCol{Key: c.s("key"), Label: c.s("label"), Type: c.s("type"), Editable: c.b("editable") && editAction != "",
			Editor: c.s("editor"), Min: numText(c, "min"), Max: numText(c, "max"), Step: numText(c, "step")}
		if col.Label == "" {
			col.Label = col.Key
		}
		if col.Type == "" {
			col.Type = "text"
		}
		if col.Editor == "" {
			switch col.Type {
			case "number":
				col.Editor = "number"
			case "boolean":
				col.Editor = "toggle"
			default:
				col.Editor = "text"
			}
		}
		col.Num = col.Type == "number"
		col.Options = options(c["options"], nil)
		t.Cols = append(t.Cols, col)
	}
	t.HasRowAct = len(m.list("row_actions")) > 0
	for _, r := range m.list("rows") {
		row := uiRow{}
		if id, ok := r["id"]; ok && id != nil {
			row.ID = fmt.Sprint(id)
		}
		for _, col := range t.Cols {
			v := r[col.Key]
			if col.Key == "id" && v == nil {
				v = r["id"]
			}
			cell := cellOf(col, v)
			if col.Editable && row.ID != "" {
				cell.Edit = editCell(col, v, row.ID, editAction, n.BlockID)
			}
			row.Cells = append(row.Cells, cell)
		}
		for _, a := range m.list("row_actions") {
			row.Actions = append(row.Actions, uiRowAction{Label: a.s("label"), Tone: btnTone(a.s("tone")), Confirm: a.s("confirm"),
				Vals: valsJSON(a.s("action"), n.BlockID, map[string]any{"id": r["id"]})})
		}
		t.Rows = append(t.Rows, row)
	}
	for _, a := range m.list("bulk_actions") {
		t.Bulk = append(t.Bulk, uiRowAction{Label: a.s("label"), Tone: btnTone(a.s("tone")), Confirm: a.s("confirm"),
			Vals: valsJSON(a.s("action"), n.BlockID, map[string]any{})})
	}
	if p := m.obj("paging"); p != nil {
		t.Paged = true
		t.Page = max(p.i("page", 1), 1)
		t.Size = max(p.i("page_size", len(t.Rows)), 1)
		t.Total = p.i("total", -1)
		t.HasMore = p.b("has_more") || (t.Total >= 0 && t.Page*t.Size < t.Total)
		t.First = (t.Page-1)*t.Size + 1
		t.Last = t.First + len(t.Rows) - 1
		a := p.s("action")
		t.PrevVals = valsJSON(a, n.BlockID, map[string]any{"page": t.Page - 1, "page_size": t.Size})
		t.NextVals = valsJSON(a, n.BlockID, map[string]any{"page": t.Page + 1, "page_size": t.Size})
	}
	return t
}

// cellOf formats one value for its column type.
func cellOf(col uiCol, v any) uiCell {
	c := uiCell{Null: v == nil}
	if v == nil {
		return c
	}
	switch col.Type {
	case "badge":
		if o, ok := v.(map[string]any); ok {
			c.Text, c.Tone = jmap(o).s("text"), toneOf(jmap(o).s("tone"))
		} else {
			c.Text, _ = scalarText(v)
		}
	case "boolean":
		b, ok := v.(bool)
		switch {
		case ok && b:
			c.Bool, c.Text = 1, "Yes"
		case ok:
			c.Bool, c.Text = -1, "No"
		default:
			c.Text, _ = scalarText(v)
		}
	case "date":
		s, _ := scalarText(v)
		c.Text, c.Full = s, s
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			c.Text = t.UTC().Format("2006-01-02 15:04")
		}
	case "number":
		c.Text, c.Num = scalarText(v)
		if x, ok := v.(json.Number); ok {
			c.Text = x.String()
		}
	default:
		c.Text, c.Num = scalarText(v)
		if x, ok := v.(json.Number); ok {
			c.Text = x.String()
		}
	}
	c.Code = col.Type == "code"
	if c.Full == "" {
		c.Full = c.Text
	}
	c.Sort = c.Text
	if f, ok := v.(json.Number); ok {
		c.Sort = f.String()
	} else if b, ok := v.(bool); ok {
		c.Sort = strconv.FormatBool(b)
	}
	return c
}

func editCell(col uiCol, v any, rowID, action, target string) *uiCellEdit {
	e := &uiCellEdit{Label: col.Label + " of " + rowID, Vals: valsJSON(action, target, map[string]any{"id": rowID, "column": col.Key}),
		Min: col.Min, Max: col.Max, Step: col.Step}
	switch col.Editor {
	case "toggle":
		e.Kind, e.Name = "toggle", "b:value"
		e.Checked, _ = v.(bool)
	case "number":
		e.Kind, e.Name = "number", "n:value"
		e.Value, _ = scalarText(v)
		if x, ok := v.(json.Number); ok {
			e.Value = x.String()
		}
	case "select":
		e.Kind, e.Name = "select", "s:value"
		cur, _ := scalarText(v)
		e.Options = options(nil, nil)
		for _, o := range col.Options {
			o.Selected = o.Value == cur
			e.Options = append(e.Options, o)
		}
	default:
		e.Kind, e.Name = "text", "s:value"
		e.Value, _ = scalarText(v)
		if x, ok := v.(json.Number); ok {
			e.Value = x.String()
		}
	}
	return e
}

// options reads select options (text or {value, label}); selected marks the chosen ones.
func options(raw any, selected map[string]bool) []uiOption {
	l, _ := raw.([]any)
	out := []uiOption{}
	for _, x := range l {
		var o uiOption
		switch v := x.(type) {
		case string:
			o = uiOption{Value: v, Label: v}
		case map[string]any:
			o = uiOption{Value: jmap(v).s("value"), Label: jmap(v).s("label")}
			if o.Label == "" {
				o.Label = o.Value
			}
		default:
			continue
		}
		o.Selected = selected[o.Value]
		out = append(out, o)
	}
	return out
}

// fieldKinds maps a field type to the prefix of its input name (how the panel reads it back).
var fieldKinds = map[string]string{"text": "s", "textarea": "s", "number": "n", "select": "s", "toggle": "b",
	"date": "s", "datetime": "s", "user": "s", "secret": "s", "json": "j"}

func (u *uiCtx) form(n *uiNode, m jmap) *uiForm {
	f := &uiForm{Submit: m.s("submit"), Cancel: m.s("cancel"), Vals: valsJSON(m.s("action"), n.BlockID, m.obj("values"))}
	if f.Submit == "" {
		f.Submit = "Save"
	}
	resend := u.Form != "" && u.Form == n.BlockID && len(u.Errors) > 0
	for _, fm := range m.list("fields") {
		typ := fm.s("type")
		fd := uiField{ID: n.ID + "-" + fm.s("name"), Name: fm.s("name"), Type: typ, Label: fm.s("label"), Help: fm.s("help"),
			Placeholder: fm.s("placeholder"), Required: fm.b("required"), Disabled: fm.b("disabled"), Multiple: fm.b("multiple"),
			Min: numText(fm, "min"), Max: numText(fm, "max"), Step: numText(fm, "step"), Rows: fm.i("rows", 4)}
		if l := fm.i("max_length", 0); l > 0 {
			fd.MaxLen = strconv.Itoa(l)
		}
		kind := fieldKinds[typ]
		if kind == "" {
			continue
		}
		if typ == "select" && fd.Multiple {
			kind = "m"
		}
		fd.Input = kind + ":" + fd.Name
		fd.Error = u.Errors[fd.Name]
		def := fm["default"]
		var sent []string
		if resend {
			sent = u.Sent[fd.Input]
		}
		switch typ {
		case "toggle":
			fd.Checked, _ = def.(bool)
			if resend {
				fd.Checked = len(sent) > 0 && sent[len(sent)-1] == "true"
			}
		case "select":
			sel := map[string]bool{}
			if resend {
				for _, s := range sent {
					sel[s] = true
				}
			} else if l, ok := def.([]any); ok {
				for _, x := range l {
					s, _ := scalarText(x)
					sel[s] = true
				}
			} else if def != nil {
				s, _ := scalarText(def)
				if x, ok := def.(json.Number); ok {
					s = x.String()
				}
				sel[s] = true
			}
			fd.Options = options(fm["options"], sel)
		case "json":
			if resend && len(sent) > 0 {
				fd.Value = sent[0]
			} else if def != nil {
				b, _ := json.MarshalIndent(def, "", "  ")
				fd.Value = string(b)
			}
			fd.Rows = fm.i("rows", 6)
		case "secret":
			// write-only: never shown again
		case "user":
			fd.Picker, fd.Users = u.Users != "", u.Users
			fd.List = fd.ID + "-list"
			fallthrough
		default:
			if resend && len(sent) > 0 {
				fd.Value = sent[0]
			} else if def != nil {
				fd.Value, _ = scalarText(def)
				if x, ok := def.(json.Number); ok {
					fd.Value = x.String()
				}
			}
		}
		f.Fields = append(f.Fields, fd)
	}
	return f
}

// uiLogLines sorts the lines newest first (by time; lines without one keep their place at the end).
func uiLogLines(list []jmap) []uiLine {
	out := make([]uiLine, 0, len(list))
	for _, l := range list {
		lv := l.s("level")
		if lv == "" {
			lv = "info"
		}
		out = append(out, uiLine{Time: l.s("time"), Text: l.s("text"), Level: lv})
	}
	key := func(s string) (time.Time, bool) {
		t, err := time.Parse(time.RFC3339Nano, s)
		return t, err == nil
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, aok := key(out[i].Time)
		b, bok := key(out[j].Time)
		switch {
		case aok && bok:
			return a.After(b)
		case aok != bok:
			return aok
		}
		return out[i].Time > out[j].Time
	})
	return out
}

// ---- charts: inline SVG, drawn here; no script ----

const (
	uiChartW, uiChartH                     = 640, 240
	uiChartL, uiChartR, uiChartT, uiChartB = 52, 12, 12, 36
)

type uiChart struct {
	Kind, XLabel, YLabel string
	W, H                 int
	PlotL, PlotR         float64
	PlotT, PlotB         float64
	Grid                 []uiTick
	XTicks               []uiTick
	Series               []uiSeries
	Head                 []string   // data table: x, then one column per series
	Data                 [][]string // data table rows
	Empty                bool
	YTickX, XTickY       float64 // where the axis labels go
}

type uiTick struct {
	Pos   float64
	Label string
}

type uiSeries struct {
	Name, Class, Points string
	Bars                []uiBar
	Dots                []uiDot
}

type uiBar struct{ X, Y, W, H float64 }

type uiDot struct {
	X, Y  float64
	Label string
}

func buildChart(m jmap) *uiChart {
	c := &uiChart{Kind: m.s("kind"), XLabel: m.s("x_label"), YLabel: m.s("y_label"), W: uiChartW, H: uiChartH,
		PlotL: uiChartL, PlotR: uiChartW - uiChartR, PlotT: uiChartT, PlotB: uiChartH - uiChartB, YTickX: uiChartL - 6, XTickY: uiChartH - uiChartB + 18}
	type pt struct {
		x string
		y float64
	}
	var xs []string
	xnum := true
	seen := map[string]bool{}
	var series [][]pt
	ymin, ymax := 0.0, 0.0
	first := true
	for _, s := range m.list("series") {
		var pts []pt
		for _, p := range s.list("points") {
			y, ok := p.n("y")
			if !ok || math.IsNaN(y) || math.IsInf(y, 0) {
				continue
			}
			x, _ := scalarText(p["x"])
			if xn, ok := p["x"].(json.Number); ok {
				x = xn.String()
			} else {
				xnum = false
			}
			if !seen[x] {
				seen[x] = true
				xs = append(xs, x)
			}
			pts = append(pts, pt{x, y})
			if first || y < ymin {
				ymin = min(y, 0)
			}
			if first || y > ymax {
				ymax = y
			}
			first = false
		}
		series = append(series, pts)
		c.Series = append(c.Series, uiSeries{Name: s.s("name")})
	}
	if len(xs) == 0 {
		c.Empty = true
		return c
	}
	if xnum {
		sort.Slice(xs, func(i, j int) bool {
			a, _ := strconv.ParseFloat(xs[i], 64)
			b, _ := strconv.ParseFloat(xs[j], 64)
			return a < b
		})
	}
	ymin = math.Min(ymin, 0)
	step, top := niceScale(ymin, ymax)
	if top <= ymin {
		top = ymin + 1
	}
	plotW, plotH := c.PlotR-c.PlotL, c.PlotB-c.PlotT
	ypos := func(y float64) float64 { return uiRound1(c.PlotB - (y-ymin)/(top-ymin)*plotH) }
	for v := ymin; v <= top+step/2; v += step {
		c.Grid = append(c.Grid, uiTick{Pos: ypos(v), Label: fmtFloat(uiRound6(v))})
	}
	idx := map[string]int{}
	for i, x := range xs {
		idx[x] = i
	}
	n := len(xs)
	band := plotW / float64(n)
	xpos := func(i int) float64 {
		if c.Kind == "bar" || n == 1 {
			return uiRound1(c.PlotL + band*(float64(i)+0.5))
		}
		return uiRound1(c.PlotL + plotW*float64(i)/float64(n-1))
	}
	every := max(1, int(math.Ceil(float64(n)/8)))
	for i, x := range xs {
		if i%every == 0 || i == n-1 {
			c.XTicks = append(c.XTicks, uiTick{Pos: xpos(i), Label: cutRunes(x, 16)})
		}
	}
	ns := max(len(series), 1)
	for si, pts := range series {
		s := &c.Series[si]
		s.Class = "ui-s" + strconv.Itoa(si%6)
		var pp []string
		sort.SliceStable(pts, func(a, b int) bool { return idx[pts[a].x] < idx[pts[b].x] })
		for _, p := range pts {
			x, y := xpos(idx[p.x]), ypos(p.y)
			label := fmt.Sprintf("%s, %s: %s", s.Name, p.x, fmtFloat(p.y))
			if c.Kind == "bar" {
				gw := band * 0.8
				bw := gw / float64(ns)
				bx := uiRound1(c.PlotL + band*float64(idx[p.x]) + band*0.1 + bw*float64(si))
				y0 := ypos(0)
				top, h := math.Min(y, y0), math.Abs(y0-y)
				s.Bars = append(s.Bars, uiBar{X: bx, Y: uiRound1(top), W: uiRound1(math.Max(bw-1, 1)), H: uiRound1(math.Max(h, 0.5))})
				s.Dots = append(s.Dots, uiDot{X: bx, Y: y, Label: label})
			} else {
				pp = append(pp, fmt.Sprintf("%g,%g", x, y))
				s.Dots = append(s.Dots, uiDot{X: x, Y: y, Label: label})
			}
		}
		s.Points = strings.Join(pp, " ")
	}
	c.Head = append([]string{c.XLabel}, make([]string, 0)...)
	if c.Head[0] == "" {
		c.Head[0] = "x"
	}
	for _, s := range c.Series {
		c.Head = append(c.Head, s.Name)
	}
	for _, x := range xs {
		row := []string{x}
		for _, pts := range series {
			v := ""
			for _, p := range pts {
				if p.x == x {
					v = fmtFloat(p.y)
				}
			}
			row = append(row, v)
		}
		c.Data = append(c.Data, row)
	}
	return c
}

// niceScale returns a tick step and the top of the axis (4-5 ticks).
func niceScale(lo, hi float64) (step, top float64) {
	span := hi - lo
	if span <= 0 {
		span = math.Max(math.Abs(hi), 1)
	}
	raw := span / 4
	mag := math.Pow(10, math.Floor(math.Log10(raw)))
	switch f := raw / mag; {
	case f <= 1:
		step = mag
	case f <= 2:
		step = 2 * mag
	case f <= 5:
		step = 5 * mag
	default:
		step = 10 * mag
	}
	top = lo + math.Ceil(span/step)*step
	return step, top
}

func uiRound1(f float64) float64 { return math.Round(f*10) / 10 }
func uiRound6(f float64) float64 { return math.Round(f*1e6) / 1e6 }
