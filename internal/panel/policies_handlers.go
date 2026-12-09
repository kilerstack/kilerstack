package panel

// Policy editor: the generic routes every target uses (tables, storage,
// realtime) and the Authentication > Policies page. All SQL work happens in
// dbadmin (policies_api.go); this file only shapes forms and answers.
//
//	GET  /projects/{ref}/policies/_form      re-render the form (template picked, values kept)
//	POST /projects/{ref}/policies/preview    live SQL for the form
//	POST /projects/{ref}/policies/save       create or replace
//	GET  /projects/{ref}/policies/_delete    confirm dialog
//	POST /projects/{ref}/policies/delete
//	GET  /projects/{ref}/policies/_rls       confirm dialog (disable) or direct enable
//	POST /projects/{ref}/policies/rls
//	POST /projects/{ref}/policies/auto-rls

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

func init() {
	RegisterRoutes(func(r *Router) {
		p := r.P
		r.Proj("GET /projects/{ref}/policies/_form", p.policiesForm)
		r.Proj("POST /projects/{ref}/policies/preview", p.policiesPreview)
		r.Proj("POST /projects/{ref}/policies/save", p.policiesSave)
		r.Proj("GET /projects/{ref}/policies/_delete", p.policiesDeleteDialog)
		r.Proj("POST /projects/{ref}/policies/delete", p.policiesDelete)
		r.Proj("GET /projects/{ref}/policies/_rls", p.policiesRLSDialog)
		r.Proj("POST /projects/{ref}/policies/rls", p.policiesRLS)
		r.Proj("POST /projects/{ref}/policies/auto-rls", p.policiesAutoRLS)
	})
}

// NewPolicyEditor builds a fully filled editor value. Pages of other modules
// (Storage, Realtime) call it to get roles and tables for free.
func (c *Ctx) NewPolicyEditor(target, schema, table string) *PolicyEditorData {
	if target == "" {
		target = PolicyTargetTable
	}
	d := &PolicyEditorData{Ref: c.Proj.Ref, Schema: schema, Table: table, Target: target, Templates: PolicyTemplates(target), Errors: map[string]string{}}
	d.Spec = dbadmin.PolicySpec{Schema: schema, Table: table, Command: "SELECT", Behavior: "permissive"}
	var roles struct {
		Roles []string `json:"roles"`
	}
	if c.get(c.api("policies/roles"), &roles) == nil {
		d.Roles = roles.Roles
	}
	if target == PolicyTargetTable {
		var l struct {
			Tables []dbadmin.PolicyTable `json:"tables"`
		}
		if c.get(c.api("policies?schema="+url.QueryEscape(schema)), &l) == nil {
			for _, t := range l.Tables {
				d.Tables = append(d.Tables, t.Name)
			}
		}
	}
	return d
}

// editorFromRequest rebuilds the editor from posted or queried form values.
func (c *Ctx) editorFromRequest(vals url.Values) *PolicyEditorData {
	target := vals.Get("target")
	if target != PolicyTargetStorage && target != PolicyTargetRealtime {
		target = PolicyTargetTable
	}
	schema, table := strings.TrimSpace(vals.Get("schema")), strings.TrimSpace(vals.Get("table"))
	d := c.NewPolicyEditor(target, schema, table)
	d.Original = strings.TrimSpace(vals.Get("original"))
	if target == PolicyTargetStorage {
		d.Bucket = strings.TrimSpace(vals.Get("bucket"))
	}
	d.FormAction = ""
	d.Spec = dbadmin.PolicySpec{Schema: schema, Table: table, Name: vals.Get("name"), Command: vals.Get("command"), Behavior: vals.Get("behavior"),
		Roles: vals["roles"], Using: vals.Get("using"), Check: vals.Get("check")}
	d.Spec.Command = strings.ToUpper(d.Spec.Command)
	if vals.Get("close") != "" {
		d.Close = safeLocal(vals.Get("close"))
	}
	return d
}

func (c *Ctx) specErrors(d *PolicyEditorData) {
	sp := d.Spec
	if err := sp.Validate(); err != nil {
		if fe, ok := err.(dbadmin.FieldErrors); ok {
			d.Errors = fe
		}
	}
}

func (p *Panel) policiesForm(c *Ctx) {
	vals := c.R.URL.Query()
	d := c.editorFromRequest(vals)
	if t, ok := FindPolicyTemplate(d.Target, vals.Get("template")); ok {
		d.Spec.Command, d.Spec.Roles, d.Spec.Using, d.Spec.Check, d.Spec.Behavior = t.Command, t.Roles, t.Using, t.Check, t.Behavior
		if d.Bucket != "" {
			lit := "'" + strings.ReplaceAll(d.Bucket, "'", "''") + "'"
			d.Spec.Using = strings.ReplaceAll(d.Spec.Using, "'my-bucket'", lit)
			d.Spec.Check = strings.ReplaceAll(d.Spec.Check, "'my-bucket'", lit)
		}
		if strings.TrimSpace(d.Spec.Name) == "" {
			d.Spec.Name = t.Name
		}
	}
	c.Frag("auth_policies", "policy-form", d)
}

func (p *Panel) policiesPreview(c *Ctx) {
	d := c.editorFromRequest(c.postValues())
	res := c.call(http.MethodPost, c.api("policies/preview"), d.Spec)
	var out struct {
		SQL    string            `json:"sql"`
		Valid  bool              `json:"valid"`
		Fields map[string]string `json:"fields"`
	}
	if res.OK() {
		_ = res.JSON(&out)
	}
	// Say what is wrong with an expression only once the person typed one.
	notes := map[string]string{}
	if m := out.Fields["using"]; m != "" && strings.TrimSpace(d.Spec.Using) != "" {
		notes["using"] = m
	}
	if m := out.Fields["check"]; m != "" && strings.TrimSpace(d.Spec.Check) != "" {
		notes["check"] = m
	}
	c.Frag("auth_policies", "policy-sql", map[string]any{"HTML": highlightPolicySQL(out.SQL), "Valid": out.Valid, "Fields": notes, "Err": !res.OK()})
}

func (c *Ctx) postValues() url.Values {
	_ = c.R.ParseForm()
	return c.R.PostForm
}

// safeLocal keeps a same-site path (with query) and drops the sheet state.
func safeLocal(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	path := u.EscapedPath()
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return ""
	}
	q := u.Query()
	for _, k := range []string{"sheet", "new", "edit"} {
		q.Del(k)
	}
	out := path
	if e := q.Encode(); e != "" {
		out += "?" + e
	}
	return out
}

// backURL is the page the form came from, without the sheet state.
func (c *Ctx) backURL(fallback string) string {
	for _, raw := range []string{c.R.Header.Get("HX-Current-URL"), c.R.Header.Get("Referer")} {
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil && (u.Host == "" || u.Host == c.R.Host) {
			if s := safeLocal(u.RequestURI()); s != "" {
				return s
			}
		}
	}
	return fallback
}

func (p *Panel) policiesSave(c *Ctx) {
	d := c.editorFromRequest(c.postValues())
	d.FormAction = c.R.URL.Path
	var res *admin.Result
	if d.Original != "" {
		res = c.call(http.MethodPut, c.api("policies"), map[string]any{"original": d.Original, "spec": d.Spec})
	} else {
		res = c.call(http.MethodPost, c.api("policies"), d.Spec)
	}
	if !res.OK() {
		var e struct {
			Message string            `json:"message"`
			Fields  map[string]string `json:"fields"`
		}
		_ = res.JSON(&e)
		d.Errors = e.Fields
		if d.Errors == nil {
			d.Errors = map[string]string{}
		}
		if len(e.Fields) == 0 {
			d.Message = res.Message()
		}
		c.FragStatus(http.StatusUnprocessableEntity, "#policy-form", "outerHTML", "auth_policies", "policy-form", d)
		return
	}
	c.Flash("Policy \"" + d.Spec.Name + "\" saved.")
	c.Redirect(c.backURL("/projects/" + pathEsc(c.Proj.Ref) + "/auth/policies"))
}

func (p *Panel) policiesDeleteDialog(c *Ctx) {
	q := c.R.URL.Query()
	c.Frag("auth_policies", "confirm-dialog", map[string]any{
		"ID": "pol-del", "Title": "Delete policy \"" + q.Get("name") + "\"?",
		"Body":   "Rows that this policy let through can no longer be reached by the roles it covered. This cannot be undone.",
		"Action": "/projects/" + pathEsc(c.Proj.Ref) + "/policies/delete", "Button": "Delete policy", "Danger": true,
		"Fields": map[string]string{"schema": q.Get("schema"), "table": q.Get("table"), "name": q.Get("name")},
	})
}

func (p *Panel) policiesDelete(c *Ctx) {
	q := url.Values{"schema": {c.F("schema")}, "table": {c.F("table")}, "name": {c.F("name")}}
	res := c.call(http.MethodDelete, c.api("policies?"+q.Encode()), nil)
	if !res.OK() {
		c.FragStatus(http.StatusUnprocessableEntity, "#pol-del-form", "outerHTML", "auth_policies", "confirm-form", map[string]any{
			"ID": "pol-del", "Body": "The policy was not deleted.", "Action": c.R.URL.Path, "Button": "Delete policy", "Danger": true, "Err": res.Message(),
			"Fields": map[string]string{"schema": c.F("schema"), "table": c.F("table"), "name": c.F("name")}})
		return
	}
	c.Flash("Policy deleted.")
	c.Redirect(c.backURL("/projects/" + pathEsc(c.Proj.Ref) + "/auth/policies"))
}

func (p *Panel) policiesRLSDialog(c *Ctx) {
	q := c.R.URL.Query()
	c.Frag("auth_policies", "confirm-dialog", map[string]any{
		"ID": "pol-rls", "Title": "Disable row level security on " + q.Get("schema") + "." + q.Get("table") + "?",
		"Body":   "Without row level security every role that has table privileges can read and write every row, whatever the policies say. Policies are kept and apply again when you turn RLS on.",
		"Action": "/projects/" + pathEsc(c.Proj.Ref) + "/policies/rls", "Button": "Disable RLS", "Danger": true,
		"Fields": map[string]string{"schema": q.Get("schema"), "table": q.Get("table"), "enabled": "false"},
	})
}

func (p *Panel) policiesRLS(c *Ctx) {
	res := c.call(http.MethodPost, c.api("policies/rls"), map[string]any{"schema": c.F("schema"), "table": c.F("table"), "enabled": c.F("enabled") == "true"})
	if !res.OK() {
		if c.HX() && c.R.Header.Get("HX-Target") == "pol-rls-form" {
			c.FragStatus(http.StatusUnprocessableEntity, "#pol-rls-form", "outerHTML", "auth_policies", "confirm-form", map[string]any{
				"ID": "pol-rls", "Body": "RLS was not changed.", "Action": c.R.URL.Path, "Button": "Disable RLS", "Danger": true, "Err": res.Message(),
				"Fields": map[string]string{"schema": c.F("schema"), "table": c.F("table"), "enabled": c.F("enabled")}})
			return
		}
		c.Toast("Could not change RLS: "+res.Message(), true)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	if c.F("enabled") == "true" {
		c.Flash("Row level security is on for " + c.F("table") + ".")
	} else {
		c.Flash("Row level security is off for " + c.F("table") + ".")
	}
	c.Redirect(c.backURL("/projects/" + pathEsc(c.Proj.Ref) + "/auth/policies"))
}

func (p *Panel) policiesAutoRLS(c *Ctx) {
	res := c.call(http.MethodPost, c.api("policies/auto-rls"), map[string]any{"enabled": c.F("enabled") != "false"})
	if !res.OK() {
		c.Toast("Could not set up the trigger: "+res.Message(), true)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	if c.F("enabled") == "false" {
		c.Flash("The automatic RLS trigger is removed.")
	} else {
		c.Flash("New tables in public now get row level security automatically.")
	}
	c.Redirect(c.backURL("/projects/" + pathEsc(c.Proj.Ref) + "/auth/policies"))
}
