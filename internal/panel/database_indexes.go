package panel

import (
	"net/http"
	"net/url"
	"strings"
)

type dbIndexRow struct {
	OID        int64    `json:"oid"`
	Name       string   `json:"name"`
	Table      string   `json:"table"`
	Schema     string   `json:"schema"`
	Definition string   `json:"definition"`
	Unique     bool     `json:"unique"`
	Primary    bool     `json:"primary"`
	Method     string   `json:"method"`
	Columns    []string `json:"columns"`
	SizeBytes  int64    `json:"size_bytes"`
	Scans      int64    `json:"scans"`
	Constraint bool     `json:"constraint_backed"`
}

type dbIndexData struct {
	Ref, Schema string
	Schemas     []dbSchemaItem
	Q           string
	Items       []dbIndexRow
	Total       int
	View        *dbIndexRow // sheet: definition
	New         bool
	Tables      []string
	Table       string
	TableCols   []string
	Picked      []string
	Method      string
	Unique      bool
	Name        string
	Err         string
}

func (p *Panel) dbIndexesPage(c *Ctx) {
	v := c.dbView("Indexes", "Database Indexes", "indexes")
	d := &dbIndexData{Ref: c.Proj.Ref, Schema: c.dbSchema(), Q: strings.TrimSpace(c.Q("q")), Method: "btree"}
	rows, bn := dbCatList[dbIndexRow](c, "indexes?schema="+url.QueryEscape(d.Schema))
	v.Banner = bn
	if !c.SheetOnly() {
		d.Schemas = c.dbSchemas()
	}
	d.Total = len(rows)
	for _, r := range rows {
		if n := c.Q("edit"); n != "" && r.Name == n {
			x := r
			d.View = &x
		}
		if dbContainsFold(r.Name, d.Q) || dbContainsFold(r.Table, d.Q) || dbContainsFold(strings.Join(r.Columns, " "), d.Q) {
			d.Items = append(d.Items, r)
		}
	}
	if c.Q("new") != "" {
		d.New = true
		p.dbIndexFormLists(c, d, c.Q("table"))
	}
	v.Data = d
	c.Render("database_indexes", v)
}

// dbIndexFormLists fills the table list and the columns of the chosen table.
func (p *Panel) dbIndexFormLists(c *Ctx, d *dbIndexData, table string) {
	tbls, _ := dbCatList[dbTableRow](c, "tables?schema="+url.QueryEscape(d.Schema))
	for _, t := range tbls {
		if t.Kind == "table" || t.Kind == "partitioned table" || t.Kind == "materialized view" {
			d.Tables = append(d.Tables, t.Name)
		}
	}
	d.Table = table
	if table != "" {
		cols, _ := dbCatList[dbColRow](c, "columns?schema="+url.QueryEscape(d.Schema)+"&table="+url.QueryEscape(table))
		for _, cr := range cols {
			d.TableCols = append(d.TableCols, cr.Name)
		}
	}
}

func (p *Panel) dbIndexCreate(c *Ctx) {
	d := &dbIndexData{Ref: c.Proj.Ref, Schema: c.dbSchemaForm(), New: true, Method: c.F("method"), Unique: c.F("unique") == "1", Name: c.F("name"), Picked: c.dbFormList("columns")}
	p.dbIndexFormLists(c, d, c.F("table"))
	fail := func(msg string) {
		d.Err = msg
		c.FragStatus(http.StatusUnprocessableEntity, "#idx-form", "outerHTML", "database_indexes", "idx-form", d)
	}
	if d.Table == "" {
		fail("Pick a table.")
		return
	}
	if len(d.Picked) == 0 {
		fail("Pick at least one column.")
		return
	}
	body := map[string]any{"schema": d.Schema, "table": d.Table, "columns": d.Picked, "method": d.Method, "unique": d.Unique, "name": d.Name}
	if msg := c.dbCatCall(http.MethodPost, "indexes", body); msg != "" {
		fail(msg)
		return
	}
	c.dbDone("Index created.", c.dbURL("indexes", "schema", d.Schema))
}

func (p *Panel) dbIndexDeleteDialog(c *Ctx) {
	schema, name := c.dbSchema(), c.Q("name")
	c.dbConfirm("database_indexes", "idx-del", "Delete index "+name+"?", "Queries that used this index can get slower. A primary key or unique constraint index cannot be dropped here.",
		name, c.dbURL("indexes/delete"), "Delete index", map[string]string{"schema": schema, "name": name}, "")
}

func (p *Panel) dbIndexDelete(c *Ctx) {
	schema, name := c.dbSchemaForm(), c.F("name")
	fields := map[string]string{"schema": schema, "name": name}
	title, body := "Delete index "+name+"?", "Queries that used this index can get slower. A primary key or unique constraint index cannot be dropped here."
	if c.Raw("confirm") != name {
		c.dbConfirmErr("database_indexes", "idx-del", title, body, name, c.dbURL("indexes/delete"), "Delete index", fields, "The name does not match. Type "+name+" exactly.")
		return
	}
	if msg := c.dbCatCall(http.MethodDelete, "indexes?schema="+url.QueryEscape(schema)+"&name="+url.QueryEscape(name), nil); msg != "" {
		c.dbConfirmErr("database_indexes", "idx-del", title, body, name, c.dbURL("indexes/delete"), "Delete index", fields, msg)
		return
	}
	c.dbDone("Index "+name+" deleted.", c.dbURL("indexes", "schema", schema))
}
