package panel

// Module Table Editor. Owner prefix: tables_*.
//
// Files: tables.go (page, state, sidebar data), tables_grid.go (grid view
// model), tables_rows.go (row sheet, delete rows, role users), tables_new.go
// (New table sheet, FK panel), tables_ops.go (table menu: edit, duplicate,
// delete, export, realtime, columns), tables_highlight.go (Definition view),
// templates tables.html + shared_tables_*.html, static tables.css + tables.js.

func init() {
	RegisterModule(Module{
		ID: "tables", Label: "Table Editor", Icon: "table", Order: 20, Key: "t", Path: "/projects/{ref}/tables",
		Sidebar: []Group{{Items: []Item{{Label: "Tables", Path: "/projects/{ref}/tables"}}}},
	})
	RegisterIcon("link", `<path d="M10 14a4 4 0 005.7 0l3-3a4 4 0 00-5.7-5.7l-1 1"/><path d="M14 10a4 4 0 00-5.7 0l-3 3a4 4 0 005.7 5.7l1-1"/>`)
	RegisterIcon("user-x", `<circle cx="9" cy="8" r="3.5"/><path d="M2.5 20c0-3.6 2.9-6 6.5-6s6.5 2.4 6.5 6"/><path d="M17 8l4 4M21 8l-4 4"/>`)
	RegisterIcon("user-check", `<circle cx="9" cy="8" r="3.5"/><path d="M2.5 20c0-3.6 2.9-6 6.5-6s6.5 2.4 6.5 6"/><path d="M16.5 10l2 2 3.5-4"/>`)
	RegisterIcon("layers", `<path d="M12 3l9 5-9 5-9-5 9-5z"/><path d="M3 13l9 5 9-5"/>`)
	RegisterIcon("columns", `<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M9 4v16M15 4v16"/>`)
	RegisterIcon("rows", `<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M3 9.5h18M3 14.5h18"/>`)
	RegisterIcon("arrow-left", `<path d="M19 12H5M11 6l-6 6 6 6"/>`)
	RegisterIcon("arrow-right", `<path d="M5 12h14M13 6l6 6-6 6"/>`)
	RegisterIcon("sort", `<path d="M4 7h10M4 12h7M4 17h4"/><path d="M17 5v14M14 16l3 3 3-3"/>`)
	RegisterIcon("realtime-on", `<path d="M2.5 12H6l3-7.5 5 15 3-7.5h4.5"/>`)
	RegisterScript("tables.js")
	RegisterRoutes(func(r *Router) {
		p := r.P
		const t = "/projects/{ref}/tables"
		r.Proj("GET "+t, p.tablesPage)
		r.Proj("GET "+t+"/_users", p.tablesUsers)
		r.Proj("GET "+t+"/definition", p.tablesDefinitionText)
		r.Proj("GET "+t+"/export", p.tablesExport)
		r.Proj("POST "+t+"/row", p.tablesRowSave)
		r.Proj("POST "+t+"/_delete-rows", p.tablesDeleteRowsDialog)
		r.Proj("POST "+t+"/delete-rows", p.tablesDeleteRows)
		r.Proj("POST "+t+"/_new/op", p.tablesNewOp)
		r.Proj("POST "+t+"/_new/preview", p.tablesNewPreview)
		r.Proj("POST "+t+"/_new/fk", p.tablesNewFK)
		r.Proj("POST "+t+"/new", p.tablesNewCreate)
		r.Proj("POST "+t+"/_col/preview", p.tablesColPreview)
		r.Proj("POST "+t+"/col", p.tablesColCreate)
		r.Proj("GET "+t+"/_col-delete", p.tablesColDeleteDialog)
		r.Proj("POST "+t+"/col-delete", p.tablesColDelete)
		r.Proj("POST "+t+"/_edit/preview", p.tablesEditPreview)
		r.Proj("POST "+t+"/edit", p.tablesEditSave)
		r.Proj("GET "+t+"/_dup", p.tablesDupDialog)
		r.Proj("POST "+t+"/dup", p.tablesDup)
		r.Proj("GET "+t+"/_drop", p.tablesDropDialog)
		r.Proj("POST "+t+"/drop", p.tablesDrop)
		r.Proj("POST "+t+"/realtime", p.tablesRealtime)
		r.Proj("GET /projects/{ref}/_rls", p.rlsDialog)
		r.Proj("POST /projects/{ref}/_rls", p.rlsRun)
	})
	RegisterCommand(Command{ID: "tables:new", Label: "New table", Group: "Table Editor", Path: "/projects/{ref}/tables?new=table", Project: true})
	RegisterCommand(Command{ID: "tables:insert", Label: "Insert row", Group: "Table Editor", Action: "tables:insert-row", Project: true})
}
