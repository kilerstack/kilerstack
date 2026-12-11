package panel

type plListData struct {
	Ref     string
	Items   []plItem
	Catalog *plCatalog
	Banner  *Banner
}

func (p *Panel) plView(c *Ctx, title, crumb string) *View {
	v := c.newView(title, "plugins")
	v.Crumb, v.Section = crumb, "plugins"
	return v
}

// pluginsInstalled lists the plugins of the project with status, health and
// whether the catalog has a newer version.
func (p *Panel) pluginsInstalled(c *Ctx) {
	v := p.plView(c, "Plugins", "Plugins")
	d := &plListData{Ref: c.Proj.Ref}
	d.Items, v.Banner = c.loadPlugins()
	if v.Banner == nil && len(d.Items) > 0 {
		// The update marker needs the catalog; a catalog problem does not hide the list.
		if cat, bn := c.loadCatalog(); bn == nil {
			for i := range d.Items {
				for _, e := range cat.Plugins {
					if e.ID == d.Items[i].ID && e.UpdateAvailable {
						d.Items[i].UpdateTo = e.Version
					}
				}
			}
		}
	}
	v.Data = d
	c.Render("plugins_list", v)
}

// pluginsCatalog shows the catalog as cards.
func (p *Panel) pluginsCatalog(c *Ctx) {
	v := p.plView(c, "Catalog - Plugins", "Catalog")
	d := &plListData{Ref: c.Proj.Ref}
	d.Catalog, v.Banner = c.loadCatalog()
	if d.Catalog != nil {
		for _, s := range d.Catalog.Sources {
			if s.Error != "" {
				d.Banner = &Banner{Kind: "warn", Title: "The " + s.Kind + " catalog could not be read.", Detail: s.Error}
			}
		}
	}
	v.Data = d
	c.Render("plugins_catalog", v)
}
