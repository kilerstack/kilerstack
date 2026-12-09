package panel

// Module Home (project overview). Owner prefix: home_*. The same owner also
// holds connect_*, settings_*, projects_* and cmdk_* (see docs/dev.md).

func init() {
	RegisterModule(Module{
		ID: "home", Label: "Home", Icon: "home", Order: 10, Key: "h", Path: "/projects/{ref}",
		Sidebar: []Group{{Title: "Project", Items: []Item{{Label: "Overview", Path: "/projects/{ref}"}}}},
	})
	RegisterScript("home.css")
	RegisterScript("home.js")
	RegisterRoutes(func(r *Router) {
		p := r.P
		r.Proj("GET /projects/{ref}/{$}", p.overview)
		r.Proj("GET /projects/{ref}", p.overview)
		// fragments of the Home page (polled)
		r.Proj("GET /projects/{ref}/_home/cards", p.homeCardsFrag)
		r.Proj("GET /projects/{ref}/_home/infra", p.homeInfraFrag)
		r.Proj("GET /projects/{ref}/_home/services", p.homeServicesFrag)
		// keys: masked row, 30 s reveal, raw text for the Copy button
		r.Proj("GET /projects/{ref}/_key/{kind}", p.keyRow)
		r.Proj("POST /projects/{ref}/_verify", p.verify)
		// rotate keys (dialog, action, one-time page)
		r.Proj("GET /projects/{ref}/_rotate", p.rotateDialog)
		r.Proj("POST /projects/{ref}/rotate", p.rotateKeys)
		r.Proj("GET /projects/{ref}/rotated", p.rotated)
		// lifecycle used by Settings > General and the Home banners
		r.Proj("POST /projects/{ref}/stop", p.stopProject)
		r.Proj("POST /projects/{ref}/start", p.startProject)
	})
	RegisterCommand(Command{ID: "home:copy-url", Label: "Copy API URL", Action: "home:copy-url", Project: true})
	RegisterCommand(Command{ID: "home:copy-anon", Label: "Copy anon key", Action: "home:copy-anon", Project: true})
	RegisterCommand(Command{ID: "home:api-keys", Label: "Get API keys...", Path: "/projects/{ref}/settings/api-keys", Project: true})
	RegisterCommand(Command{ID: "settings:instance", Label: "Instance settings", Group: "Pages", Path: "/settings"})
	RegisterCommand(Command{ID: "projects:new", Label: "New project", Path: "/projects?new=1"})
}
