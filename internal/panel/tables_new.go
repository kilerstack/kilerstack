package panel

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

type teTypeOpt struct{ Name, Desc string }

var teTypeList = []teTypeOpt{
	{"int8", "signed eight-byte integer"}, {"int4", "signed four-byte integer"}, {"int2", "signed two-byte integer"},
	{"float4", "single precision floating-point number"}, {"float8", "double precision floating-point number"},
	{"numeric", "exact numeric of selectable precision"}, {"text", "variable-length character string"},
	{"varchar", "variable-length character string with a limit"}, {"uuid", "universally unique identifier"},
	{"bool", "logical boolean (true/false)"}, {"timestamptz", "date and time, including time zone"},
	{"timestamp", "date and time, no time zone"}, {"date", "calendar date"}, {"time", "time of day"},
	{"interval", "time span"}, {"json", "textual JSON data"}, {"jsonb", "binary JSON data, decomposed"},
	{"bytea", "variable-length binary string"}, {"vector(1536)", "pgvector embedding (needs the vector extension)"},
}

func (c *Ctx) typeOptions() []teTypeOpt {
	out := append([]teTypeOpt(nil), teTypeList...)
	var t struct {
		Types []dbadmin.TypeInfo `json:"types"`
	}
	if res := c.call(http.MethodGet, c.api("db/types"), nil); res.OK() {
		_ = res.JSON(&t)
	}
	for _, x := range t.Types {
		out = append(out, teTypeOpt{x.Name, "your " + x.Kind + " type"})
	}
	return out
}

type teNTCol struct {
	Name, Type, Default     string
	PK, Null, Unique, Array bool
	Err                     string
}

type teNTFK struct {
	Cols, RefCols                           []string
	RefSchema, RefTable, OnUpdate, OnDelete string
	Label                                   string
	Err                                     string
}

type teNT struct {
	Ref, Schema, Name, Comment string
	RLS, Realtime, DataAPI     bool
	Cols                       []teNTCol
	FKs                        []teNTFK
	Errors                     map[string]string
	SQL, SQLNote               string
	Schemas                    []string
	Types                      []teTypeOpt
	Err                        string
	ClearFK, Focus             bool
	Close                      string
}

func (p *Panel) newTableDefaults(c *Ctx, schema string) *teNT {
	f := &teNT{Ref: c.Proj.Ref, Schema: schema, RLS: true, DataAPI: true, Focus: true, Errors: map[string]string{}, Close: urlClose(c.R.URL.RequestURI()),
		Cols: []teNTCol{{Name: "id", Type: "uuid", Default: "gen_random_uuid()", PK: true}, {Name: "created_at", Type: "timestamptz", Default: "now()"}}}
	p.fillNT(c, f)
	return f
}

func (p *Panel) parseNT(c *Ctx) *teNT {
	f := &teNT{Ref: c.Proj.Ref, Schema: c.F("schema"), Name: c.F("name"), Comment: c.F("comment"), RLS: c.Raw("rls") != "", Realtime: c.Raw("rt") != "", DataAPI: c.Raw("api") != "",
		Errors: map[string]string{}, Close: teSafeClose(c.F("close"), c.Proj.Ref)}
	n, _ := strconv.Atoi(c.F("ncols"))
	for i := 0; i < n && i < 100; i++ {
		k := "c" + strconv.Itoa(i) + "_"
		f.Cols = append(f.Cols, teNTCol{Name: c.F(k + "name"), Type: c.F(k + "type"), Default: c.F(k + "def"),
			PK: c.Raw(k+"pk") != "", Null: c.Raw(k+"null") != "", Unique: c.Raw(k+"uq") != "", Array: c.Raw(k+"arr") != ""})
	}
	nf, _ := strconv.Atoi(c.F("nfk"))
	for i := 0; i < nf && i < 20; i++ {
		k := "fk" + strconv.Itoa(i) + "_"
		fk := teNTFK{Cols: splitList(c.F(k + "cols")), RefCols: splitList(c.F(k + "rc")), RefSchema: c.F(k + "rs"), RefTable: c.F(k + "rt"), OnUpdate: c.F(k + "upd"), OnDelete: c.F(k + "del")}
		fk.Label = fkLabel(fk)
		f.FKs = append(f.FKs, fk)
	}
	return f
}

func fkLabel(fk teNTFK) string {
	return strings.Join(fk.Cols, ", ") + " -> " + fk.RefSchema + "." + fk.RefTable + "(" + strings.Join(fk.RefCols, ", ") + ")"
}

func (f *teNT) spec() dbadmin.TableSpec {
	t := dbadmin.TableSpec{Schema: f.Schema, Name: f.Name, Comment: f.Comment, RLS: f.RLS, Realtime: f.Realtime, DataAPI: f.DataAPI}
	for _, col := range f.Cols {
		t.Columns = append(t.Columns, dbadmin.ColumnSpec{Name: col.Name, Type: col.Type, Default: col.Default, PK: col.PK, Nullable: col.Null, Unique: col.Unique, Array: col.Array})
	}
	for _, fk := range f.FKs {
		t.FKs = append(t.FKs, dbadmin.FKSpec{Cols: fk.Cols, RefSchema: fk.RefSchema, RefTable: fk.RefTable, RefCols: fk.RefCols, OnUpdate: fk.OnUpdate, OnDelete: fk.OnDelete})
	}
	return t
}

// fillNT adds the lists and the SQL preview.
func (p *Panel) fillNT(c *Ctx, f *teNT) {
	var sc struct {
		Schemas []dbadmin.Schema `json:"schemas"`
	}
	_ = c.get(c.api("db/schemas"), &sc)
	f.Schemas = nil
	for _, s := range sc.Schemas {
		if !s.System {
			f.Schemas = append(f.Schemas, s.Name)
		}
	}
	if len(f.Schemas) == 0 {
		f.Schemas = []string{"public"}
	}
	f.Types = c.typeOptions()
	f.previewSQL()
}

func (f *teNT) previewSQL() {
	sql, _, err := dbadmin.BuildTableSQL(f.spec())
	f.SQL = sql
	if err != nil {
		f.SQL = ""
		if f.Name == "" {
			f.SQLNote = "Enter a table name to see the SQL."
		} else {
			f.SQLNote = err.Error()
		}
	}
}

func (p *Panel) tablesNewPreview(c *Ctx) {
	f := p.parseNT(c)
	f.previewSQL()
	c.Frag("tables", "te-nt-sql", f)
}

// tablesNewOp changes the column or foreign key list and draws the form again.
func (p *Panel) tablesNewOp(c *Ctx) {
	f := p.parseNT(c)
	arg, _ := strconv.Atoi(c.F("arg"))
	switch c.F("op") {
	case "addcol":
		f.Cols = append(f.Cols, teNTCol{Type: "text", Null: true})
	case "delcol":
		if arg >= 0 && arg < len(f.Cols) {
			f.Cols = append(f.Cols[:arg], f.Cols[arg+1:]...)
		}
	case "delfk":
		if arg >= 0 && arg < len(f.FKs) {
			f.FKs = append(f.FKs[:arg], f.FKs[arg+1:]...)
		}
	case "fk-save":
		fp := p.parseFKPanel(c, f)
		if msg := fp.validate(); msg != "" {
			fp.Err = msg
			p.fillFKPanel(c, fp)
			c.FragStatus(http.StatusUnprocessableEntity, "#te-fk-slot", "innerHTML", "tables", "te-fk-panel", fp)
			return
		}
		fk := teNTFK{RefSchema: fp.Schema, RefTable: fp.Table, OnUpdate: fp.Upd, OnDelete: fp.Del}
		for _, r := range fp.Rows {
			fk.Cols, fk.RefCols = append(fk.Cols, r.L), append(fk.RefCols, r.R)
		}
		fk.Label = fkLabel(fk)
		f.FKs = append(f.FKs, fk)
		f.ClearFK = true
	}
	p.fillNT(c, f)
	c.W.Header().Set("HX-Retarget", "#te-nt-form")
	c.W.Header().Set("HX-Reswap", "outerHTML")
	c.Frag("tables", "te-nt-form", f)
}

func (p *Panel) tablesNewCreate(c *Ctx) {
	f := p.parseNT(c)
	p.fillNT(c, f)
	sql, field, err := dbadmin.BuildTableSQL(f.spec())
	if err != nil {
		f.Errors[field] = err.Error()
		c.FragStatus(http.StatusUnprocessableEntity, "#te-nt-form", "outerHTML", "tables", "te-nt-form", f)
		return
	}
	if msg := p.runDDL(c, sql); msg != "" {
		f.Errors["sql"] = msg
		c.FragStatus(http.StatusUnprocessableEntity, "#te-nt-form", "outerHTML", "tables", "te-nt-form", f)
		return
	}
	msg := "Table " + f.Name + " created."
	if f.RLS {
		msg += " RLS is on with no policies: apps get no rows until you add a policy."
	}
	c.Flash(msg)
	nav := &teState{Ref: c.Proj.Ref, Schema: f.Schema, Table: f.Name, View: "data", Open: []string{f.Name}, Size: teDefaultSize, Page: 1, Role: "postgres"}
	c.Redirect(nav.URL())
}

// ---- foreign key sub panel ----

type teFKRow struct{ L, R string }

type teFKPanel struct {
	Ref           string
	LocalCols     []string
	Schemas       []string
	Schema, Table string
	Tables        []string
	RefCols       []string
	Rows          []teFKRow
	Upd, Del      string
	Actions       []string
	Err           string
	Effect        map[string]string
}

var fkEffect = map[string]string{
	"no action":   "An update or delete that breaks the link raises an error at the end of the statement.",
	"restrict":    "An update or delete that breaks the link raises an error at once.",
	"cascade":     "The change flows to the rows that point here: they are updated or deleted too.",
	"set null":    "The linking column of the pointing rows becomes NULL.",
	"set default": "The linking column of the pointing rows gets its default value.",
}

func (p *Panel) parseFKPanel(c *Ctx, main *teNT) *teFKPanel {
	fp := &teFKPanel{Ref: c.Proj.Ref, Schema: c.F("fkn_schema"), Table: c.F("fkn_table"), Upd: c.F("fkn_upd"), Del: c.F("fkn_del"), Actions: dbadmin.FKActions, Effect: fkEffect}
	if fp.Schema == "" {
		fp.Schema = main.Schema
	}
	if fp.Upd == "" {
		fp.Upd = "no action"
	}
	if fp.Del == "" {
		fp.Del = "no action"
	}
	for _, col := range main.Cols {
		if col.Name != "" {
			fp.LocalCols = append(fp.LocalCols, col.Name)
		}
	}
	n, _ := strconv.Atoi(c.F("fkn_n"))
	for i := 0; i < n && i < 8; i++ {
		is := strconv.Itoa(i)
		fp.Rows = append(fp.Rows, teFKRow{c.F("fkn_l" + is), c.F("fkn_r" + is)})
	}
	switch c.F("fkop") {
	case "addrow":
		fp.Rows = append(fp.Rows, teFKRow{})
	case "delrow":
		if k, _ := strconv.Atoi(c.F("fkarg")); k >= 0 && k < len(fp.Rows) {
			fp.Rows = append(fp.Rows[:k], fp.Rows[k+1:]...)
		}
	}
	// A new schema or table starts the column mapping again.
	prevS, prevT := c.F("fkn_prevs"), c.F("fkn_prevt")
	if prevS != "" && fp.Schema != prevS {
		fp.Table = ""
	}
	if (prevS != "" && fp.Schema != prevS) || (prevT != "" && fp.Table != prevT) {
		for i := range fp.Rows {
			fp.Rows[i].R = ""
		}
	}
	if len(fp.Rows) == 0 {
		fp.Rows = []teFKRow{{}}
	}
	return fp
}

func (fp *teFKPanel) validate() string {
	if fp.Table == "" {
		return "Select a table to reference."
	}
	seen := map[string]bool{}
	for i, r := range fp.Rows {
		if r.L == "" || r.R == "" {
			return "Pick a column on both sides (row " + strconv.Itoa(i+1) + ")."
		}
		if seen[r.L] {
			return "Column " + r.L + " is used twice."
		}
		seen[r.L] = true
	}
	return ""
}

func (p *Panel) fillFKPanel(c *Ctx, fp *teFKPanel) {
	var sc struct {
		Schemas []dbadmin.Schema `json:"schemas"`
	}
	_ = c.get(c.api("db/schemas"), &sc)
	for _, s := range sc.Schemas {
		fp.Schemas = append(fp.Schemas, s.Name)
	}
	var tl struct {
		Tables []dbadmin.TableRow `json:"tables"`
	}
	_ = c.get(c.api("db/tables?schema="+url.QueryEscape(fp.Schema)), &tl)
	fp.Tables = nil
	for _, t := range tl.Tables {
		if t.Kind == "table" {
			fp.Tables = append(fp.Tables, t.Name)
		}
	}
	fp.RefCols = nil
	if fp.Table != "" {
		if m, _ := c.loadMeta(fp.Schema, fp.Table); m != nil {
			for _, col := range m.Columns {
				fp.RefCols = append(fp.RefCols, col.Name)
			}
			// A fresh pick suggests the primary key.
			if len(fp.Rows) == 1 && fp.Rows[0].R == "" && len(m.PKCols) == 1 {
				fp.Rows[0].R = m.PKCols[0]
			}
		}
	}
}

// tablesNewFK opens or redraws the foreign key panel.
func (p *Panel) tablesNewFK(c *Ctx) {
	main := p.parseNT(c)
	fp := p.parseFKPanel(c, main)
	p.fillFKPanel(c, fp)
	c.W.Header().Set("HX-Retarget", "#te-fk-slot")
	c.W.Header().Set("HX-Reswap", "innerHTML")
	c.Frag("tables", "te-fk-panel", fp)
}
