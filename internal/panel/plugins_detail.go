package panel

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/admin"
)

var plTabs = []struct{ Key, Label string }{
	{"overview", "Overview"}, {"settings", "Settings"}, {"secrets", "Secrets"}, {"permissions", "Permissions"},
	{"migrations", "Migrations"}, {"functions", "Functions"}, {"danger", "Danger zone"},
}

// plSettingRow is one field of the settings form.
type plSettingRow struct {
	Key, Label, Type, Help string
	Text                   string // the value as the field shows it
	Checked                bool
	Options                []string
	Min, Max               string
	Default                string
	IsDefault              bool
	Err                    string
}

type plSettingsForm struct {
	Base  string
	Rows  []plSettingRow
	Err   string
	Saved bool
}

type plSecretsView struct {
	Base    string
	Secrets []plSecret
	Missing []string
	Edit    string // key whose Replace form is open
	Err     string
	ErrKey  string
}

type plFnRow struct {
	plFn
	Hosts   []string // the network list the function really has
	AnyHost bool
}

// plDetailView is the data of the detail page.
type plDetailView struct {
	Ref, ID, Base string
	Tab           string
	Tabs          map[string]any
	D             *plDetail
	Perms         []permLabel
	Catalog       *plCatEntry // the catalog entry of this plugin, when there is one
	Settings      *plSettingsForm
	Secrets       *plSecretsView
	Fns           []plFnRow
	Pages         []plPage
}

func plBase(ref, id string) string { return "/projects/" + pathEsc(ref) + "/plugins/" + pathEsc(id) }

func (p *Panel) pluginDetail(c *Ctx) {
	id := c.R.PathValue("id")
	tab := c.R.PathValue("tab")
	if tab == "" {
		tab = "overview"
	}
	known := false
	for _, t := range plTabs {
		known = known || t.Key == tab
	}
	if !known {
		c.notFound("This plugin page does not exist.", "projects/"+c.Proj.Ref+"/plugins/"+id)
		return
	}
	d, res := c.loadPlugin(id)
	if res != nil {
		if res.Status == http.StatusNotFound {
			c.notFound("Plugin \""+id+"\" is not installed in this project.", "projects/"+c.Proj.Ref+"/plugins")
			return
		}
		v := p.plView(c, id+" - Plugins", id)
		v.Banner = apiError("Could not load the plugin.", res)
		v.Data = &plDetailView{Ref: c.Proj.Ref, ID: id, Base: plBase(c.Proj.Ref, id), Tab: tab}
		c.Render("plugins_detail", v)
		return
	}
	v := p.plView(c, d.Name+" - Plugins", d.Name)
	v.Data = p.detailView(c, d, tab)
	c.Render("plugins_detail", v)
}

func (p *Panel) detailView(c *Ctx, d *plDetail, tab string) *plDetailView {
	id := d.Plugin.ID
	x := &plDetailView{Ref: c.Proj.Ref, ID: id, Base: plBase(c.Proj.Ref, id), Tab: tab, D: d, Perms: manifestLabels(d.Permissions, d.Manifest.Exports, d.Manifest.uses()),
		Pages: d.Manifest.Pages()}
	var items []any
	for _, t := range plTabs {
		if d.Plugin.Orphaned && t.Key != "overview" && t.Key != "migrations" && t.Key != "danger" {
			continue
		}
		href := x.Base
		if t.Key != "overview" {
			href += "/" + t.Key
		}
		items = append(items, tabItem{t.Key, t.Label, href})
	}
	x.Tabs = map[string]any{"Cur": tab, "Items": items}
	switch tab {
	case "settings":
		x.Settings = settingsForm(x.Base, d.Settings, nil)
	case "secrets":
		x.Secrets = &plSecretsView{Base: x.Base, Secrets: d.Secrets, Missing: d.MissingSecrets, Edit: c.Q("edit")}
	case "permissions", "functions":
		x.Fns = c.pluginFnRows(d)
	case "danger", "overview":
		if cat, bn := c.loadCatalog(); bn == nil {
			for i := range cat.Plugins {
				if cat.Plugins[i].ID == id {
					x.Catalog = &cat.Plugins[i]
				}
			}
		}
	}
	return x
}

// pluginFnRows adds the network list each plugin function really has (from
// the functions API) to the functions of the plugin.
func (c *Ctx) pluginFnRows(d *plDetail) []plFnRow {
	fns, _ := c.loadFns()
	out := []plFnRow{}
	for _, f := range d.Functions {
		row := plFnRow{plFn: f}
		for _, x := range fns {
			if x.Slug == f.Name {
				row.Hosts, row.AnyHost = x.NetAllow, x.AnyHost()
			}
		}
		out = append(out, row)
	}
	return out
}

func settingsForm(base string, settings []plSetting, errs map[string]string) *plSettingsForm {
	f := &plSettingsForm{Base: base}
	for _, s := range settings {
		row := plSettingRow{Key: s.Key, Label: s.Label, Type: s.Type, Help: s.Help, Options: s.Options,
			Min: numAttr(s.Min), Max: numAttr(s.Max), IsDefault: s.IsDefault, Err: errs[s.Key]}
		row.Text = valueText(s.Value, s.Type)
		row.Checked = s.Value == true
		if s.Default != nil {
			row.Default = valueText(s.Default, s.Type)
		}
		f.Rows = append(f.Rows, row)
	}
	return f
}

// renderTab answers an action with the tab body (target #pl-tab).
func (p *Panel) renderTab(c *Ctx, id, tab string, mod func(*plDetailView)) {
	d, res := c.loadPlugin(id)
	if res != nil {
		c.FragStatus(res.Status, "", "", "plugins_detail", "banner", apiError("Could not load the plugin.", res))
		return
	}
	x := p.detailView(c, d, tab)
	if mod != nil {
		mod(x)
	}
	c.Frag("plugins_detail", "pl-tab", x)
}

// ---- Overview: health ----

func (p *Panel) pluginHealth(c *Ctx) {
	id := c.R.PathValue("id")
	res := c.call(http.MethodPost, c.plAPI(pathEsc(id)+"/health"), nil)
	if !res.OK() {
		c.Toast("Health check failed to run: "+res.Message(), true)
	} else {
		var out struct {
			Healthy bool   `json:"healthy"`
			Error   string `json:"error"`
		}
		_ = res.JSON(&out)
		if out.Healthy {
			c.Toast(id+" is healthy.", false)
		} else {
			c.Toast(id+" is not healthy: "+out.Error, true)
		}
		c.Trigger("plChanged", "")
	}
	p.renderTab(c, id, "overview", nil)
}

// ---- Settings ----

// pluginSettingsSave sends the fields that changed. An empty number, URL or
// JSON field goes back to its default. Errors appear next to their field.
func (p *Panel) pluginSettingsSave(c *Ctx) {
	id := c.R.PathValue("id")
	_ = c.R.ParseForm()
	d, res := c.loadPlugin(id)
	if res != nil {
		c.FragStatus(res.Status, "", "", "plugins_detail", "banner", apiError("Could not load the plugin.", res))
		return
	}
	changes := map[string]any{}
	for _, s := range d.Settings {
		cur := valueText(s.Value, s.Type)
		if s.Type == "boolean" {
			on := c.R.PostForm.Get(s.Key) == "true"
			if !slices.Contains(c.R.PostForm["_bool"], s.Key) || on == (s.Value == true) {
				continue
			}
			changes[s.Key] = on
			continue
		}
		if !c.R.PostForm.Has(s.Key) {
			continue
		}
		val := strings.ReplaceAll(c.R.PostForm.Get(s.Key), "\r\n", "\n")
		if val == cur {
			continue
		}
		if strings.TrimSpace(val) == "" && s.Type != "text" {
			if !s.IsDefault {
				changes[s.Key] = nil
			}
			continue
		}
		changes[s.Key] = val
	}
	form := func(errs map[string]string, msg string, saved bool) *plSettingsForm {
		f := settingsForm(plBase(c.Proj.Ref, id), d.Settings, errs)
		f.Err, f.Saved = msg, saved
		// Keep what the user typed in fields that failed.
		for i := range f.Rows {
			if _, bad := errs[f.Rows[i].Key]; bad {
				f.Rows[i].Text = c.R.PostForm.Get(f.Rows[i].Key)
			}
		}
		return f
	}
	if len(changes) == 0 {
		c.Toast("Nothing changed.", false)
		c.Frag("plugins_detail", "pl-settings", form(nil, "", false))
		return
	}
	res = c.call(http.MethodPut, c.plAPI(pathEsc(id)+"/settings"), changes)
	if !res.OK() {
		var out struct {
			Message string            `json:"message"`
			Errors  map[string]string `json:"errors"`
		}
		_ = res.JSON(&out)
		msg := "The settings were not saved: " + res.Message()
		if len(out.Errors) > 0 {
			msg = "The settings were not saved. Fix the fields marked below."
		}
		c.FragStatus(http.StatusUnprocessableEntity, "", "", "plugins_detail", "pl-settings", form(out.Errors, msg, false))
		return
	}
	d, res = c.loadPlugin(id)
	if res != nil {
		c.FragStatus(res.Status, "", "", "plugins_detail", "banner", apiError("Could not load the plugin.", res))
		return
	}
	c.Toast("Settings saved. Functions use them on the next request.", false)
	c.Trigger("plChanged", "")
	f := settingsForm(plBase(c.Proj.Ref, id), d.Settings, nil)
	f.Saved = true
	c.Frag("plugins_detail", "pl-settings", f)
}

// pluginSettingReset sets one setting back to its default.
func (p *Panel) pluginSettingReset(c *Ctx) {
	id, key := c.R.PathValue("id"), c.Q("key")
	res := c.call(http.MethodPut, c.plAPI(pathEsc(id)+"/settings"), map[string]any{key: nil})
	if !res.OK() {
		c.Toast("Could not reset "+key+": "+res.Message(), true)
	} else {
		c.Toast(key+" is back to its default.", false)
		c.Trigger("plChanged", "")
	}
	p.renderTab(c, id, "settings", nil)
}

// ---- Secrets ----

func (p *Panel) pluginSecretForm(c *Ctx) {
	p.renderTab(c, c.R.PathValue("id"), "secrets", func(x *plDetailView) { x.Secrets.Edit = c.Q("key") })
}

// pluginSecretSave sets one secret. The value is never sent back.
func (p *Panel) pluginSecretSave(c *Ctx) {
	id, key, val := c.R.PathValue("id"), c.F("key"), c.Raw("value")
	if strings.TrimSpace(val) == "" {
		p.renderTab(c, id, "secrets", func(x *plDetailView) {
			x.Secrets.Edit, x.Secrets.ErrKey, x.Secrets.Err = key, key, "Enter a value."
		})
		return
	}
	res := c.call(http.MethodPut, c.plAPI(pathEsc(id)+"/secrets"), map[string]any{"set": map[string]string{key: val}})
	if !res.OK() {
		msg := res.Message()
		p.renderTab(c, id, "secrets", func(x *plDetailView) { x.Secrets.Edit, x.Secrets.ErrKey, x.Secrets.Err = key, key, msg })
		return
	}
	var out struct {
		Status string `json:"status"`
	}
	_ = res.JSON(&out)
	c.Toast("Secret "+key+" saved. "+id+" is "+out.Status+".", false)
	c.Trigger("plChanged", "")
	p.renderTab(c, id, "secrets", nil)
}

func (p *Panel) pluginSecretDelete(c *Ctx) {
	id, key := c.R.PathValue("id"), c.F("key")
	res := c.call(http.MethodPut, c.plAPI(pathEsc(id)+"/secrets"), map[string]any{"delete": []string{key}})
	if !res.OK() {
		c.Toast("Could not remove "+key+": "+res.Message(), true)
	} else {
		c.Toast("Secret "+key+" removed.", false)
		c.Trigger("plChanged", "")
	}
	p.renderTab(c, id, "secrets", nil)
}

// ---- Danger zone: disable, enable, update, uninstall ----

func (p *Panel) pluginEnable(c *Ctx)  { p.pluginSetEnabled(c, true) }
func (p *Panel) pluginDisable(c *Ctx) { p.pluginSetEnabled(c, false) }

func (p *Panel) pluginSetEnabled(c *Ctx, on bool) {
	id := c.R.PathValue("id")
	verb := "disable"
	if on {
		verb = "enable"
	}
	res := c.call(http.MethodPost, c.plAPI(pathEsc(id)+"/"+verb), nil)
	if !res.OK() {
		c.Toast("Could not "+verb+" "+id+": "+res.Message(), true)
	} else if on {
		c.Toast(id+" is enabled again: its cron jobs and triggers are back.", false)
	} else {
		c.Toast(id+" is disabled: cron jobs and triggers are off, functions answer 503. The data stays.", false)
	}
	c.Trigger("plChanged", "")
	p.renderTab(c, id, "danger", nil)
}

// pluginUpdateReview: GET {id}/_update?version= runs a dry run of the catalog
// update and shows the permission diff (target #pl-update-review).
func (p *Panel) pluginUpdateReview(c *Ctx) {
	id := c.R.PathValue("id")
	res := c.call(http.MethodPost, c.plAPI(pathEsc(id)+"/update-from-catalog?dry_run=true"), map[string]string{"version": c.Q("version")})
	p.updateReview(c, id, res, "catalog", "")
}

// pluginUpdateUpload runs a dry-run update with an uploaded package.
func (p *Panel) pluginUpdateUpload(c *Ctx) {
	id := c.R.PathValue("id")
	body, bn := readUpload(c)
	if bn != nil {
		rv := &plReview{Ref: c.Proj.Ref, Update: true, Err: bn}
		c.FragStatus(http.StatusUnprocessableEntity, "", "", "plugins_detail", "pl-update-review", rv)
		return
	}
	res := admin.Call(c.R.Context(), http.MethodPost, c.plAPI(pathEsc(id)+"/update?dry_run=true"), body, "application/gzip")
	tok := ""
	if res.OK() {
		tok = uploads.put(&upload{Ref: c.Proj.Ref, ID: id, Body: body})
	}
	p.updateReview(c, id, res, "upload", tok)
}

func (p *Panel) updateReview(c *Ctx, id string, res *admin.Result, source, tok string) {
	rv := &plReview{Ref: c.Proj.Ref, Update: true, Source: source, Token: tok, Action: plBase(c.Proj.Ref, id) + "/_update"}
	var out plResult
	if !res.OK() {
		rv.Err = apiError("This update cannot be applied.", res)
	} else if err := res.JSON(&out); err != nil {
		rv.Err = &Banner{Kind: "error", Title: "Could not read the answer.", Detail: err.Error()}
	} else {
		x := newReview(c.Proj.Ref, &out)
		x.Update, x.Source, x.Token, x.Action, x.Version = true, source, tok, rv.Action, out.Version
		if d, r := c.loadPlugin(id); r == nil {
			x.From = d.Plugin.Version
		}
		rv = x
	}
	status := http.StatusOK
	if rv.Err != nil {
		status = http.StatusUnprocessableEntity
	}
	c.FragStatus(status, "", "", "plugins_detail", "pl-update-review", rv)
}

// pluginUpdate applies a reviewed update. New permissions need the approve
// box; without it the API refuses and the message says why.
func (p *Panel) pluginUpdate(c *Ctx) {
	id := c.R.PathValue("id")
	approve := c.F("approve") == "1"
	q := ""
	if approve {
		q = "?approve_permissions=true"
	}
	var res *admin.Result
	if tok := c.F("token"); tok != "" {
		u := uploads.get(tok, c.Proj.Ref, false)
		if u == nil || u.ID != id {
			c.FragStatus(http.StatusUnprocessableEntity, "#pl-confirm-err", "innerHTML", "plugins_detail", "pl-confirm-err",
				&Banner{Kind: "error", Title: "The upload has expired.", Detail: "Upload the package again."})
			return
		}
		res = admin.Call(c.R.Context(), http.MethodPost, c.plAPI(pathEsc(id)+"/update"+q), u.Body, "application/gzip")
		if res.OK() {
			uploads.get(tok, c.Proj.Ref, true)
		}
	} else {
		res = c.call(http.MethodPost, c.plAPI(pathEsc(id)+"/update-from-catalog"+q), map[string]string{"version": c.F("version")})
	}
	if !res.OK() {
		bn := apiError("The plugin was not updated.", res)
		var out struct {
			NeedsApproval bool `json:"needs_approval"`
		}
		if res.JSON(&out) == nil && out.NeedsApproval {
			bn.Detail = "The new version asks for more permissions. Read them above, tick \"Approve new permissions\" and update again."
		}
		c.FragStatus(http.StatusUnprocessableEntity, "#pl-confirm-err", "innerHTML", "plugins_detail", "pl-confirm-err", bn)
		return
	}
	var out plResult
	_ = res.JSON(&out)
	c.Flash("Updated " + id + " to " + out.Version + ".")
	c.Redirect(plBase(c.Proj.Ref, id))
}

type plUninstallForm struct {
	Ref, ID, Base string
	Keep          bool
	Orphaned      bool
	Err           string
}

func (p *Panel) pluginUninstallDialog(c *Ctx) {
	id := c.R.PathValue("id")
	d, res := c.loadPlugin(id)
	if res != nil {
		c.Toast("Could not load the plugin: "+res.Message(), true)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	c.Frag("plugins_detail", "pl-uninstall-dialog", &plUninstallForm{Ref: c.Proj.Ref, ID: id, Base: plBase(c.Proj.Ref, id),
		Keep: !d.Plugin.Orphaned, Orphaned: d.Plugin.Orphaned})
}

// pluginUninstall checks the typed id, then uninstalls (keep or remove data).
func (p *Panel) pluginUninstall(c *Ctx) {
	id := c.R.PathValue("id")
	keep := c.F("data") != "remove"
	f := &plUninstallForm{Ref: c.Proj.Ref, ID: id, Base: plBase(c.Proj.Ref, id), Keep: keep, Orphaned: c.F("orphaned") == "1"}
	if c.F("confirm") != id {
		f.Err = "Type the plugin id " + id + " to confirm."
		c.FragStatus(http.StatusUnprocessableEntity, "", "", "plugins_detail", "pl-uninstall-form", f)
		return
	}
	res := c.call(http.MethodDelete, c.plAPI(pathEsc(id)+"?keep_data="+strconv.FormatBool(keep)), nil)
	if !res.OK() {
		f.Err = res.Message()
		c.FragStatus(http.StatusUnprocessableEntity, "", "", "plugins_detail", "pl-uninstall-form", f)
		return
	}
	var out struct {
		KeptData bool  `json:"kept_data"`
		BackupID int64 `json:"backup_id"`
	}
	_ = res.JSON(&out)
	msg := "Uninstalled " + id + " and removed its data (backup " + strconv.FormatInt(out.BackupID, 10) + ")."
	if out.KeptData {
		msg = "Uninstalled " + id + "; its data is kept (backup " + strconv.FormatInt(out.BackupID, 10) + ")."
	}
	c.Flash(msg)
	c.Redirect("/projects/" + pathEsc(c.Proj.Ref) + "/plugins")
}
