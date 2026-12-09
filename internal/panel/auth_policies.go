package panel

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

// Authentication > Policies: every table of a schema with its policies, and
// the editor sheet (?new=<table> to create, ?edit=<table>~<policy> to change).

type policiesPage struct {
	Ref     string
	Schema  string
	Schemas []string
	Q       string
	Tables  []dbadmin.PolicyTable
	AutoRLS bool
	PE      *PolicyEditorData
	Edit    bool
	Missing string
	Total   int
}

func (p *Panel) authPolicies(c *Ctx) {
	v := c.newView("Policies", "auth")
	v.Crumb, v.Section = "Auth", "auth/policies"
	d := &policiesPage{Ref: c.Proj.Ref, Schema: strings.TrimSpace(c.Q("schema")), Q: strings.TrimSpace(c.Q("q"))}
	if d.Schema == "" {
		d.Schema = "public"
	}
	var schemas struct {
		Schemas []string `json:"schemas"`
	}
	if c.get(c.api("policies/schemas"), &schemas) == nil {
		d.Schemas = schemas.Schemas
	}
	if !contains(d.Schemas, d.Schema) {
		d.Schemas = append([]string{d.Schema}, d.Schemas...)
	}
	var l struct {
		Tables  []dbadmin.PolicyTable `json:"tables"`
		AutoRLS bool                  `json:"auto_rls"`
	}
	if !c.SheetOnly() {
		if bn := c.get(c.api("policies?schema="+url.QueryEscape(d.Schema)), &l); bn != nil {
			bn.Title = "Could not load the policies."
			v.Banner = bn
		}
		d.AutoRLS = l.AutoRLS
		q := strings.ToLower(d.Q)
		for _, t := range l.Tables {
			if q != "" && !strings.Contains(strings.ToLower(t.Name), q) {
				keep := t.Policies[:0:0]
				for _, pol := range t.Policies {
					if strings.Contains(strings.ToLower(pol.Name), q) {
						keep = append(keep, pol)
					}
				}
				if len(keep) == 0 {
					continue
				}
				t.Policies = keep
			}
			d.Tables = append(d.Tables, t)
		}
		d.Total = len(d.Tables)
	}
	switch {
	case c.Q("new") != "":
		table := c.Q("new")
		if table == "1" {
			table = ""
		}
		d.PE = c.NewPolicyEditor(PolicyTargetTable, d.Schema, table)
		if table == "" && len(d.PE.Tables) > 0 {
			d.PE.Table = d.PE.Tables[0]
			d.PE.Spec.Table = d.PE.Table
		}
		d.PE.Close = urlClose(c.R.URL.RequestURI())
		d.PE.Errors = map[string]string{}
	case c.Q("edit") != "":
		table, name, _ := strings.Cut(c.Q("edit"), "~")
		var spec dbadmin.PolicySpec
		res := c.call(http.MethodGet, c.api("policies/one?"+url.Values{"schema": {d.Schema}, "table": {table}, "name": {name}}.Encode()), nil)
		d.Edit = true
		d.PE = c.NewPolicyEditor(PolicyTargetTable, d.Schema, table)
		if res.OK() && res.JSON(&spec) == nil {
			d.PE.Spec = spec
			d.PE.Original = name
		} else {
			d.Missing = name
		}
		d.PE.Close = urlClose(c.R.URL.RequestURI())
	}
	if d.PE != nil {
		// Server-render the first preview so the box is never empty.
		if res := c.call(http.MethodPost, c.api("policies/preview"), d.PE.Spec); res.OK() {
			var out struct {
				SQL string `json:"sql"`
			}
			_ = res.JSON(&out)
			d.PE.SQL = highlightPolicySQL(out.SQL)
		}
	}
	v.Data = d
	c.Render("auth_policies", v)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
