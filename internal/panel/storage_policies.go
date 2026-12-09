package panel

import (
	"net/http"
	"net/url"
	"strings"
)

// Policies of storage.objects and storage.buckets. The panel calls the admin
// routes in internal/admin/storage_panel.go; the policy SQL is built there.

type stPolicy struct {
	Table      string   `json:"table"`
	Name       string   `json:"name"`
	Command    string   `json:"command"`
	Permissive bool     `json:"permissive"`
	Roles      []string `json:"roles"`
	Using      *string  `json:"using"`
	Check      *string  `json:"check"`
	Bucket     string   `json:"bucket"`
}

type stPolicyTpl struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Desc    string   `json:"desc"`
	Command string   `json:"command"`
	Roles   []string `json:"roles"`
	Using   string   `json:"using"`
	Check   string   `json:"check"`
}

// polGroup is one card of the page.
type polGroup struct {
	Title, Sub string
	Bucket     string // set for a bucket card
	Table      string // objects or buckets
	Public     bool
	Policies   []stPolicy
}

type polData struct {
	Ref       string
	Groups    []polGroup
	Schema    []polGroup
	Templates []stPolicyTpl
	Total     int
	Tabs      map[string]any
	// Sheet state
	NewBucket, NewTable string
	Editor              *PolicyEditorData
	SQLLink             string
	SheetDesc           string
}

func (p *Panel) storagePoliciesPage(c *Ctx) {
	ref := c.Proj.Ref
	v := c.newView("Storage policies", "storage")
	v.Crumb, v.Section = "Storage policies", "storage"
	d := &polData{Ref: ref, Tabs: c.storageTabs("policies")}
	v.Data = d
	var pol struct {
		Policies  []stPolicy    `json:"policies"`
		Templates []stPolicyTpl `json:"templates"`
	}
	if bn := c.get(c.api("storage/policies"), &pol); bn != nil {
		bn.Title = "Could not load the policies."
		bn.Retry, bn.Target = "/projects/"+ref+"/storage/policies", "#main"
		v.Banner = bn
		c.Render("storage_policies", v)
		return
	}
	d.Templates, d.Total = pol.Templates, len(pol.Policies)
	buckets, _, bn := p.loadBuckets(c)
	if bn != nil {
		v.Banner = bn
		c.Render("storage_policies", v)
		return
	}
	known := map[string]bool{}
	for _, b := range buckets {
		known[b.ID] = true
		g := polGroup{Title: b.Name, Bucket: b.ID, Table: "objects", Public: b.Public}
		for _, po := range pol.Policies {
			if po.Table == "objects" && po.Bucket == b.ID {
				g.Policies = append(g.Policies, po)
			}
		}
		d.Groups = append(d.Groups, g)
	}
	other := polGroup{Title: "Other policies under storage.objects", Table: "objects"}
	bk := polGroup{Title: "Policies under storage.buckets", Table: "buckets"}
	for _, po := range pol.Policies {
		switch {
		case po.Table == "buckets":
			bk.Policies = append(bk.Policies, po)
		case po.Bucket == "" || !known[po.Bucket]:
			other.Policies = append(other.Policies, po)
		}
	}
	d.Schema = []polGroup{other, bk}

	if c.Q("new") == "policy" {
		d.NewBucket, d.NewTable = c.Q("bucket"), c.Q("table")
		if d.NewTable != "buckets" {
			d.NewTable = "objects"
		}
		d.SheetDesc = "A policy on storage." + d.NewTable
		if d.NewBucket != "" {
			d.SheetDesc += " for bucket " + d.NewBucket
		}
		d.Editor = &PolicyEditorData{Ref: ref, Schema: "storage", Table: d.NewTable, Target: PolicyTargetStorage,
			Templates: PolicyTemplates(PolicyTargetStorage), Bucket: d.NewBucket, NoTemplates: d.NewBucket != "", FormAction: "/projects/" + pathEsc(ref) + "/storage/policies"}
		d.SQLLink = "/projects/" + pathEsc(ref) + "/sql" + qs("sql", "create policy \"my policy\"\n  on storage."+d.NewTable+"\n  for select\n  to authenticated\n  using (bucket_id = '"+strings.ReplaceAll(d.NewBucket, "'", "''")+"');")
	}
	c.Render("storage_policies", v)
}

// storagePolicyCreate is the FormAction of the policy editor and of the template dialog.
// Fields: template + bucket (a template), or table, name, command, roles (several, or comma separated), using, check.
func (p *Panel) storagePolicyCreate(c *Ctx) {
	_ = c.R.ParseForm()
	body := map[string]any{}
	if tpl := c.F("template"); tpl != "" {
		body["template"], body["bucket"] = tpl, c.F("bucket")
		if n := c.F("name"); n != "" {
			body["name"] = n
		}
	} else {
		var roles []string
		for _, r := range c.R.PostForm["roles"] {
			roles = append(roles, splitCSV(r)...)
		}
		body["table"], body["name"], body["command"], body["roles"] = firstNonEmpty(c.F("table"), "objects"), c.F("name"), c.F("command"), roles
		body["behavior"] = c.F("behavior")
		body["using"], body["check"] = c.Raw("using"), firstNonEmpty(c.Raw("check"), c.Raw("with_check"))
	}
	res := c.call(http.MethodPost, c.api("storage/policies"), body)
	if !res.OK() {
		c.Toast("Policy not created: "+res.Message(), true)
		c.FragStatus(http.StatusUnprocessableEntity, "#policy-err", "innerHTML", "storage_policies", "st-policy-err", res.Message())
		return
	}
	c.Flash("Policy created.")
	c.Redirect("/projects/" + pathEsc(c.Proj.Ref) + "/storage/policies")
}

func (p *Panel) storagePolicyApplyDialog(c *Ctx) {
	tpl, bucket := c.Q("tpl"), c.Q("bucket")
	data := map[string]any{"Ref": c.Proj.Ref, "Tpl": tpl, "Bucket": bucket}
	var out struct {
		SQL  string `json:"sql"`
		Spec struct {
			Name string `json:"name"`
		} `json:"spec"`
	}
	res := c.call(http.MethodPost, c.api("storage/policies")+"?dry=true", map[string]any{"template": tpl, "bucket": bucket})
	if !res.OK() {
		data["Err"] = res.Message()
	} else if err := res.JSON(&out); err == nil {
		data["SQL"], data["Name"] = out.SQL, out.Spec.Name
	}
	c.Frag("storage_policies", "st-policy-apply-dialog", data)
}

func (p *Panel) storagePolicyDropDialog(c *Ctx) {
	c.Frag("storage_policies", "st-policy-drop-dialog", map[string]any{"Ref": c.Proj.Ref, "Table": c.Q("table"), "Name": c.Q("name"), "Err": ""})
}

func (p *Panel) storagePolicyDrop(c *Ctx) {
	table, name := c.F("table"), c.Raw("name")
	res := c.call(http.MethodDelete, c.api("storage/policies")+"?table="+url.QueryEscape(table)+"&name="+url.QueryEscape(name), nil)
	if !res.OK() {
		c.FragStatus(http.StatusUnprocessableEntity, "#policy-drop-form", "outerHTML", "storage_policies", "st-policy-drop-form",
			map[string]any{"Ref": c.Proj.Ref, "Table": table, "Name": name, "Err": res.Message()})
		return
	}
	c.Flash("Policy dropped.")
	c.Redirect("/projects/" + pathEsc(c.Proj.Ref) + "/storage/policies")
}
