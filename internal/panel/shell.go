package panel

// The shell is everything around the page content: top bar, icon rail,
// context sidebar, sheet root and the Cmd+K data. It is built in Render, so a
// module only sets View.Nav (its module ID) and renders its own main area.

import (
	"encoding/json"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Shell is the data of the chrome templates.
type Shell struct {
	Env      string // "PRODUCTION" or "LOCAL"
	EnvKind  string // "production" or "local"
	HasRail  bool
	Rail     []RailItem
	Mod      *ModView
	Proj     *project.Project // project in context (open or remembered), may be nil
	Status   string           // display status of Proj
	CmdJSON  string
	Scripts  []string
	Styles   []string // module stylesheets (RegisterStyle, or RegisterScript("x.css"))
	Admin    string   // short name in the avatar
	ShowConn bool     // the Connect button
}

// RailItem is one icon of the left rail.
type RailItem struct {
	ID, Label, Href, Key string
	Icon                 template.HTML
	Active, Divider      bool
}

// ModView is the context sidebar of the active module.
type ModView struct {
	ID, Label string
	Groups    []GroupView
	HasItems  bool
}

type GroupView struct {
	Title string
	Items []ItemView
}

type ItemView struct {
	Label, Href, Badge string
	Active             bool
}

// envKind says whether this is a production instance. KILERSTACK_ENV
// ("production" or "local") wins. Else the instance name prod/production, or
// a public https URL that is not a loopback address, means production.
func (p *Panel) envKind() string {
	switch strings.ToLower(strings.TrimSpace(names.Getenv("KILERSTACK_ENV"))) {
	case "production", "prod":
		return "production"
	case "local", "dev", "development":
		return "local"
	}
	if p.a == nil || p.a.Cfg == nil {
		return "local"
	}
	cfg := p.a.Cfg
	switch cfg.Instance {
	case "prod", "production":
		return "production"
	}
	if u, err := url.Parse(cfg.PublicURL); err == nil && u.Scheme == "https" {
		h := u.Hostname()
		if h != "localhost" && h != "127.0.0.1" && h != "::1" && !strings.HasSuffix(h, ".localhost") && !strings.HasSuffix(h, ".test") {
			return "production"
		}
	}
	return "local"
}

// shellProject is the project the shell talks about: the open one, else the
// one remembered in the cookie (global pages such as Settings keep the rail).
func (c *Ctx) shellProject() *project.Project {
	if c.Proj != nil {
		return c.Proj
	}
	if c.P.a == nil || c.P.a.Manager == nil {
		return nil
	}
	if ck, err := c.R.Cookie("gb_project"); err == nil && ck.Value != "" {
		if pr, err := c.P.a.Manager.Get(c.R.Context(), ck.Value); err == nil {
			return pr
		}
	}
	return nil
}

// buildShell computes the chrome for one page.
func (c *Ctx) buildShell(v *View) *Shell {
	sh := &Shell{EnvKind: c.P.envKind(), Admin: "A", Styles: registeredStyles()}
	for _, s := range registeredScripts() {
		if strings.HasSuffix(s, ".css") {
			sh.Styles = append(sh.Styles, s)
		} else {
			sh.Scripts = append(sh.Scripts, s)
		}
	}
	sh.Env = strings.ToUpper(sh.EnvKind)
	pr := c.shellProject()
	if v.Nav != "projects" {
		sh.Proj = pr
	}
	if sh.Proj != nil {
		sh.Status = displayStatus(sh.Proj.Status)
		sh.ShowConn = true
	}
	mods := sortedModules()
	ref := ""
	if sh.Proj != nil {
		ref = sh.Proj.Ref
		sh.HasRail = true
	}
	if sh.HasRail {
		lastGroup := -1
		for _, m := range mods {
			g := m.Order / 100
			it := RailItem{ID: m.ID, Label: m.Label, Key: m.Key, Icon: icon(m.Icon, 20), Active: m.ID == v.Nav, Divider: lastGroup >= 0 && g != lastGroup}
			lastGroup = g
			path := m.Path
			if path == "" {
				if groups := c.moduleGroups(m); len(groups) > 0 && len(groups[0].Items) > 0 {
					path = groups[0].Items[0].Path
				}
			}
			it.Href = expandRef(path, ref)
			sh.Rail = append(sh.Rail, it)
			if m.ID == v.Nav {
				sh.Mod = c.modView(m, ref)
			}
		}
	}
	sh.CmdJSON = c.commandJSON(v, mods, sh.Proj)
	return sh
}

func (c *Ctx) moduleGroups(m Module) []Group {
	if m.SidebarFunc != nil {
		return m.SidebarFunc(c)
	}
	return m.Sidebar
}

// modView expands the sidebar of a module and marks the active item: the item
// with the longest matching path (and the most matching query pairs).
func (c *Ctx) modView(m Module, ref string) *ModView {
	mv := &ModView{ID: m.ID, Label: m.Label}
	reqPath := c.R.URL.Path
	reqQ := c.R.URL.Query()
	best, bestScore := [2]int{-1, -1}, 0
	groups := c.moduleGroups(m)
	for gi, g := range groups {
		gv := GroupView{Title: g.Title}
		for ii, it := range g.Items {
			href := expandRef(it.Path, ref)
			gv.Items = append(gv.Items, ItemView{Label: it.Label, Href: href, Badge: it.Badge})
			if s := matchScore(href, reqPath, reqQ); s > bestScore {
				best, bestScore = [2]int{gi, ii}, s
			}
		}
		mv.Groups = append(mv.Groups, gv)
		mv.HasItems = mv.HasItems || len(gv.Items) > 0
	}
	if best[0] >= 0 {
		mv.Groups[best[0]].Items[best[1]].Active = true
	}
	return mv
}

// matchScore is 0 when the item does not match the request path and query.
func matchScore(item, reqPath string, reqQ url.Values) int {
	ip, iq, _ := strings.Cut(item, "?")
	if reqPath != ip && !strings.HasPrefix(reqPath, strings.TrimSuffix(ip, "/")+"/") {
		return 0
	}
	score := len(ip)*10 + 1
	if iq != "" {
		want, _ := url.ParseQuery(iq)
		for k, vs := range want {
			if len(vs) == 0 || reqQ.Get(k) != vs[0] {
				return 0
			}
			score++
		}
	}
	return score
}

type cmdOut struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Group  string `json:"group"`
	Href   string `json:"href,omitempty"`
	Action string `json:"action,omitempty"`
	Keys   string `json:"keys,omitempty"`
	Hint   string `json:"hint,omitempty"`
}

// commandJSON lists what Cmd+K can do: pages, projects, registered commands, built-in actions.
func (c *Ctx) commandJSON(v *View, mods []Module, pr *project.Project) string {
	ref := ""
	if pr != nil {
		ref = pr.Ref
	}
	var out []cmdOut
	if pr != nil {
		for _, m := range mods {
			for _, g := range c.moduleGroups(m) {
				for _, it := range g.Items {
					label := m.Label
					if it.Label != m.Label {
						label += " › " + it.Label
					}
					keys := ""
					if m.Key != "" && strings.EqualFold(it.Path, m.Path) {
						keys = "g " + m.Key
					}
					out = append(out, cmdOut{ID: "page:" + m.ID + ":" + it.Path, Label: label, Group: "Pages", Href: expandRef(it.Path, ref), Keys: keys})
				}
			}
		}
	}
	out = append(out, cmdOut{ID: "page:projects", Label: "All projects", Group: "Pages", Href: "/projects", Keys: "g p"})
	for _, p := range v.Projects {
		if p.Ref == ref {
			continue
		}
		href := "/projects/" + pathEsc(p.Ref)
		out = append(out, cmdOut{ID: "proj:" + p.Ref, Label: "Switch to " + p.Name, Group: "Projects", Href: href, Hint: p.Ref})
	}
	seen := map[string]bool{}
	for _, cm := range registeredCommands() {
		if cm.Project && pr == nil || seen[cm.ID] { // two modules may register the same action (New table)
			continue
		}
		seen[cm.ID] = true
		g := cm.Group
		if g == "" {
			g = "Actions"
		}
		out = append(out, cmdOut{ID: cm.ID, Label: cm.Label, Group: g, Href: expandRef(cm.Path, ref), Action: cm.Action, Keys: cm.Keys})
	}
	if pr != nil {
		out = append(out, cmdOut{ID: "act:connect", Label: "Connect to this project", Group: "Actions", Action: "sheet:connect"})
	}
	out = append(out,
		cmdOut{ID: "act:shortcuts", Label: "Keyboard shortcuts", Group: "Actions", Action: "sheet:shortcuts", Keys: "?"},
		cmdOut{ID: "act:theme-system", Label: "Theme: System", Group: "Actions", Action: "theme:system"},
		cmdOut{ID: "act:theme-dark", Label: "Theme: Dark", Group: "Actions", Action: "theme:dark"},
		cmdOut{ID: "act:theme-light", Label: "Theme: Light", Group: "Actions", Action: "theme:light"},
	)
	b, err := json.Marshal(out)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// resolveSheet finds the shell sheet asked for by ?sheet=<name>.
func (c *Ctx) resolveSheet() *SheetView {
	name := c.Q("sheet")
	if name == "" {
		return nil
	}
	f := registeredSheet(name)
	if f == nil {
		return nil
	}
	sv := f(c)
	if sv != nil && sv.NeedProject && c.shellProject() == nil {
		return nil
	}
	return sv
}

// SheetOnly is true when the browser asked only for the sheet area. A page
// handler may skip its heavy work then.
func (c *Ctx) SheetOnly() bool {
	return c.HX() && c.R.Header.Get("HX-Target") == "sheet-root"
}

// interceptSheet answers a sheet-only request for a shell sheet without
// running the page handler.
func (p *Panel) interceptSheet(c *Ctx) bool {
	if !c.SheetOnly() || c.R.Method != http.MethodGet {
		return false
	}
	// No sheet state in the URL: the sheet closes. Nothing to render.
	if c.Q("sheet") == "" && c.Q("new") == "" && c.Q("edit") == "" {
		c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
		c.W.WriteHeader(http.StatusOK)
		return true
	}
	if registeredSheet(c.Q("sheet")) == nil {
		return false
	}
	v := c.newView("", "")
	v.Projects = []projectItem{}
	c.renderSheetOnly(v)
	return true
}
