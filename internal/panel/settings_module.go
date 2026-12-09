package panel

// Module Settings. Project settings (General, Infrastructure, Data API, API
// Keys, JWT, Database, Vault) live under /projects/{ref}/settings. The
// instance page (admin tokens, versions, appearance, keyboard shortcuts) stays
// at /settings. Owner prefix: settings_*.

func init() {
	RegisterModule(Module{
		ID: "settings", Label: "Settings", Icon: "sliders", Order: 230, Key: "c", Global: true, Path: "/projects/{ref}/settings",
		SidebarFunc: func(c *Ctx) []Group {
			return []Group{
				{Title: "Project settings", Items: []Item{
					{Label: "General", Path: "/projects/{ref}/settings"},
					{Label: "Infrastructure", Path: "/projects/{ref}/settings/infrastructure"},
					{Label: "Data API", Path: "/projects/{ref}/settings/data-api"},
					{Label: "API Keys", Path: "/projects/{ref}/settings/api-keys"},
					{Label: "JWT", Path: "/projects/{ref}/settings/jwt"},
					{Label: "Database", Path: "/projects/{ref}/settings/database"},
					{Label: "Vault", Path: "/projects/{ref}/settings/vault"},
				}},
				{Title: "Instance", Items: []Item{{Label: "Instance", Path: "/settings"}}},
			}
		},
	})
	RegisterScript("settings.css")
	RegisterRoutes(func(r *Router) {
		p := r.P
		// project settings
		r.Proj("GET /projects/{ref}/settings", p.settingsGeneral)
		r.Proj("POST /projects/{ref}/settings/general", p.settingsRename)
		r.Proj("POST /projects/{ref}/settings/restart", p.settingsRestart)
		r.Proj("GET /projects/{ref}/_stop", p.settingsStopDialog)
		r.Proj("GET /projects/{ref}/settings/infrastructure", p.settingsInfra)
		r.Proj("GET /projects/{ref}/settings/infrastructure/_body", p.settingsInfraBody)
		r.Proj("GET /projects/{ref}/settings/data-api", p.settingsDataAPI)
		r.Proj("POST /projects/{ref}/settings/data-api", p.settingsDataAPISave)
		r.Proj("GET /projects/{ref}/settings/api-keys", p.settingsKeys)
		r.Proj("GET /projects/{ref}/settings/jwt", p.settingsJWT)
		r.Proj("GET /projects/{ref}/settings/database", p.settingsDatabase)
		r.Proj("GET /projects/{ref}/settings/vault", p.settingsVault)
		// instance settings
		r.Page("GET /settings", p.settingsPage)
		r.Page("GET /settings/_tokens", p.tokenList)
		r.Page("GET /settings/_token", p.tokenDialog)
		r.Page("POST /settings/tokens", p.tokenCreate)
		r.Page("GET /settings/tokens/{id}/_revoke", p.tokenRevokeDialog)
		r.Page("POST /settings/tokens/{id}/revoke", p.tokenRevoke)
		r.Page("GET /settings/backups/{id}/download", p.orphanDownload)
		r.Page("GET /settings/backups/{id}/_delete", p.orphanDeleteDialog)
		r.Page("POST /settings/backups/{id}/delete", p.orphanDelete)
	})
}
