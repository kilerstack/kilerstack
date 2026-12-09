package panel

// Helpers for the Database screens (prefix database_*). They call the catalog
// routes of internal/dbadmin (database_catalog.go) through the admin API.

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

type dbSchemaItem struct {
	Name   string `json:"name"`
	System bool   `json:"system"`
	Tables int    `json:"tables"`
}

var dbIdentRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]{0,62}$`)

// dbSchema reads ?schema= (default public). A value that is not a plain identifier falls back to public.
func (c *Ctx) dbSchema() string {
	s := c.Q("schema")
	if s == "" || !dbIdentRe.MatchString(s) {
		return "public"
	}
	return s
}

// dbSchemas lists the schemas for the schema selector.
func (c *Ctx) dbSchemas() []dbSchemaItem {
	var out struct {
		Schemas []dbSchemaItem `json:"schemas"`
	}
	if c.get(c.api("db/schemas"), &out) != nil {
		return []dbSchemaItem{{Name: "public"}}
	}
	return out.Schemas
}

// dbCatList reads {"items": [...]} from db/catalog/<rest>.
func dbCatList[T any](c *Ctx, rest string) ([]T, *Banner) {
	var out struct {
		Items []T `json:"items"`
	}
	if bn := c.get(c.api("db/catalog/"+rest), &out); bn != nil {
		return nil, bn
	}
	return out.Items, nil
}

// catCall runs a write route and returns the message of a failure.
func (c *Ctx) dbCatCall(method, rest string, body any) string {
	res := c.call(method, c.api("db/catalog/"+rest), body)
	if res.OK() {
		return ""
	}
	return res.Message()
}

// dbURL builds /projects/<ref>/database/<page>?k=v... Empty values are left out.
func (c *Ctx) dbURL(page string, kv ...any) string {
	return "/projects/" + pathEsc(c.Proj.Ref) + "/database/" + page + qs(kv...)
}

func (c *Ctx) dbView(title, crumb, section string) *View {
	v := c.newView(title, "database")
	v.Crumb, v.Section = crumb, "database/"+section
	return v
}

// confirm renders the shared typed-confirmation dialog.
func (c *Ctx) dbConfirm(page, id, title, body, typed, action, button string, fields map[string]string, errMsg string) {
	c.Frag(page, "confirm-dialog", map[string]any{"ID": id, "Title": title, "Body": body, "Confirm": typed,
		"Action": action, "Button": button, "Danger": true, "Fields": fields, "Err": errMsg})
}

// confirmForm re-renders only the form of the dialog (an error answer).
func (c *Ctx) dbConfirmErr(page, id, title, body, typed, action, button string, fields map[string]string, errMsg string) {
	c.FragStatus(http.StatusUnprocessableEntity, "#"+id+"-form", "outerHTML", page, "confirm-form", map[string]any{"ID": id, "Title": title, "Body": body,
		"Confirm": typed, "Action": action, "Button": button, "Danger": true, "Fields": fields, "Err": errMsg})
}

// done flashes a message and sends the browser to the list.
func (c *Ctx) dbDone(msg, to string) {
	c.Flash(msg)
	c.Redirect(to)
}

// formList returns the values of a repeated form field, trimmed, without empty entries.
func (c *Ctx) dbFormList(name string) []string {
	_ = c.R.ParseForm()
	var out []string
	for _, v := range c.R.PostForm[name] {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func q1(s string) string { return url.QueryEscape(s) }

func dbContainsFold(hay, needle string) bool {
	return needle == "" || strings.Contains(strings.ToLower(hay), strings.ToLower(needle))
}

// dbIdentOK says whether s may be used as a name in a quoted identifier by the panel.
func dbIdentOK(s string) bool { return s != "" && len(s) <= 63 && !strings.ContainsRune(s, 0) }
