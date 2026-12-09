package panel

// Module registry. A module is one icon in the left rail plus the context
// sidebar that belongs to it. A module file calls RegisterModule,
// RegisterRoutes, RegisterCommand and RegisterSheet from init(), so the core
// files (panel.go, layout.html) never change when a module grows.
//
// Paths may contain the placeholder {ref}. The shell replaces it with the ref
// of the open project.

import (
	"net/http"
	"sort"
	"strings"
	"sync"
)

// Item is one link in a sidebar group.
type Item struct {
	Label string
	Path  string // may contain {ref}; may carry a query (?tab=x) that must match
	Badge string // "Beta", "New" or empty
}

// Group is a block of sidebar items under an upper-case heading.
type Group struct {
	Title string // empty = no heading
	Items []Item
}

// Module is one entry of the left icon rail.
type Module struct {
	ID    string // matches View.Nav (c.newView(title, "<ID>"))
	Label string // aria-label, tooltip and sidebar heading
	Icon  string // name from icons.go (RegisterIcon adds more)
	// Order sorts the rail. A new hundred starts a new group (a divider):
	// 10 Home, 20 Tables, 30 SQL | 110 Database ... | 210 Advisors, 220 Logs, 230 Settings.
	Order int
	// Path is where the rail icon goes. Empty: the first sidebar item.
	Path string
	// Global modules work without a project in the URL (Settings). The shell
	// then uses the project that was open last (cookie gb_project).
	Global bool
	// Key is the letter after "g" in the go-to shortcut ("g t").
	Key     string
	Sidebar []Group
	// SidebarFunc, when set, builds the groups per request instead of Sidebar.
	SidebarFunc func(c *Ctx) []Group
}

// Command is an entry of the Cmd/Ctrl+K menu.
type Command struct {
	ID     string
	Label  string
	Group  string // heading in the menu; default "Actions"
	Path   string // navigates (may contain {ref}); or
	Action string // a client action: dispatches the window event "gb:command" {detail:{action}}
	Keys   string // shortcut hint, for example "g t"
	// Project: show only when a project is open.
	Project bool
}

// SheetView describes a right-hand panel that the shell can open from any
// page with ?sheet=<name> (Connect, shortcut help).
type SheetView struct {
	Title    string
	Desc     string
	Wide     bool
	Template string // partial name (a file templates/_*.html or components.html)
	Data     any
	// NeedProject: no sheet without a project in context.
	NeedProject bool
}

// Router registers panel routes. Page needs a session, Proj needs a session
// and a project in {ref}. Dev only exists on LOCAL instances.
type Router struct{ P *Panel }

func (r *Router) Page(pattern string, h func(*Ctx)) { r.P.Page(pattern, h) }
func (r *Router) Proj(pattern string, h func(*Ctx)) { r.P.Proj(pattern, h) }

// Dev registers a page that exists only when the instance is LOCAL. It answers 404 in production.
func (r *Router) Dev(pattern string, h func(*Ctx)) {
	r.P.Page(pattern, func(c *Ctx) {
		if c.P.envKind() != "local" {
			http.NotFound(c.W, c.R)
			return
		}
		h(c)
	})
}

var reg = struct {
	mu       sync.Mutex
	modules  []Module
	routes   []func(*Router)
	commands []Command
	sheets   map[string]func(*Ctx) *SheetView
	scripts  []string
	styles   []string
}{sheets: map[string]func(*Ctx) *SheetView{}}

// RegisterModule adds a rail icon and its sidebar. Call it from init().
func RegisterModule(m Module) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	for _, x := range reg.modules {
		if x.ID == m.ID {
			panic("panel: module registered twice: " + m.ID)
		}
	}
	reg.modules = append(reg.modules, m)
}

// RegisterRoutes adds routes. The function runs once, when the panel is built.
func RegisterRoutes(f func(r *Router)) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.routes = append(reg.routes, f)
}

// RegisterCommand adds an entry to the Cmd/Ctrl+K menu.
func RegisterCommand(c Command) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.commands = append(reg.commands, c)
}

// RegisterSheet adds a shell sheet that opens with ?sheet=<name> on any page.
func RegisterSheet(name string, f func(c *Ctx) *SheetView) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.sheets[name] = f
}

// RegisterScript adds /static/<name> to every full page (for a module's own JS).
func RegisterScript(name string) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.scripts = append(reg.scripts, name)
}

// RegisterStyle adds /static/<name> (a module's own CSS file) to every full page.
func RegisterStyle(name string) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.styles = append(reg.styles, name)
}

func registeredStyles() []string {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return append([]string(nil), reg.styles...)
}

func sortedModules() []Module {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	out := append([]Module(nil), reg.modules...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Order < out[j].Order })
	return out
}

func registeredSheet(name string) func(*Ctx) *SheetView {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return reg.sheets[name]
}

func registeredScripts() []string {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return append([]string(nil), reg.scripts...)
}

func registeredCommands() []Command {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return append([]Command(nil), reg.commands...)
}

func registeredRoutes() []func(*Router) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return append([]func(*Router){}, reg.routes...)
}

func expandRef(path, ref string) string {
	return strings.ReplaceAll(path, "{ref}", pathEsc(ref))
}
