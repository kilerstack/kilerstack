package panel

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

// teSheet is the panel on the right: one of the four forms of the Table Editor.
type teSheet struct {
	Kind string // row, new-table, column, edit-table
	Row  *teRowForm
	NT   *teNT
	Col  *teColForm
	ET   *teEditForm
}

func (p *Panel) buildSheet(c *Ctx, d *tablesData) *teSheet {
	q := c.R.URL.Query()
	switch {
	case q.Get("new") == "table":
		f := p.newTableDefaults(c, d.S.Schema)
		return &teSheet{Kind: "new-table", NT: f}
	case d.Meta == nil:
		return nil
	case q.Get("new") == "row" && d.Meta.Editable:
		return &teSheet{Kind: "row", Row: p.rowFormFor(c, d, "", q.Get("from"))}
	case q.Get("new") == "column" && d.Meta.Editable:
		return &teSheet{Kind: "column", Col: p.newColForm(c, d)}
	case strings.HasPrefix(q.Get("edit"), "col~") && d.Meta.Editable:
		// ?edit=col~<name> opens the Edit column sheet (?edit=table and ?edit=<row key> are the other two)
		if f := p.editColForm(c, d, strings.TrimPrefix(q.Get("edit"), "col~")); f != nil {
			return &teSheet{Kind: "column", Col: f}
		}
		return nil
	case q.Get("edit") == "table" && d.Meta.Editable:
		return &teSheet{Kind: "edit-table", ET: p.editTableForm(c, d)}
	case q.Get("edit") != "" && q.Get("edit") != "table" && d.Meta.Editable:
		return &teSheet{Kind: "row", Row: p.rowFormFor(c, d, q.Get("edit"), "")}
	}
	return nil
}

// ---- row form ----

type teField struct {
	I           int
	Col         dbadmin.ColumnMeta
	Mode        string // value, null, default
	Value       string
	Orig        string
	OrigNull    bool
	Required    bool
	HasDefault  bool
	CanNull     bool
	Placeholder string
	Kind        string // textarea, input, bool, enum, json
	Locked      string // why the field cannot be set
	FKNote      string
	Err         string
}

type teRowForm struct {
	Ref, Schema, Table string
	Role, UID          string
	Op                 string // insert or update
	Key                string
	Title              string
	Required, Optional []teField
	More               bool
	Err                string
	Note               string // result of a test as anon or authenticated
	Dup                bool
	N                  int // number of columns of the table
	Close              string
}

func fieldKind(c dbadmin.ColumnMeta) string {
	switch {
	case c.Base == "bool" && !c.Array:
		return "bool"
	case c.Base == "enum" && !c.Array:
		return "enum"
	case c.Base == "json":
		return "json"
	case c.Base == "text" && c.Type == "text":
		return "textarea"
	}
	return "input"
}

func (f *teField) fill(c dbadmin.ColumnMeta) {
	f.Col = c
	f.HasDefault = c.Default != nil || c.Identity != ""
	f.CanNull = c.Nullable
	f.Required = !c.Nullable && !f.HasDefault && !c.Generated
	f.Kind = fieldKind(c)
	switch {
	case c.Generated:
		f.Locked = "Generated column"
	case c.Identity == "always":
		f.Locked = "Identity column (always generated)"
	}
	switch {
	case c.Default != nil:
		f.Placeholder = "Default: " + *c.Default
	case c.Identity != "":
		f.Placeholder = "Default: generated identity"
	case c.Nullable:
		f.Placeholder = "NULL"
	}
	if c.FK != nil {
		f.FKNote = c.FK.Schema + "." + c.FK.Table + "." + c.FK.Column
	}
}

func (p *Panel) rowFormFor(c *Ctx, d *tablesData, editKey, fromKey string) *teRowForm {
	s, m := d.S, d.Meta
	f := &teRowForm{Ref: s.Ref, Schema: s.Schema, Table: s.Table, Role: s.Role, UID: s.UID, Op: "insert", Title: "Add new row to " + s.Table,
		N: len(m.Columns), Close: urlClose(c.R.URL.RequestURI())}
	var vals []*string
	src := editKey
	if src == "" {
		src = fromKey
	}
	if src != "" {
		q := url.Values{"schema": {s.Schema}, "table": {s.Table}, "key": {src}, "size": {"1"}}
		res := c.call(http.MethodGet, c.api("db/grid?"+q.Encode()), nil)
		var g dbadmin.GridResult
		if res.OK() {
			_ = res.JSON(&g)
		}
		if !res.OK() || len(g.Rows) == 0 {
			f.Err = "This row no longer exists."
			if !res.OK() {
				f.Err = res.Message()
			}
			return f
		}
		vals = g.Rows[0]
	}
	if editKey != "" {
		f.Op, f.Key, f.Title = "update", editKey, "Update row from "+s.Table
	}
	f.Dup = editKey == "" && fromKey != ""
	for i, col := range m.Columns {
		fl := teField{I: i}
		fl.fill(col)
		fl.Mode = "default"
		switch {
		case fl.Required:
			fl.Mode = "value"
		case !fl.HasDefault && fl.CanNull:
			fl.Mode = "null"
		}
		if vals != nil {
			isNull := vals[i] == nil
			if !isNull {
				fl.Value = *vals[i]
			}
			fl.Orig, fl.OrigNull = fl.Value, isNull
			switch {
			case isNull:
				fl.Mode = "null"
			default:
				fl.Mode = "value"
			}
			if f.Dup && (col.PK || col.Identity != "") && fl.HasDefault {
				fl.Mode, fl.Value = "default", ""
			}
		}
		if fl.Locked != "" && f.Op == "update" {
			continue
		}
		if fl.Required || f.Op == "update" {
			f.Required = append(f.Required, fl)
		} else {
			f.Optional = append(f.Optional, fl)
		}
	}
	return f
}

// rowFormFromPost rebuilds the form from what was posted (an error, or Create more).
func (p *Panel) rowFormFromPost(c *Ctx, m *dbadmin.TableMeta, keepValues bool) *teRowForm {
	f := &teRowForm{Ref: c.Proj.Ref, Schema: c.F("schema"), Table: c.F("table"), Role: c.F("role"), UID: c.F("uid"), Op: c.F("op"), Key: c.Raw("key"), More: c.Raw("more") != "", N: len(m.Columns)}
	if f.Op != "update" {
		f.Op = "insert"
	}
	f.Title = "Add new row to " + f.Table
	if f.Op == "update" {
		f.Title = "Update row from " + f.Table
	}
	n, _ := strconv.Atoi(c.F("n"))
	byName := map[string]int{}
	for i, col := range m.Columns {
		byName[col.Name] = i
	}
	posted := map[int]teField{}
	for i := 0; i < n && i < 500; i++ {
		name := c.Raw("c" + strconv.Itoa(i))
		ci, ok := byName[name]
		if !ok {
			continue
		}
		fl := teField{I: ci, Mode: c.F("m" + strconv.Itoa(i)), Value: c.Raw("v" + strconv.Itoa(i)), Orig: c.Raw("o" + strconv.Itoa(i)), OrigNull: c.F("on"+strconv.Itoa(i)) == "1"}
		posted[ci] = fl
	}
	for i, col := range m.Columns {
		fl := teField{I: i}
		fl.fill(col)
		fl.Mode = "default"
		if fl.Required {
			fl.Mode = "value"
		} else if !fl.HasDefault && fl.CanNull {
			fl.Mode = "null"
		}
		if pf, ok := posted[i]; ok {
			fl.Orig, fl.OrigNull = pf.Orig, pf.OrigNull
			if keepValues {
				fl.Mode, fl.Value = pf.Mode, pf.Value
			}
		}
		if fl.Locked != "" && f.Op == "update" {
			continue
		}
		if fl.Required || f.Op == "update" {
			f.Required = append(f.Required, fl)
		} else {
			f.Optional = append(f.Optional, fl)
		}
	}
	return f
}

func (c *Ctx) loadMeta(schema, table string) (*dbadmin.TableMeta, string) {
	res := c.call(http.MethodGet, c.api("db/tablemeta?schema="+url.QueryEscape(schema)+"&name="+url.QueryEscape(table)), nil)
	if !res.OK() {
		return nil, res.Message()
	}
	var m dbadmin.TableMeta
	_ = res.JSON(&m)
	return &m, ""
}

func (p *Panel) tablesRowSave(c *Ctx) {
	schema, table := c.F("schema"), c.F("table")
	m, msg := c.loadMeta(schema, table)
	if m == nil {
		c.Toast(msg, true)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	f := p.rowFormFromPost(c, m, true)
	op := f.Op
	n, _ := strconv.Atoi(c.F("n"))
	byName := map[string]dbadmin.ColumnMeta{}
	for _, col := range m.Columns {
		byName[col.Name] = col
	}
	body := dbadmin.RowWrite{Schema: schema, Table: table, Op: op, Values: map[string]dbadmin.CellValue{}, Role: f.Role, UserID: f.UID}
	if op == "update" {
		body.Keys = []string{f.Key}
	}
	for i := 0; i < n && i < 500; i++ {
		is := strconv.Itoa(i)
		name := c.Raw("c" + is)
		col, ok := byName[name]
		if !ok {
			continue
		}
		mode, val := c.F("m"+is), c.Raw("v"+is)
		if mode != "null" && mode != "default" {
			mode = "value"
		}
		if col.Generated || (col.Identity == "always") {
			continue
		}
		if op == "insert" && mode == "default" {
			continue
		}
		if op == "update" {
			origNull, orig := c.F("on"+is) == "1", c.Raw("o"+is)
			unchanged := (mode == "null" && origNull) || (mode == "value" && !origNull && val == orig)
			if unchanged {
				continue
			}
		}
		if mode == "value" && col.Base == "json" && strings.TrimSpace(val) != "" && !json.Valid([]byte(val)) {
			f.Err = "Column " + name + ": the value is not valid JSON."
			c.FragStatus(http.StatusUnprocessableEntity, "#te-row-form", "outerHTML", "tables", "te-row-form", f)
			return
		}
		body.Values[name] = dbadmin.CellValue{Mode: mode, V: val}
	}
	if op == "update" && len(body.Values) == 0 {
		f.Err = "Nothing changed."
		c.FragStatus(http.StatusUnprocessableEntity, "#te-row-form", "outerHTML", "tables", "te-row-form", f)
		return
	}
	res := c.call(http.MethodPost, c.api("db/row"), body)
	if !res.OK() {
		f.Err = res.Message()
		c.FragStatus(http.StatusUnprocessableEntity, "#te-row-form", "outerHTML", "tables", "te-row-form", f)
		return
	}
	var out dbadmin.RowWriteResult
	_ = res.JSON(&out)
	if out.RolledBack {
		who := out.Role
		verb := map[string]string{"insert": "Insert", "update": "Update"}[op]
		f.Note = verb + " allowed for " + who + " by row level security (" + thousands(int(out.Affected)) + " row). Nothing was saved: writes as " + who + " are tests and end with a rollback. Switch Role to postgres to save."
		c.Frag("tables", "te-row-form", f)
		return
	}
	if op == "insert" {
		c.Toast("Row added to "+table+".", false)
	} else {
		c.Toast("Row updated.", false)
	}
	c.Trigger("teRefresh", "")
	if op == "insert" && f.More {
		nf := p.rowFormFromPost(c, m, false)
		nf.More = true
		c.Frag("tables", "te-row-form", nf)
		return
	}
	c.Trigger("closeSheet", "")
	c.W.WriteHeader(http.StatusNoContent)
}

// ---- delete rows ----

type teDelete struct {
	Ref, Schema, Table, Role, UID string
	Keys                          []string
	Count                         int
	Err                           string
}

func (p *Panel) tablesDeleteRowsDialog(c *Ctx) {
	_ = c.R.ParseForm()
	d := &teDelete{Ref: c.Proj.Ref, Schema: c.F("schema"), Table: c.F("table"), Role: c.F("role"), UID: c.F("uid"), Keys: c.R.PostForm["key"]}
	d.Count = len(d.Keys)
	if d.Count == 0 {
		c.Toast("Select a row first.", true)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	c.Frag("tables", "te-delete-rows", d)
}

func (p *Panel) tablesDeleteRows(c *Ctx) {
	_ = c.R.ParseForm()
	d := &teDelete{Ref: c.Proj.Ref, Schema: c.F("schema"), Table: c.F("table"), Role: c.F("role"), UID: c.F("uid"), Keys: c.R.PostForm["key"]}
	d.Count = len(d.Keys)
	res := c.call(http.MethodPost, c.api("db/row"), dbadmin.RowWrite{Schema: d.Schema, Table: d.Table, Op: "delete", Keys: d.Keys, Role: d.Role, UserID: d.UID})
	if !res.OK() {
		d.Err = res.Message()
		c.FragStatus(http.StatusUnprocessableEntity, "#te-delete-form", "outerHTML", "tables", "te-delete-form", d)
		return
	}
	var out dbadmin.RowWriteResult
	_ = res.JSON(&out)
	c.Trigger("closeModal", "")
	if out.RolledBack {
		c.Toast("Delete allowed for "+out.Role+" ("+strconv.FormatInt(out.Affected, 10)+" row). Rolled back: nothing was deleted.", false)
	} else {
		c.Toast(strconv.FormatInt(out.Affected, 10)+" "+tePlural(int(out.Affected), "row", "rows")+" deleted.", false)
		c.Trigger("teRefresh", "")
	}
	c.W.WriteHeader(http.StatusNoContent)
}

// ---- role: user search ----

func (p *Panel) tablesUsers(c *Ctx) {
	s := c.teParse()
	var out struct {
		Users []dbadmin.UserHit `json:"users"`
	}
	if res := c.call(http.MethodGet, c.api("db/users?q="+url.QueryEscape(strings.TrimSpace(c.Q("uq")))), nil); res.OK() {
		_ = res.JSON(&out)
	}
	type hit struct{ Email, ID, Href string }
	var hits []hit
	for _, u := range out.Users {
		hits = append(hits, hit{u.Email, u.ID, s.WithRole("authenticated", u.ID)})
	}
	c.Frag("tables", "te-users", map[string]any{"Hits": hits, "Q": c.Q("uq")})
}

// ---- definition text and export ----

func (p *Panel) tablesDefinitionText(c *Ctx) {
	res := c.call(http.MethodGet, c.api("db/definition?schema="+url.QueryEscape(c.Q("schema"))+"&name="+url.QueryEscape(c.Q("table"))), nil)
	if !res.OK() {
		c.Text(http.StatusBadGateway, res.Message())
		return
	}
	c.Text(http.StatusOK, string(res.Body))
}

func (p *Panel) tablesExport(c *Ctx) {
	q := url.Values{"schema": {c.Q("schema")}, "table": {c.Q("table")}, "format": {c.Q("format")}}
	for _, k := range c.R.URL.Query()["key"] {
		q.Add("key", k)
	}
	r2 := c.R.Clone(c.R.Context())
	u, _ := url.Parse(c.api("db/export") + "?" + q.Encode())
	r2.URL, r2.Method, r2.RequestURI = u, http.MethodGet, ""
	admin.ServeLocal(c.W, r2)
}

func tePlural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
