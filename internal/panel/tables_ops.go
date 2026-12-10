package panel

import (
	"net/http"
	"strings"

	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

// teURLFor is the page URL of one table.
func teURLFor(ref, schema, table string) string {
	s := &teState{Ref: ref, Schema: schema, Table: table, View: "data", Page: 1, Size: teDefaultSize, Role: "postgres"}
	if table != "" {
		s.Open = []string{table}
	}
	return s.URL()
}

// teSafeClose is the URL a sheet goes back to. It must stay inside this project's panel; anything else
// (a forged hidden field) falls back to the table list.
func teSafeClose(raw, ref string) string {
	prefix := "/projects/" + pathEsc(ref) + "/"
	if strings.HasPrefix(raw, prefix) && !strings.ContainsAny(raw, "\r\n\\") {
		return urlClose(raw)
	}
	return prefix + "tables"
}

// runDDL runs one SQL script as postgres in ONE transaction (sql/exec). It returns the error text or "".
// A form can make several statements (rename and retype a column): when one fails, none stays, so the
// form can be sent again. The SQL comes from the structured forms of the Table Editor (identifiers are
// checked), not from typed text, so a table that supabase_admin owns (made by a migration) may be
// changed: elevate is on. The editor still refuses statements that reach the operating system.
func (p *Panel) runDDL(c *Ctx, sql string) string {
	res := c.call(http.MethodPost, c.api("sql/exec"), map[string]any{"sql": sql, "role": "postgres", "elevate": true})
	if !res.OK() {
		return res.Message()
	}
	var out dbadmin.ExecResult
	if err := res.JSON(&out); err != nil {
		return err.Error()
	}
	return ddlError(&out)
}

// ddlError is the first statement error of a result, or "".
func ddlError(out *dbadmin.ExecResult) string {
	for _, s := range out.Statements {
		if s.Error != nil {
			return s.Error.Message
		}
	}
	if !out.OK {
		return "The change was not saved."
	}
	return ""
}

// ---- RLS ----

func (p *Panel) rlsDialog(c *Ctx) {
	schema, table := c.Q("schema"), c.Q("table")
	c.Frag("tables", "rls-dialog", map[string]any{"Ref": c.Proj.Ref, "Schema": schema, "Table": table,
		"SQL": "alter table " + qident(schema, table) + " enable row level security;", "Err": ""})
}

func (p *Panel) rlsRun(c *Ctx) {
	schema, table := c.F("schema"), c.F("table")
	sql := "alter table " + qident(schema, table) + " enable row level security;"
	if msg := p.runDDL(c, sql); msg != "" {
		c.FragStatus(http.StatusUnprocessableEntity, "#rls-form", "outerHTML", "tables", "rls-form",
			map[string]any{"Ref": c.Proj.Ref, "Schema": schema, "Table": table, "SQL": sql, "Err": msg})
		return
	}
	c.Flash("RLS is on for " + schema + "." + table + ".")
	c.Redirect(teURLFor(c.Proj.Ref, schema, table) + "&view=policies")
}

// ---- add column ----

type teColForm struct {
	Ref, Schema, Table string
	Col                teNTCol
	Types              []teTypeOpt
	SQL, SQLNote, Err  string
	Errors             map[string]string
	Close              string
	// Edit mode: the sheet changes an existing column. Orig holds what it is now.
	Edit bool
	Orig dbadmin.ColumnEdit
}

// SheetTitle is the heading of the column sheet.
func (f *teColForm) SheetTitle() string {
	if f.Edit {
		return "Edit column " + f.Orig.Name
	}
	return "Add a column to " + f.Table
}

// ColLabel is the name of the column the sheet is about.
func (f *teColForm) ColLabel() string {
	if f.Edit {
		return f.Orig.Name
	}
	return f.Col.Name
}

// editColForm builds the Edit column sheet from the table metadata. It returns nil for an unknown column.
func (p *Panel) editColForm(c *Ctx, d *tablesData, name string) *teColForm {
	for _, m := range d.Meta.Columns {
		if m.Name != name {
			continue
		}
		def := ""
		if m.Default != nil {
			def = *m.Default
		}
		f := &teColForm{Ref: d.S.Ref, Schema: d.Meta.Schema, Table: d.Meta.Name, Edit: true, Errors: map[string]string{}, Close: urlClose(c.R.URL.RequestURI()),
			Orig: dbadmin.ColumnEdit{Name: m.Name, Type: m.Type, Default: def, Nullable: m.Nullable, Unique: m.Unique},
			Col:  teNTCol{Name: m.Name, Type: m.Type, Default: def, Null: m.Nullable, Unique: m.Unique}}
		f.Types = c.typeOptions()
		f.previewSQL()
		return f
	}
	return nil
}

func (p *Panel) newColForm(c *Ctx, d *tablesData) *teColForm {
	f := &teColForm{Ref: d.S.Ref, Schema: d.S.Schema, Table: d.S.Table, Col: teNTCol{Type: "text", Null: true}, Errors: map[string]string{}, Close: urlClose(c.R.URL.RequestURI())}
	f.Types = c.typeOptions()
	f.previewSQL()
	return f
}

func (f *teColForm) previewSQL() {
	if f.Edit {
		sql, _, err := dbadmin.BuildAlterColumnSQL(f.Schema, f.Table, f.Orig, dbadmin.ColumnEdit{Name: f.Col.Name, Type: f.Col.Type, Default: f.Col.Default, Nullable: f.Col.Null, Unique: f.Col.Unique})
		f.SQL, f.SQLNote = sql, ""
		if err != nil {
			f.SQL, f.SQLNote = "", err.Error()
		}
		return
	}
	sql, _, err := dbadmin.BuildAddColumnSQL(f.Schema, f.Table, dbadmin.ColumnSpec{Name: f.Col.Name, Type: f.Col.Type, Default: f.Col.Default, Nullable: f.Col.Null, Unique: f.Col.Unique, Array: f.Col.Array})
	f.SQL = sql
	if err != nil {
		f.SQL = ""
		f.SQLNote = err.Error()
		if f.Col.Name == "" {
			f.SQLNote = "Enter a column name to see the SQL."
		}
	}
}

func (p *Panel) parseColForm(c *Ctx) *teColForm {
	f := &teColForm{Ref: c.Proj.Ref, Schema: c.F("schema"), Table: c.F("table"), Errors: map[string]string{}, Close: teSafeClose(c.F("close"), c.Proj.Ref),
		Col: teNTCol{Name: c.F("name"), Type: c.F("type"), Default: c.F("def"), Null: c.Raw("null") != "", Unique: c.Raw("uq") != "", Array: c.Raw("arr") != ""}}
	if c.F("orig_name") != "" {
		f.Edit = true
		f.Orig = dbadmin.ColumnEdit{Name: c.F("orig_name"), Type: c.F("orig_type"), Default: c.F("orig_def"), Nullable: c.F("orig_null") == "1", Unique: c.F("orig_uq") == "1"}
	}
	return f
}

func (p *Panel) tablesColPreview(c *Ctx) {
	f := p.parseColForm(c)
	f.previewSQL()
	c.Frag("tables", "te-col-sql", f)
}

func (p *Panel) tablesColCreate(c *Ctx) {
	f := p.parseColForm(c)
	f.Types = c.typeOptions()
	f.previewSQL()
	if f.SQL == "" {
		f.Errors["name"] = f.SQLNote
		c.FragStatus(http.StatusUnprocessableEntity, "#te-col-form", "outerHTML", "tables", "te-col-form", f)
		return
	}
	if msg := p.runDDL(c, f.SQL); msg != "" {
		f.Err = msg
		c.FragStatus(http.StatusUnprocessableEntity, "#te-col-form", "outerHTML", "tables", "te-col-form", f)
		return
	}
	if f.Edit {
		c.Flash("Column " + f.Col.Name + " of " + f.Table + " changed.")
	} else {
		c.Flash("Column " + f.Col.Name + " added to " + f.Table + ".")
	}
	c.Redirect(teURLFor(c.Proj.Ref, f.Schema, f.Table))
}

// ---- delete column ----

func (p *Panel) tablesColDeleteDialog(c *Ctx) {
	schema, table, col := c.Q("schema"), c.Q("table"), c.Q("col")
	c.Frag("tables", "confirm-dialog", map[string]any{"ID": "te-coldel", "Title": "Delete column " + col + "?",
		"Body":    "This drops the column and the data in it from " + schema + "." + table + ". It cannot be undone.",
		"Confirm": col, "Action": "/projects/" + pathEsc(c.Proj.Ref) + "/tables/col-delete", "Button": "Delete column", "Danger": true,
		"Fields": map[string]string{"schema": schema, "table": table, "col": col}})
}

func (p *Panel) tablesColDelete(c *Ctx) {
	schema, table, col := c.F("schema"), c.F("table"), c.F("col")
	fail := func(msg string) {
		c.FragStatus(http.StatusUnprocessableEntity, "#te-coldel-form", "outerHTML", "tables", "confirm-form", map[string]any{"ID": "te-coldel",
			"Body": "This drops the column and the data in it from " + schema + "." + table + ". It cannot be undone.", "Confirm": col,
			"Action": "/projects/" + pathEsc(c.Proj.Ref) + "/tables/col-delete", "Button": "Delete column", "Danger": true,
			"Fields": map[string]string{"schema": schema, "table": table, "col": col}, "Err": msg})
	}
	if c.F("confirm") != col {
		fail("Type the column name to confirm.")
		return
	}
	if msg := p.runDDL(c, dbadmin.BuildDropColumnSQL(schema, table, col)); msg != "" {
		fail(msg)
		return
	}
	c.Flash("Column " + col + " deleted.")
	c.Redirect(teURLFor(c.Proj.Ref, schema, table))
}

// ---- edit table ----

type teEditForm struct {
	Ref, Schema, Table string
	Name, Comment      string
	RLS, Realtime      bool
	SQL, SQLNote, Err  string
	Close              string
}

func (p *Panel) editTableForm(c *Ctx, d *tablesData) *teEditForm {
	m := d.Meta
	f := &teEditForm{Ref: d.S.Ref, Schema: m.Schema, Table: m.Name, Name: m.Name, Comment: m.Comment, RLS: m.RLS, Realtime: m.Realtime, Close: urlClose(c.R.URL.RequestURI())}
	f.previewSQL(dbadmin.EditState{Name: m.Name, Comment: m.Comment, RLS: m.RLS, Realtime: m.Realtime})
	return f
}

func (f *teEditForm) previewSQL(cur dbadmin.EditState) {
	sql, _, err := dbadmin.BuildEditTableSQL(f.Schema, cur, dbadmin.EditState{Name: f.Name, Comment: f.Comment, RLS: f.RLS, Realtime: f.Realtime})
	f.SQL = sql
	if err != nil {
		f.SQL, f.SQLNote = "", err.Error()
	}
}

func (p *Panel) parseEditForm(c *Ctx) (*teEditForm, dbadmin.EditState, bool) {
	f := &teEditForm{Ref: c.Proj.Ref, Schema: c.F("schema"), Table: c.F("table"), Name: c.F("name"), Comment: c.F("comment"), RLS: c.Raw("rls") != "", Realtime: c.Raw("rt") != "", Close: teSafeClose(c.F("close"), c.Proj.Ref)}
	m, msg := c.loadMeta(f.Schema, f.Table)
	if m == nil {
		f.Err = msg
		return f, dbadmin.EditState{}, false
	}
	return f, dbadmin.EditState{Name: m.Name, Comment: m.Comment, RLS: m.RLS, Realtime: m.Realtime}, true
}

func (p *Panel) tablesEditPreview(c *Ctx) {
	f, cur, ok := p.parseEditForm(c)
	if ok {
		f.previewSQL(cur)
	}
	c.Frag("tables", "te-edit-sql", f)
}

func (p *Panel) tablesEditSave(c *Ctx) {
	f, cur, ok := p.parseEditForm(c)
	if !ok {
		c.FragStatus(http.StatusUnprocessableEntity, "#te-edit-form", "outerHTML", "tables", "te-edit-form", f)
		return
	}
	f.previewSQL(cur)
	if f.SQL == "" {
		f.Err = f.SQLNote
		c.FragStatus(http.StatusUnprocessableEntity, "#te-edit-form", "outerHTML", "tables", "te-edit-form", f)
		return
	}
	if msg := p.runDDL(c, f.SQL); msg != "" {
		f.Err = msg
		c.FragStatus(http.StatusUnprocessableEntity, "#te-edit-form", "outerHTML", "tables", "te-edit-form", f)
		return
	}
	c.Flash("Table " + f.Name + " updated.")
	c.Redirect(teURLFor(c.Proj.Ref, f.Schema, f.Name))
}

// ---- duplicate, delete, realtime ----

type teDup struct {
	Ref, Schema, Table, Name string
	Data                     bool
	SQL, Err                 string
	RLS                      bool
}

func (p *Panel) tablesDupDialog(c *Ctx) {
	d := &teDup{Ref: c.Proj.Ref, Schema: c.Q("schema"), Table: c.Q("table")}
	d.Name = d.Table + "_duplicate"
	d.preview()
	c.Frag("tables", "te-dup", d)
}

func (d *teDup) preview() {
	sql, _, err := dbadmin.BuildDuplicateSQL(d.Schema, d.Table, d.Name, d.Data, d.RLS)
	d.SQL = sql
	if err != nil {
		d.SQL = ""
		d.Err = err.Error()
	}
}

func (p *Panel) tablesDup(c *Ctx) {
	d := &teDup{Ref: c.Proj.Ref, Schema: c.F("schema"), Table: c.F("table"), Name: c.F("name"), Data: c.Raw("data") != ""}
	if m, _ := c.loadMeta(d.Schema, d.Table); m != nil {
		d.RLS = m.RLS
	}
	d.preview()
	if d.SQL == "" {
		c.FragStatus(http.StatusUnprocessableEntity, "#te-dup-form", "outerHTML", "tables", "te-dup-form", d)
		return
	}
	if msg := p.runDDL(c, d.SQL); msg != "" {
		d.SQL, d.Err = "", msg
		d.preview()
		d.Err = msg
		c.FragStatus(http.StatusUnprocessableEntity, "#te-dup-form", "outerHTML", "tables", "te-dup-form", d)
		return
	}
	c.Flash("Table " + d.Table + " duplicated as " + d.Name + ".")
	c.Redirect(teURLFor(c.Proj.Ref, d.Schema, d.Name))
}

type teDrop struct {
	Ref, Schema, Table, Kind, Err string
}

func (p *Panel) tablesDropDialog(c *Ctx) {
	d := &teDrop{Ref: c.Proj.Ref, Schema: c.Q("schema"), Table: c.Q("table"), Kind: c.Q("kind")}
	c.Frag("tables", "te-drop", d)
}

func (p *Panel) tablesDrop(c *Ctx) {
	d := &teDrop{Ref: c.Proj.Ref, Schema: c.F("schema"), Table: c.F("table"), Kind: c.F("kind")}
	if c.F("confirm") != d.Table {
		d.Err = "Type the table name to confirm."
		c.FragStatus(http.StatusUnprocessableEntity, "#te-drop-form", "outerHTML", "tables", "te-drop-form", d)
		return
	}
	if msg := p.runDDL(c, dbadmin.BuildDropTableSQL(d.Schema, d.Table, d.Kind, c.Raw("cascade") != "")); msg != "" {
		d.Err = msg
		c.FragStatus(http.StatusUnprocessableEntity, "#te-drop-form", "outerHTML", "tables", "te-drop-form", d)
		return
	}
	c.Flash("Table " + d.Table + " deleted.")
	c.Redirect(teURLFor(c.Proj.Ref, d.Schema, ""))
}

func (p *Panel) tablesRealtime(c *Ctx) {
	schema, table, on := c.F("schema"), c.F("table"), c.F("on") == "1"
	if msg := p.runDDL(c, dbadmin.BuildRealtimeSQL(schema, table, on)); msg != "" {
		c.Toast(msg, true)
		c.W.WriteHeader(http.StatusNoContent)
		return
	}
	if on {
		c.Toast("Realtime is on for "+table+".", false)
	} else {
		c.Toast("Realtime is off for "+table+".", false)
	}
	c.Trigger("teRefresh", "")
	c.W.WriteHeader(http.StatusNoContent)
}
