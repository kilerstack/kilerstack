package panel

import (
	"net/http"
	"net/url"
	"strings"
)

type dbTableRow struct {
	OID       int64  `json:"oid"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	RLS       bool   `json:"rls"`
	Columns   int    `json:"columns"`
	EstRows   int64  `json:"est_rows"`
	SizeBytes int64  `json:"size_bytes"`
	Comment   string `json:"comment"`
	Realtime  bool   `json:"realtime"`
}

type dbColRow struct {
	Pos      int     `json:"pos"`
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Nullable bool    `json:"nullable"`
	Default  *string `json:"default"`
	Identity string  `json:"identity"`
	PK       bool    `json:"pk"`
	Unique   bool    `json:"unique"`
	Comment  string  `json:"comment"`
	FK       *string `json:"fk"`
}

type dbTablesData struct {
	Ref, Schema string
	Schemas     []dbSchemaItem
	System      bool
	Q, Kind, CQ string
	Items       []dbTableRow
	Total       int
	Table       string // set: the column view
	TableInfo   *dbTableRow
	Cols        []dbColRow
	ColsTotal   int
}

func (p *Panel) dbTablesPage(c *Ctx) {
	v := c.dbView("Tables", "Database Tables", "tables")
	d := &dbTablesData{Ref: c.Proj.Ref, Schema: c.dbSchema(), Q: strings.TrimSpace(c.Q("q")), Kind: c.Q("kind"), CQ: strings.TrimSpace(c.Q("cq"))}
	if !c.SheetOnly() {
		d.Schemas = c.dbSchemas()
	}
	rows, bn := dbCatList[dbTableRow](c, "tables?schema="+url.QueryEscape(d.Schema))
	v.Banner = bn
	d.Total = len(rows)
	for i := range rows {
		r := rows[i]
		if t := c.Q("table"); t != "" && r.Name == t {
			info := r
			d.TableInfo = &info
		}
		if d.Kind != "" && r.Kind != d.Kind && !(d.Kind == "table" && r.Kind == "partitioned table") {
			continue
		}
		if !dbContainsFold(r.Name, d.Q) && !dbContainsFold(r.Comment, d.Q) {
			continue
		}
		d.Items = append(d.Items, r)
	}
	if t := c.Q("table"); t != "" && d.TableInfo != nil {
		d.Table = t
		cols, bn2 := dbCatList[dbColRow](c, "columns?schema="+url.QueryEscape(d.Schema)+"&table="+url.QueryEscape(t))
		if bn2 != nil {
			v.Banner = bn2
		}
		d.ColsTotal = len(cols)
		for _, cr := range cols {
			if dbContainsFold(cr.Name, d.CQ) || dbContainsFold(cr.Type, d.CQ) {
				d.Cols = append(d.Cols, cr)
			}
		}
		v.Crumb = "Columns of " + t
	} else if t != "" {
		c.notFound("Table "+d.Schema+"."+t+" does not exist.", "projects/"+c.Proj.Ref+"/database/tables")
		return
	}
	v.Data = d
	c.Render("database_tables", v)
}

// dbTableRealtime flips the supabase_realtime publication for one table and answers the switch cell.
func (p *Panel) dbTableRealtime(c *Ctx) {
	schema, table := c.F("schema"), c.F("table")
	on := c.F("on") == "1"
	msg := ""
	if !dbIdentRe.MatchString(schema) || !dbIdentOK(table) {
		msg = "Bad table name."
	} else {
		msg = c.dbCatCall(http.MethodPut, "publications/supabase_realtime/tables", map[string]any{"schema": schema, "table": table, "enabled": on})
	}
	if msg != "" {
		on = !on
		c.Toast(msg, true)
	}
	c.Frag("database_tables", "rt-cell", map[string]any{"Ref": c.Proj.Ref, "Schema": schema, "Name": table, "On": on})
}

// ---- schema visualizer ----

type dbGraphData struct {
	Ref, Schema string
	Schemas     []dbSchemaItem
	G           *gvGraph
}

func (p *Panel) dbGraphPage(c *Ctx) {
	v := c.dbView("Schema Visualizer", "Schema Visualizer", "schemas")
	d := &dbGraphData{Ref: c.Proj.Ref, Schema: c.dbSchema(), Schemas: c.dbSchemas()}
	var out struct {
		Tables []gvTableIn `json:"tables"`
		FKs    []gvFKIn    `json:"fks"`
	}
	if bn := c.get(c.api("db/catalog/graph?schema="+url.QueryEscape(d.Schema)), &out); bn != nil {
		bn.Title = "Could not load the schema."
		v.Banner = bn
	} else {
		d.G = dbLayoutGraph(d.Schema, out.Tables, out.FKs)
	}
	v.Data = d
	c.Render("database_graph", v)
}
