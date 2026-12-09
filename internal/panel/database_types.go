package panel

import (
	"net/http"
	"net/url"
	"strings"
)

type dbTypeRow struct {
	OID     int64    `json:"oid"`
	Name    string   `json:"name"`
	Comment string   `json:"comment"`
	Values  []string `json:"values"`
}

type dbTypesData struct {
	Ref, Schema string
	Schemas     []dbSchemaItem
	System      bool
	Q           string
	Items       []dbTypeRow
	Total       int
	Open        bool
	Name, Desc  string
	ValuesText  string
	Err         string
}

func (p *Panel) dbTypesPage(c *Ctx) {
	v := c.dbView("Enumerated Types", "Enumerated Types", "types")
	d := &dbTypesData{Ref: c.Proj.Ref, Schema: c.dbSchema(), Q: strings.TrimSpace(c.Q("q")), Open: c.Q("new") != ""}
	if !c.SheetOnly() {
		d.Schemas = c.dbSchemas()
		rows, bn := dbCatList[dbTypeRow](c, "types?schema="+url.QueryEscape(d.Schema))
		v.Banner = bn
		d.Total = len(rows)
		for _, r := range rows {
			if dbContainsFold(r.Name, d.Q) || dbContainsFold(strings.Join(r.Values, " "), d.Q) {
				d.Items = append(d.Items, r)
			}
		}
	}
	v.Data = d
	c.Render("database_types", v)
}

func (p *Panel) dbTypeCreate(c *Ctx) {
	d := &dbTypesData{Ref: c.Proj.Ref, Schema: c.dbSchemaForm(), Open: true, Name: c.F("name"), Desc: c.F("description"), ValuesText: c.Raw("values")}
	var vals []string
	for _, l := range strings.Split(strings.ReplaceAll(d.ValuesText, "\r", ""), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			vals = append(vals, l)
		}
	}
	fail := func(msg string) {
		d.Err = msg
		c.FragStatus(http.StatusUnprocessableEntity, "#type-form", "outerHTML", "database_types", "type-form", d)
	}
	if d.Name == "" {
		fail("Enter a name.")
		return
	}
	if len(vals) == 0 {
		fail("Add at least one value.")
		return
	}
	body := map[string]any{"schema": d.Schema, "name": d.Name, "description": d.Desc, "values": vals}
	if msg := c.dbCatCall(http.MethodPost, "types", body); msg != "" {
		fail(msg)
		return
	}
	c.dbDone("Type "+d.Name+" created.", c.dbURL("types", "schema", d.Schema))
}
