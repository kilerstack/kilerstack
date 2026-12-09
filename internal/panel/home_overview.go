package panel

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/project"
)

// ---- Home page ----

// homeCard is one status card (icon box on the left, mono label and value).
type homeCard struct {
	Icon, Label, Value, Sub, Tone, Href string
}

type homeData struct {
	P       *project.Project
	URL     string
	Direct  string // connection string with a placeholder, never the password
	Env     string
	Status  string
	Minutes int
}

func (p *Panel) overview(c *Ctx) {
	pr := c.Proj
	v := c.newView(pr.Name, "home")
	v.Crumb, v.Section = "Overview", ""
	d := &homeData{P: pr, URL: p.a.Manager.ProjectURL(pr.Ref), Status: displayStatus(pr.Status), Minutes: 60}
	d.Direct = p.directString(pr)
	d.Env = envSnippet("generic", d.URL, pr.AnonKey)
	if pr.Status == project.StatusRunning {
		if st := p.containerStates(c, pr.Ref); st != "" {
			d.Status = st
		}
	}
	switch d.Status {
	case "degraded":
		v.Banner = &Banner{Kind: "warn", Title: "A service of this project is not running.", Detail: "Restart the project or open the logs.",
			Links: []Link{{Label: "Restart", Post: "/projects/" + pr.Ref + "/restart"}, {Label: "Open logs", Href: "/projects/" + pr.Ref + "/logs"}}}
	case "error":
		v.Banner = &Banner{Kind: "error", Title: "This project failed to start.", Detail: "Open the logs to see why.",
			Links: []Link{{Label: "Restart", Post: "/projects/" + pr.Ref + "/restart"}, {Label: "Open logs", Href: "/projects/" + pr.Ref + "/logs"}}}
	}
	v.Data = d
	c.Render("home_overview", v)
}

// containerStates returns "degraded" when the project runs but a container does not, else "".
func (p *Panel) containerStates(c *Ctx, ref string) string {
	var info struct {
		Status     string            `json:"status"`
		Containers map[string]string `json:"containers"`
	}
	res := c.call(http.MethodGet, "/api/admin/projects/"+pathEsc(ref), nil)
	if !res.OK() || res.JSON(&info) != nil {
		return ""
	}
	if info.Status == "error" {
		return "error"
	}
	if info.Status == "running" {
		for _, cs := range info.Containers {
			if cs != "running" {
				return "degraded"
			}
		}
	}
	return ""
}

// directString is the psql URI of the project database. The password stays a
// placeholder: kilerstack never shows it.
func (p *Panel) directString(pr *project.Project) string {
	cfg := p.a.Cfg
	return fmt.Sprintf("postgresql://supabase_admin:[YOUR-DB-PASSWORD]@127.0.0.1:%d/%s", cfg.DBPort(), pr.DBName)
}

func envSnippet(tab, url, anon string) string {
	switch tab {
	case "vite":
		return "VITE_SUPABASE_URL=" + url + "\nVITE_SUPABASE_ANON_KEY=" + anon + "\n"
	case "next":
		return "NEXT_PUBLIC_SUPABASE_URL=" + url + "\nNEXT_PUBLIC_SUPABASE_ANON_KEY=" + anon + "\n"
	case "expo":
		return "EXPO_PUBLIC_SUPABASE_URL=" + url + "\nEXPO_PUBLIC_SUPABASE_ANON_KEY=" + anon + "\n"
	}
	return "SUPABASE_URL=" + url + "\nSUPABASE_ANON_KEY=" + anon + "\n"
}

// parallel runs the functions at once and waits for all of them.
func parallel(fns ...func()) {
	var wg sync.WaitGroup
	for _, f := range fns {
		wg.Add(1)
		go func() { defer wg.Done(); f() }()
	}
	wg.Wait()
}

// ---- status cards ----

func (p *Panel) homeCardsFrag(c *Ctx) {
	c.Frag("home_overview", "home-cards", map[string]any{"Ref": c.Proj.Ref, "Cards": p.homeCards(c)})
}

func (p *Panel) homeCards(c *Ctx) []homeCard {
	pr := c.Proj
	ref := pr.Ref
	base := "/projects/" + pathEsc(ref)
	status := homeCard{Icon: "dots", Label: "Status", Tone: "ok"}
	db := homeCard{Icon: "database", Label: "Database", Value: "--", Href: base + "/database"}
	mig := homeCard{Icon: "history", Label: "Last migration", Value: "No migrations", Href: base + "/database/migrations"}
	bak := homeCard{Icon: "archive", Label: "Last backup", Value: "No backups", Href: base + "/database/backups"}
	rt := homeCard{Icon: "realtime", Label: "Realtime", Value: "--", Href: base + "/realtime"}
	fn := homeCard{Icon: "bolt", Label: "Edge functions", Value: "No functions", Href: base + "/functions"}

	parallel(
		func() {
			st := displayStatus(pr.Status)
			sub := ""
			var info struct {
				Status     string            `json:"status"`
				Error      string            `json:"error"`
				Containers map[string]string `json:"containers"`
			}
			if res := c.call(http.MethodGet, "/api/admin/projects/"+pathEsc(ref), nil); res.OK() && res.JSON(&info) == nil {
				st = displayStatus(info.Status)
				var bad []string
				for k, s := range info.Containers {
					if s != "running" {
						bad = append(bad, k+" "+s)
					}
				}
				if info.Status == "running" && len(bad) > 0 {
					st, sub = "degraded", strings.Join(bad, ", ")
				} else if info.Status == "running" {
					sub = "auth and rest running"
				}
				if info.Error != "" {
					sub = cut(info.Error, 80)
				}
			}
			switch st {
			case "running":
				status.Value, status.Tone = "Healthy", "ok"
			case "degraded":
				status.Value, status.Tone = "Degraded", "warn"
			case "starting":
				status.Value, status.Tone = "Starting", "warn"
			case "stopped":
				status.Value, status.Tone = "Stopped", "muted"
			case "error":
				status.Value, status.Tone = "Error", "bad"
			default:
				status.Value, status.Tone = strings.ToUpper(st[:1])+st[1:], "muted"
			}
			status.Sub = sub
		},
		func() {
			var st statsReply
			if res := c.call(http.MethodGet, "/api/admin/stats", nil); res.OK() && res.JSON(&st) == nil {
				if s, ok := st.Projects[ref]; ok {
					db.Value = humanBytes(s.DBBytes)
					db.Sub = fmt.Sprintf("%d %s", s.Connections, plural(s.Connections, "connection", "connections"))
				}
			}
		},
		func() {
			var m struct {
				Migrations []struct {
					Version, Name string
					Statements    int
				} `json:"migrations"`
			}
			if res := c.call(http.MethodGet, c.api("db/migrations"), nil); res.OK() && res.JSON(&m) == nil && len(m.Migrations) > 0 {
				last := m.Migrations[len(m.Migrations)-1]
				mig.Value = last.Name
				if mig.Value == "" {
					mig.Value = last.Version
				}
				mig.Sub = fmt.Sprintf("%s, %d total", migrationDate(last.Version), len(m.Migrations))
			}
		},
		func() {
			var b struct {
				Backups []struct {
					CreatedAt time.Time `json:"created_at"`
					Kind      string    `json:"kind"`
				} `json:"backups"`
			}
			if res := c.call(http.MethodGet, c.api("backups"), nil); res.OK() && res.JSON(&b) == nil && len(b.Backups) > 0 {
				latest := b.Backups[0]
				for _, x := range b.Backups {
					if x.CreatedAt.After(latest.CreatedAt) {
						latest = x
					}
				}
				bak.Value = relTime(latest.CreatedAt)
				bak.Sub = latest.CreatedAt.Local().Format("Jan 2, 15:04") + ", " + latest.Kind
			}
		},
		func() {
			var r struct {
				Running bool   `json:"running"`
				Memory  string `json:"memory"`
				Tenants int    `json:"tenants"`
			}
			if res := c.call(http.MethodGet, "/api/admin/realtime", nil); res.OK() && res.JSON(&r) == nil {
				if r.Running {
					rt.Value, rt.Tone = "Running", "ok"
					rt.Sub = fmt.Sprintf("%d %s", r.Tenants, plural(r.Tenants, "tenant", "tenants"))
					if m := strings.TrimSpace(strings.SplitN(r.Memory, "/", 2)[0]); m != "" {
						rt.Sub += ", " + m
					}
				} else {
					rt.Value, rt.Tone = "Stopped", "muted"
				}
			}
		},
		func() {
			var f struct {
				Functions []struct{} `json:"functions"`
			}
			if res := c.call(http.MethodGet, c.api("functions"), nil); res.OK() && res.JSON(&f) == nil && len(f.Functions) > 0 {
				n := len(f.Functions)
				fn.Value = fmt.Sprintf("%d deployed", n)
				fn.Sub = "shared edge runtime"
			}
		},
	)
	return []homeCard{status, db, mig, bak, rt, fn}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// migrationDate turns a version like 20240115103000 into "Jan 15, 2024".
func migrationDate(v string) string {
	if len(v) >= 8 {
		if t, err := time.Parse("20060102", v[:8]); err == nil {
			return t.Format("Jan 2, 2006")
		}
	}
	return "version " + v
}

// ---- keys ----

func keyOf(pr *project.Project, kind string) (string, string, bool) {
	switch kind {
	case "anon":
		return pr.AnonKey, "anon", true
	case "service":
		return pr.ServiceKey, "service_role", true
	}
	return "", "", false
}

// keyRow shows a key masked, revealed (the row hides itself after 30 s) or as
// plain text for the Copy button. Reveal and copy are written to the log.
func (p *Panel) keyRow(c *Ctx) {
	key, label, ok := keyOf(c.Proj, c.R.PathValue("kind"))
	if !ok {
		http.NotFound(c.W, c.R)
		return
	}
	if c.Q("raw") == "1" {
		p.log.Info("panel: api key copied", "ref", c.Proj.Ref, "key", label)
		c.Text(http.StatusOK, key)
		return
	}
	reveal := c.Q("mask") != "1"
	if reveal {
		p.log.Info("panel: api key revealed", "ref", c.Proj.Ref, "key", label)
	}
	pfx := ""
	if c.Q("pfx") == "cn-" { // the Connect sheet uses other element ids than the page below it
		pfx = "cn-"
	}
	c.Frag("home_overview", "key-row", map[string]any{"Ref": c.Proj.Ref, "Kind": c.R.PathValue("kind"), "Label": label, "Key": key, "Reveal": reveal, "Pfx": pfx})
}

// ---- verify (Connect sheet) ----

// verify calls the project through the gateway of this server (path mode on
// the listen address), with the anon key, like an app would.
func (p *Panel) verify(c *Ctx) {
	pr := c.Proj
	if pr.Status != project.StatusRunning {
		c.Frag("home_overview", "verify-result", map[string]any{"Err": "Project is " + pr.Status + ". Start it first."})
		return
	}
	base := "http://" + p.a.Cfg.Listen
	if h := strings.SplitN(p.a.Cfg.Listen, ":", 2); len(h) == 2 && (h[0] == "" || h[0] == "0.0.0.0") {
		base = "http://127.0.0.1:" + h[1]
	}
	base += "/p/" + pr.Ref
	cl := &http.Client{Timeout: 10 * time.Second}
	type r struct {
		Name string
		Code int
		Err  string
	}
	var out []r
	t0 := time.Now()
	for _, x := range []struct{ n, path string }{{"REST", "/rest/v1/"}, {"Auth", "/auth/v1/health"}} {
		req, _ := http.NewRequestWithContext(c.R.Context(), http.MethodGet, base+x.path, nil)
		req.Header.Set("apikey", pr.AnonKey)
		resp, err := cl.Do(req)
		if err != nil {
			out = append(out, r{Name: x.n, Err: err.Error()})
			continue
		}
		resp.Body.Close()
		out = append(out, r{Name: x.n, Code: resp.StatusCode})
	}
	c.Frag("home_overview", "verify-result", map[string]any{"Results": out, "MS": time.Since(t0).Milliseconds()})
}

// ---- stop and start ----

func (p *Panel) stopProject(c *Ctx) { p.lifecycle(c, "stop", "stopped") }

func (p *Panel) startProject(c *Ctx) { p.lifecycle(c, "start", "started") }

// lifecycle runs stop or start and sends the browser back to where it came from.
func (p *Panel) lifecycle(c *Ctx, action, done string) {
	ref := c.Ref()
	res := c.call(http.MethodPost, "/api/admin/projects/"+pathEsc(ref)+"/"+action, nil)
	if !res.OK() {
		c.Toast(strings.ToUpper(action[:1])+action[1:]+" failed: "+res.Message(), true)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	c.Flash("Project " + c.Proj.Name + " " + done + ".")
	back := "/projects/" + pathEsc(ref) + "/settings"
	if cu := c.R.Header.Get("HX-Current-URL"); cu != "" {
		if u, err := url.Parse(cu); err == nil && strings.HasPrefix(u.Path, "/projects/"+pathEsc(ref)) {
			back = u.RequestURI()
		}
	}
	c.Redirect(back)
}

// ---- rotate keys ----

func (p *Panel) rotateDialog(c *Ctx) {
	var us struct {
		Total int `json:"total"`
	}
	if res := c.call(http.MethodGet, c.api("auth/users?per_page=1"), nil); res.OK() {
		_ = res.JSON(&us)
	}
	c.Frag("home_overview", "rotate-dialog", map[string]any{"P": c.Proj, "Users": us.Total, "Err": ""})
}

func (p *Panel) rotateKeys(c *Ctx) {
	if c.Raw("confirm") != "rotate" {
		c.FragStatus(http.StatusUnprocessableEntity, "#rotate-form", "outerHTML", "home_overview", "rotate-form",
			map[string]any{"P": c.Proj, "Err": "Type rotate to confirm."})
		return
	}
	res := c.call(http.MethodPost, c.api("rotate-keys"), nil)
	if !res.OK() {
		c.FragStatus(http.StatusUnprocessableEntity, "#rotate-form", "outerHTML", "home_overview", "rotate-form",
			map[string]any{"P": c.Proj, "Err": res.Message()})
		return
	}
	var k struct {
		Anon    string `json:"anon_key"`
		Service string `json:"service_role_key"`
	}
	_ = res.JSON(&k)
	tok := randHex(16)
	p.once.put(tok, c.Proj.Ref, c.Proj.Name, k.Anon, k.Service)
	p.log.Info("panel: keys rotated", "ref", c.Proj.Ref)
	c.Redirect("/projects/" + pathEsc(c.Proj.Ref) + "/rotated?t=" + tok)
}

// rotated shows the new keys once, on a page that browsers do not cache.
func (p *Panel) rotated(c *Ctx) {
	e := p.once.take(c.Q("t"), c.Proj.Ref)
	if e == nil {
		c.Redirect("/projects/" + pathEsc(c.Proj.Ref))
		return
	}
	v := c.newView("New keys", "home")
	v.Crumb, v.Section = "New keys", ""
	v.Data = map[string]any{"Anon": e.anon, "Service": e.service, "Ref": e.ref, "Name": e.name}
	c.Render("home_rotated", v)
}

type onceEntry struct {
	ref, name, anon, service string
	at                       time.Time
}

// onceStore holds the keys of a rotation for one page view.
type onceStore struct {
	mu sync.Mutex
	m  map[string]*onceEntry
}

func (o *onceStore) put(tok, ref, name, anon, service string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for k, e := range o.m {
		if time.Since(e.at) > 10*time.Minute {
			delete(o.m, k)
		}
	}
	o.m[tok] = &onceEntry{ref: ref, name: name, anon: anon, service: service, at: time.Now()}
}

func (o *onceStore) take(tok, ref string) *onceEntry {
	o.mu.Lock()
	defer o.mu.Unlock()
	e := o.m[tok]
	delete(o.m, tok)
	if e == nil || e.ref != ref || time.Since(e.at) > 10*time.Minute {
		return nil
	}
	return e
}
