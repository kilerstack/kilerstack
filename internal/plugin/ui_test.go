package plugin

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// everyComponent is an answer with each component of the catalog once.
const everyComponent = `{"ui": 1, "blocks": [
 {"type": "page", "title": "Demo", "description": "All of it", "actions": [
   {"type": "button", "label": "Reload", "action": "reload"},
   {"type": "link", "label": "Docs", "href": "https://docs.example.com/x"},
   {"type": "download", "label": "CSV", "action": "export"}],
  "blocks": [
   {"type": "section", "title": "S", "collapsible": true, "collapsed": false, "blocks": [{"type": "divider"}]},
   {"type": "stack", "direction": "row", "gap": "sm", "blocks": [{"type": "badge", "text": "new", "tone": "ok"}]},
   {"type": "grid", "columns": 3, "blocks": [{"type": "stat", "label": "Users", "value": 3, "tone": "info", "help": "h"}]},
   {"type": "tabs", "id": "t", "active": "a", "action": "tab", "tabs": [{"id": "a", "label": "A", "blocks": []}, {"id": "b", "label": "B"}]},
   {"type": "modal", "id": "m", "title": "Edit", "open": true, "blocks": [
     {"type": "form", "id": "f", "action": "save", "submit": "Save", "cancel": "Cancel", "values": {"key": "k"}, "fields": [
       {"name": "a", "type": "text", "label": "A", "required": true, "max_length": 10, "default": "x", "placeholder": "p"},
       {"name": "b", "type": "textarea", "label": "B", "rows": 4},
       {"name": "c", "type": "number", "label": "C", "min": 0, "max": 100, "step": 1},
       {"name": "d", "type": "select", "label": "D", "options": ["x", {"value": "y", "label": "Y"}], "multiple": true},
       {"name": "e", "type": "toggle", "label": "E", "default": true},
       {"name": "f", "type": "date", "label": "F"},
       {"name": "g", "type": "datetime", "label": "G"},
       {"name": "h", "type": "user", "label": "H"},
       {"name": "i", "type": "secret", "label": "I"},
       {"name": "j", "type": "json", "label": "J", "default": {"a": 1}}]}]},
   {"type": "stats", "items": [{"label": "A", "value": "1"}, {"label": "B", "value": null}]},
   {"type": "card", "title": "C", "text": "t", "blocks": [{"type": "markdown", "text": "**b**"}], "actions": [{"type": "button", "label": "Go", "opens": "m"}]},
   {"type": "alert", "level": "warn", "title": "T", "text": "careful"},
   {"type": "code", "text": "select 1", "language": "sql", "copy": true},
   {"type": "json", "value": {"a": [1, 2]}, "title": "J", "collapsed": true},
   {"type": "empty", "title": "Nothing", "text": "yet", "action": {"type": "button", "label": "Add", "action": "add"}},
   {"type": "table", "id": "tbl", "title": "Rows", "columns": [
      {"key": "name", "label": "Name"}, {"key": "n", "type": "number", "editable": true, "editor": "number", "min": 0, "max": 9},
      {"key": "on", "type": "boolean", "editable": true, "editor": "toggle"}, {"key": "st", "type": "badge"},
      {"key": "at", "type": "date"}, {"key": "c", "type": "code"}],
    "rows": [{"id": "r1", "name": "x", "n": 1, "on": true, "st": {"text": "ok", "tone": "ok"}, "at": "2026-01-01", "c": "a"}, {"id": 2, "name": null}],
    "paging": {"page": 1, "page_size": 2, "total": 9, "has_more": true, "action": "page"},
    "row_actions": [{"label": "Delete", "action": "del", "tone": "danger", "confirm": "Sure?"}],
    "edit_action": "edit", "selectable": true, "bulk_actions": [{"label": "Delete all", "action": "del_many"}], "empty": "No rows"},
   {"type": "chart", "kind": "line", "title": "Per day", "x_label": "day", "y_label": "n",
    "series": [{"name": "sent", "points": [{"x": "d1", "y": 1}, {"x": "d2", "y": 2.5}]}]},
   {"type": "log", "title": "Log", "lines": [{"time": "2026-01-01T00:00:00Z", "text": "hi", "level": "info"}]},
   {"type": "confirm", "id": "c1", "title": "Sure?", "text": "Really", "action": "wipe", "values": {"all": true}, "confirm_label": "Wipe", "tone": "danger"},
   {"type": "link", "label": "Other page", "page": "other"},
   {"type": "link", "label": "Panel", "href": "/projects/x/plugins"}]}],
 "state": {"tab": "a"}, "toast": {"tone": "ok", "text": "Saved"}, "refresh": 5, "redirect": "other", "close": true,
 "errors": {"a": "too long"}, "download": {"filename": "x.csv", "mime": "text/csv", "text": "a,b"}}`

func uiManifest() *Manifest {
	return &Manifest{ID: "demo", UI: &UI{AllowLinks: []string{"docs.example.com"},
		Pages: []Page{{ID: "main", Title: "Main", Function: "ui"}, {ID: "other", Title: "Other", Function: "ui"}}}}
}

// invalids walks a tree and lists the reasons of invalid blocks.
func invalids(v any) []string {
	var out []string
	switch x := v.(type) {
	case map[string]any:
		if x["type"] == "invalid" {
			out = append(out, fmt.Sprint(x["reason"]))
		}
		for _, c := range x {
			out = append(out, invalids(c)...)
		}
	case []any:
		for _, c := range x {
			out = append(out, invalids(c)...)
		}
	}
	return out
}

func TestValidateAnswerEveryComponent(t *testing.T) {
	a, err := ValidateAnswer([]byte(everyComponent), uiManifest())
	if err != nil {
		t.Fatal(err)
	}
	if bad := invalids(a.Blocks); len(bad) > 0 {
		t.Fatalf("invalid blocks: %v", bad)
	}
	if a.Refresh != 5 || a.Redirect != "other" || !a.Close || a.Toast.Text != "Saved" || a.Errors["a"] != "too long" ||
		a.Download.Filename != "x.csv" || string(a.State) != `{"tab":"a"}` {
		t.Fatalf("extras: %+v", a)
	}
	// Every component of the catalog is in the sample.
	for _, typ := range ComponentTypes() {
		if !strings.Contains(everyComponent, `"type": "`+typ+`"`) {
			t.Errorf("the sample has no %s", typ)
		}
	}
}

// one validates a single block and returns its invalid reasons.
func one(t *testing.T, block string) []string {
	t.Helper()
	a, err := ValidateAnswer([]byte(`{"ui":1,"blocks":[`+block+`]}`), uiManifest())
	if err != nil {
		t.Fatalf("%s: %v", block, err)
	}
	return invalids(a.Blocks)
}

func TestValidateAnswerBlockErrors(t *testing.T) {
	cases := []struct{ block, want string }{
		{`{"type":"nope"}`, `unknown component "nope"`},
		{`{"text":"x"}`, "needs a type"},
		{`"x"`, "must be an object"},
		{`{"type":"badge","text":"x","colour":"red"}`, `unknown key "colour"`},
		{`{"type":"badge"}`, "text is required"},
		{`{"type":"badge","text":1}`, "text: must be text"},
		{`{"type":"badge","text":"x","tone":"pink"}`, "tone: must be one of"},
		{`{"type":"grid","columns":7,"blocks":[]}`, "columns: must be from 1 to 6"},
		{`{"type":"grid","columns":1.5}`, "whole number"},
		{`{"type":"section","collapsible":"yes"}`, "true or false"},
		{`{"type":"modal","title":"x"}`, "modal needs an id"},
		{`{"type":"divider","id":"a b"}`, "id must match"},
		{`{"type":"button","label":"x"}`, "needs action or opens"},
		{`{"type":"button","label":"x","action":"a.b"}`, "action: must match"},
		{`{"type":"link","label":"x","href":"javascript:alert(1)"}`, "href must be a panel path"},
		{`{"type":"link","label":"x","href":"https://evil.example.org/"}`, "not in ui.allow_links"},
		{`{"type":"link","label":"x","href":"//evil.example.org/"}`, "href must be a panel path"},
		{`{"type":"link","label":"x","href":"http://docs.example.com/"}`, "href must be a panel path"},
		{`{"type":"link","label":"x","href":"https://u:p@docs.example.com/"}`, "href must be a panel path"},
		{`{"type":"link","label":"x","page":"nope"}`, "names no page"},
		{`{"type":"page","title":"x","actions":[{"type":"divider"}]}`, "divider is not allowed here"},
		{`{"type":"form","id":"f","action":"a","fields":[{"name":"x","type":"text","label":"X","min":1}]}`, "min applies to number"},
		{`{"type":"form","id":"f","action":"a","fields":[{"name":"x","type":"color","label":"X"}]}`, "type: must be one of"},
		{`{"type":"form","id":"f","action":"a","fields":[{"name":"x","type":"select","label":"X"}]}`, "needs options"},
		{`{"type":"form","id":"f","action":"a","fields":[{"name":"x","type":"text","label":"X"},{"name":"x","type":"text","label":"Y"}]}`, "used twice"},
		{`{"type":"form","id":"f","action":"a","fields":[{"name":"x y","type":"text","label":"X"}]}`, "name: must match"},
		{`{"type":"table","columns":[{"key":"a"}],"rows":[{"b":1}]}`, `"b" is not a column`},
		{`{"type":"table","columns":[{"key":"a"}],"rows":[{"a":1}],"row_actions":[{"label":"x","action":"y"}]}`, "needs an id"},
		{`{"type":"table","columns":[{"key":"a","editable":true}],"rows":[]}`, "need edit_action"},
		{`{"type":"table","columns":[{"key":"a"}],"bulk_actions":[{"label":"x","action":"y"}]}`, "need selectable"},
		{`{"type":"table","columns":[{"key":"a"}],"rows":[{"a":{"x":1}}]}`, "must be text, a number"},
		{`{"type":"table","columns":[{"key":"a"}],"rows":[{"id":"1"},{"id":"1"}]}`, "used twice"},
		{`{"type":"chart","kind":"pie","title":"x","series":[]}`, "kind: must be one of"},
		{`{"type":"chart","kind":"bar","title":"x","series":[{"name":"s","points":[{"x":"a","y":"b"}]}]}`, "must be a number"},
		{`{"type":"tabs","id":"t","tabs":[{"id":"a","label":"A"}],"active":"b"}`, "active names no tab"},
		{`{"type":"stats","items":[{"label":"a","value":{"x":1}}]}`, "must be text, a number"},
		{`{"type":"button","label":"x","action":"a","values":{"a b":1}}`, "must match"},
	}
	for _, c := range cases {
		got := one(t, c.block)
		if len(got) != 1 || !strings.Contains(got[0], c.want) {
			t.Errorf("%s: got %v, want %q", c.block, got, c.want)
		}
	}
	// A bad block inside a good one: the parent stays, the child is replaced.
	got := one(t, `{"type":"section","title":"ok","blocks":[{"type":"badge","text":"fine"},{"type":"script"}]}`)
	if len(got) != 1 || !strings.Contains(got[0], "script") {
		t.Fatalf("nested: %v", got)
	}
}

func TestValidateAnswerLimits(t *testing.T) {
	deep := `{"type":"divider"}`
	for i := 0; i < MaxUIDepth; i++ {
		deep = `{"type":"stack","blocks":[` + deep + `]}`
	}
	if got := one(t, deep); len(got) != 1 || !strings.Contains(got[0], "deeper than 12") {
		t.Fatalf("depth: %v", got)
	}
	ok := `{"type":"divider"}`
	for i := 0; i < MaxUIDepth-1; i++ {
		ok = `{"type":"stack","blocks":[` + ok + `]}`
	}
	if got := one(t, ok); len(got) != 0 {
		t.Fatalf("depth 12: %v", got)
	}
	many := strings.Repeat(`{"type":"divider"},`, MaxUIBlocks) + `{"type":"divider"}`
	if _, err := ValidateAnswer([]byte(`{"ui":1,"blocks":[`+many+`]}`), nil); err == nil || !strings.Contains(err.Error(), "more than 2000 blocks") {
		t.Fatalf("count: %v", err)
	}
	if _, err := ValidateAnswer([]byte(`{"ui":1,"blocks":[`+strings.Repeat(`{"type":"divider"},`, MaxUIBlocks-1)+`{"type":"divider"}]}`), nil); err != nil {
		t.Fatalf("2000 blocks: %v", err)
	}
	big := `{"ui":1,"state":{"x":"` + strings.Repeat("a", MaxUIState) + `"}}`
	if _, err := ValidateAnswer([]byte(big), nil); err == nil || !strings.Contains(err.Error(), "state is larger") {
		t.Fatalf("state: %v", err)
	}
	if got := one(t, `{"type":"markdown","text":"`+strings.Repeat("a", maxMarkdown+1)+`"}`); len(got) != 1 || !strings.Contains(got[0], "at most") {
		t.Fatalf("markdown: %v", got)
	}
	if got := one(t, `{"type":"json","value":"`+strings.Repeat("a", maxJSONVal)+`"}`); len(got) != 1 || !strings.Contains(got[0], "larger") {
		t.Fatalf("json: %v", got)
	}
}

func TestValidateAnswerTopLevel(t *testing.T) {
	cases := []struct{ answer, want string }{
		{`<html>`, "not JSON"},
		{`[1]`, "must be a JSON object"},
		{`{"blocks":[]}`, `"ui": 1`},
		{`{"ui":2,"blocks":[]}`, `"ui": 1`},
		{`{"ui":1,"blocks":{}}`, "blocks must be a list"},
		{`{"ui":1,"html":"<b>"}`, `unknown key "html"`},
		{`{"ui":1,"refresh":1}`, "refresh"},
		{`{"ui":1,"refresh":301}`, "refresh"},
		{`{"ui":1,"redirect":"nope"}`, "redirect must be a page id"},
		{`{"ui":1,"toast":{"text":"x","tone":"x"}}`, "toast"},
		{`{"ui":1,"toast":"hi"}`, "toast"},
		{`{"ui":1,"errors":{"a b":"x"}}`, "errors"},
		{`{"ui":1,"close":"yes"}`, "close"},
		{`{"ui":1,"download":{"filename":"../x","mime":"text/csv","text":""}}`, "filename"},
		{`{"ui":1,"download":{"filename":"x.html","mime":"text/html","text":"<b>"}}`, "mime"},
		{`{"ui":1} {"ui":1}`, "more than one"},
	}
	for _, c := range cases {
		_, err := ValidateAnswer([]byte(c.answer), uiManifest())
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.answer, err, c.want)
		}
	}
}

// Hostile strings pass validation unchanged (the panel escapes them); they never become another component.
func TestValidateAnswerHostileText(t *testing.T) {
	hostile := `<script>alert(1)</script>\"><img src=x onerror=alert(1)>`
	a, err := ValidateAnswer([]byte(`{"ui":1,"blocks":[{"type":"alert","text":"`+hostile+`","title":"`+hostile+`"}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(a.Blocks)
	if !strings.Contains(string(b), "\\u003cscript\\u003ealert(1)") {
		t.Fatalf("%s", b)
	}
}

func TestStateSignature(t *testing.T) {
	key := []byte("k")
	now := time.Unix(1_800_000_000, 0)
	tok := signState(key, "ref", "demo", "main", []byte(`{"tab":"b"}`), now)
	st, err := openState(key, "ref", "demo", "main", tok, now.Add(time.Hour))
	if err != nil || string(st) != `{"tab":"b"}` {
		t.Fatalf("valid: %s %v", st, err)
	}
	bad := []struct{ name, tok, ref, page string }{
		{"other page", tok, "ref", "other"},
		{"other project", tok, "ref2", "main"},
		{"forged state", strings.Replace(tok, strings.Split(tok, ".")[1], "eyJ0YWIiOiJ4In0", 1), "ref", "main"},
		{"no mac", strings.Join(strings.Split(tok, ".")[:3], "."), "ref", "main"},
		{"garbage", "hello", "ref", "main"},
	}
	for _, b := range bad {
		if _, err := openState(key, b.ref, "demo", b.page, b.tok, now); err == nil {
			t.Errorf("%s: accepted", b.name)
		}
	}
	if _, err := openState([]byte("other key"), "ref", "demo", "main", tok, now); err == nil {
		t.Error("other key: accepted")
	}
	if _, err := openState(key, "ref", "demo", "main", tok, now.Add(uiStateTTL+time.Second)); err == nil {
		t.Error("expired: accepted")
	}
}

func TestUILimiter(t *testing.T) {
	var l uiLimiter
	now := time.Unix(1_800_000_000, 0)
	for i := 0; i < UIRate; i++ {
		if !l.allow("a", now) {
			t.Fatalf("call %d refused", i)
		}
	}
	if l.allow("a", now) {
		t.Fatal("call 9 in the same second allowed")
	}
	if !l.allow("b", now) {
		t.Fatal("another plugin shares the bucket")
	}
	if !l.allow("a", now.Add(200*time.Millisecond)) {
		t.Fatal("no refill after 200 ms")
	}
}

func TestUIManifestLint(t *testing.T) {
	base := func(extra string) Problems {
		m := &Manifest{Schema: 1, ID: "demo", Name: "Demo", Version: "1.0.0", Summary: "x"}
		switch extra {
		case "no page":
			m.Functions = []Function{{Slug: "ui", UI: true}}
		case "not ui":
			m.Functions = []Function{{Slug: "ui"}}
			m.UI = &UI{Pages: []Page{{ID: "p", Title: "P", Function: "ui"}}}
		case "bad host":
			m.UI = &UI{AllowLinks: []string{"https://x.com"}, Pages: []Page{{ID: "p", Title: "P", Blocks: []Block{{Type: "markdown", Text: "x"}}}}}
		case "ok":
			m.Functions = []Function{{Slug: "ui", UI: true}}
			m.UI = &UI{AllowLinks: []string{"docs.example.com"}, Pages: []Page{{ID: "p", Title: "P", Function: "ui"}}}
		}
		return m.Validate()
	}
	for want, c := range map[string]string{"needs a page": "no page", "not a ui function": "not ui", "lower case host": "bad host"} {
		ps := base(c)
		if len(ps) != 1 || !strings.Contains(ps[0].Msg, want) {
			t.Errorf("%s: %v", c, ps)
		}
	}
	if ps := base("ok"); ps != nil {
		t.Errorf("ok: %v", ps)
	}
}
