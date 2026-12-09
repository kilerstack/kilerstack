package panel

import (
	"net/http"
	"net/url"
	"strings"
)

type dbPubRow struct {
	OID       int64  `json:"oid"`
	Name      string `json:"name"`
	Insert    bool   `json:"insert"`
	Update    bool   `json:"update"`
	Delete    bool   `json:"delete"`
	Truncate  bool   `json:"truncate"`
	AllTables bool   `json:"all_tables"`
	Tables    int    `json:"tables"`
	Owner     string `json:"owner"`
}

type dbPubTable struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

type dbPubData struct {
	Ref, Schema string
	Schemas     []dbSchemaItem
	Items       []dbPubRow
	Pub         string // detail view
	PubRow      *dbPubRow
	Tables      []dbPubTable
	Q           string
	Count       int
}

func (p *Panel) dbPublicationsPage(c *Ctx) {
	v := c.dbView("Publications", "Database Publications", "publications")
	d := &dbPubData{Ref: c.Proj.Ref, Schema: c.dbSchema(), Q: strings.TrimSpace(c.Q("q"))}
	rows, bn := dbCatList[dbPubRow](c, "publications")
	v.Banner = bn
	d.Items = rows
	if name := c.Q("name"); name != "" {
		for i := range rows {
			if rows[i].Name == name {
				d.PubRow = &rows[i]
			}
		}
		if d.PubRow == nil {
			c.notFound("Publication "+name+" does not exist.", "projects/"+c.Proj.Ref+"/database/publications")
			return
		}
		d.Pub = name
		d.Schemas = c.dbSchemas()
		all, bn2 := dbCatList[dbPubTable](c, "publications/"+url.PathEscape(name)+"/tables?schema="+url.QueryEscape(d.Schema))
		if bn2 != nil {
			v.Banner = bn2
		}
		d.Count = len(all)
		for _, t := range all {
			if dbContainsFold(t.Name, d.Q) {
				d.Tables = append(d.Tables, t)
			}
		}
		v.Crumb = "Publication " + name
	}
	v.Data = d
	c.Render("database_publications", v)
}

// dbPubFlag flips one of insert/update/delete/truncate and answers the whole switch row.
func (p *Panel) dbPubFlag(c *Ctx) {
	name := c.F("name")
	rows, _ := dbCatList[dbPubRow](c, "publications")
	var cur *dbPubRow
	for i := range rows {
		if rows[i].Name == name {
			cur = &rows[i]
		}
	}
	if cur == nil {
		c.notFound("Publication "+name+" does not exist.", "projects/"+c.Proj.Ref+"/database/publications")
		return
	}
	on := c.F("on") == "1"
	switch c.F("flag") {
	case "insert":
		cur.Insert = on
	case "update":
		cur.Update = on
	case "delete":
		cur.Delete = on
	case "truncate":
		cur.Truncate = on
	}
	body := map[string]any{"insert": cur.Insert, "update": cur.Update, "delete": cur.Delete, "truncate": cur.Truncate}
	if msg := c.dbCatCall(http.MethodPut, "publications/"+url.PathEscape(name), body); msg != "" {
		c.Toast(msg, true)
		rows, _ = dbCatList[dbPubRow](c, "publications")
		for i := range rows {
			if rows[i].Name == name {
				cur = &rows[i]
			}
		}
	}
	c.Frag("database_publications", "pub-row", map[string]any{"Ref": c.Proj.Ref, "P": cur})
}

// dbPubTableToggle flips one table in a publication and answers the switch cell.
func (p *Panel) dbPubTableToggle(c *Ctx) {
	name, schema, table := c.F("name"), c.dbSchemaForm(), c.F("table")
	on := c.F("on") == "1"
	if msg := c.dbCatCall(http.MethodPut, "publications/"+url.PathEscape(name)+"/tables", map[string]any{"schema": schema, "table": table, "enabled": on}); msg != "" {
		on = !on
		c.Toast(msg, true)
	}
	c.Frag("database_publications", "pub-table-switch", map[string]any{"Ref": c.Proj.Ref, "Pub": name, "Schema": schema, "Name": table, "On": on})
}
