package panel

// Saved queries: save, rename, favorite, duplicate, delete, export, and the
// user picker of the Run as menu. The list in the sidebar is replaced with an
// out-of-band swap (#sqlbar-lists), so the search box keeps its text.

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

func (c *Ctx) snippetPath(id int64) string {
	return c.api("sql/snippets/" + strconv.FormatInt(id, 10))
}

func formID(c *Ctx) int64 {
	id, _ := strconv.ParseInt(c.F("id"), 10, 64)
	return id
}

// barOOB answers with the refreshed query list.
func (c *Ctx) barOOB(cur int64) {
	c.Frag("sql", "sql-bar-oob", c.sqlBar("editor", cur))
}

func (c *Ctx) apiFail(res interface{ Message() string }) {
	c.Toast(res.Message(), true)
	c.W.WriteHeader(http.StatusNoContent)
}

func (p *Panel) sqlSave(c *Ctx) {
	text := c.Raw("sql")
	tab := c.F("tab")
	id := formID(c)
	var s dbadmin.Snippet
	if id > 0 {
		body := map[string]any{"sql": text}
		if n := c.F("name"); n != "" {
			body["name"] = n
		}
		res := c.call(http.MethodPut, c.snippetPath(id), body)
		if res.OK() {
			_ = res.JSON(&s)
		} else if res.Status != http.StatusNotFound {
			c.apiFail(res)
			return
		} else {
			id = 0 // deleted meanwhile: save it as a new query
		}
	}
	if id == 0 {
		name := c.F("name")
		if name == "" {
			name = deriveName(text)
		}
		res := c.call(http.MethodPost, c.api("sql/snippets"), map[string]any{"name": name, "sql": text})
		if !res.OK() {
			c.apiFail(res)
			return
		}
		_ = res.JSON(&s)
	}
	c.Trigger("sqlSaved", map[string]any{"tab": tab, "id": s.ID, "name": s.Name, "favorite": s.Favorite})
	c.Toast("Saved \""+s.Name+"\"", false)
	c.barOOB(s.ID)
}

type sqlRenameForm struct {
	Ref  string
	ID   int64
	Name string
	Err  string
}

func (p *Panel) sqlRenameDialog(c *Ctx) {
	id, _ := strconv.ParseInt(c.Q("id"), 10, 64)
	var s dbadmin.Snippet
	if res := c.call(http.MethodGet, c.snippetPath(id), nil); !res.OK() || res.JSON(&s) != nil {
		c.Toast("That query does not exist any more.", true)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	c.Frag("sql", "sql-rename-dialog", &sqlRenameForm{Ref: c.Proj.Ref, ID: s.ID, Name: s.Name})
}

func (p *Panel) sqlRename(c *Ctx) {
	id := formID(c)
	name := dbadmin.CleanSnippetName(c.F("name"))
	f := &sqlRenameForm{Ref: c.Proj.Ref, ID: id, Name: name}
	if name == "" {
		f.Err = "Give the query a name."
		c.FragStatus(http.StatusOK, "", "", "sql", "sql-rename-form", f)
		return
	}
	res := c.call(http.MethodPut, c.snippetPath(id), map[string]any{"name": name})
	if !res.OK() {
		f.Err = res.Message()
		c.FragStatus(http.StatusOK, "", "", "sql", "sql-rename-form", f)
		return
	}
	c.Trigger("closeModal", "")
	c.Trigger("sqlRenamed", map[string]any{"id": id, "name": name})
	c.barOOB(id)
}

func (p *Panel) sqlFav(c *Ctx) {
	id := formID(c)
	on := c.F("on") == "1"
	res := c.call(http.MethodPut, c.snippetPath(id), map[string]any{"favorite": on})
	if !res.OK() {
		c.apiFail(res)
		return
	}
	c.Trigger("sqlFav", map[string]any{"id": id, "favorite": on})
	if on {
		c.Toast("Added to favorites", false)
	} else {
		c.Toast("Removed from favorites", false)
	}
	c.barOOB(id)
}

func (p *Panel) sqlDup(c *Ctx) {
	var s dbadmin.Snippet
	res := c.call(http.MethodPost, c.snippetPath(formID(c))+"/duplicate", nil)
	if !res.OK() || res.JSON(&s) != nil {
		c.apiFail(res)
		return
	}
	c.Flash("Duplicated as \"" + s.Name + "\"")
	c.Redirect(c.sqlURL(url.Values{"id": {strconv.FormatInt(s.ID, 10)}}))
}

func (p *Panel) sqlDeleteDialog(c *Ctx) {
	id, _ := strconv.ParseInt(c.Q("id"), 10, 64)
	var s dbadmin.Snippet
	if res := c.call(http.MethodGet, c.snippetPath(id), nil); !res.OK() || res.JSON(&s) != nil {
		c.Toast("That query does not exist any more.", true)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	c.Frag("sql", "confirm-dialog", map[string]any{
		"ID": "sqldel", "Title": "Delete query \"" + cut(s.Name, 60) + "\"?",
		"Body":   "The saved query is removed. A tab that shows it keeps the text until you close it.",
		"Action": "/projects/" + pathEsc(c.Proj.Ref) + "/sql/delete", "Button": "Delete query", "Danger": true,
		"Fields": map[string]string{"id": strconv.FormatInt(id, 10)},
	})
}

func (p *Panel) sqlDelete(c *Ctx) {
	id := formID(c)
	res := c.call(http.MethodDelete, c.snippetPath(id), nil)
	if !res.OK() && res.Status != http.StatusNotFound {
		c.apiFail(res)
		return
	}
	c.Trigger("closeModal", "")
	c.Trigger("sqlDeleted", map[string]any{"id": id})
	c.Toast("Query deleted", false)
	c.barOOB(0)
}

var fileSafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func (p *Panel) sqlSnippetExport(c *Ctx) {
	id, _ := strconv.ParseInt(c.R.PathValue("id"), 10, 64)
	var s dbadmin.Snippet
	if res := c.call(http.MethodGet, c.snippetPath(id), nil); !res.OK() || res.JSON(&s) != nil {
		c.Text(http.StatusNotFound, "That query does not exist.")
		return
	}
	name := strings.Trim(fileSafe.ReplaceAllString(strings.ToLower(s.Name), "-"), "-.")
	if name == "" {
		name = "query"
	}
	c.W.Header().Set("Content-Type", "application/sql; charset=utf-8")
	c.W.Header().Set("Content-Disposition", `attachment; filename="`+name+`.sql"`)
	_, _ = c.W.Write([]byte(s.SQL))
}

// ---- Run as: user picker ----

type sqlUserPick struct {
	ID    string
	Label string
}

func (p *Panel) sqlUsers(c *Ctx) {
	var out struct {
		Users []authUser `json:"users"`
	}
	data := map[string]any{"Q": c.Q("q")}
	res := c.call(http.MethodGet, c.api("auth/users")+"?per_page=8&q="+url.QueryEscape(strings.TrimSpace(c.Q("q"))), nil)
	if !res.OK() || res.JSON(&out) != nil {
		data["Err"] = "Could not load users."
	}
	var list []sqlUserPick
	for _, u := range out.Users {
		l := u.Email
		if l == "" {
			l = u.Phone
		}
		if l == "" {
			l = u.ID
		}
		list = append(list, sqlUserPick{ID: u.ID, Label: l})
	}
	data["Users"] = list
	c.Frag("sql", "sql-users", data)
}
