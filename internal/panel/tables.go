package panel

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

// teState is everything the URL says about the Table Editor: schema, open
// tabs, current table, view, page, sort, filters and the Role. A link or a
// form builds its URL from a state, so nothing lives anywhere else.
type teState struct {
	Ref, Schema, Table string
	Open               []string
	View               string // data, definition, policies
	Page, Size         int
	Sort               []dbadmin.SortSpec
	F                  []string // filters, "col.op.value"
	Role, UID          string
	Exact              bool
}

const teDefaultSize = 100

func (c *Ctx) teParse() *teState {
	q := c.R.URL.Query()
	s := &teState{Ref: c.Proj.Ref, Schema: q.Get("schema"), Table: q.Get("table"), View: q.Get("view"), Role: q.Get("role"), UID: q.Get("uid"), Exact: q.Get("exact") == "1"}
	if s.Schema == "" {
		s.Schema = "public"
	}
	if s.View != "definition" && s.View != "policies" {
		s.View = "data"
	}
	if s.Role != "anon" && s.Role != "authenticated" {
		s.Role = "postgres"
	}
	if s.Role != "authenticated" {
		s.UID = ""
	}
	s.Page, _ = strconv.Atoi(q.Get("page"))
	if s.Page < 1 {
		s.Page = 1
	}
	s.Size, _ = strconv.Atoi(q.Get("size"))
	okSize := false
	for _, n := range dbadmin.GridSizes {
		okSize = okSize || n == s.Size
	}
	if !okSize {
		s.Size = teDefaultSize
	}
	s.Sort = dbadmin.ParseSort(q.Get("sort"))
	s.F = q["f"]
	seen := map[string]bool{}
	for _, n := range strings.Split(q.Get("open"), ",") {
		if n = strings.TrimSpace(n); n != "" && !seen[n] && len(s.Open) < 12 {
			seen[n] = true
			s.Open = append(s.Open, n)
		}
	}
	if s.Table != "" && !seen[s.Table] {
		s.Open = append(s.Open, s.Table)
	}
	return s
}

func (s *teState) clone() *teState {
	n := *s
	n.Open = append([]string(nil), s.Open...)
	n.Sort = append([]dbadmin.SortSpec(nil), s.Sort...)
	n.F = append([]string(nil), s.F...)
	return &n
}

// Path is the page URL without a query.
func (s *teState) Path() string { return "/projects/" + pathEsc(s.Ref) + "/tables" }

func (s *teState) values() url.Values {
	v := url.Values{}
	if s.Schema != "public" {
		v.Set("schema", s.Schema)
	}
	if s.Table != "" {
		v.Set("table", s.Table)
	}
	if len(s.Open) > 0 {
		v.Set("open", strings.Join(s.Open, ","))
	}
	if s.View != "data" {
		v.Set("view", s.View)
	}
	if s.Page > 1 {
		v.Set("page", strconv.Itoa(s.Page))
	}
	if s.Size != teDefaultSize {
		v.Set("size", strconv.Itoa(s.Size))
	}
	if len(s.Sort) > 0 {
		v.Set("sort", dbadmin.FormatSort(s.Sort))
	}
	for _, f := range s.F {
		v.Add("f", f)
	}
	if s.Role != "postgres" {
		v.Set("role", s.Role)
		if s.UID != "" {
			v.Set("uid", s.UID)
		}
	}
	if s.Exact {
		v.Set("exact", "1")
	}
	return v
}

// URL is the canonical URL of this state.
func (s *teState) URL() string {
	if e := s.values().Encode(); e != "" {
		return s.Path() + "?" + e
	}
	return s.Path()
}

// Hidden lists the fields a GET form must carry to keep this state. skip names
// the keys the form sets itself.
func (s *teState) Hidden(skip ...string) []teHidden {
	skipSet := map[string]bool{}
	for _, k := range skip {
		skipSet[k] = true
	}
	v := s.values()
	var out []teHidden
	for _, k := range []string{"schema", "table", "open", "view", "page", "size", "sort", "f", "role", "uid", "exact"} {
		if skipSet[k] {
			continue
		}
		for _, x := range v[k] {
			out = append(out, teHidden{k, x})
		}
	}
	// The default Role and schema still must reach the server.
	return out
}

type teHidden struct{ Name, Value string }

// With returns the URL of this state with some query pairs replaced. An empty
// value removes the pair. Changing anything but page resets the page.
func (s *teState) With(kv ...string) string {
	v := s.values()
	reset := false
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i] != "page" {
			reset = true
		}
		if kv[i+1] == "" {
			v.Del(kv[i])
		} else {
			v.Set(kv[i], kv[i+1])
		}
	}
	if reset {
		v.Del("page")
	}
	if e := v.Encode(); e != "" {
		return s.Path() + "?" + e
	}
	return s.Path()
}

// Keep returns the URL of this state with some query pairs set and the page
// kept. Sheets use it (?new=row, ?edit=<key>).
func (s *teState) Keep(kv ...string) string {
	v := s.values()
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] == "" {
			v.Del(kv[i])
		} else {
			v.Set(kv[i], kv[i+1])
		}
	}
	if e := v.Encode(); e != "" {
		return s.Path() + "?" + e
	}
	return s.Path()
}

// NavWith is Nav plus some query pairs (for example edit=table).
func (s *teState) NavWith(table string, kv ...string) string {
	n := s.clone()
	n.Table, n.View, n.Page, n.Sort, n.F, n.Exact = table, "data", 1, nil, nil, false
	return n.Keep2(kv...)
}

// Keep2 is Keep on a copy that already carries the changes.
func (s *teState) Keep2(kv ...string) string { return s.Keep(kv...) }

// Nav is the URL of another table in the same schema. Sort, filters and page start over; tabs and Role stay.
func (s *teState) Nav(table string) string {
	n := s.clone()
	n.Table, n.View, n.Page, n.Sort, n.F, n.Exact = table, "data", 1, nil, nil, false
	return n.URL()
}

// CloseTab is the URL after closing a tab.
func (s *teState) CloseTab(name string) string {
	n := s.clone()
	var rest []string
	idx := 0
	for i, t := range s.Open {
		if t == name {
			idx = i
			continue
		}
		rest = append(rest, t)
	}
	n.Open = rest
	if s.Table == name {
		n.Table, n.View, n.Page, n.Sort, n.F, n.Exact = "", "data", 1, nil, nil, false
		if len(rest) > 0 {
			if idx >= len(rest) {
				idx = len(rest) - 1
			}
			n.Table = rest[idx]
		}
	}
	return n.URL()
}

// Home is the URL of the table list without an open table (the + tab).
func (s *teState) Home() string {
	n := s.clone()
	n.Table, n.View, n.Page, n.Sort, n.F, n.Exact = "", "data", 1, nil, nil, false
	return n.URL()
}

// WithoutF is the URL without filter number i.
func (s *teState) WithoutF(i int) string {
	n := s.clone()
	if i >= 0 && i < len(n.F) {
		n.F = append(n.F[:i], n.F[i+1:]...)
	}
	n.Page = 1
	return n.URL()
}

// ClearF is the URL without any filter.
func (s *teState) ClearF() string {
	n := s.clone()
	n.F, n.Page = nil, 1
	return n.URL()
}

// WithRole is the URL for another Role.
func (s *teState) WithRole(role, uid string) string {
	n := s.clone()
	n.Role, n.UID, n.Page = role, uid, 1
	return n.URL()
}

// SortDirOf says how the view sorts a column: asc, desc or "".
func (s *teState) SortDirOf(col string) string {
	for _, x := range s.Sort {
		if x.Col == col {
			return x.Dir
		}
	}
	return ""
}

// SortLink is the URL after a header menu "Sort ascending|descending" (it replaces the sort).
func (s *teState) SortLink(col, dir string) string {
	return s.With("sort", col+":"+dir)
}

// FilterLink adds one filter.
func (s *teState) FilterLink(col, op, val string) string {
	n := s.clone()
	n.F = append(n.F, dbadmin.FormatFilter(dbadmin.FilterSpec{Col: col, Op: op, Val: val}))
	n.Page = 1
	return n.URL()
}

// ---- page data ----

type teTab struct {
	Name, Href, Close string
	Active            bool
}

type teSortRow struct {
	N        int
	Col, Dir string
}

type teFilterView struct {
	Label  string
	Remove string
}

type teCol struct {
	dbadmin.ColumnMeta
	SortDir string
	SortN   int
}

type teCell struct {
	Null bool
	Text string
	Full string // the whole value when Text was cut
}

type teRowView struct {
	Key   string
	Cells []teCell
}

// Label names a row for a screen reader: its primary key values, for example "id 1".
func (r teRowView) Label() string {
	var m map[string]any
	if json.Unmarshal([]byte(r.Key), &m) != nil || len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+" "+cut(fmt.Sprint(m[k]), 40))
	}
	return strings.Join(parts, ", ")
}

type tablesData struct {
	S         *teState
	Schemas   []dbadmin.Schema
	Tables    []dbadmin.TableRow
	System    bool
	Meta      *dbadmin.TableMeta
	Grid      *dbadmin.GridResult
	Cols      []teCol
	Rows      []teRowView
	Filters   []teFilterView
	Sorts     []teSortRow
	Tabs      []teTab
	Banner    *Banner
	UserLabel string
	Def       []template.HTML
	DefText   string
	PageCount int
	Total     string
	CountNote string
	NextURL   string
	PrevURL   string
	Sizes     []int
	Sheet     *teSheet
	Created   bool
	Editable  bool
	SQLLink   string
	PolicySQL string
	Roles     []teRole
}

type teRole struct{ ID, Label, Sub, Icon string }

var teRoles = []teRole{
	{"postgres", "Postgres", "Superuser", "database"},
	{"anon", "Anonymous", "Not logged in", "user-x"},
	{"authenticated", "Authenticated", "Logged-in user", "user-check"},
}

// qident quotes schema.table for SQL shown to the user.
func qident(schema, name string) string {
	q := func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
	return q(schema) + "." + q(name)
}

var fqRe = regexp.MustCompile(`(?i)^\s*(?:"([^"]+)"|([A-Za-z_][\w.]*))\s*(>=|<=|<>|!=|~~\*|~~|=|>|<|\b(?:ilike|like|is|in|eq|neq|gte|gt|lte|lt)\b)\s*(.*?)\s*$`)

var fqOps = map[string]string{"=": "eq", "eq": "eq", "!=": "neq", "<>": "neq", "neq": "neq", ">": "gt", "gt": "gt", ">=": "gte", "gte": "gte",
	"<": "lt", "lt": "lt", "<=": "lte", "lte": "lte", "like": "like", "~~": "like", "ilike": "ilike", "~~*": "ilike", "is": "is", "in": "in"}

// parseFilterText turns what the user typed in the filter box into one
// "col.op.value" filter: "age > 30", "name ilike %bob%", "deleted_at is null".
// Text that is not a condition on a known column becomes a search in every column.
func parseFilterText(text string, cols []string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if m := fqRe.FindStringSubmatch(text); m != nil {
		name := m[1] + m[2]
		for _, c := range cols {
			if strings.EqualFold(c, name) {
				op := fqOps[strings.ToLower(m[3])]
				val := m[4]
				if len(val) >= 2 && (val[0] == '\'' && val[len(val)-1] == '\'' || val[0] == '"' && val[len(val)-1] == '"') {
					val = val[1 : len(val)-1]
				}
				if op == "is" {
					val = strings.ToLower(val)
				}
				return dbadmin.FormatFilter(dbadmin.FilterSpec{Col: c, Op: op, Val: val})
			}
		}
	}
	return "*.search." + text
}

// filterLabel shows a filter as the chip text.
func filterLabel(raw string, cols []string) string {
	f, ok := dbadmin.ParseFilter(raw, cols)
	if !ok {
		return raw
	}
	if f.Op == "search" {
		return "any column contains \"" + f.Val + "\""
	}
	sym := map[string]string{"eq": "=", "neq": "!=", "gt": ">", "gte": ">=", "lt": "<", "lte": "<=", "like": "like", "ilike": "ilike", "is": "is", "in": "in"}[f.Op]
	return f.Col + " " + sym + " " + f.Val
}

func (p *Panel) tablesPage(c *Ctx) {
	v := c.newView("Table Editor", "tables")
	v.Crumb, v.Section = "Table Editor", "tables"
	s := c.teParse()
	d := &tablesData{S: s, Sizes: dbadmin.GridSizes, Created: c.Q("created") == "1", Roles: teRoles}
	v.Data = d

	var sc struct {
		Schemas []dbadmin.Schema `json:"schemas"`
	}
	if bn := c.get(c.api("db/schemas"), &sc); bn != nil {
		bn.Title = "Could not load the schemas."
		bn.Retry, bn.Target = s.URL(), "#main"
		d.Banner = bn
		c.Render("tables", v)
		return
	}
	d.Schemas = sc.Schemas
	for _, x := range d.Schemas {
		if x.Name == s.Schema {
			d.System = x.System
		}
	}
	var tl struct {
		Tables []dbadmin.TableRow `json:"tables"`
	}
	if bn := c.get(c.api("db/tables?schema="+url.QueryEscape(s.Schema)), &tl); bn != nil {
		bn.Title = "Could not load the tables."
		d.Banner = bn
		c.Render("tables", v)
		return
	}
	d.Tables = tl.Tables
	known := map[string]bool{}
	for _, t := range d.Tables {
		known[t.Name] = true
	}
	// Tabs that point at a table that is gone drop out.
	var open []string
	for _, n := range s.Open {
		if known[n] {
			open = append(open, n)
		}
	}
	s.Open = open
	if s.Table != "" && !known[s.Table] {
		d.Banner = &Banner{Kind: "error", Title: "Table \"" + s.Table + "\" does not exist in schema \"" + s.Schema + "\".", Detail: "It may have been renamed or dropped."}
		s.Table, s.View = "", "data"
	}
	d.SQLLink = "/projects/" + pathEsc(s.Ref) + "/sql"
	if s.Table != "" {
		p.loadTableView(c, d)
	}
	d.Tabs = nil
	for _, n := range s.Open {
		d.Tabs = append(d.Tabs, teTab{Name: n, Href: s.Nav(n), Close: s.CloseTab(n), Active: n == s.Table})
	}
	d.Sheet = p.buildSheet(c, d)
	// A filter or sort the user typed in becomes part of the URL.
	_, typedF := c.R.URL.Query()["fq"]
	_, typedS := c.R.URL.Query()["sortc"]
	if c.HX() && c.R.Header.Get("HX-Boosted") != "true" && (typedF || typedS) {
		c.W.Header().Set("HX-Push-Url", s.URL())
	}
	c.Render("tables", v)
}

// loadTableView loads meta, merges typed filters and sort into the state, and loads the rows or the definition.
func (p *Panel) loadTableView(c *Ctx, d *tablesData) {
	s := d.S
	var m dbadmin.TableMeta
	res := c.call(http.MethodGet, c.api("db/tablemeta?schema="+url.QueryEscape(s.Schema)+"&name="+url.QueryEscape(s.Table)), nil)
	if !res.OK() {
		d.Banner = &Banner{Kind: "error", Title: "Could not load " + s.Schema + "." + s.Table + ".", Detail: res.Message(), Retry: s.URL(), Target: "#main"}
		return
	}
	_ = res.JSON(&m)
	d.Meta = &m
	d.Editable = m.Editable
	cols := make([]string, len(m.Columns))
	for i, col := range m.Columns {
		cols[i] = col.Name
	}
	// Merge what the toolbar forms sent.
	if fq := c.Q("fq"); fq != "" {
		if raw := parseFilterText(fq, cols); raw != "" {
			s.F = append(s.F, raw)
			s.Page = 1
		}
	}
	if sc := c.R.URL.Query()["sortc"]; len(sc) > 0 {
		sd := c.R.URL.Query()["sortd"]
		s.Sort = nil
		for i, col := range sc {
			if col == "" {
				continue
			}
			dir := "asc"
			if i < len(sd) && sd[i] == "desc" {
				dir = "desc"
			}
			s.Sort = append(s.Sort, dbadmin.SortSpec{Col: col, Dir: dir})
		}
		s.Sort = dbadmin.ParseSort(dbadmin.FormatSort(s.Sort))
		s.Page = 1
	}
	for _, raw := range s.F {
		d.Filters = append(d.Filters, teFilterView{Label: filterLabel(raw, cols), Remove: ""})
	}
	for i := range d.Filters {
		d.Filters[i].Remove = s.WithoutF(i)
	}
	d.PolicySQL = "create policy \"allow read\" on " + qident(s.Schema, s.Table) + "\n  for select to authenticated\n  using (true);"
	d.SQLLink = "/projects/" + pathEsc(s.Ref) + "/sql?sql=" + url.QueryEscape("select * from "+qident(s.Schema, s.Table)+" limit 100;")
	if c.SheetOnly() {
		return
	}
	switch s.View {
	case "policies":
		return
	case "definition":
		dr := c.call(http.MethodGet, c.api("db/definition?schema="+url.QueryEscape(s.Schema)+"&name="+url.QueryEscape(s.Table)), nil)
		if dr.OK() {
			d.DefText = string(dr.Body)
			d.Def = highlightSQL(d.DefText)
		} else {
			d.Banner = &Banner{Kind: "error", Title: "Could not build the definition.", Detail: dr.Message()}
		}
		return
	}
	p.loadGrid(c, d)
}
