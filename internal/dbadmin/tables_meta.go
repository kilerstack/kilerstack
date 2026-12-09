package dbadmin

// Table Editor admin API, part 1: table metadata, definition text, user search.
//
//	GET /api/admin/projects/{ref}/db/tablemeta ?schema=&name=
//	GET /api/admin/projects/{ref}/db/definition ?schema=&name=   (text/plain)
//	GET /api/admin/projects/{ref}/db/users      ?q=

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

// registerProject wires one project-scoped route (same wrapper as dbadmin.go).
func registerProject(pattern string, f func(*api, http.ResponseWriter, *http.Request, *project.Project)) {
	admin.Register(pattern, func(a *app.App) http.Handler {
		x := shared(a)
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			p, err := a.Manager.Get(req.Context(), req.PathValue("ref"))
			if err != nil {
				admin.WriteError(w, http.StatusNotFound, "project not found")
				return
			}
			if p.Status == project.StatusCreating {
				admin.WriteError(w, http.StatusConflict, "project is still being created")
				return
			}
			f(x, w, req, p)
		})
	})
}

func init() {
	const b = "/api/admin/projects/{ref}"
	registerProject("GET "+b+"/db/tablemeta", (*api).tableMeta)
	registerProject("GET "+b+"/db/definition", (*api).tableDefinition)
	registerProject("GET "+b+"/db/users", (*api).userSearch)
	registerProject("GET "+b+"/db/grid", (*api).grid)
	registerProject("POST "+b+"/db/row", (*api).rowWrite)
	registerProject("GET "+b+"/db/export", (*api).export)
	registerProject("GET "+b+"/db/types", (*api).customTypes)
}

// FKRef is the target of a single-column foreign key.
type FKRef struct {
	Schema string `json:"schema"`
	Table  string `json:"table"`
	Column string `json:"column"`
}

// ColumnMeta is one column with everything the grid and the row panel need.
type ColumnMeta struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"` // format_type, for example "character varying(255)"
	Base      string   `json:"base"` // text number bool uuid datetime interval json bytea enum array other
	Nullable  bool     `json:"nullable"`
	Default   *string  `json:"default"`
	Identity  string   `json:"identity,omitempty"`
	Generated bool     `json:"generated,omitempty"`
	PK        bool     `json:"pk"`
	Unique    bool     `json:"unique"`
	Array     bool     `json:"array"`
	Enum      []string `json:"enum,omitempty"`
	FK        *FKRef   `json:"fk,omitempty"`
	Comment   string   `json:"comment,omitempty"`
}

// FKInfo is one foreign key constraint.
type FKInfo struct {
	Name      string   `json:"name"`
	Cols      []string `json:"cols"`
	RefSchema string   `json:"ref_schema"`
	RefTable  string   `json:"ref_table"`
	RefCols   []string `json:"ref_cols"`
	OnUpdate  string   `json:"on_update"`
	OnDelete  string   `json:"on_delete"`
}

// TableMeta is the reply of GET db/tablemeta.
type TableMeta struct {
	Schema   string       `json:"schema"`
	Name     string       `json:"name"`
	Kind     string       `json:"kind"`
	System   bool         `json:"system"`
	Editable bool         `json:"editable"` // a plain table in a non-system schema
	RLS      bool         `json:"rls"`
	Realtime bool         `json:"realtime"`
	DataAPI  bool         `json:"data_api"`
	Comment  string       `json:"comment"`
	Columns  []ColumnMeta `json:"columns"`
	PKCols   []string     `json:"pk_cols"`
	FKs      []FKInfo     `json:"fks"`
	Indexes  []IndexInfo  `json:"indexes"`
	Policies []PolicyInfo `json:"policies"`
	EstRows  int64        `json:"est_rows"`
	oid      uint32
	kindCh   string
	cons     []conInfo
	viewDef  string
}

type conInfo struct{ name, typ, def string }

var fkActions = map[string]string{"a": "no action", "r": "restrict", "c": "cascade", "n": "set null", "d": "set default"}

func baseOf(typname, typtype, typcat string) string {
	switch {
	case typcat == "A":
		return "array"
	case typtype == "e":
		return "enum"
	}
	switch typname {
	case "json", "jsonb":
		return "json"
	case "uuid":
		return "uuid"
	case "bytea":
		return "bytea"
	}
	switch typcat {
	case "B":
		return "bool"
	case "N":
		return "number"
	case "S":
		return "text"
	case "D":
		return "datetime"
	case "T":
		return "interval"
	}
	return "other"
}

func loadMeta(ctx context.Context, conn *pgx.Conn, schema, name string) (*TableMeta, int, error) {
	m := &TableMeta{Schema: schema, Name: name, System: systemSchemas[schema],
		Columns: []ColumnMeta{}, PKCols: []string{}, FKs: []FKInfo{}, Indexes: []IndexInfo{}, Policies: []PolicyInfo{}}
	err := conn.QueryRow(ctx, `
		select c.oid, c.relkind::text, c.relrowsecurity, c.reltuples::bigint, coalesce(obj_description(c.oid, 'pg_class'), ''),
		       exists (select 1 from pg_publication_tables pt where pt.pubname = 'supabase_realtime' and pt.schemaname = n.nspname and pt.tablename = c.relname),
		       has_table_privilege('anon', c.oid, 'select')
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and c.relname = $2 and c.relkind in ('r','p','v','m','f')`, schema, name).
		Scan(&m.oid, &m.kindCh, &m.RLS, &m.EstRows, &m.Comment, &m.Realtime, &m.DataAPI)
	if err == pgx.ErrNoRows {
		return nil, http.StatusNotFound, fmt.Errorf("%s.%s does not exist", schema, name)
	}
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	m.Kind = kindNames[m.kindCh]
	m.Editable = (m.kindCh == "r" || m.kindCh == "p") && !m.System
	if m.Kind == "view" || m.Kind == "materialized view" {
		_ = conn.QueryRow(ctx, `select pg_get_viewdef($1::oid, true)`, m.oid).Scan(&m.viewDef)
	}
	rows, err := conn.Query(ctx, `
		select a.attname, format_type(a.atttypid, a.atttypmod), t.typname, t.typtype::text, t.typcategory::text,
		       not a.attnotnull, pg_get_expr(ad.adbin, ad.adrelid), a.attidentity::text, a.attgenerated::text,
		       coalesce(col_description(a.attrelid, a.attnum), ''),
		       case when t.typcategory = 'A' then t.typelem else t.oid end
		from pg_attribute a join pg_type t on t.oid = a.atttypid
		left join pg_attrdef ad on ad.adrelid = a.attrelid and ad.adnum = a.attnum
		where a.attrelid = $1 and a.attnum > 0 and not a.attisdropped
		order by a.attnum`, m.oid)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	enumOID := map[string]uint32{}
	for rows.Next() {
		var c ColumnMeta
		var typname, typtype, typcat, ident, gen string
		var elem uint32
		if err := rows.Scan(&c.Name, &c.Type, &typname, &typtype, &typcat, &c.Nullable, &c.Default, &ident, &gen, &c.Comment, &elem); err != nil {
			rows.Close()
			return nil, http.StatusInternalServerError, err
		}
		c.Base = baseOf(typname, typtype, typcat)
		c.Array = typcat == "A"
		switch ident {
		case "a":
			c.Identity = "always"
		case "d":
			c.Identity = "by default"
		}
		c.Generated = gen != ""
		m.Columns = append(m.Columns, c)
		if typtype == "e" || (typcat == "A" && elem != 0) {
			enumOID[c.Name] = elem
		}
	}
	rows.Close()
	for i := range m.Columns {
		oid, ok := enumOID[m.Columns[i].Name]
		if !ok {
			continue
		}
		er, err := conn.Query(ctx, `select enumlabel from pg_enum where enumtypid = $1 order by enumsortorder`, oid)
		if err != nil {
			continue
		}
		for er.Next() {
			var l string
			if er.Scan(&l) == nil {
				m.Columns[i].Enum = append(m.Columns[i].Enum, l)
			}
		}
		er.Close()
		if len(m.Columns[i].Enum) > 0 && m.Columns[i].Base == "other" {
			m.Columns[i].Base = "enum"
		}
	}
	idx := map[string]int{}
	for i, c := range m.Columns {
		idx[c.Name] = i
	}
	crows, err := conn.Query(ctx, `
		select c.conname, c.contype::text,
		       array(select a.attname::text from unnest(c.conkey) with ordinality k(n, o) join pg_attribute a on a.attrelid = c.conrelid and a.attnum = k.n order by k.o),
		       coalesce(fn.nspname::text, ''), coalesce(fc.relname::text, ''),
		       array(select a.attname::text from unnest(c.confkey) with ordinality k(n, o) join pg_attribute a on a.attrelid = c.confrelid and a.attnum = k.n order by k.o),
		       c.confupdtype::text, c.confdeltype::text, pg_get_constraintdef(c.oid, true)
		from pg_constraint c
		left join pg_class fc on fc.oid = c.confrelid left join pg_namespace fn on fn.oid = fc.relnamespace
		where c.conrelid = $1 and c.contype in ('p','u','f','c','x')
		order by case c.contype when 'p' then 0 when 'u' then 1 when 'f' then 2 else 3 end, c.conname`, m.oid)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	for crows.Next() {
		var name, typ, rs, rt, upd, del, def string
		var cols, rcols []string
		if err := crows.Scan(&name, &typ, &cols, &rs, &rt, &rcols, &upd, &del, &def); err != nil {
			crows.Close()
			return nil, http.StatusInternalServerError, err
		}
		m.cons = append(m.cons, conInfo{name, typ, def})
		switch typ {
		case "p":
			m.PKCols = cols
			for _, cn := range cols {
				if i, ok := idx[cn]; ok {
					m.Columns[i].PK = true
				}
			}
		case "u":
			if len(cols) == 1 {
				if i, ok := idx[cols[0]]; ok {
					m.Columns[i].Unique = true
				}
			}
		case "f":
			m.FKs = append(m.FKs, FKInfo{Name: name, Cols: cols, RefSchema: rs, RefTable: rt, RefCols: rcols,
				OnUpdate: fkActions[upd], OnDelete: fkActions[del]})
			if len(cols) == 1 && len(rcols) == 1 {
				if i, ok := idx[cols[0]]; ok {
					m.Columns[i].FK = &FKRef{Schema: rs, Table: rt, Column: rcols[0]}
				}
			}
		}
	}
	crows.Close()
	// A partitioned table has no ctid: it can be edited only through a primary key.
	if m.kindCh == "p" && len(m.PKCols) == 0 {
		m.Editable = false
	}
	irows, err := conn.Query(ctx, `select indexname, indexdef from pg_indexes where schemaname = $1 and tablename = $2 order by indexname`, schema, name)
	if err == nil {
		for irows.Next() {
			var i IndexInfo
			if irows.Scan(&i.Name, &i.Def) == nil {
				m.Indexes = append(m.Indexes, i)
			}
		}
		irows.Close()
	}
	prows, err := conn.Query(ctx, `
		select polname,
		       case polcmd when 'r' then 'SELECT' when 'a' then 'INSERT' when 'w' then 'UPDATE' when 'd' then 'DELETE' else 'ALL' end,
		       polpermissive,
		       array(select case when r = 0 then 'public' else (select rolname::text from pg_roles where oid = r) end from unnest(polroles) r),
		       pg_get_expr(polqual, polrelid), pg_get_expr(polwithcheck, polrelid)
		from pg_policy where polrelid = $1 order by polname`, m.oid)
	if err == nil {
		for prows.Next() {
			var po PolicyInfo
			if prows.Scan(&po.Name, &po.Command, &po.Permissive, &po.Roles, &po.Using, &po.WithCheck) == nil {
				m.Policies = append(m.Policies, po)
			}
		}
		prows.Close()
	}
	return m, 0, nil
}

func (x *api) tableMeta(w http.ResponseWriter, r *http.Request, p *project.Project) {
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
	m, status, err := loadMeta(r.Context(), conn, schema, name)
	if err != nil {
		admin.WriteError(w, status, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, m)
}

// ---- definition text ----

// Definition builds the SQL that recreates the table: columns, constraints,
// indexes, RLS, policies and comments.
func (m *TableMeta) Definition() string {
	q := pg.QuoteIdent(m.Schema) + "." + pg.QuoteIdent(m.Name)
	var b strings.Builder
	if m.Kind == "view" || m.Kind == "materialized view" {
		kw := "create view "
		if m.Kind == "materialized view" {
			kw = "create materialized view "
		}
		b.WriteString(kw + q + " as\n" + strings.TrimRight(m.viewDef, "\n") + ";\n")
	} else {
		kw := "create table "
		if m.Kind == "foreign table" {
			kw = "create foreign table "
		}
		b.WriteString(kw + q + " (\n")
		var lines []string
		for _, c := range m.Columns {
			l := "  " + pg.QuoteIdent(c.Name) + " " + c.Type
			switch {
			case c.Identity != "":
				l += " generated " + c.Identity + " as identity"
			case c.Generated && c.Default != nil:
				l += " generated always as (" + *c.Default + ") stored"
			case c.Default != nil:
				l += " default " + *c.Default
			}
			if !c.Nullable {
				l += " not null"
			}
			lines = append(lines, l)
		}
		for _, k := range m.cons {
			lines = append(lines, "  constraint "+pg.QuoteIdent(k.name)+" "+strings.ReplaceAll(k.def, "\n", " "))
		}
		b.WriteString(strings.Join(lines, ",\n") + "\n);\n")
	}
	conNames := map[string]bool{}
	for _, k := range m.cons {
		conNames[k.name] = true
	}
	for _, i := range m.Indexes {
		if !conNames[i.Name] {
			b.WriteString("\n" + i.Def + ";")
		}
	}
	if len(m.Indexes) > len(conNames) {
		b.WriteString("\n")
	}
	if m.RLS {
		b.WriteString("\nalter table " + q + " enable row level security;\n")
	}
	for _, po := range m.Policies {
		b.WriteString("\ncreate policy " + pg.QuoteIdent(po.Name) + " on " + q)
		if !po.Permissive {
			b.WriteString("\n  as restrictive")
		}
		b.WriteString("\n  for " + strings.ToLower(po.Command) + "\n  to " + strings.Join(po.Roles, ", "))
		if po.Using != nil {
			b.WriteString("\n  using (" + *po.Using + ")")
		}
		if po.WithCheck != nil {
			b.WriteString("\n  with check (" + *po.WithCheck + ")")
		}
		b.WriteString(";\n")
	}
	if m.Comment != "" {
		b.WriteString("\ncomment on table " + q + " is " + pg.QuoteLiteral(m.Comment) + ";\n")
	}
	if m.Realtime {
		b.WriteString("\nalter publication supabase_realtime add table " + q + ";\n")
	}
	return strings.TrimLeft(b.String(), "\n")
}

func (x *api) tableDefinition(w http.ResponseWriter, r *http.Request, p *project.Project) {
	schema, name := r.URL.Query().Get("schema"), r.URL.Query().Get("name")
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	m, status, err := loadMeta(r.Context(), conn, schema, name)
	if err != nil {
		admin.WriteError(w, status, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(m.Definition()))
}

// ---- user search (Role = authenticated) ----

// UserHit is one auth user in the role picker.
type UserHit struct {
	ID    string `json:"id"`
	Email string `json:"email"`
}

func (x *api) userSearch(w http.ResponseWriter, r *http.Request, p *project.Project) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
	rows, err := conn.Query(r.Context(), `
		select id::text, coalesce(email, '') from auth.users
		where $1 = '' or email ilike $2 or id::text ilike $2
		order by created_at desc limit 8`, q, like)
	out := []UserHit{}
	if err != nil {
		// auth schema missing: no users to offer
		admin.WriteJSON(w, http.StatusOK, map[string]any{"users": out})
		return
	}
	defer rows.Close()
	for rows.Next() {
		var u UserHit
		if rows.Scan(&u.ID, &u.Email) == nil {
			out = append(out, u)
		}
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"users": out})
}

// ---- custom types (for the type picker) ----

// TypeInfo is a user-defined type that a column can use.
type TypeInfo struct {
	Name string `json:"name"` // qualified and quoted when needed
	Kind string `json:"kind"` // enum, domain, composite
}

func (x *api) customTypes(w http.ResponseWriter, r *http.Request, p *project.Project) {
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	rows, err := conn.Query(r.Context(), `
		select n.nspname, t.typname, t.typtype::text
		from pg_type t join pg_namespace n on n.oid = t.typnamespace
		where t.typtype in ('e', 'd') and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_%'
		  and t.typname not like '\_%'
		order by 1, 2`)
	out := []TypeInfo{}
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var ns, tn, tt string
			if rows.Scan(&ns, &tn, &tt) != nil || systemSchemas[ns] {
				continue
			}
			kind := "enum"
			if tt == "d" {
				kind = "domain"
			}
			name := pg.QuoteIdent(tn)
			if ns != "public" {
				name = pg.QuoteIdent(ns) + "." + name
			}
			out = append(out, TypeInfo{Name: name, Kind: kind})
		}
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"types": out})
}
