package panel

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kilerstack/kilerstack/internal/project"
)

func TestPermissionLabels(t *testing.T) {
	cases := map[string]string{
		"read:auth.users(id,email)":                   "Read user ids and e-mails",
		"read:auth.users":                             "Read all user data (every column of auth.users)",
		"read:public.profiles":                        "Read every column of public.profiles",
		"read:public.profiles(name,id)":               "Read columns id, name of public.profiles",
		"write:public.inbox":                          "Add, change and delete rows of public.inbox",
		"write:public.inbox(seen)":                    "Add rows and change columns seen of public.inbox (no delete)",
		"write:auth.users(email)":                     "Change e-mails",
		"net:fcm.googleapis.com":                      "Send requests to fcm.googleapis.com",
		"net:example.com:8443":                        "Send requests to example.com:8443",
		"cron":                                        "Run scheduled jobs",
		"trigger:public.t(insert,delete)->plugin_x.f": "Run plugin_x.f when rows of public.t change (insert, delete)",
		"export:plugin_x.is_premium(uuid, text)":      "Offers SQL functions: plugin_x.is_premium(uuid, text) (anon, authenticated and service_role may call it)",
		"uses:jobs":                                   "Calls the SQL functions plugin jobs offers (its exports)",
		"uses:fcm-push(optional)":                     "Calls the SQL functions plugin fcm-push offers (its exports), when that plugin is installed",
	}
	for raw, want := range cases {
		l := permissionLabel(raw)
		if l.Text != want || l.Raw != raw || l.Kind == "unknown" {
			t.Errorf("%s: got %+v, want %q", raw, l, want)
		}
	}
	// Every permission kind of the standard has a label that is not the raw string.
	for _, raw := range []string{"read:a.b", "write:a.b", "net:h.example", "cron"} {
		if l := permissionLabel(raw); l.Text == raw {
			t.Errorf("%s has no label", raw)
		}
	}
	// Unknown or malformed strings fall back to the raw text.
	for _, raw := range []string{"storage:avatars", "read:nodot", "cron:x", "net:", "", "service_role"} {
		if l := permissionLabel(raw); l.Text != raw || l.Kind != "unknown" {
			t.Errorf("%q: got %+v, want the raw string", raw, l)
		}
	}
}

func TestMarkdownSafe(t *testing.T) {
	src := "# Title <b>x</b>\n\nText with <script>alert(1)</script> and \"><img src=x onerror=alert(1)>.\n\n" +
		"- [ok](https://example.com/a?b=1&c=2)\n- [bad](javascript:alert(1))\n- [data](data:text/html,x)\n- [panel](/projects/x)\n" +
		"- [proto](//evil.com) and [entity](&#106;avascript:alert(1))\n\n```\n<script>alert(2)</script>\n```\n\n**bold** *it* `<code>`\n"
	out := string(renderMarkdown(src))
	for _, bad := range []string{"<script", "<img", "<b>", `href="javascript`, `href="data:`, `href="//`, "onerror=alert(1)>", "&#106;avascript:alert(1)\""} {
		if strings.Contains(out, bad) {
			t.Errorf("markdown output contains %q:\n%s", bad, out)
		}
	}
	for _, good := range []string{"<h3>Title &lt;b&gt;x&lt;/b&gt;</h3>", `<a href="https://example.com/a?b=1&amp;c=2" rel="noopener noreferrer" target="_blank">ok</a>`,
		`<a href="/projects/x" rel="noopener noreferrer">panel</a>`, "&lt;script&gt;alert(2)&lt;/script&gt;", "<strong>bold</strong>", "<em>it</em>",
		"<code>&lt;code&gt;</code>", "bad (javascript:alert(1))"} {
		if !strings.Contains(out, good) {
			t.Errorf("markdown output lacks %q:\n%s", good, out)
		}
	}
}

// testPanel has the templates only; no app behind it.
func testPanel() *Panel {
	p := &Panel{}
	p.loadTemplates()
	return p
}

func renderMain(t *testing.T, p *Panel, page string, data any) string {
	t.Helper()
	v := &View{Data: data, Query: url.Values{}, URL: "/x"}
	var b bytes.Buffer
	if err := p.pages[page].ExecuteTemplate(&b, "main", v); err != nil {
		t.Fatalf("%s: %v", page, err)
	}
	return b.String()
}

func sampleDetail() *plDetail {
	ok := false
	now := time.Now()
	min, max := 1.0, 100.0
	d := &plDetail{Name: "Notes <demo>", Summary: "Notes.", Schema: "plugin_notes_demo", Login: "p_x_pl_notes_demo",
		Plugin:      plRecord{ID: "notes-demo", Version: "1.0.0", Status: "needs-setup", HealthOK: &ok, HealthError: "<b>boom</b>", HealthAt: &now, UpdatedAt: now},
		Permissions: []string{"read:auth.users(id,email)", "net:example.com", "cron"},
		Grants:      []plGrant{{Object: "auth.users", Kind: "columns", Privileges: []string{"SELECT"}, Columns: []string{"email", "id"}}},
		Functions:   []plFn{{Name: "notes-demo-api", URL: "http://x/functions/v1/notes-demo-api", VerifyJWT: true}},
		Settings: []plSetting{
			{plField: plField{Key: "greeting", Label: "Greeting", Type: "text", Default: "hello"}, Value: "hi", IsDefault: false},
			{plField: plField{Key: "max_notes", Label: "Max notes", Type: "number", Min: &min, Max: &max, Default: 10.0}, Value: 10.0, IsDefault: true},
			{plField: plField{Key: "healthy", Label: "Report healthy", Type: "boolean", Default: true}, Value: true, IsDefault: true},
			{plField: plField{Key: "color", Label: "Color", Type: "select", Options: []string{"red", "green"}}, Value: "green"},
			{plField: plField{Key: "extra", Label: "Extra", Type: "json"}, Value: map[string]any{"a": 1.0}},
			{plField: plField{Key: "homepage", Label: "Homepage", Type: "url"}},
		},
		Secrets:        []plSecret{{Key: "API_TOKEN", Label: "API token", Type: "text", Required: true, Env: "PLUGIN_NOTES_DEMO_API_TOKEN"}},
		MissingSecrets: []string{"API_TOKEN"},
		Migrations:     []plMigration{{File: "001_init.sql", Checksum: strings.Repeat("a", 64), AppliedAt: now}},
	}
	d.Manifest.Health = "test/health.sql"
	d.Manifest.Cron = []plCron{{Name: "tick", Schedule: "2 seconds"}}
	d.Manifest.Triggers = []plTrigger{{Table: "public.inbox", Events: []string{"insert"}, Run: "plugin_notes_demo.on_inbox"}}
	return d
}

func TestPluginTemplates(t *testing.T) {
	p := testPanel()
	c := &Ctx{P: p, R: httptest.NewRequest("GET", "/projects/aaaa/plugins", nil), Proj: &project.Project{Ref: "aaaa"}}

	// Installed list: status, update marker, health; empty state.
	out := renderMain(t, p, "plugins_list", &plListData{Ref: "aaaa", Items: []plItem{{plRecord: plRecord{ID: "notes-demo", Version: "1.0.0", Status: "needs-setup"},
		Name: "Notes", MissingSecrets: []string{"API_TOKEN"}, UpdateTo: "1.1.0"}}})
	for _, want := range []string{"needs-setup", "update 1.1.0", "Not checked", "/projects/aaaa/plugins/notes-demo"} {
		if !strings.Contains(out, want) {
			t.Errorf("list lacks %q", want)
		}
	}
	if out := renderMain(t, p, "plugins_list", &plListData{Ref: "aaaa"}); !strings.Contains(out, "No plugins installed") {
		t.Error("list empty state")
	}

	// Catalog: chips in plain words; no builtin runtime disables install.
	cat := &plCatalog{Plugins: []plCatEntry{{ID: "fcm-push", Name: "Firebase Push", Version: "1.0.0", Permissions: []string{"read:auth.users(id,email)", "net:fcm.googleapis.com", "cron"}}}}
	out = renderMain(t, p, "plugins_catalog", &plListData{Ref: "aaaa", Catalog: cat})
	for _, want := range []string{"Read user ids and e-mails", "Send requests to fcm.googleapis.com", "Run scheduled jobs", "need the builtin functions runtime", "disabled"} {
		if !strings.Contains(out, want) {
			t.Errorf("catalog lacks %q", want)
		}
	}
	cat.FunctionsBuiltin = true
	if out = renderMain(t, p, "plugins_catalog", &plListData{Ref: "aaaa", Catalog: cat}); strings.Contains(out, "need the builtin") || !strings.Contains(out, "/plugins/_catalog/install?id=fcm-push") {
		t.Error("catalog with the builtin runtime must offer install")
	}

	// Install review: every permission with its raw string, functions, cron, triggers, secrets, settings, README.
	m := &plManifest{ID: "x", Functions: []plFunction{{Slug: "api"}}, Cron: []plCron{{Name: "tick", Schedule: "0 4 * * *"}},
		Triggers: []plTrigger{{Table: "public.t", Events: []string{"delete"}, Run: "plugin_x.f"}},
		Secrets:  []plField{{Key: "API_KEY", Label: "API key", Required: true}}, Settings: []plField{{Key: "ttl", Label: "TTL", Type: "number"}}}
	rv := newReview("aaaa", &plResult{ID: "x", Name: "X", Version: "1.0.0", Permissions: []string{"net:a.example", "cron"}, Migrations: []string{"001.sql"},
		Manifest: m, Readme: "# X\n<script>alert(1)</script>"})
	rv.Action, rv.Source = "/projects/aaaa/plugins/_install", "catalog"
	out = renderMain(t, p, "plugins_install", rv)
	for _, want := range []string{"Send requests to a.example", "net:a.example", "x-api", "plugin:x:tick", "public.t", "delete", "API_KEY", "ttl", "sql/001.sql", "&lt;script&gt;", "Install X"} {
		if !strings.Contains(out, want) {
			t.Errorf("review lacks %q", want)
		}
	}
	if strings.Contains(out, "<script>") {
		t.Error("review renders raw script")
	}

	// Detail: every tab renders; plugin strings are escaped; secrets show set/not set only.
	d := sampleDetail()
	for _, tab := range plTabs {
		x := p.detailViewNoAPI(c, d, tab.Key)
		out := renderMain(t, p, "plugins_detail", x)
		if strings.Contains(out, "<demo>") || strings.Contains(out, "<b>boom</b>") {
			t.Errorf("tab %s: plugin text not escaped", tab.Key)
		}
		switch tab.Key {
		case "overview":
			for _, want := range []string{"Setup is not finished", "Re-check", "Not healthy", "&lt;b&gt;boom&lt;/b&gt;"} {
				if !strings.Contains(out, want) {
					t.Errorf("overview lacks %q", want)
				}
			}
		case "settings":
			for _, want := range []string{`type="number"`, `min="1"`, `max="100"`, `type="checkbox"`, `<option value="green" selected`, "&#34;a&#34;: 1", `type="url"`, "Reset to default"} {
				if !strings.Contains(out, want) {
					t.Errorf("settings lacks %q", want)
				}
			}
		case "secrets":
			if !strings.Contains(out, "not set") || !strings.Contains(out, "API_TOKEN") {
				t.Error("secrets tab")
			}
		case "permissions":
			if !strings.Contains(out, "Read user ids and e-mails") || !strings.Contains(out, "email, id") {
				t.Error("permissions tab")
			}
		case "migrations":
			if !strings.Contains(out, "sql/001_init.sql") {
				t.Error("migrations tab")
			}
		case "danger":
			if !strings.Contains(out, "Uninstall...") || !strings.Contains(out, "Disable") {
				t.Error("danger tab")
			}
		}
	}

	// Settings errors appear next to their field.
	f := settingsForm("/b", d.Settings, map[string]string{"max_notes": "500 is above the maximum 100"})
	var b bytes.Buffer
	if err := p.pages["plugins_detail"].ExecuteTemplate(&b, "pl-settings", f); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `id="ps-max_notes-err"`) || !strings.Contains(b.String(), "above the maximum") {
		t.Errorf("inline error missing: %s", b.String())
	}

	// Secrets: an open Replace form never holds the value.
	sv := &plSecretsView{Base: "/b", Secrets: []plSecret{{Key: "API_TOKEN", Label: "T", IsSet: true}}, Edit: "API_TOKEN"}
	b.Reset()
	if err := p.pages["plugins_detail"].ExecuteTemplate(&b, "pl-secrets", sv); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `type="password" name="value"`) || strings.Contains(b.String(), "value=\"secret") || !strings.Contains(b.String(), ">set<") {
		t.Errorf("secret form: %s", b.String())
	}
}

// detailViewNoAPI is detailView without the API calls (tests).
func (p *Panel) detailViewNoAPI(c *Ctx, d *plDetail, tab string) *plDetailView {
	x := &plDetailView{Ref: "aaaa", ID: d.Plugin.ID, Base: plBase("aaaa", d.Plugin.ID), Tab: tab, D: d, Perms: permissionLabels(d.Permissions)}
	x.Tabs = map[string]any{"Cur": tab, "Items": []any{tabItem{"overview", "Overview", x.Base}}}
	x.Settings = settingsForm(x.Base, d.Settings, nil)
	x.Secrets = &plSecretsView{Base: x.Base, Secrets: d.Secrets, Missing: d.MissingSecrets}
	for _, f := range d.Functions {
		x.Fns = append(x.Fns, plFnRow{plFn: f, Hosts: []string{"example.com"}})
	}
	return x
}

func hxRequest(method, target string, body *strings.Reader, ctype string) *http.Request {
	r := httptest.NewRequest(method, target, body)
	r.Header.Set("HX-Request", "true")
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	return r
}

func TestPluginHandlers(t *testing.T) {
	p := testPanel()
	newCtx := func(r *http.Request, rec *httptest.ResponseRecorder) *Ctx {
		c := &Ctx{P: p, R: r, Proj: &project.Project{Ref: "aaaa"}}
		c.W = &triggerWriter{ResponseWriter: rec, c: c}
		return c
	}

	// Uninstall refuses a wrong typed id before it calls the API.
	rec := httptest.NewRecorder()
	r := hxRequest("POST", "/projects/aaaa/plugins/notes-demo/_uninstall", strings.NewReader("data=remove&confirm=notes"), "application/x-www-form-urlencoded")
	r.SetPathValue("id", "notes-demo")
	p.pluginUninstall(newCtx(r, rec))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Type the plugin id notes-demo") ||
		!strings.Contains(rec.Body.String(), `value="remove" checked`) {
		t.Errorf("uninstall: %d %s", rec.Code, rec.Body.String())
	}

	// The uninstall dialog of a plugin whose data is kept removes the data.
	var b bytes.Buffer
	if err := p.pages["plugins_detail"].ExecuteTemplate(&b, "pl-uninstall-dialog", &plUninstallForm{ID: "x", Base: "/b", Orphaned: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `name="data" value="remove"`) || !strings.Contains(b.String(), "backup") || !strings.Contains(b.String(), `data-confirm="x"`) {
		t.Errorf("dialog: %s", b.String())
	}

	// Upload without a file: a plain error in the review area.
	rec = httptest.NewRecorder()
	var mb bytes.Buffer
	mw := multipart.NewWriter(&mb)
	_ = mw.WriteField("other", "1")
	mw.Close()
	r = hxRequest("POST", "/projects/aaaa/plugins/_upload", strings.NewReader(mb.String()), mw.FormDataContentType())
	p.pluginsUploadReview(newCtx(r, rec))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Pick the .tar.gz") {
		t.Errorf("upload: %d %s", rec.Code, rec.Body.String())
	}

	// An expired upload token is refused in plain words.
	rec = httptest.NewRecorder()
	r = hxRequest("POST", "/projects/aaaa/plugins/_install", strings.NewReader("token=nope"), "application/x-www-form-urlencoded")
	p.pluginsInstall(newCtx(r, rec))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "The upload has expired") || rec.Header().Get("HX-Retarget") != "#pl-confirm-err" {
		t.Errorf("install token: %d %s", rec.Code, rec.Body.String())
	}

	// The upload store keeps a package per project.
	tok := uploads.put(&upload{Ref: "aaaa", ID: "x", Body: []byte("1")})
	if uploads.get(tok, "bbbb", false) != nil || uploads.get(tok, "aaaa", true) == nil || uploads.get(tok, "aaaa", false) != nil {
		t.Error("upload store")
	}
}

// TestPanelRoutes registers every panel route on one mux: a conflict panics.
func TestPanelRoutes(t *testing.T) {
	p := testPanel()
	p.mux = http.NewServeMux()
	p.routes()
	r := &Router{P: p}
	for _, f := range registeredRoutes() {
		f(r)
	}
}

// TestPluginBlocksEscape: strings from the plugin and from SQL never become markup.
func TestPluginBlocksEscape(t *testing.T) {
	p := testPanel()
	hostile := []string{`<script>alert(1)</script>`, `"><img src=x onerror=alert(1)>`, `javascript:alert(1)`}
	body := []byte(`{"ui":1,"plugin":"x","page":"o","title":"<script>alert(1)</script>","blocks":[
	 {"type":"stats","items":[{"label":"<script>alert(1)</script>","value":1234567},{"label":"F","value":2.5},{"label":"S","value":"\"><img src=x onerror=alert(1)>"},{"label":"E","value":null,"error":"<b>bad</b>"}]},
	 {"type":"table","columns":["id","<script>alert(1)</script>"],"rows":[[1,"<script>alert(1)</script>"],[2,"\"><img src=x onerror=alert(1)>"],[3,null]],"page":2,"page_size":3,"has_more":true,"sort":"id","desc":true},
	 {"type":"markdown","text":"[x](javascript:alert(1)) <script>alert(1)</script> \"><img src=x onerror=alert(1)> [ok](https://example.com)"},
	 {"type":"alert","level":"danger","text":"\"><img src=x onerror=alert(1)>"},
	 {"type":"chart"}]}`)
	pg, err := decodePage(body)
	if err != nil {
		t.Fatal(err)
	}
	link := func(i, page int, sort string, desc bool) string {
		u := "/b/pages/o?p" + strconv.Itoa(i) + "=" + strconv.Itoa(page)
		if sort != "" {
			u += "&s" + strconv.Itoa(i) + "=" + sort
		}
		return u
	}
	pv := &plPageView{Target: "pl-blocks-o", Title: pg.Title, Blocks: blockViews(pg.Blocks, link, "pl-blocks-o")}
	var b bytes.Buffer
	if err := p.pages["plugins_page"].ExecuteTemplate(&b, "pl-blocks", pv); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, h := range hostile[:2] {
		if strings.Contains(out, h) {
			t.Errorf("output contains %q as markup", h)
		}
	}
	for _, bad := range []string{"<img", "<script", `href="javascript:`, "<b>bad"} {
		if strings.Contains(out, bad) {
			t.Errorf("output contains %q:\n%s", bad, out)
		}
	}
	for _, want := range []string{"1,234,567", "2.5", "&lt;script&gt;alert(1)&lt;/script&gt;", "&#34;&gt;&lt;img src=x onerror=alert(1)&gt;", "NULL",
		`aria-sort="descending"`, "Rows 4-6", "Prev", "banner pl-alert error", "not known to this panel", `href="https://example.com"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	// The page wrapper escapes the title too.
	if s := renderMain(t, p, "plugins_page", &plPageView{Title: pg.Title, PageID: "o", Target: "t"}); strings.Contains(s, "<script>alert") {
		t.Error("page title not escaped")
	}
	if alertKind("warn") != "warn" || alertKind("danger") != "error" || alertKind("info") != "" {
		t.Error("alertKind")
	}
	if v, ok := fmtValue(json.Number("12345678901234567890")); v != "12345678901234567890" || !ok {
		t.Errorf("big number %s", v)
	}
}

func TestPluginAPIPaths(t *testing.T) {
	c := &Ctx{Proj: &project.Project{Ref: "aaaa"}}
	for in, want := range map[string]string{"": "/api/admin/projects/aaaa/plugins", "?dry_run=true": "/api/admin/projects/aaaa/plugins?dry_run=true",
		"x/settings": "/api/admin/projects/aaaa/plugins/x/settings"} {
		if got := c.plAPI(in); got != want {
			t.Errorf("plAPI(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMarkdownTable(t *testing.T) {
	src := "Intro\n\n| Key | Kind | What |\n|---|:---:|---|\n| `a|b` | secret | Paste **all**. |\n| x \\| y | <b>n</b> |\n\nAfter\n"
	out := string(renderMarkdown(src))
	for _, good := range []string{"<th>Key</th>", "<td><code>a|b</code></td>", "<strong>all</strong>", "<td>x | y</td>",
		"<td>&lt;b&gt;n&lt;/b&gt;</td><td></td>", "<p>After</p>", "<p>Intro</p>"} {
		if !strings.Contains(out, good) {
			t.Errorf("table output lacks %q:\n%s", good, out)
		}
	}
	if strings.Contains(out, "|---") || strings.Contains(out, "<b>") {
		t.Errorf("table output wrong:\n%s", out)
	}
}

func TestMarkdownListContinuationAndDoubleBacktick(t *testing.T) {
	src := "- **Send** test: pick a user,\n  and send it.\n- second\n\nUse ``fetch(`${URL}/x`)`` here.\n"
	out := string(renderMarkdown(src))
	for _, good := range []string{"<li><strong>Send</strong> test: pick a user, and send it.</li>", "<li>second</li>", "<code>fetch(`${URL}/x`)</code>"} {
		if !strings.Contains(out, good) {
			t.Errorf("output lacks %q:\n%s", good, out)
		}
	}
}
