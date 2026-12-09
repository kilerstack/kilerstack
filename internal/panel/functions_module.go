package panel

// Module Edge Functions. Owner prefix: functions_*.
//
//	functions_list.go     function list, New function guide, upload deploy
//	functions_detail.go   Overview, Logs, Code, Settings, Test panel, delete
//	functions_secrets.go  Secrets
//	functions_charts.go   SVG charts and time helpers
//	templates/functions_*.html, static/functions.css, static/functions.js

func init() {
	RegisterIcon("send", `<path d="M21 3L10 14M21 3l-7 18-4-7-7-4 18-7z"/>`)
	RegisterIcon("book", `<path d="M4 5a2 2 0 012-2h13v16H6a2 2 0 00-2 2V5z"/><path d="M4 19a2 2 0 012-2h13"/>`)
	RegisterScript("functions.js")

	RegisterModule(Module{
		ID: "functions", Label: "Edge Functions", Icon: "bolt", Order: 140, Key: "f", Path: "/projects/{ref}/functions",
		Sidebar: []Group{{Title: "Manage", Items: []Item{
			{Label: "Functions", Path: "/projects/{ref}/functions"},
			{Label: "Secrets", Path: "/projects/{ref}/functions/secrets"},
			{Label: "Logs", Path: "/projects/{ref}/functions/logs"},
		}}},
	})
	RegisterCommand(Command{ID: "functions:new", Label: "Edge Functions: New function", Group: "Actions", Path: "/projects/{ref}/functions/new", Project: true})
	RegisterRoutes(func(r *Router) {
		p := r.P
		const f = "/projects/{ref}/functions"
		r.Proj("GET "+f, p.functionsPage)
		r.Proj("GET "+f+"/new", p.functionsNew)
		r.Proj("POST "+f+"/_deploy", p.functionsDeploy)
		r.Proj("GET "+f+"/secrets", p.secretsPage)
		r.Proj("GET "+f+"/_secrets", p.secretList)
		r.Proj("GET "+f+"/_secret-form", p.secretFormFrag)
		r.Proj("POST "+f+"/secrets", p.secretSave)
		r.Proj("GET "+f+"/_secret-delete", p.secretDeleteDialog)
		r.Proj("POST "+f+"/secrets/delete", p.secretDelete)
		r.Proj("GET "+f+"/logs", p.functionsLogs)
		r.Proj("GET "+f+"/_logs", p.functionsLogs)
		r.Proj("GET "+f+"/{slug}", p.functionDetail)
		r.Proj("GET "+f+"/{slug}/logs", p.functionDetail)
		r.Proj("GET "+f+"/{slug}/code", p.functionDetail)
		r.Proj("GET "+f+"/{slug}/settings", p.functionDetail)
		r.Proj("GET "+f+"/{slug}/_download", p.functionDownload)
		r.Proj("GET "+f+"/{slug}/_jwt-off", p.jwtOffDialog)
		r.Proj("POST "+f+"/{slug}/verify-jwt", p.jwtSet)
		r.Proj("POST "+f+"/{slug}/settings", p.functionSettingsSave)
		r.Proj("GET "+f+"/{slug}/_delete", p.functionDeleteDialog)
		r.Proj("POST "+f+"/{slug}/delete", p.functionDelete)
		r.Proj("POST "+f+"/{slug}/_invoke", p.functionInvoke)
	})
}
