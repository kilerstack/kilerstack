// Package panel is the web UI of kilerstack: html/template pages and htmx
// fragments, embedded in the binary. It holds no business logic. Every action
// goes through the admin API (admin.Call, in-process) or an internal service.
//
// The panel shares the admin password, sessions, lockout and CSRF token with
// the admin API (admin.SharedAuth). Page URLs live under /projects/<ref>/...;
// /p/<ref> belongs to the gateway.
package panel

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/project"
)

//go:embed static templates
var assets embed.FS

// Panel is the http.Handler of the UI.
type Panel struct {
	a     *app.App
	log   *slog.Logger
	pages map[string]*template.Template
	mux   *http.ServeMux
	jobs  *jobStore
	res   *resultCache
	once  *onceStore
	ver   string
}

// New builds the panel. Call it after admin.New, so the shared auth exists.
func New(a *app.App) http.Handler {
	p := &Panel{a: a, log: a.Log, jobs: newJobStore(), res: newResultCache(), once: &onceStore{m: map[string]*onceEntry{}}, ver: fmt.Sprint(time.Now().Unix())}
	p.loadTemplates()
	p.mux = http.NewServeMux()
	p.routes()
	r := &Router{P: p}
	for _, f := range registeredRoutes() {
		f(r)
	}
	return withGzip(p.secure(p.mux))
}

func (p *Panel) loadTemplates() {
	p.pages = map[string]*template.Template{}
	entries, err := fs.ReadDir(assets, "templates")
	if err != nil {
		panic(err)
	}
	// Files that start with "shared_" are shared partials: every page gets them
	// (a module's sheet or card used from more than one page). layout and
	// components are shared too. Every other file is one page.
	shared := []string{"templates/layout.html", "templates/components.html"}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "shared_") {
			shared = append(shared, "templates/"+e.Name())
		}
	}
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".html")
		if name == "layout" || name == "components" || strings.HasPrefix(name, "shared_") {
			continue
		}
		var t *template.Template
		fm := funcMap()
		// partial runs a named template of this page's set. Shell sheets use it.
		fm["partial"] = func(tpl string, data any) (template.HTML, error) {
			var b bytes.Buffer
			if err := t.ExecuteTemplate(&b, tpl, data); err != nil {
				return "", err
			}
			return template.HTML(b.String()), nil
		}
		t = template.New(name).Funcs(fm)
		files := append(append([]string{}, shared...), "templates/"+e.Name())
		if _, err := t.ParseFS(assets, files...); err != nil {
			panic("panel template " + name + ": " + err.Error())
		}
		p.pages[name] = t
	}
}

// secure adds the headers every panel response carries.
func (p *Panel) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; "+
			"connect-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'; object-src 'none'")
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		if admin.IsSecure(r) {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// ---- request context ----

// Ctx is one request.
type Ctx struct {
	P    *Panel
	W    http.ResponseWriter
	R    *http.Request
	CSRF string
	Proj *project.Project
	hdr  map[string]any // HX-Trigger events
}

func (c *Ctx) Q(k string) string   { return c.R.URL.Query().Get(k) }
func (c *Ctx) F(k string) string   { return strings.TrimSpace(c.R.PostFormValue(k)) }
func (c *Ctx) Raw(k string) string { return c.R.PostFormValue(k) }
func (c *Ctx) HX() bool            { return c.R.Header.Get("HX-Request") == "true" }
func (c *Ctx) Ref() string         { return c.R.PathValue("ref") }
func (c *Ctx) IsPlainPost() bool   { return !c.HX() && c.R.Method == http.MethodPost }

// Trigger adds a client event (HX-Trigger) to the answer.
func (c *Ctx) Trigger(event string, detail any) {
	if c.hdr == nil {
		c.hdr = map[string]any{}
	}
	c.hdr[event] = detail
}

// Toast shows a message in the toast area of the page.
func (c *Ctx) Toast(msg string, bad bool) {
	c.Trigger("showToast", map[string]any{"value": msg, "error": bad})
}

// triggerWriter puts the HX-Trigger header on the response just before the
// status line goes out. A handler that ends with WriteHeader(204) has no body
// write, and headers set after WriteHeader are lost.
type triggerWriter struct {
	http.ResponseWriter
	c    *Ctx
	sent bool
}

func (t *triggerWriter) WriteHeader(status int) {
	if !t.sent {
		t.sent = true
		t.c.flushHeaders()
	}
	t.ResponseWriter.WriteHeader(status)
}

func (t *triggerWriter) Write(b []byte) (int, error) {
	if !t.sent {
		t.sent = true
		t.c.flushHeaders()
	}
	return t.ResponseWriter.Write(b)
}

func (t *triggerWriter) Flush() {
	if f, ok := t.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (t *triggerWriter) Unwrap() http.ResponseWriter { return t.ResponseWriter }

func (c *Ctx) flushHeaders() {
	if len(c.hdr) == 0 {
		return
	}
	b, _ := json.Marshal(c.hdr)
	c.W.Header().Set("HX-Trigger", asciiJSON(b))
}

// asciiJSON escapes non-ASCII characters, because HTTP header values must be ASCII.
func asciiJSON(b []byte) string {
	var sb strings.Builder
	for _, r := range string(b) {
		if r < 0x7f && r >= 0x20 {
			sb.WriteRune(r)
		} else if r > 0xffff {
			r -= 0x10000
			fmt.Fprintf(&sb, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
		} else {
			fmt.Fprintf(&sb, `\u%04x`, r)
		}
	}
	return sb.String()
}

// Redirect sends the browser to a new page. For htmx it is a client redirect.
func (c *Ctx) Redirect(to string) {
	c.flushHeaders()
	if c.HX() {
		c.W.Header().Set("HX-Redirect", to)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(c.W, c.R, to, http.StatusSeeOther)
}

// Flash stores a message that the next full page shows as a toast.
func (c *Ctx) Flash(msg string) {
	http.SetCookie(c.W, &http.Cookie{Name: "gb_flash", Value: url.QueryEscape(msg), Path: "/", MaxAge: 60, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: admin.IsSecure(c.R)})
}

// Text writes a plain text answer.
func (c *Ctx) Text(status int, s string) {
	c.W.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.W.WriteHeader(status)
	_, _ = c.W.Write([]byte(s))
}

// ---- routes and wrappers ----

func (p *Panel) handle(pattern string, needProject bool, h func(*Ctx)) {
	p.mux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := &Ctx{P: p, R: r}
		c.W = &triggerWriter{ResponseWriter: w, c: c}
		w.Header().Set("Cache-Control", "no-store")
		if !p.authenticate(c) {
			return
		}
		if needProject {
			pr, err := p.a.Manager.Get(r.Context(), r.PathValue("ref"))
			if err != nil {
				c.notFound("Project \""+r.PathValue("ref")+"\" does not exist.", "projects")
				return
			}
			c.Proj = pr
			c.rememberProject()
		}
		if p.interceptSheet(c) {
			return
		}
		h(c)
		c.flushHeaders()
	}))
}

// Page registers a global screen, Proj a project screen.
func (p *Panel) Page(pattern string, h func(*Ctx)) { p.handle(pattern, false, h) }
func (p *Panel) Proj(pattern string, h func(*Ctx)) { p.handle(pattern, true, h) }

// authenticate checks the session. It answers by itself when it fails.
func (p *Panel) authenticate(c *Ctx) bool {
	r := c.R
	au := admin.SharedAuth()
	if au == nil {
		http.Error(c.W, "admin API is not ready", http.StatusServiceUnavailable)
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if s := r.Header.Get("Sec-Fetch-Site"); s == "cross-site" {
			http.Error(c.W, "cross-site request refused", http.StatusForbidden)
			return false
		}
		// Plain HTML forms carry the token as a field, htmx requests as a header.
		// Only a request that carries a session cookie is worth parsing: an anonymous body is never read.
		if r.Header.Get("X-CSRF-Token") == "" && hasSessionCookie(r) && strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			r.Body = http.MaxBytesReader(c.W, r.Body, 16<<20)
			_ = r.ParseForm()
			if t := r.PostFormValue("_csrf"); t != "" {
				r.Header.Set("X-CSRF-Token", t)
			}
		}
	}
	pr, status, _ := au.Authenticate(r)
	if pr == nil || pr.Kind != "session" {
		if status == http.StatusForbidden {
			http.Error(c.W, "The form expired or came from another site. Reload the page and try again.", http.StatusForbidden)
			return false
		}
		next := r.URL.RequestURI()
		if r.Method != http.MethodGet {
			next = "/"
			if cu := r.Header.Get("HX-Current-URL"); cu != "" {
				if u, err := url.Parse(cu); err == nil {
					next = u.RequestURI()
				}
			}
		}
		to := "/login?next=" + url.QueryEscape(next)
		if c.HX() {
			c.W.Header().Set("HX-Redirect", to)
			c.W.WriteHeader(http.StatusUnauthorized)
		} else {
			http.Redirect(c.W, r, to, http.StatusSeeOther)
		}
		return false
	}
	c.CSRF = pr.CSRF
	return true
}

func hasSessionCookie(r *http.Request) bool {
	for _, ck := range r.Cookies() {
		if strings.Contains(ck.Name, "session") {
			return true
		}
	}
	return false
}

func (c *Ctx) rememberProject() {
	if c.Proj == nil || c.R.Method != http.MethodGet || c.HX() && c.R.Header.Get("HX-Boosted") != "true" {
		return
	}
	http.SetCookie(c.W, &http.Cookie{Name: "gb_project", Value: c.Proj.Ref, Path: "/", MaxAge: 86400 * 365, SameSite: http.SameSiteLaxMode, Secure: admin.IsSecure(c.R)})
}

// ---- rendering ----

// Link is a button or link in a banner.
type Link struct {
	Label string
	Href  string
	Post  string // hx-post target (a button)
}

// Banner is the error or info strip: what happened, why, what to do.
type Banner struct {
	Kind   string // "error", "warn" or "" (plain)
	Title  string
	Detail string
	Retry  string // URL to GET again (a Retry button)
	Target string // hx-target of Retry
	Links  []Link
}

// View is the data every page template gets.
type View struct {
	Title    string
	Nav      string // active menu item
	Tab      string
	Section  string // path below /projects/<ref>/ that the switcher keeps
	Crumb    string
	Project  *project.Project
	Projects []projectItem
	CSRF     string
	Theme    string
	Flash    string
	Ver      string
	Banner   *Banner
	Data     any
	Frag     string
	Shell    *Shell
	Sheet    *SheetView // a shell sheet (?sheet=connect); page sheets use the "sheet" block
	URL      string     // current path and query, for links that add or drop ?sheet= ?new= ?edit=
	Query    url.Values
}

type projectItem struct {
	Ref, Name, Status string
}

func (c *Ctx) theme() string {
	if ck, err := c.R.Cookie("gb_theme"); err == nil && (ck.Value == "light" || ck.Value == "dark") {
		return ck.Value
	}
	return ""
}

func (c *Ctx) newView(title, nav string) *View {
	v := &View{Title: title, Nav: nav, Project: c.Proj, CSRF: c.CSRF, Theme: c.theme(), Ver: c.P.ver, URL: c.R.URL.RequestURI(), Query: c.R.URL.Query()}
	if ck, err := c.R.Cookie("gb_flash"); err == nil && ck.Value != "" && c.R.Header.Get("HX-Request") != "true" {
		v.Flash, _ = url.QueryUnescape(ck.Value)
		http.SetCookie(c.W, &http.Cookie{Name: "gb_flash", Value: "", Path: "/", MaxAge: -1, Secure: admin.IsSecure(c.R)})
	}
	return v
}

// Render writes a page. A normal request gets the whole layout. A boosted
// request (menu click) gets the main area plus the menu and top bar. A request
// that targets a region (HX-Target) gets the template "frag-<id>".
func (c *Ctx) Render(page string, v *View) {
	t := c.P.pages[page]
	if t == nil {
		http.Error(c.W, "no such page "+page, http.StatusInternalServerError)
		return
	}
	if v.Projects == nil {
		v.Projects = c.P.projectItems(c)
	}
	v.Sheet = c.resolveSheet()
	name := "layout"
	if c.HX() && c.R.Header.Get("HX-History-Restore-Request") != "true" {
		if c.R.Header.Get("HX-Boosted") == "true" {
			name = "boost"
		} else if c.R.Header.Get("HX-Target") == "sheet-root" {
			name = "sheet-root-content"
		} else if tg := c.R.Header.Get("HX-Target"); tg != "" && t.Lookup("frag-"+tg) != nil {
			name = "frag-" + tg
			v.Frag = tg
		} else {
			name = "boost"
		}
	}
	if name == "layout" || name == "boost" {
		v.Shell = c.buildShell(v)
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, name, v); err != nil {
		c.P.log.Error("panel render", "page", page, "tpl", name, "err", err)
		http.Error(c.W, "render error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	c.flushHeaders()
	c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = c.W.Write(buf.Bytes())
}

// renderSheetOnly answers a sheet request that the shell can serve alone.
func (c *Ctx) renderSheetOnly(v *View) {
	t := c.P.pages["error"]
	v.Sheet = c.resolveSheet()
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "sheet-root-content", v); err != nil {
		c.P.log.Error("panel sheet", "err", err)
		http.Error(c.W, "render error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	c.flushHeaders()
	c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = c.W.Write(buf.Bytes())
}

// RenderStatus is Render with a status code.
func (c *Ctx) RenderStatus(status int, page string, v *View) {
	// Header must be set before the body: wrap the writer.
	c.W = &statusWriter{ResponseWriter: c.W, status: status}
	c.Render(page, v)
}

type statusWriter struct {
	http.ResponseWriter
	status  int
	written bool
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if !s.written {
		s.written = true
		s.ResponseWriter.WriteHeader(s.status)
	}
	return s.ResponseWriter.Write(b)
}

// Frag renders a named template without layout (for modal dialogs and parts).
func (c *Ctx) Frag(page, tpl string, data any) {
	t := c.P.pages[page]
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, tpl, data); err != nil {
		c.P.log.Error("panel fragment", "page", page, "tpl", tpl, "err", err)
		http.Error(c.W, "render error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	c.flushHeaders()
	c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = c.W.Write(buf.Bytes())
}

// FragStatus is Frag with a status code. Retarget changes where htmx puts the part.
func (c *Ctx) FragStatus(status int, retarget, reswap, page, tpl string, data any) {
	if retarget != "" {
		c.W.Header().Set("HX-Retarget", retarget)
	}
	if reswap != "" {
		c.W.Header().Set("HX-Reswap", reswap)
	}
	c.W = &statusWriter{ResponseWriter: c.W, status: status}
	c.Frag(page, tpl, data)
}

func (c *Ctx) notFound(msg, back string) {
	v := c.newView("Not found", "")
	label := "Go to " + strings.Title(back)
	switch parts := strings.Split(back, "/"); {
	case back == "projects":
		label = "Go to projects"
	case len(parts) == 2 && parts[0] == "projects":
		label = "Go to overview"
	case len(parts) > 2:
		label = "Go to " + strings.ReplaceAll(parts[len(parts)-1], "-", " ")
	}
	v.Banner = &Banner{Kind: "error", Title: "Not found.", Detail: msg, Links: []Link{{Label: label, Href: "/" + back}}}
	c.RenderStatus(http.StatusNotFound, "error", v)
}

// projectItems lists the projects for the switcher.
func (p *Panel) projectItems(c *Ctx) []projectItem {
	ps, err := p.a.Manager.List(c.R.Context())
	if err != nil {
		return []projectItem{}
	}
	out := make([]projectItem, 0, len(ps))
	for _, x := range ps {
		out = append(out, projectItem{Ref: x.Ref, Name: x.Name, Status: displayStatus(x.Status)})
	}
	return out
}

func displayStatus(s string) string {
	if s == project.StatusCreating {
		return "starting"
	}
	return s
}

// ---- admin API helpers ----

// call runs an admin route in-process.
func (c *Ctx) call(method, target string, body any) *admin.Result {
	return admin.CallJSON(c.R.Context(), method, target, body)
}

// get calls GET and decodes the JSON answer into out. A failure becomes a banner.
func (c *Ctx) get(target string, out any) *Banner {
	res := c.call(http.MethodGet, target, nil)
	return bannerFor(res, out)
}

func bannerFor(res *admin.Result, out any) *Banner {
	if !res.OK() {
		return &Banner{Kind: "error", Title: "Could not load this page.", Detail: res.Message()}
	}
	if out != nil && len(res.Body) > 0 {
		if err := res.JSON(out); err != nil {
			return &Banner{Kind: "error", Title: "Could not read the answer.", Detail: err.Error()}
		}
	}
	return nil
}

func pathEsc(s string) string { return url.PathEscape(s) }

// api builds /api/admin/projects/<ref>/<rest> for the current project.
func (c *Ctx) api(rest string) string {
	return "/api/admin/projects/" + pathEsc(c.Proj.Ref) + "/" + rest
}
