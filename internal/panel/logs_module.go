package panel

// Module Logs. Owner prefix: logs_*. The screen is in logs.go and templates/logs.html.

func init() {
	RegisterScript("logs_page.js")
	RegisterModule(Module{
		ID: "logs", Label: "Logs", Icon: "logs", Order: 220, Key: "l", Path: "/projects/{ref}/logs?service=db",
		Sidebar: []Group{{Title: "Collections", Items: []Item{
			{Label: "Postgres", Path: "/projects/{ref}/logs?service=db"},
			{Label: "Auth", Path: "/projects/{ref}/logs?service=auth"},
			{Label: "PostgREST", Path: "/projects/{ref}/logs?service=rest"},
			{Label: "Realtime", Path: "/projects/{ref}/logs?service=realtime"},
			{Label: "Edge Functions", Path: "/projects/{ref}/logs?service=functions"},
			{Label: "Gateway (kilerstack)", Path: "/projects/{ref}/logs?service=kilerstack"},
		}}},
	})
	RegisterRoutes(func(r *Router) {
		p := r.P
		r.Proj("GET /projects/{ref}/logs", p.logsPage)
		r.Proj("GET /projects/{ref}/logs/_download", p.logsDownload)
	})
}
