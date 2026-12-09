package panel

import "net/http"

// Component catalog: every shell component on one page, for visual checks.
// It exists on LOCAL instances only (Router.Dev answers 404 in production).

func init() {
	RegisterRoutes(func(r *Router) {
		p := r.P
		r.Dev("GET /dev/components", p.devComponents)
		r.Dev("GET /dev/components/_confirm", p.devConfirm)
		r.Dev("POST /dev/components/_confirm", p.devConfirmDo)
		r.Dev("POST /dev/components/_save", func(c *Ctx) { c.Toast("Saved. Nothing was stored.", false); c.W.WriteHeader(http.StatusNoContent) })
	})
}

func (p *Panel) devComponents(c *Ctx) {
	v := c.newView("Component catalog", "")
	v.Crumb = "Components"
	v.Data = map[string]any{
		"PE": &PolicyEditorData{Ref: "demo", Schema: "public", Table: "items", Target: PolicyTargetTable, Templates: PolicyTemplates(PolicyTargetTable), FormAction: "#"},
		"Rows": []map[string]string{
			{"Name": "orders", "Rows": "1,204", "RLS": "on"},
			{"Name": "profiles", "Rows": "322", "RLS": "on"},
			{"Name": "audit_log", "Rows": "58,013", "RLS": "off"},
		},
		"Tokens": []string{"bg", "surface", "surface-2", "surface-3", "border", "border-strong", "text", "text-muted", "accent", "danger", "warning", "success"},
	}
	c.Render("dev_components", v)
}

func (p *Panel) devConfirm(c *Ctx) {
	c.Frag("dev_components", "confirm-dialog", map[string]any{
		"ID": "dev-del", "Title": "Delete table \"orders\"?", "Body": "This removes the table and all of its rows. It cannot be undone.",
		"Confirm": "orders", "Action": "/dev/components/_confirm", "Button": "Delete table", "Danger": true, "Fields": map[string]string{"table": "orders"},
	})
}

func (p *Panel) devConfirmDo(c *Ctx) {
	if c.F("confirm") != "orders" {
		c.FragStatus(http.StatusUnprocessableEntity, "#dev-del-form", "outerHTML", "dev_components", "confirm-form", map[string]any{
			"ID": "dev-del", "Body": "Type the table name to confirm.", "Confirm": "orders", "Action": "/dev/components/_confirm", "Button": "Delete table", "Danger": true, "Err": "The name does not match.",
		})
		return
	}
	c.Trigger("closeModal", true)
	c.Toast("Sample action done. Nothing was deleted.", false)
	c.W.WriteHeader(http.StatusNoContent)
}
