package panel

// Module SQL Editor. Owner prefix: sql_*. Own files: sql.go, sql_*.go,
// templates/sql.html, static/sql.css, static/sql.js.
//
// Pages (all in the template "sql", chosen by sqlPage.Mode):
//
//	/projects/{ref}/sql              editor with tabs (?id= ?template= ?example= ?history= ?sql= ?new=1)
//	/projects/{ref}/sql/templates    template cards
//	/projects/{ref}/sql/examples     example schema cards
//	/projects/{ref}/sql/activity     running queries
//
// The query list lives in the context sidebar: the page overrides the
// "sidebar-body" block of the shell.

func init() {
	RegisterModule(Module{
		ID: "sql", Label: "SQL Editor", Icon: "sql", Order: 30, Key: "q", Path: "/projects/{ref}/sql",
		Sidebar: []Group{
			{Items: []Item{{Label: "Editor", Path: "/projects/{ref}/sql"}}},
			{Title: "Reference", Items: []Item{
				{Label: "Templates", Path: "/projects/{ref}/sql/templates"},
				{Label: "Examples", Path: "/projects/{ref}/sql/examples"},
			}},
			{Items: []Item{{Label: "Running queries", Path: "/projects/{ref}/sql/activity"}}},
		},
	})
	RegisterIcon("heart", `<path d="M12 20s-7.5-4.6-7.5-10A4.3 4.3 0 0112 7.2 4.3 4.3 0 0119.5 10c0 5.4-7.5 10-7.5 10z"/>`)
	RegisterIcon("format", `<path d="M4 6h16M4 11h10M4 16h16M4 21h10"/>`)
	RegisterScript("sql.js")
	RegisterCommand(Command{ID: "sql:new", Label: "New SQL query", Group: "Actions", Path: "/projects/{ref}/sql?new=1", Project: true})
	RegisterCommand(Command{ID: "sql:running", Label: "View running queries", Group: "Actions", Path: "/projects/{ref}/sql/activity", Project: true})
	RegisterRoutes(func(r *Router) {
		p := r.P
		r.Proj("GET /projects/{ref}/sql", p.sqlPage)
		r.Proj("GET /projects/{ref}/sql/templates", p.sqlTemplatesPage)
		r.Proj("GET /projects/{ref}/sql/examples", p.sqlExamplesPage)
		r.Proj("GET /projects/{ref}/sql/activity", p.sqlActivityPage)
		r.Proj("GET /projects/{ref}/sql/_activity", p.sqlActivityFrag)
		r.Proj("GET /projects/{ref}/sql/_session", p.sqlSessionDialog)
		r.Proj("POST /projects/{ref}/sql/activity/cancel", p.sqlSessionCancel)
		r.Proj("POST /projects/{ref}/sql/run", p.sqlRun)
		r.Proj("GET /projects/{ref}/sql/result", p.sqlResultPage)
		r.Proj("GET /projects/{ref}/sql/export", p.sqlExport)
		r.Proj("POST /projects/{ref}/sql/cancel", p.sqlCancel)
		r.Proj("POST /projects/{ref}/sql/save", p.sqlSave)
		r.Proj("GET /projects/{ref}/sql/_rename", p.sqlRenameDialog)
		r.Proj("POST /projects/{ref}/sql/rename", p.sqlRename)
		r.Proj("POST /projects/{ref}/sql/fav", p.sqlFav)
		r.Proj("POST /projects/{ref}/sql/dup", p.sqlDup)
		r.Proj("GET /projects/{ref}/sql/_delete", p.sqlDeleteDialog)
		r.Proj("POST /projects/{ref}/sql/delete", p.sqlDelete)
		r.Proj("GET /projects/{ref}/sql/snippets/{id}/export", p.sqlSnippetExport)
		r.Proj("GET /projects/{ref}/sql/_users", p.sqlUsers)
	})
}
