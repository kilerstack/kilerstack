package panel

// Module Advisors (prefix advisors_*): security and performance findings from
// SQL rules, and Query Performance from pg_stat_statements. The rules live in
// internal/dbadmin/advisors_*.go.

func init() {
	RegisterModule(Module{
		ID: "advisors", Label: "Advisors", Icon: "shield", Order: 210, Key: "v", Path: "/projects/{ref}/advisors/security",
		Sidebar: []Group{{Title: "Advisors", Items: []Item{
			{Label: "Security Advisor", Path: "/projects/{ref}/advisors/security"},
			{Label: "Performance Advisor", Path: "/projects/{ref}/advisors/performance"},
			{Label: "Query Performance", Path: "/projects/{ref}/advisors/query-performance"},
		}}},
	})
	RegisterRoutes(func(r *Router) {
		p := r.P
		r.Proj("GET /projects/{ref}/advisors", p.advisorsIndex)
		r.Proj("GET /projects/{ref}/advisors/query-performance", p.queryPerfPage)
		r.Proj("GET /projects/{ref}/advisors/query-performance/_reset", p.queryPerfResetDialog)
		r.Proj("POST /projects/{ref}/advisors/query-performance/reset", p.queryPerfReset)
		r.Proj("POST /projects/{ref}/advisors/query-performance/enable", p.queryPerfEnable)
		r.Proj("GET /projects/{ref}/advisors/{kind}/export", p.advisorsExport)
		r.Proj("GET /projects/{ref}/advisors/{kind}", p.advisorsPage)
	})
	RegisterCommand(Command{ID: "adv:security", Label: "Security Advisor", Path: "/projects/{ref}/advisors/security", Group: "Pages", Project: true})
	RegisterCommand(Command{ID: "adv:perf", Label: "Performance Advisor", Path: "/projects/{ref}/advisors/performance", Group: "Pages", Project: true})
	RegisterCommand(Command{ID: "adv:qp", Label: "Query Performance", Path: "/projects/{ref}/advisors/query-performance", Group: "Pages", Project: true})
}
