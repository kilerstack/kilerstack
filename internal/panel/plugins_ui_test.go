package panel

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
)

// renderRoot draws an answer of a ui function as the content region.
func renderRoot(t *testing.T, ans *uiAnswerJSON, u *uiCtx) string {
	t.Helper()
	p := testPanel()
	if u == nil {
		u = &uiCtx{Root: "ui-root", Post: "/p/_ui", Download: "/p/_download", Users: "/p/_users", CSRF: "c", State: "s1",
			PageURL: func(id string) string { return "/p/pages/" + id }}
	}
	var b bytes.Buffer
	if err := p.pages["plugins_page"].ExecuteTemplate(&b, "ui-root", uiRoot(u, ans, nil)); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func decodeAnswer(t *testing.T, raw []byte) *uiAnswerJSON {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var a uiAnswerJSON
	if err := dec.Decode(&a); err != nil {
		t.Fatal(err)
	}
	return &a
}

// Every component of the catalog draws, with its accessible parts.
func TestUIRenderEveryComponent(t *testing.T) {
	raw, err := os.ReadFile("../plugin/testdata/every_component.json")
	if err != nil {
		t.Fatal(err)
	}
	// The function's state is JSON; the API sends it signed, as text.
	raw = bytes.Replace(raw, []byte(`"state": {"tab": "a"},`), nil, 1)
	a := decodeAnswer(t, raw)
	a.Close = false
	out := renderRoot(t, a, nil)
	for _, want := range []string{
		`id="ui-root"`, `name="_state" value="s1"`,
		`<h2 class="ui-h">Demo</h2>`, `<details class="ui-section"`, `ui-dir-row ui-gap-sm`, `ui-grid ui-cols-3`,
		`role="tablist"`, `role="tab"`, `aria-selected="true"`, `role="tabpanel"`, `hx-vals="{&#34;_action&#34;:&#34;tab&#34;`,
		`<dialog id="ui-m" class="ui-modal" aria-labelledby="ui-m-t" data-ui-open>`, `data-close`,
		`<form id="ui-f" class="ui-form"`, `name="s:a"`, `maxlength="10"`, `required`, `<textarea id="ui-f-b"`,
		`type="number" min="0" max="100" step="1"`, `name="m:d" multiple`, `name="b:e" value="false"`, `type="checkbox" name="b:e" value="true" checked`,
		`type="date"`, `type="datetime-local"`, `list="ui-f-h-list"`, `hx-get="/p/_users"`, `type="password" autocomplete="new-password"`,
		`data-ui-json`, `aria-invalid="true"`, `id="ui-f-a-err">too long</div>`, `aria-describedby=" ui-f-a-err"`,
		`class="pl-stat`, `<b>3</b>`, `class="badge ok"`, `banner pl-alert warn`, `<strong>b</strong>`,
		`data-copy-text="select 1"`, `<details class="ui-json"`, `empty-card ui-empty`,
		`data-ui-sort`, `data-ui-selall="ui-tbl"`, `name="m:ids" value="r1"`, `class="ui-cell-edit"`, `name="n:value" value="1"`,
		`<span class="badge ok">ok</span>`, `hx-confirm="Sure?"`, `Rows 1-2 of 9`, `page\&#34;:2`,
		`<svg class="ui-svg ui-chart-line"`, `role="img"`, `<polyline fill="none" points="`, `<table class="sr"><caption>Per day</caption>`,
		`<ol class="ui-log-lines">`, `ui-lv-info`, `<dialog id="ui-c1"`, `href="/p/pages/other"`, `href="https://docs.example.com/x" rel="noopener noreferrer" target="_blank"`,
		`<form class="ui-download" method="post" action="/p/_download" hx-boost="false">`, `name="_csrf" value="c"`,
		`data-ui-refresh="5"`, `hx-trigger="every 5s"`, `data-ui-opens="ui-m"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %s", want)
		}
	}
	if strings.Contains(out, "ui-invalid") {
		t.Errorf("an invalid block:\n%s", out)
	}
	// Close: true closes the modals.
	a.Close = true
	if out := renderRoot(t, a, nil); strings.Contains(out, "data-ui-open>") {
		t.Error("close: true left a modal open")
	}
}

// Hostile strings in every text field stay text; links stay on panel paths and https.
func TestUIRenderEscapes(t *testing.T) {
	h := `<script>alert(1)</script>"><img src=x onerror=alert(1)>`
	hj, _ := json.Marshal(h)
	hs := string(hj)
	raw := `{"ui":1,"blocks":[
	 {"type":"page","title":` + hs + `,"description":` + hs + `,"blocks":[
	  {"type":"section","title":` + hs + `,"description":` + hs + `},
	  {"type":"tabs","id":"t","tabs":[{"id":"a","label":` + hs + `}]},
	  {"type":"modal","id":"m","title":` + hs + `},
	  {"type":"stats","items":[{"label":` + hs + `,"value":` + hs + `,"help":` + hs + `}]},
	  {"type":"card","title":` + hs + `,"text":` + hs + `},
	  {"type":"badge","text":` + hs + `},
	  {"type":"alert","title":` + hs + `,"text":` + hs + `},
	  {"type":"markdown","text":` + hs + `},
	  {"type":"code","text":` + hs + `,"language":` + hs + `},
	  {"type":"json","title":` + hs + `,"value":{"k":` + hs + `}},
	  {"type":"empty","title":` + hs + `,"text":` + hs + `},
	  {"type":"table","id":"tb","title":` + hs + `,"columns":[{"key":"a","label":` + hs + `,"editable":true},{"key":"b","type":"badge"}],
	   "rows":[{"id":` + hs + `,"a":` + hs + `,"b":{"text":` + hs + `}}],"edit_action":"e","row_actions":[{"label":` + hs + `,"action":"x","confirm":` + hs + `}],"empty":` + hs + `},
	  {"type":"chart","kind":"bar","title":` + hs + `,"x_label":` + hs + `,"series":[{"name":` + hs + `,"points":[{"x":` + hs + `,"y":1}]}]},
	  {"type":"log","title":` + hs + `,"lines":[{"time":` + hs + `,"text":` + hs + `}]},
	  {"type":"form","id":"f","action":"a","submit":` + hs + `,"cancel":` + hs + `,"values":{"k":` + hs + `},"fields":[
	    {"name":"n","type":"text","label":` + hs + `,"help":` + hs + `,"default":` + hs + `,"placeholder":` + hs + `},
	    {"name":"s","type":"select","label":` + hs + `,"options":[` + hs + `,{"value":` + hs + `,"label":` + hs + `}]},
	    {"name":"j","type":"json","label":` + hs + `,"default":` + hs + `}]},
	  {"type":"button","label":` + hs + `,"action":"x","confirm":` + hs + `,"values":{"v":` + hs + `}},
	  {"type":"confirm","id":"c","title":` + hs + `,"text":` + hs + `,"action":"x","confirm_label":` + hs + `},
	  {"type":"link","label":` + hs + `,"href":"javascript:alert(1)"},
	  {"type":"link","label":"x","href":"//evil.example/"},
	  {"type":"download","label":` + hs + `,"action":"d","values":{"v":` + hs + `}},
	  {"type":"invalid","reason":` + hs + `,"component":` + hs + `},
	  {"type":` + hs + `}]}],
	 "errors":{"n":` + hs + `}}`
	a := decodeAnswer(t, []byte(raw))
	u := &uiCtx{Root: "ui-root", Post: "/p/_ui", Download: "/p/_download", CSRF: "c", State: `"><script>`, Form: "f",
		Sent: url.Values{"s:n": {h}}, PageURL: func(id string) string { return "/p/" + id }}
	out := renderRoot(t, a, u)
	for _, bad := range []string{"<script", "<img", `href="javascript:`, `href="//evil`, "onerror=alert(1)>"} {
		if strings.Contains(out, bad) {
			i := strings.Index(out, bad)
			t.Errorf("output contains %q near: %s", bad, out[max(0, i-200):min(len(out), i+100)])
		}
	}
	if n := strings.Count(out, "&lt;script&gt;alert(1)&lt;/script&gt;"); n < 30 {
		t.Errorf("only %d escaped copies of the hostile string", n)
	}
	// A hostile text never closes an attribute.
	if regexp.MustCompile(`"\s*><img`).MatchString(out) {
		t.Error("an attribute was closed by plugin text")
	}
}

func TestUIFormValues(t *testing.T) {
	f := url.Values{"_values": {`{"id":"r1","n":2,"bad key":1}`}, "s:title": {"hi"}, "n:count": {"12"}, "n:empty": {""},
		"b:on": {"false", "true"}, "b:off": {"false"}, "m:ids": {"a", "b"}, "j:data": {`{"a":1}`}, "j:bad": {`{"a":`},
		"n:nan": {"12abc"}, "x y:z": {"1"}, "s:bad name!": {"1"}}
	v, errs := uiFormValues(f)
	b, _ := json.Marshal(v)
	want := `{"count":12,"data":{"a":1},"empty":null,"id":"r1","ids":["a","b"],"n":2,"off":false,"on":true,"title":"hi"}`
	if string(b) != want {
		t.Errorf("values %s\nwant   %s", b, want)
	}
	if !strings.HasPrefix(errs["bad"], "Not valid JSON") || errs["nan"] != "Enter a number." || len(errs) != 2 {
		t.Errorf("errors %v", errs)
	}
}

func TestUIChart(t *testing.T) {
	m := jmap{"kind": "bar", "title": "t", "series": []any{
		map[string]any{"name": "a", "points": []any{map[string]any{"x": "d1", "y": json.Number("3")}, map[string]any{"x": "d2", "y": json.Number("-1")}}},
		map[string]any{"name": "b", "points": []any{map[string]any{"x": "d2", "y": json.Number("10")}}}}}
	c := buildChart(m)
	if c.Empty || len(c.Series) != 2 || len(c.Series[0].Bars) != 2 || len(c.Series[1].Bars) != 1 || len(c.Data) != 2 {
		t.Fatalf("%+v", c)
	}
	for _, s := range c.Series {
		for _, b := range s.Bars {
			if b.Y < c.PlotT-0.1 || b.Y+b.H > c.PlotB+0.1 || b.X < c.PlotL || b.X+b.W > c.PlotR+0.1 {
				t.Errorf("bar outside the plot: %+v", b)
			}
		}
	}
	if got := c.Data[1]; got[0] != "d2" || got[1] != "-1" || got[2] != "10" {
		t.Errorf("data %v", got)
	}
	if e := buildChart(jmap{"kind": "line", "series": []any{}}); !e.Empty {
		t.Error("an empty chart is not empty")
	}
}

func TestUserAccess(t *testing.T) {
	for _, c := range []struct {
		perms      []string
		ids, email bool
	}{
		{nil, false, false}, {[]string{"read:auth.users"}, true, true}, {[]string{"read:auth.users(id)"}, true, false},
		{[]string{"read:auth.users(email,id)"}, true, true}, {[]string{"read:auth.users(email)"}, false, false},
		{[]string{"write:auth.users", "read:auth.usersx"}, false, false},
	} {
		if i, e := userAccess(c.perms); i != c.ids || e != c.email {
			t.Errorf("%v: %v %v", c.perms, i, e)
		}
	}
}
