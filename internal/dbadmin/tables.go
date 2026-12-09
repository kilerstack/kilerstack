package dbadmin

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

// systemSchemas hold objects that kilerstack or Supabase own. The panel shows
// them read-only.
var systemSchemas = map[string]bool{
	"auth": true, "storage": true, "extensions": true, "realtime": true, "vault": true,
	"graphql": true, "graphql_public": true, "net": true, "cron": true, "pgsodium": true,
	"pgsodium_masks": true, "supabase_functions": true, "supabase_migrations": true,
	"pgbouncer": true, "_realtime": true, "_analytics": true,
}

// Schema is one schema with its relation count.
type Schema struct {
	Name   string `json:"name"`
	System bool   `json:"system"`
	Tables int    `json:"tables"`
}

func (x *api) schemas(w http.ResponseWriter, r *http.Request, p *project.Project) {
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	rows, err := conn.Query(r.Context(), `
		select n.nspname, (select count(*) from pg_class c where c.relnamespace = n.oid and c.relkind in ('r','p','v','m','f'))
		from pg_namespace n
		where n.nspname not like 'pg\_%' and n.nspname <> 'information_schema'
		order by (n.nspname = 'public') desc, n.nspname`)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []Schema{}
	for rows.Next() {
		var s Schema
		if err := rows.Scan(&s.Name, &s.Tables); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.System = systemSchemas[s.Name]
		out = append(out, s)
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"schemas": out})
}

// TableRow is one line of the table list.
type TableRow struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"` // table, view, materialized view, foreign table
	RLS      bool   `json:"rls"`
	Policies int    `json:"policies"`
	EstRows  int64  `json:"est_rows"`
}

var kindNames = map[string]string{"r": "table", "p": "table", "v": "view", "m": "materialized view", "f": "foreign table"}

func (x *api) tables(w http.ResponseWriter, r *http.Request, p *project.Project) {
	schema := r.URL.Query().Get("schema")
	if schema == "" {
		schema = "public"
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	rows, err := conn.Query(r.Context(), `
		select c.relname, c.relkind::text, c.relrowsecurity,
		       (select count(*) from pg_policy po where po.polrelid = c.oid), c.reltuples::bigint
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and c.relkind in ('r','p','v','m','f')
		order by c.relname`, schema)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []TableRow{}
	for rows.Next() {
		var t TableRow
		var kind string
		if err := rows.Scan(&t.Name, &kind, &t.RLS, &t.Policies, &t.EstRows); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		t.Kind = kindNames[kind]
		out = append(out, t)
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"schema": schema, "system": systemSchemas[schema], "tables": out})
}

// ColumnInfo describes one table column.
type ColumnInfo struct {
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Nullable bool    `json:"nullable"`
	Default  *string `json:"default"`
	Identity string  `json:"identity,omitempty"`
	PK       bool    `json:"pk"`
}

// IndexInfo describes one index.
type IndexInfo struct {
	Name string `json:"name"`
	Def  string `json:"def"`
}

// PolicyInfo describes one RLS policy.
type PolicyInfo struct {
	Name       string   `json:"name"`
	Command    string   `json:"command"`
	Permissive bool     `json:"permissive"`
	Roles      []string `json:"roles"`
	Using      *string  `json:"using"`
	WithCheck  *string  `json:"with_check"`
}

// TableDetail is the reply of GET db/table.
type TableDetail struct {
	Schema   string       `json:"schema"`
	Name     string       `json:"name"`
	Kind     string       `json:"kind"`
	System   bool         `json:"system"`
	RLS      bool         `json:"rls"`
	Columns  []ColumnInfo `json:"columns"`
	Indexes  []IndexInfo  `json:"indexes"`
	Policies []PolicyInfo `json:"policies"`
	EstRows  int64        `json:"est_rows"`
	Rows     int64        `json:"rows"`  // exact count, or the estimate when Exact is false
	Exact    bool         `json:"exact"` // Rows is an exact count
	Comment  string       `json:"comment"`
}

// exactCountBelow: a table the planner thinks is smaller than this gets an exact count.
const exactCountBelow = 20000

func (x *api) table(w http.ResponseWriter, r *http.Request, p *project.Project) {
	schema, name := r.URL.Query().Get("schema"), r.URL.Query().Get("name")
	if schema == "" || name == "" {
		admin.WriteError(w, http.StatusBadRequest, "schema and name are required")
		return
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	d, status, err := loadTable(r.Context(), conn, schema, name, true)
	if err != nil {
		admin.WriteError(w, status, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, d)
}

func loadTable(ctx context.Context, conn *pgx.Conn, schema, name string, full bool) (*TableDetail, int, error) {
	d := &TableDetail{Schema: schema, Name: name, System: systemSchemas[schema],
		Columns: []ColumnInfo{}, Indexes: []IndexInfo{}, Policies: []PolicyInfo{}}
	var oid uint32
	var kind string
	err := conn.QueryRow(ctx, `
		select c.oid, c.relkind::text, c.relrowsecurity, c.reltuples::bigint, coalesce(obj_description(c.oid, 'pg_class'), '')
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and c.relname = $2 and c.relkind in ('r','p','v','m','f')`, schema, name).
		Scan(&oid, &kind, &d.RLS, &d.EstRows, &d.Comment)
	if err == pgx.ErrNoRows {
		return nil, http.StatusNotFound, fmt.Errorf("%s.%s does not exist", schema, name)
	}
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	d.Kind = kindNames[kind]
	rows, err := conn.Query(ctx, `
		select a.attname, format_type(a.atttypid, a.atttypmod), not a.attnotnull,
		       pg_get_expr(ad.adbin, ad.adrelid), a.attidentity::text,
		       exists (select 1 from pg_constraint pc where pc.conrelid = a.attrelid and pc.contype = 'p' and a.attnum = any(pc.conkey))
		from pg_attribute a left join pg_attrdef ad on ad.adrelid = a.attrelid and ad.adnum = a.attnum
		where a.attrelid = $1 and a.attnum > 0 and not a.attisdropped
		order by a.attnum`, oid)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	for rows.Next() {
		var c ColumnInfo
		var ident string
		if err := rows.Scan(&c.Name, &c.Type, &c.Nullable, &c.Default, &ident, &c.PK); err != nil {
			rows.Close()
			return nil, http.StatusInternalServerError, err
		}
		switch ident {
		case "a":
			c.Identity = "always"
		case "d":
			c.Identity = "by default"
		}
		d.Columns = append(d.Columns, c)
	}
	rows.Close()
	if !full {
		return d, 0, nil
	}
	irows, err := conn.Query(ctx, `select indexname, indexdef from pg_indexes where schemaname = $1 and tablename = $2 order by indexname`, schema, name)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	for irows.Next() {
		var i IndexInfo
		if err := irows.Scan(&i.Name, &i.Def); err != nil {
			irows.Close()
			return nil, http.StatusInternalServerError, err
		}
		d.Indexes = append(d.Indexes, i)
	}
	irows.Close()
	prows, err := conn.Query(ctx, `
		select polname,
		       case polcmd when 'r' then 'SELECT' when 'a' then 'INSERT' when 'w' then 'UPDATE' when 'd' then 'DELETE' else 'ALL' end,
		       polpermissive,
		       array(select case when r = 0 then 'public' else (select rolname from pg_roles where oid = r) end from unnest(polroles) r),
		       pg_get_expr(polqual, polrelid), pg_get_expr(polwithcheck, polrelid)
		from pg_policy where polrelid = $1 order by polname`, oid)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	for prows.Next() {
		var po PolicyInfo
		if err := prows.Scan(&po.Name, &po.Command, &po.Permissive, &po.Roles, &po.Using, &po.WithCheck); err != nil {
			prows.Close()
			return nil, http.StatusInternalServerError, err
		}
		d.Policies = append(d.Policies, po)
	}
	prows.Close()

	d.Rows = d.EstRows
	if kind != "f" && d.EstRows < exactCountBelow {
		var n int64
		if _, err := conn.Exec(ctx, "set statement_timeout = '5s'"); err == nil {
			if err := conn.QueryRow(ctx, "select count(*) from "+pg.QuoteIdent(schema)+"."+pg.QuoteIdent(name)).Scan(&n); err == nil {
				d.Rows, d.Exact = n, true
			}
		}
	}
	if d.Rows < 0 {
		d.Rows = 0
	}
	return d, 0, nil
}

// RowsPage is the reply of GET db/rows.
type RowsPage struct {
	Columns []ColumnInfo `json:"columns"`
	Rows    [][]*string  `json:"rows"`
	Page    int          `json:"page"`
	Size    int          `json:"size"`
	HasMore bool         `json:"has_more"`
	Sort    string       `json:"sort"`
	Dir     string       `json:"dir"`
	// Cut is true when a cell was shortened to fit the page.
	Cut bool `json:"cut"`
}

// DefaultPageSize is the number of table rows per page.
const DefaultPageSize = 50

func (x *api) rows(w http.ResponseWriter, r *http.Request, p *project.Project) {
	q := r.URL.Query()
	schema, name := q.Get("schema"), q.Get("table")
	if schema == "" || name == "" {
		admin.WriteError(w, http.StatusBadRequest, "schema and table are required")
		return
	}
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	size, _ := strconv.Atoi(q.Get("size"))
	if size < 1 || size > 200 {
		size = DefaultPageSize
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	d, status, err := loadTable(r.Context(), conn, schema, name, false)
	if err != nil {
		admin.WriteError(w, status, err.Error())
		return
	}
	out := &RowsPage{Columns: d.Columns, Rows: [][]*string{}, Page: page, Size: size, Dir: "asc"}
	if len(d.Columns) == 0 {
		admin.WriteJSON(w, http.StatusOK, out)
		return
	}
	sel := make([]string, len(d.Columns))
	var pk []string
	known := map[string]bool{}
	for i, c := range d.Columns {
		sel[i] = "left(" + pg.QuoteIdent(c.Name) + "::text, " + strconv.Itoa(maxCellChars+1) + ")"
		known[c.Name] = true
		if c.PK {
			pk = append(pk, pg.QuoteIdent(c.Name))
		}
	}
	order := ""
	if s := q.Get("sort"); s != "" && known[s] {
		out.Sort = s
		if q.Get("dir") == "desc" {
			out.Dir = "desc"
		}
		order = " order by " + pg.QuoteIdent(s) + " " + out.Dir + " nulls last"
		if len(pk) > 0 {
			order += ", " + strings.Join(pk, ", ")
		}
	} else if len(pk) > 0 {
		order = " order by " + strings.Join(pk, ", ")
	}
	sql := "select " + strings.Join(sel, ", ") + " from " + pg.QuoteIdent(schema) + "." + pg.QuoteIdent(name) + order +
		" limit " + strconv.Itoa(size+1) + " offset " + strconv.Itoa((page-1)*size)
	ctx := r.Context()
	if _, err := conn.Exec(ctx, "set statement_timeout = '15s'"); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if _, err := conn.Exec(ctx, "set default_transaction_read_only = on"); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	rows, err := conn.Query(ctx, sql, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		admin.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": toPGError(err).Message, "error": toPGError(err)})
		return
	}
	for rows.Next() {
		raw := rows.RawValues()
		row := make([]*string, len(raw))
		for i, v := range raw {
			if v != nil {
				s := string(v)
				if len(s) > maxCellChars {
					s, out.Cut = cutUTF8(s, maxCellChars), true
				}
				row[i] = &s
			}
		}
		out.Rows = append(out.Rows, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		admin.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": toPGError(err).Message, "error": toPGError(err)})
		return
	}
	if len(out.Rows) > size {
		out.Rows, out.HasMore = out.Rows[:size], true
	}
	admin.WriteJSON(w, http.StatusOK, out)
}

// ---- new table SQL ----

// NewColumn is one column of a table the panel creates.
type NewColumn struct {
	Name     string
	Type     string
	Default  string
	Nullable bool
	PK       bool
}

// NewTable is the form of "New table".
type NewTable struct {
	Schema  string
	Name    string
	Columns []NewColumn
	RLS     bool
}

var (
	identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)
	typeRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_ ]{0,40}(\([0-9, ]{1,20}\))?(\[\])?$`)
)

// BuildCreateTable returns the SQL for a new table, or the first field error as
// (field, message). The panel shows the SQL as a preview and runs it through
// the SQL editor route, so there is one way to run SQL.
func BuildCreateTable(t NewTable) (sql string, field string, err error) {
	if !identRe.MatchString(t.Schema) {
		return "", "schema", fmt.Errorf("Schema name is not valid.")
	}
	if !identRe.MatchString(t.Name) {
		return "", "name", fmt.Errorf("Use letters, digits and _ (start with a letter or _, max 63).")
	}
	if len(t.Columns) == 0 {
		return "", "columns", fmt.Errorf("Add at least one column.")
	}
	seen := map[string]bool{}
	var defs, pks []string
	for i, c := range t.Columns {
		f := "col" + strconv.Itoa(i)
		if !identRe.MatchString(c.Name) {
			return "", f, fmt.Errorf("Column %d: use letters, digits and _ for the name.", i+1)
		}
		if seen[c.Name] {
			return "", f, fmt.Errorf("Column %q is listed twice.", c.Name)
		}
		seen[c.Name] = true
		if !typeRe.MatchString(strings.TrimSpace(c.Type)) {
			return "", f, fmt.Errorf("Column %q: the type is not valid.", c.Name)
		}
		if strings.ContainsAny(c.Default, ";") || strings.Contains(c.Default, "--") {
			return "", f, fmt.Errorf("Column %q: the default must be one expression.", c.Name)
		}
		def := "  " + pg.QuoteIdent(c.Name) + " " + strings.TrimSpace(c.Type)
		if strings.TrimSpace(c.Default) != "" {
			def += " default " + strings.TrimSpace(c.Default)
		}
		if !c.Nullable || c.PK {
			def += " not null"
		}
		if c.PK {
			pks = append(pks, pg.QuoteIdent(c.Name))
		}
		defs = append(defs, def)
	}
	if len(pks) > 0 {
		defs = append(defs, "  primary key ("+strings.Join(pks, ", ")+")")
	}
	qn := pg.QuoteIdent(t.Schema) + "." + pg.QuoteIdent(t.Name)
	sql = "create table " + qn + " (\n" + strings.Join(defs, ",\n") + "\n);"
	if t.RLS {
		sql += "\nalter table " + qn + " enable row level security;"
	}
	return sql, "", nil
}
