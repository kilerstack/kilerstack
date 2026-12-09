package panel

// Module Realtime (prefix realtime_*): Inspector (WebSocket client in the
// browser), Policies (realtime.messages) and Settings (tenant limits).

func init() {
	RegisterScript("realtime_inspector.js")
	RegisterModule(Module{
		ID: "realtime", Label: "Realtime", Icon: "realtime", Order: 150, Key: "r", Path: "/projects/{ref}/realtime/inspector",
		Sidebar: []Group{
			{Title: "Tools", Items: []Item{{Label: "Inspector", Path: "/projects/{ref}/realtime/inspector"}}},
			{Title: "Configuration", Items: []Item{
				{Label: "Policies", Path: "/projects/{ref}/realtime/policies"},
				{Label: "Settings", Path: "/projects/{ref}/realtime/settings"},
			}},
		},
	})
	RegisterRoutes(func(r *Router) {
		p := r.P
		r.Proj("GET /projects/{ref}/realtime", p.rtIndex)
		r.Proj("GET /projects/{ref}/realtime/inspector", p.rtInspectorPage)
		r.Proj("POST /projects/{ref}/realtime/token", p.rtToken)
		r.Proj("GET /projects/{ref}/realtime/settings", p.rtSettingsPage)
		r.Proj("POST /projects/{ref}/realtime/settings", p.rtSettingsSave)
		r.Proj("GET /projects/{ref}/realtime/policies", p.rtPoliciesPage)
		r.Proj("POST /projects/{ref}/realtime/policies", p.rtPolicyCreate)
		r.Proj("GET /projects/{ref}/realtime/policies/_delete", p.rtPolicyDeleteDialog)
		r.Proj("POST /projects/{ref}/realtime/policies/delete", p.rtPolicyDelete)
	})
	RegisterCommand(Command{ID: "rt:inspector", Label: "Realtime Inspector", Path: "/projects/{ref}/realtime/inspector", Group: "Pages", Project: true})
}
