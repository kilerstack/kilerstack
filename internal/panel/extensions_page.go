package panel

import (
	"context"
	"net/http"
	"strings"

	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

// extUse says which kilerstack feature an extension feeds (the "Used by" column).
type extUse struct{ Label, Path string }

func extUsedBy(ref string) map[string]extUse {
	b := "/projects/" + pathEsc(ref)
	return map[string]extUse{
		"pg_stat_statements": {"Query Performance", b + "/advisors/query-performance"},
		"pg_cron":            {"Cron jobs", b + "/database/cron"},
		"pg_net":             {"Cron HTTP requests", b + "/database/cron/net"},
		"vector":             {"Vector search", ""},
		"supabase_vault":     {"Vault secrets", ""},
		"pgcrypto":           {"Hashing and keys", ""},
		"uuid-ossp":          {"UUID functions", ""},
		"pg_trgm":            {"Text search", ""},
	}
}

type extData struct {
	UsedBy    map[string]extUse
	Ref       string
	Q         string
	Installed bool
	Items     []dbadmin.Extension
	Total     int
}

func (p *Panel) loadExt(c *Ctx) (*extData, *Banner) {
	d := &extData{UsedBy: extUsedBy(c.Proj.Ref), Ref: c.Proj.Ref, Q: strings.TrimSpace(c.Q("q")), Installed: c.Q("installed") == "1"}
	var out struct {
		Extensions []dbadmin.Extension `json:"extensions"`
	}
	if bn := c.get(c.api("db/extensions"), &out); bn != nil {
		bn.Title = "Could not load the extensions."
		bn.Retry, bn.Target = "/projects/"+c.Proj.Ref+"/database/extensions", "#ext-list"
		return d, bn
	}
	d.Total = len(out.Extensions)
	q := strings.ToLower(d.Q)
	for _, e := range out.Extensions {
		if d.Installed && !e.Installed {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(e.Name), q) && !strings.Contains(strings.ToLower(e.Comment), q) {
			continue
		}
		d.Items = append(d.Items, e)
	}
	return d, nil
}

func (p *Panel) extensionsPage(c *Ctx) {
	v := c.newView("Extensions", "database")
	v.Crumb, v.Section = "Extensions", "database/extensions"
	d, bn := p.loadExt(c)
	v.Data, v.Banner = d, bn
	c.Render("extensions_page", v)
}

func (p *Panel) extRow(c *Ctx, name, errMsg string) {
	var out struct {
		Extensions []dbadmin.Extension `json:"extensions"`
	}
	_ = c.get(c.api("db/extensions"), &out)
	for _, e := range out.Extensions {
		if e.Name == name {
			c.Frag("extensions_page", "ext-row", map[string]any{"E": e, "Ref": c.Proj.Ref, "Err": errMsg, "U": extUsedBy(c.Proj.Ref)})
			return
		}
	}
	c.W.WriteHeader(http.StatusNotFound)
}

func (p *Panel) extEnable(c *Ctx) {
	name := c.R.PathValue("name")
	res := c.call(http.MethodPut, c.api("db/extensions/"+pathEsc(name)), map[string]any{"enabled": true})
	msg := ""
	if !res.OK() {
		msg = res.Message()
	}
	p.extRow(c, name, msg)
}

func (p *Panel) extDisableDialog(c *Ctx) {
	name := c.R.PathValue("name")
	var dep struct {
		Count   int      `json:"count"`
		Objects []string `json:"objects"`
	}
	if res := c.call(http.MethodGet, c.api("db/extensions/"+pathEsc(name)+"/dependents"), nil); res.OK() {
		_ = res.JSON(&dep)
	}
	c.Frag("extensions_page", "ext-disable-dialog", map[string]any{"Ref": c.Proj.Ref, "Name": name, "Dep": dep, "Err": ""})
}

func (p *Panel) extDisable(c *Ctx) {
	name := c.R.PathValue("name")
	cascade := c.F("cascade") == "1"
	if c.Raw("confirm") != name {
		c.FragStatus(http.StatusUnprocessableEntity, "#ext-disable-form", "outerHTML", "extensions_page", "ext-disable-form",
			map[string]any{"Ref": c.Proj.Ref, "Name": name, "Dep": map[string]any{"Count": atoiSafe(c.F("count"))}, "Err": "The name does not match. Type " + name + " exactly."})
		return
	}
	res := c.call(http.MethodPut, c.api("db/extensions/"+pathEsc(name)), map[string]any{"enabled": false, "cascade": cascade})
	if !res.OK() {
		c.FragStatus(http.StatusUnprocessableEntity, "#ext-disable-form", "outerHTML", "extensions_page", "ext-disable-form",
			map[string]any{"Ref": c.Proj.Ref, "Name": name, "Dep": map[string]any{"Count": atoiSafe(c.F("count"))}, "Err": res.Message()})
		return
	}
	c.Trigger("closeModal", "")
	c.Toast("Extension "+name+" disabled.", false)
	c.Trigger("refreshExt", "")
	c.W.WriteHeader(http.StatusNoContent)
}

var _ = context.Background
