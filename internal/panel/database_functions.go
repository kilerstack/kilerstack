package panel

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type dbFnRow struct {
	OID        int64  `json:"oid"`
	Name       string `json:"name"`
	Schema     string `json:"schema"`
	Kind       string `json:"kind"`
	Args       string `json:"args"`
	ReturnType string `json:"return_type"`
	SecDef     bool   `json:"security_definer"`
	Language   string `json:"language"`
}

type dbFnDetail struct {
	OID        int64  `json:"oid"`
	Schema     string `json:"schema"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Args       string `json:"args"`
	ReturnType string `json:"return_type"`
	Definition string `json:"definition"`
	Language   string `json:"language"`
	SecDef     bool   `json:"security_definer"`
}

type dbFnData struct {
	Ref, Schema string
	Schemas     []dbSchemaItem
	System      bool
	Q, Ret, Sec string
	Items       []dbFnRow
	Total       int
	Returns     []string
	Edit        *dbFnDetail // sheet: the function that is edited, or the template of a new one
	New         bool
	Err         string
	SQL         string
}

const dbNewFunctionSQL = `create or replace function public.my_function()
returns void
language plpgsql
set search_path = ''
as $$
begin
  -- your code here
  null;
end;
$$;`

func (p *Panel) dbFunctionsPage(c *Ctx) {
	v := c.dbView("Functions", "Database Functions", "functions")
	d := &dbFnData{Ref: c.Proj.Ref, Schema: c.dbSchema(), Q: strings.TrimSpace(c.Q("q")), Ret: c.Q("ret"), Sec: c.Q("sec")}
	if !c.SheetOnly() {
		d.Schemas = c.dbSchemas()
		rows, bn := dbCatList[dbFnRow](c, "functions?schema="+url.QueryEscape(d.Schema))
		v.Banner = bn
		d.Total = len(rows)
		seen := map[string]bool{}
		for _, r := range rows {
			if r.Kind == "procedure" {
				r.ReturnType = "procedure"
			}
			if !seen[r.ReturnType] {
				seen[r.ReturnType] = true
				d.Returns = append(d.Returns, r.ReturnType)
			}
			if d.Ret != "" && r.ReturnType != d.Ret {
				continue
			}
			if d.Sec == "definer" && !r.SecDef || d.Sec == "invoker" && r.SecDef {
				continue
			}
			if !dbContainsFold(r.Name, d.Q) {
				continue
			}
			d.Items = append(d.Items, r)
		}
	}
	if edit := c.Q("edit"); edit != "" {
		d.Edit = p.dbLoadFn(c, edit, v)
		if d.Edit != nil {
			d.SQL = d.Edit.Definition
		}
	} else if c.Q("new") != "" {
		d.New = true
		d.SQL = dbNewFunctionSQL
		if from := c.Q("from"); from != "" {
			if f := p.dbLoadFn(c, from, v); f != nil {
				d.SQL = f.Definition
				d.Edit = nil
			}
		}
	}
	v.Data = d
	c.Render("database_functions", v)
}

func (p *Panel) dbLoadFn(c *Ctx, oid string, v *View) *dbFnDetail {
	if _, err := strconv.ParseInt(oid, 10, 64); err != nil {
		return nil
	}
	var f dbFnDetail
	if bn := c.get(c.api("db/catalog/function?oid="+oid), &f); bn != nil {
		bn.Title = "Could not load the function."
		v.Banner = bn
		return nil
	}
	return &f
}

// dbFunctionSave runs the CREATE OR REPLACE text from the sheet.
func (p *Panel) dbFunctionSave(c *Ctx) {
	sql := strings.TrimSpace(c.Raw("sql"))
	oid := c.F("oid")
	fail := func(msg string) {
		d := &dbFnData{Ref: c.Proj.Ref, Schema: c.F("schema"), SQL: sql, Err: msg, New: oid == ""}
		if oid != "" {
			d.Edit = &dbFnDetail{OID: dbAtoi64(oid), Name: c.F("name"), Schema: c.F("fschema"), Args: c.F("args"), ReturnType: c.F("ret")}
		}
		c.FragStatus(http.StatusUnprocessableEntity, "#fn-form", "outerHTML", "database_functions", "fn-form", d)
	}
	if sql == "" {
		fail("Write the function definition.")
		return
	}
	if msg := c.dbCatCall(http.MethodPost, "function", map[string]any{"sql": sql}); msg != "" {
		fail(msg)
		return
	}
	c.dbDone("Function saved.", c.dbURL("functions", "schema", c.F("schema")))
}

func dbAtoi64(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }

func (p *Panel) dbFunctionDeleteDialog(c *Ctx) {
	oid := c.Q("oid")
	f := p.dbLoadFn(c, oid, &View{})
	if f == nil {
		c.notFound("This function does not exist.", "projects/"+c.Proj.Ref+"/database/functions")
		return
	}
	c.dbConfirm("database_functions", "fn-del", "Delete "+f.Kind+" "+f.Schema+"."+f.Name+"?",
		"This drops "+f.Schema+"."+f.Name+"("+f.Args+"). Triggers or policies that use it make the drop fail. Nothing is dropped with CASCADE.",
		f.Name, c.dbURL("functions/delete"), "Delete "+f.Kind, map[string]string{"oid": oid, "schema": f.Schema}, "")
}

func (p *Panel) dbFunctionDelete(c *Ctx) {
	oid := c.F("oid")
	f := p.dbLoadFn(c, oid, &View{})
	if f == nil {
		c.notFound("This function does not exist.", "projects/"+c.Proj.Ref+"/database/functions")
		return
	}
	fields := map[string]string{"oid": oid, "schema": f.Schema}
	title, body := "Delete "+f.Kind+" "+f.Schema+"."+f.Name+"?", "This drops "+f.Schema+"."+f.Name+"("+f.Args+")."
	if c.Raw("confirm") != f.Name {
		c.dbConfirmErr("database_functions", "fn-del", title, body, f.Name, c.dbURL("functions/delete"), "Delete "+f.Kind, fields, "The name does not match. Type "+f.Name+" exactly.")
		return
	}
	if msg := c.dbCatCall(http.MethodDelete, "function?oid="+oid, nil); msg != "" {
		c.dbConfirmErr("database_functions", "fn-del", title, body, f.Name, c.dbURL("functions/delete"), "Delete "+f.Kind, fields, msg)
		return
	}
	c.dbDone("Function "+f.Name+" deleted.", c.dbURL("functions", "schema", f.Schema))
}
