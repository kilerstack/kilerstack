package panel

import (
	"net/http"
	"net/url"
	"strings"
)

// The Realtime policies live on realtime.messages. The page embeds the shared policy editor
// partial (policy_editor.go) with Target "realtime".

type rtPolicy struct {
	Name       string   `json:"name"`
	Command    string   `json:"command"`
	Permissive bool     `json:"permissive"`
	Roles      []string `json:"roles"`
	Using      *string  `json:"using"`
	Check      *string  `json:"check"`
}

type rtPoliciesData struct {
	Ref          string
	Policies     []rtPolicy
	Exists, RLS  bool
	PolicyEditor *PolicyEditorData
	Open         bool
	Err          string
}

func (p *Panel) rtPolicyEditor(c *Ctx, errs map[string]string) *PolicyEditorData {
	return &PolicyEditorData{Ref: c.Proj.Ref, Schema: "realtime", Table: "messages", Target: PolicyTargetRealtime,
		Templates: PolicyTemplates(PolicyTargetRealtime), FormAction: "/projects/" + pathEsc(c.Proj.Ref) + "/realtime/policies", Errors: errs}
}

func (p *Panel) rtPoliciesPage(c *Ctx) {
	v := c.newView("Realtime Policies", "realtime")
	v.Crumb = "Policies"
	d := &rtPoliciesData{Ref: c.Proj.Ref, Open: c.Q("new") != ""}
	var out struct {
		Items  []rtPolicy `json:"items"`
		Exists bool       `json:"exists"`
		RLS    bool       `json:"rls"`
	}
	if bn := c.get(c.api("db/catalog/policies?schema=realtime&table=messages"), &out); bn != nil {
		bn.Title = "Could not load the policies."
		v.Banner = bn
	}
	d.Policies, d.Exists, d.RLS = out.Items, out.Exists, out.RLS
	d.PolicyEditor = p.rtPolicyEditor(c, nil)
	v.Data = d
	c.Render("realtime_policies", v)
}

// rtPolicyCreate answers the POST of the policy editor. It reads the usual field names of the form.
func (p *Panel) rtPolicyCreate(c *Ctx) {
	first := func(names ...string) string {
		for _, n := range names {
			if s := c.F(n); s != "" {
				return s
			}
		}
		return ""
	}
	roles := c.dbFormList("roles")
	if len(roles) == 0 {
		roles = c.dbFormList("roles[]")
	}
	if len(roles) == 0 {
		for _, r := range strings.Split(first("target_roles", "role"), ",") {
			if r = strings.TrimSpace(r); r != "" {
				roles = append(roles, r)
			}
		}
	}
	permissive := !strings.EqualFold(first("behavior", "policy_behavior", "permissive"), "restrictive") && first("permissive") != "false"
	body := map[string]any{
		"schema": "realtime", "table": "messages", "name": first("name", "policy_name"),
		"command": first("command", "cmd", "policy_command"), "permissive": permissive, "roles": roles,
		"using": first("using", "definition"), "check": first("check", "with_check"),
	}
	res := c.call(http.MethodPost, c.api("db/catalog/policies"), body)
	if !res.OK() {
		field := "form"
		if strings.Contains(strings.ToLower(res.Message()), "name") {
			field = "name"
		}
		pe := p.rtPolicyEditor(c, map[string]string{field: res.Message(), "form": res.Message()})
		c.FragStatus(http.StatusUnprocessableEntity, "#rt-pe", "outerHTML", "realtime_policies", "rt-pe", pe)
		return
	}
	c.dbDone("Policy "+body["name"].(string)+" saved.", "/projects/"+pathEsc(c.Proj.Ref)+"/realtime/policies")
}

func (p *Panel) rtPolicyDeleteDialog(c *Ctx) {
	name := c.Q("name")
	c.dbConfirm("realtime_policies", "rt-pol-del", "Delete policy "+name+"?", "Clients that depended on this policy lose access to the channels it allowed.", name,
		"/projects/"+pathEsc(c.Proj.Ref)+"/realtime/policies/delete", "Delete policy", map[string]string{"name": name}, "")
}

func (p *Panel) rtPolicyDelete(c *Ctx) {
	name := c.F("name")
	action := "/projects/" + pathEsc(c.Proj.Ref) + "/realtime/policies/delete"
	title, body := "Delete policy "+name+"?", "Clients that depended on this policy lose access to the channels it allowed."
	if c.Raw("confirm") != name {
		c.dbConfirmErr("realtime_policies", "rt-pol-del", title, body, name, action, "Delete policy", map[string]string{"name": name}, "The name does not match. Type "+name+" exactly.")
		return
	}
	if msg := c.dbCatCall(http.MethodDelete, "policies?schema=realtime&table=messages&name="+url.QueryEscape(name), nil); msg != "" {
		c.dbConfirmErr("realtime_policies", "rt-pol-del", title, body, name, action, "Delete policy", map[string]string{"name": name}, msg)
		return
	}
	c.dbDone("Policy "+name+" deleted.", "/projects/"+pathEsc(c.Proj.Ref)+"/realtime/policies")
}
