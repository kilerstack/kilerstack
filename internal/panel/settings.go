package panel

import (
	"net/http"
	"strconv"
	"time"
)

type tokenRow struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

type settingsData struct {
	Tokens  []tokenRow
	Info    map[string]any
	Images  map[string]string
	Orphans []backupRow
	Theme   string
	Err     *Banner

	Shortcuts []shortcutGroup
}

func (p *Panel) settingsPage(c *Ctx) {
	v := c.newView("Settings", "settings")
	v.Crumb = "Settings"
	d := &settingsData{Theme: v.Theme}
	if d.Theme == "" {
		d.Theme = "system"
	}
	var tk struct {
		Tokens []tokenRow `json:"tokens"`
	}
	if bn := c.get("/api/admin/tokens", &tk); bn != nil {
		bn.Title = "Could not load the admin tokens."
		v.Banner = bn
	}
	d.Tokens = tk.Tokens
	if res := c.call(http.MethodGet, "/api/admin/instance", nil); res.OK() {
		var info struct {
			Images map[string]string `json:"images"`
		}
		_ = res.JSON(&info)
		_ = res.JSON(&d.Info)
		d.Images = info.Images
	}
	d.Orphans = p.orphanBackups(c)
	d.Shortcuts = shortcutGroups()
	v.Data = d
	c.Render("settings", v)
}

func (p *Panel) orphanBackups(c *Ctx) []backupRow {
	var bs struct {
		Backups []backupRow `json:"backups"`
	}
	if res := c.call(http.MethodGet, "/api/admin/backups", nil); !res.OK() || res.JSON(&bs) != nil {
		return nil
	}
	live := map[string]bool{}
	for _, x := range p.projectItems(c) {
		live[x.Ref] = true
	}
	var out []backupRow
	for _, b := range bs.Backups {
		if !live[b.Ref] {
			out = append(out, b)
		}
	}
	return out
}

func (p *Panel) tokenList(c *Ctx) {
	var tk struct {
		Tokens []tokenRow `json:"tokens"`
	}
	bn := c.get("/api/admin/tokens", &tk)
	c.Frag("settings", "token-list", map[string]any{"Tokens": tk.Tokens, "Banner": bn})
}

func (p *Panel) tokenDialog(c *Ctx) {
	c.Frag("settings", "token-dialog", map[string]any{"Name": "", "Err": ""})
}

func (p *Panel) tokenCreate(c *Ctx) {
	name := c.F("name")
	if name == "" || len(name) > 64 {
		c.FragStatus(http.StatusUnprocessableEntity, "#token-form", "outerHTML", "settings", "token-form", map[string]any{"Name": name, "Err": "Enter a name (max 64 characters)."})
		return
	}
	res := c.call(http.MethodPost, "/api/admin/tokens", map[string]any{"name": name})
	if !res.OK() {
		c.FragStatus(http.StatusUnprocessableEntity, "#token-form", "outerHTML", "settings", "token-form", map[string]any{"Name": name, "Err": res.Message()})
		return
	}
	var out struct {
		Token string `json:"token"`
	}
	_ = res.JSON(&out)
	c.Trigger("refreshTokens", "")
	c.W.Header().Set("HX-Retarget", "#modal-root")
	c.W.Header().Set("HX-Reswap", "innerHTML")
	c.Frag("settings", "token-once", map[string]any{"Name": name, "Token": out.Token})
}

func (p *Panel) tokenRevokeDialog(c *Ctx) {
	id := c.R.PathValue("id")
	name := id
	var tk struct {
		Tokens []tokenRow `json:"tokens"`
	}
	if c.get("/api/admin/tokens", &tk) == nil {
		for _, t := range tk.Tokens {
			if strconv.FormatInt(t.ID, 10) == id {
				name = t.Name
			}
		}
	}
	c.Frag("settings", "token-revoke-dialog", map[string]any{"ID": id, "Name": name, "Err": ""})
}

func (p *Panel) tokenRevoke(c *Ctx) {
	id := c.R.PathValue("id")
	res := c.call(http.MethodDelete, "/api/admin/tokens/"+pathEsc(id), nil)
	if !res.OK() && res.Status != http.StatusNotFound {
		c.FragStatus(http.StatusUnprocessableEntity, "#token-revoke-form", "outerHTML", "settings", "token-revoke-form", map[string]any{"ID": id, "Name": c.F("name"), "Err": res.Message()})
		return
	}
	c.Trigger("closeModal", "")
	c.Trigger("refreshTokens", "")
	c.Toast("Token "+c.F("name")+" revoked.", false)
	c.W.WriteHeader(http.StatusNoContent)
}

// ---- orphan backups ----

func (p *Panel) orphanOwned(c *Ctx, id int64) bool {
	for _, b := range p.orphanBackups(c) {
		if b.ID == id {
			return true
		}
	}
	return false
}

func (p *Panel) orphanDownload(c *Ctx) {
	id, _ := strconv.ParseInt(c.R.PathValue("id"), 10, 64)
	if !p.orphanOwned(c, id) {
		c.notFound("This backup does not exist or belongs to a live project.", "settings")
		return
	}
	target := "/api/admin/backups/" + strconv.FormatInt(id, 10) + "/download"
	if c.Q("part") == "storage" {
		target += "?part=storage"
	}
	p.passthrough(c, http.MethodGet, target)
}

func (p *Panel) orphanDeleteDialog(c *Ctx) {
	c.Frag("settings", "orphan-delete-dialog", map[string]any{"ID": c.R.PathValue("id"), "Err": ""})
}

func (p *Panel) orphanDelete(c *Ctx) {
	id, _ := strconv.ParseInt(c.R.PathValue("id"), 10, 64)
	if !p.orphanOwned(c, id) {
		c.W.WriteHeader(http.StatusNotFound)
		return
	}
	res := c.call(http.MethodDelete, "/api/admin/backups/"+strconv.FormatInt(id, 10), nil)
	if !res.OK() {
		c.FragStatus(http.StatusUnprocessableEntity, "#orphan-delete-form", "outerHTML", "settings", "orphan-delete-form", map[string]any{"ID": c.R.PathValue("id"), "Err": res.Message()})
		return
	}
	c.Flash("Backup deleted.")
	c.Redirect("/settings")
}
