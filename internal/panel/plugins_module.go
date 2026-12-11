package panel

// Module Plugins. Owner prefix: plugins_*.
//
//	plugins_list.go      Installed and Catalog
//	plugins_install.go   install review (catalog or upload), uploads kept for the confirm step
//	plugins_detail.go    plugin detail tabs and actions
//	plugins_perms.go     permissions in plain language
//	plugins_markdown.go  safe Markdown subset (README, markdown blocks)
//	plugins_pages.go     declarative pages
//	plugins_ui.go        the component catalog: one renderer for both kinds of pages
//	plugins_uipage.go    pages a ui function draws: actions, downloads, user picker
//	templates/plugins_*.html, templates/shared_plugins_ui.html, static/plugins.css, static/plugins_ui.js
//
// Every action goes through the plugin admin API in-process
// (/api/admin/projects/{ref}/plugins, /api/admin/plugins/catalog).

import "strings"

func init() {
	RegisterIcon("puzzle", `<path d="M10 3h4v3a2 2 0 104 0V5h3v5h-1a2 2 0 100 4h1v7h-6v-1a2 2 0 10-4 0v1H4v-6h1a2 2 0 100-4H4V5h6V3z"/>`)
	RegisterStyle("plugins.css")
	RegisterScript("plugins_ui.js")

	RegisterModule(Module{
		ID: "plugins", Label: "Plugins", Icon: "puzzle", Order: 160, Key: "x", Path: "/projects/{ref}/plugins",
		SidebarFunc: pluginsSidebar,
	})
	RegisterCommand(Command{ID: "plugins:open", Label: "Plugins", Group: "Pages", Path: "/projects/{ref}/plugins", Keys: "g x", Project: true})
	RegisterCommand(Command{ID: "plugins:install", Label: "Install plugin", Group: "Actions", Path: "/projects/{ref}/plugins/_catalog", Project: true})
	RegisterRoutes(func(r *Router) {
		p := r.P
		const b = "/projects/{ref}/plugins"
		r.Proj("GET "+b, p.pluginsInstalled)
		r.Proj("GET "+b+"/_catalog", p.pluginsCatalog)
		r.Proj("GET "+b+"/_catalog/install", p.pluginsInstallReview)
		r.Proj("GET "+b+"/_upload", p.pluginsUploadPage)
		r.Proj("POST "+b+"/_upload", p.pluginsUploadReview)
		r.Proj("POST "+b+"/_install", p.pluginsInstall)
		r.Proj("GET "+b+"/{id}", p.pluginDetail)
		r.Proj("GET "+b+"/{id}/{tab}", p.pluginDetail)
		r.Proj("POST "+b+"/{id}/_health", p.pluginHealth)
		r.Proj("POST "+b+"/{id}/settings", p.pluginSettingsSave)
		r.Proj("POST "+b+"/{id}/settings/_reset", p.pluginSettingReset)
		r.Proj("GET "+b+"/{id}/_secret-form", p.pluginSecretForm)
		r.Proj("POST "+b+"/{id}/secrets", p.pluginSecretSave)
		r.Proj("POST "+b+"/{id}/secrets/_delete", p.pluginSecretDelete)
		r.Proj("POST "+b+"/{id}/_enable", p.pluginEnable)
		r.Proj("POST "+b+"/{id}/_disable", p.pluginDisable)
		r.Proj("GET "+b+"/{id}/_update", p.pluginUpdateReview)
		r.Proj("POST "+b+"/{id}/_update-upload", p.pluginUpdateUpload)
		r.Proj("POST "+b+"/{id}/_update", p.pluginUpdate)
		r.Proj("GET "+b+"/{id}/_uninstall", p.pluginUninstallDialog)
		r.Proj("POST "+b+"/{id}/_uninstall", p.pluginUninstall)
		r.Proj("GET "+b+"/{id}/pages/{page}", p.pluginPage)
		r.Proj("POST "+b+"/{id}/pages/{page}/_ui", p.pluginUIAction)
		r.Proj("POST "+b+"/{id}/pages/{page}/_download", p.pluginUIDownload)
		r.Proj("GET "+b+"/{id}/_users", p.pluginUsers)
	})
}

// pluginsSidebar: the fixed entries, then one entry per installed plugin.
func pluginsSidebar(c *Ctx) []Group {
	groups := []Group{{Title: "Manage", Items: []Item{
		{Label: "Installed", Path: "/projects/{ref}/plugins"},
		{Label: "Catalog", Path: "/projects/{ref}/plugins/_catalog"},
		{Label: "Upload a package", Path: "/projects/{ref}/plugins/_upload"},
	}}}
	// The command menu asks every module for its groups on every page; read
	// the installed plugins only on plugin pages.
	if c.Proj == nil || !strings.HasPrefix(c.R.URL.Path, "/projects/"+c.Proj.Ref+"/plugins") {
		return groups
	}
	items, bn := c.loadPlugins()
	if bn != nil || len(items) == 0 {
		return groups
	}
	// One group per plugin: its detail, then one entry per page (declarative or drawn by a ui function).
	for _, it := range items {
		base := "/projects/{ref}/plugins/" + pathEsc(it.ID)
		g := Group{Title: it.Name, Items: []Item{{Label: "Details", Path: base}}}
		for _, pg := range it.Pages {
			g.Items = append(g.Items, Item{Label: pg.Title, Path: base + "/pages/" + pathEsc(pg.ID)})
		}
		groups = append(groups, g)
	}
	return groups
}
