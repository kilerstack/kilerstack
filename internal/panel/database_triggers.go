package panel

import (
	"net/http"
	"net/url"
	"strings"
)

type dbTrigRow struct {
	OID         int64    `json:"oid"`
	Name        string   `json:"name"`
	Table       string   `json:"table"`
	Schema      string   `json:"schema"`
	Function    string   `json:"function"`
	Events      []string `json:"events"`
	Timing      string   `json:"timing"`
	Orientation string   `json:"orientation"`
	Enabled     bool     `json:"enabled"`
	Definition  string   `json:"definition"`
}

type dbEvtTrigRow struct {
	OID      int64    `json:"oid"`
	Name     string   `json:"name"`
	Event    string   `json:"event"`
	Function string   `json:"function"`
	Enabled  bool     `json:"enabled"`
	Tags     []string `json:"tags"`
	Owner    string   `json:"owner"`
}

type dbTrigForm struct {
	Name, Table, Timing, Orientation, Function string
	Events                                     []string
	Edit                                       bool // the trigger exists: save replaces it
	Old                                        string
	Err                                        string
}

type dbTrigData struct {
	Ref, Schema string
	Schemas     []dbSchemaItem
	Tab         string // data or event
	Q, Tbl      string
	Items       []dbTrigRow
	Total       int
	Events      []dbEvtTrigRow
	EvtTotal    int
	Tables      []string // for the table filter and the form
	Functions   []string // trigger functions: schema.name
	Form        *dbTrigForm
	Open        bool // sheet is open
}

func (p *Panel) dbTriggersPage(c *Ctx) {
	v := c.dbView("Triggers", "Database Triggers", "triggers")
	d := &dbTrigData{Ref: c.Proj.Ref, Schema: c.dbSchema(), Tab: "data", Q: strings.TrimSpace(c.Q("q")), Tbl: c.Q("table")}
	if c.Q("tab") == "event" {
		d.Tab = "event"
	}
	if !c.SheetOnly() {
		d.Schemas = c.dbSchemas()
	}
	var out struct {
		Items  []dbTrigRow    `json:"items"`
		Events []dbEvtTrigRow `json:"events"`
	}
	if bn := c.get(c.api("db/catalog/triggers?schema="+url.QueryEscape(d.Schema)), &out); bn != nil {
		bn.Title = "Could not load the triggers."
		v.Banner = bn
	}
	d.Total, d.EvtTotal = len(out.Items), len(out.Events)
	seen := map[string]bool{}
	for _, r := range out.Items {
		if !seen[r.Table] {
			seen[r.Table] = true
			d.Tables = append(d.Tables, r.Table)
		}
		if d.Tbl != "" && r.Table != d.Tbl {
			continue
		}
		if !dbContainsFold(r.Name, d.Q) && !dbContainsFold(r.Table, d.Q) && !dbContainsFold(r.Function, d.Q) {
			continue
		}
		d.Items = append(d.Items, r)
	}
	for _, e := range out.Events {
		if dbContainsFold(e.Name, d.Q) || dbContainsFold(e.Function, d.Q) {
			d.Events = append(d.Events, e)
		}
	}
	if c.Q("new") != "" || c.Q("edit") != "" {
		d.Open = true
		p.dbFillTrigForm(c, d, out.Items)
	}
	v.Data = d
	c.Render("database_triggers", v)
}

// fillTrigForm prepares the sheet: table list, trigger functions and the form values.
func (p *Panel) dbFillTrigForm(c *Ctx, d *dbTrigData, existing []dbTrigRow) {
	tbls, _ := dbCatList[dbTableRow](c, "tables?schema="+url.QueryEscape(d.Schema))
	d.Tables = nil
	for _, t := range tbls {
		if t.Kind == "table" || t.Kind == "partitioned table" || t.Kind == "view" {
			d.Tables = append(d.Tables, t.Name)
		}
	}
	fns, _ := dbCatList[dbFnRow](c, "functions?schema=*")
	for _, f := range fns {
		if f.ReturnType == "trigger" {
			d.Functions = append(d.Functions, f.Schema+"."+f.Name)
		}
	}
	f := &dbTrigForm{Timing: "AFTER", Orientation: "ROW", Events: []string{"INSERT"}}
	if t := c.Q("table"); t != "" {
		f.Table = t
	}
	if e := c.Q("edit"); e != "" {
		for _, r := range existing {
			if r.Name+"@"+r.Table == e {
				f = &dbTrigForm{Name: r.Name, Table: r.Table, Timing: r.Timing, Orientation: r.Orientation, Function: r.Function, Events: r.Events, Edit: true, Old: r.Name}
			}
		}
	}
	d.Form = f
}

// dbTriggerSave creates a trigger, or replaces the one that is edited.
func (p *Panel) dbTriggerSave(c *Ctx) {
	schema := c.dbSchemaForm()
	f := &dbTrigForm{Name: c.F("name"), Table: c.F("table"), Timing: c.F("timing"), Orientation: c.F("orientation"), Function: c.F("function"),
		Events: c.dbFormList("events"), Old: c.F("old")}
	f.Edit = f.Old != ""
	fail := func(msg string) {
		d := &dbTrigData{Ref: c.Proj.Ref, Schema: schema, Form: f, Open: true}
		f.Err = msg
		p.dbFillTrigLists(c, d)
		c.FragStatus(http.StatusUnprocessableEntity, "#trg-form", "outerHTML", "database_triggers", "trg-form", d)
	}
	if f.Name == "" {
		fail("Enter a name.")
		return
	}
	if f.Table == "" {
		fail("Pick a table.")
		return
	}
	if f.Function == "" {
		fail("Pick the function to run.")
		return
	}
	if len(f.Events) == 0 {
		fail("Pick at least one event.")
		return
	}
	// An edit replaces the old trigger in the same request, so a failed create keeps it.
	body := map[string]any{"replace": f.Old, "schema": schema, "table": f.Table, "name": f.Name, "events": f.Events, "timing": f.Timing, "orientation": f.Orientation, "function": f.Function}
	if msg := c.dbCatCall(http.MethodPost, "triggers", body); msg != "" {
		fail(msg)
		return
	}
	c.dbDone("Trigger "+f.Name+" saved.", c.dbURL("triggers", "schema", schema))
}

func (p *Panel) dbFillTrigLists(c *Ctx, d *dbTrigData) {
	tbls, _ := dbCatList[dbTableRow](c, "tables?schema="+url.QueryEscape(d.Schema))
	for _, t := range tbls {
		if t.Kind == "table" || t.Kind == "partitioned table" || t.Kind == "view" {
			d.Tables = append(d.Tables, t.Name)
		}
	}
	fns, _ := dbCatList[dbFnRow](c, "functions?schema=*")
	for _, f := range fns {
		if f.ReturnType == "trigger" {
			d.Functions = append(d.Functions, f.Schema+"."+f.Name)
		}
	}
}

// dbSchemaForm reads the schema of a POST body.
func (c *Ctx) dbSchemaForm() string {
	s := c.F("schema")
	if s == "" || !dbIdentRe.MatchString(s) {
		return "public"
	}
	return s
}

// dbTriggerEnable flips ENABLE/DISABLE TRIGGER and answers the switch cell.
func (p *Panel) dbTriggerEnable(c *Ctx) {
	schema, table, name := c.dbSchemaForm(), c.F("table"), c.F("name")
	on := c.F("on") == "1"
	if msg := c.dbCatCall(http.MethodPut, "triggers/enable", map[string]any{"schema": schema, "table": table, "name": name, "enabled": on}); msg != "" {
		on = !on
		c.Toast(msg, true)
	}
	c.Frag("database_triggers", "trg-switch", map[string]any{"Ref": c.Proj.Ref, "Schema": schema, "Table": table, "Name": name, "On": on})
}

func (p *Panel) dbTriggerDeleteDialog(c *Ctx) {
	schema, table, name := c.dbSchema(), c.Q("table"), c.Q("name")
	c.dbConfirm("database_triggers", "trg-del", "Delete trigger "+name+"?", "This drops the trigger from "+schema+"."+table+". The function it called stays.",
		name, c.dbURL("triggers/delete"), "Delete trigger", map[string]string{"schema": schema, "table": table, "name": name}, "")
}

func (p *Panel) dbTriggerDelete(c *Ctx) {
	schema, table, name := c.dbSchemaForm(), c.F("table"), c.F("name")
	fields := map[string]string{"schema": schema, "table": table, "name": name}
	title, body := "Delete trigger "+name+"?", "This drops the trigger from "+schema+"."+table+". The function it called stays."
	if c.Raw("confirm") != name {
		c.dbConfirmErr("database_triggers", "trg-del", title, body, name, c.dbURL("triggers/delete"), "Delete trigger", fields, "The name does not match. Type "+name+" exactly.")
		return
	}
	if msg := c.dbCatCall(http.MethodDelete, "triggers?schema="+url.QueryEscape(schema)+"&table="+url.QueryEscape(table)+"&name="+url.QueryEscape(name), nil); msg != "" {
		c.dbConfirmErr("database_triggers", "trg-del", title, body, name, c.dbURL("triggers/delete"), "Delete trigger", fields, msg)
		return
	}
	c.dbDone("Trigger "+name+" deleted.", c.dbURL("triggers", "schema", schema))
}
