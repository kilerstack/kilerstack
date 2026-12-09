package panel

// Module Database. Owner prefix: database_*, plus backups_*, cron_*, extensions_* for the screens that
// grew out of it. Realtime, Advisors and Logs have their own module files
// (realtime_module.go, advisors_module.go, logs_module.go).

func init() {
	RegisterStyle("db_obs.css")
	RegisterScript("database_graph.js")
	RegisterIcon("minus", `<path d="M5 12h14"/>`)
	RegisterIcon("graph", `<rect x="3" y="3.5" width="7" height="6" rx="1.5"/><rect x="14" y="14.5" width="7" height="6" rx="1.5"/><path d="M10 6.5h2.5a2 2 0 012 2v6"/>`)
	RegisterIcon("pulse", `<path d="M3 12h4l2.5-6 4 12 2.5-6H21"/>`)

	RegisterModule(Module{
		ID: "database", Label: "Database", Icon: "database", Order: 110, Key: "d", Path: "/projects/{ref}/database/schemas",
		Sidebar: []Group{
			{Title: "Database Management", Items: []Item{
				{Label: "Schema Visualizer", Path: "/projects/{ref}/database/schemas"},
				{Label: "Tables", Path: "/projects/{ref}/database/tables"},
				{Label: "Functions", Path: "/projects/{ref}/database/functions"},
				{Label: "Triggers", Path: "/projects/{ref}/database/triggers"},
				{Label: "Enumerated Types", Path: "/projects/{ref}/database/types"},
				{Label: "Extensions", Path: "/projects/{ref}/database/extensions"},
				{Label: "Indexes", Path: "/projects/{ref}/database/indexes"},
				{Label: "Publications", Path: "/projects/{ref}/database/publications"},
			}},
			{Title: "Access Control", Items: []Item{
				{Label: "Roles", Path: "/projects/{ref}/database/roles"},
			}},
			{Title: "Platform", Items: []Item{
				{Label: "Backups", Path: "/projects/{ref}/database/backups"},
				{Label: "Migrations", Path: "/projects/{ref}/database/migrations"},
				{Label: "Import", Path: "/projects/{ref}/database/import"},
				{Label: "Cron jobs", Path: "/projects/{ref}/database/cron"},
			}},
			{Title: "Configuration", Items: []Item{
				{Label: "Settings", Path: "/projects/{ref}/database/settings"},
			}},
		},
	})
	RegisterRoutes(func(r *Router) {
		p := r.P
		r.Proj("GET /projects/{ref}/database", p.dbIndex)
		r.Proj("GET /projects/{ref}/database/migrations", p.migrationsPage)

		// catalog screens (database_*.go)
		r.Proj("GET /projects/{ref}/database/schemas", p.dbGraphPage)
		r.Proj("GET /projects/{ref}/database/tables", p.dbTablesPage)
		r.Proj("POST /projects/{ref}/database/tables/realtime", p.dbTableRealtime)
		r.Proj("GET /projects/{ref}/database/functions", p.dbFunctionsPage)
		r.Proj("POST /projects/{ref}/database/functions", p.dbFunctionSave)
		r.Proj("GET /projects/{ref}/database/functions/_delete", p.dbFunctionDeleteDialog)
		r.Proj("POST /projects/{ref}/database/functions/delete", p.dbFunctionDelete)
		r.Proj("GET /projects/{ref}/database/triggers", p.dbTriggersPage)
		r.Proj("POST /projects/{ref}/database/triggers", p.dbTriggerSave)
		r.Proj("POST /projects/{ref}/database/triggers/enable", p.dbTriggerEnable)
		r.Proj("GET /projects/{ref}/database/triggers/_delete", p.dbTriggerDeleteDialog)
		r.Proj("POST /projects/{ref}/database/triggers/delete", p.dbTriggerDelete)
		r.Proj("GET /projects/{ref}/database/types", p.dbTypesPage)
		r.Proj("POST /projects/{ref}/database/types", p.dbTypeCreate)
		r.Proj("GET /projects/{ref}/database/indexes", p.dbIndexesPage)
		r.Proj("POST /projects/{ref}/database/indexes", p.dbIndexCreate)
		r.Proj("GET /projects/{ref}/database/indexes/_delete", p.dbIndexDeleteDialog)
		r.Proj("POST /projects/{ref}/database/indexes/delete", p.dbIndexDelete)
		r.Proj("GET /projects/{ref}/database/publications", p.dbPublicationsPage)
		r.Proj("POST /projects/{ref}/database/publications/flag", p.dbPubFlag)
		r.Proj("POST /projects/{ref}/database/publications/table", p.dbPubTableToggle)
		r.Proj("GET /projects/{ref}/database/roles", p.dbRolesPage)
		r.Proj("GET /projects/{ref}/database/settings", p.dbSettingsPage)

		// backups (backups_*.go)
		r.Proj("GET /projects/{ref}/database/backups", p.backupsPage)
		r.Proj("GET /projects/{ref}/database/backups/_list", p.backupList)
		r.Proj("POST /projects/{ref}/database/backups", p.backupNow)
		r.Proj("GET /projects/{ref}/database/backups/{id}/download", p.backupDownload)
		r.Proj("GET /projects/{ref}/database/backups/{id}/_restore", p.restoreDialog)
		r.Proj("POST /projects/{ref}/database/backups/{id}/restore", p.restoreRun)
		r.Proj("GET /projects/{ref}/database/backups/_restore-status", p.restoreStatus)

		// import (database.go)
		r.Proj("GET /projects/{ref}/database/import", p.importPage)
		r.Proj("POST /projects/{ref}/database/import/dry", p.importDry)
		r.Proj("POST /projects/{ref}/database/import/start", p.importStart)
		r.Proj("GET /projects/{ref}/database/import/_status", p.importStatus)
		r.Proj("POST /projects/{ref}/database/import/reset", p.importReset)

		// extensions (extensions_page.go)
		r.Proj("GET /projects/{ref}/database/extensions", p.extensionsPage)
		r.Proj("POST /projects/{ref}/database/extensions/{name}/enable", p.extEnable)
		r.Proj("GET /projects/{ref}/database/extensions/{name}/_disable", p.extDisableDialog)
		r.Proj("POST /projects/{ref}/database/extensions/{name}/disable", p.extDisable)

		// cron (cron_page.go)
		r.Proj("GET /projects/{ref}/database/cron", p.cronPage)
		r.Proj("GET /projects/{ref}/database/cron/_list", p.cronList)
		r.Proj("POST /projects/{ref}/database/cron/install", p.cronInstall)
		r.Proj("GET /projects/{ref}/database/cron/net", p.cronNet)
		r.Proj("GET /projects/{ref}/database/cron/{id}", p.cronDetail)
		r.Proj("POST /projects/{ref}/database/cron/{id}/active", p.cronActive)
		r.Proj("GET /projects/{ref}/database/cron/{id}/_runs", p.cronRuns)
	})
	for _, cm := range []Command{
		{ID: "db:graph", Label: "Database: Schema Visualizer", Path: "/projects/{ref}/database/schemas", Group: "Pages", Project: true},
		{ID: "db:new-trigger", Label: "Create a database trigger", Path: "/projects/{ref}/database/triggers?new=1", Project: true},
		{ID: "db:new-index", Label: "Create an index", Path: "/projects/{ref}/database/indexes?new=1", Project: true},
		{ID: "db:new-function", Label: "Create a database function", Path: "/projects/{ref}/database/functions?new=1", Project: true},
		{ID: "db:backup", Label: "Back up this project now", Path: "/projects/{ref}/database/backups", Project: true},
	} {
		RegisterCommand(cm)
	}
}
