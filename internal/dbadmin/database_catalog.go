package dbadmin

// Catalog API for the Database screens of the panel: tables, columns, schema
// graph, functions, triggers, enumerated types, indexes, publications, roles and
// settings. Every read is a direct SQL query on the project database
// (pg_catalog). Every write builds its DDL from validated, quoted identifiers.
//
//	GET    /api/admin/projects/{ref}/db/catalog/tables?schema=
//	GET    /api/admin/projects/{ref}/db/catalog/columns?schema=&table=
//	GET    /api/admin/projects/{ref}/db/catalog/graph?schema=
//	GET    /api/admin/projects/{ref}/db/catalog/functions?schema=
//	GET    /api/admin/projects/{ref}/db/catalog/function?oid=
//	POST   /api/admin/projects/{ref}/db/catalog/function        {sql}
//	DELETE /api/admin/projects/{ref}/db/catalog/function?oid=
//	GET    /api/admin/projects/{ref}/db/catalog/triggers?schema=
//	POST   /api/admin/projects/{ref}/db/catalog/triggers        {schema, table, name, events, timing, orientation, function}
//	PUT    /api/admin/projects/{ref}/db/catalog/triggers/enable {schema, table, name, enabled}
//	DELETE /api/admin/projects/{ref}/db/catalog/triggers?schema=&table=&name=
//	GET    /api/admin/projects/{ref}/db/catalog/types?schema=
//	POST   /api/admin/projects/{ref}/db/catalog/types           {schema, name, description, values}
//	GET    /api/admin/projects/{ref}/db/catalog/indexes?schema=
//	POST   /api/admin/projects/{ref}/db/catalog/indexes         {schema, table, columns, method, unique, name}
//	DELETE /api/admin/projects/{ref}/db/catalog/indexes?schema=&name=
//	GET    /api/admin/projects/{ref}/db/catalog/publications
//	GET    /api/admin/projects/{ref}/db/catalog/publications/{name}/tables?schema=
//	PUT    /api/admin/projects/{ref}/db/catalog/publications/{name}/tables {schema, table, enabled}
//	PUT    /api/admin/projects/{ref}/db/catalog/publications/{name}        {insert, update, delete, truncate}
//	GET    /api/admin/projects/{ref}/db/catalog/roles
//	GET    /api/admin/projects/{ref}/db/catalog/settings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

type projHandler func(*api, http.ResponseWriter, *http.Request, *project.Project)

// registerProj registers an admin route that needs a running project. It is
// the same wrapper as the one in dbadmin.go, kept here so this file stands alone.
func registerProj(pattern string, f projHandler) {
	admin.Register(pattern, func(a *app.App) http.Handler {
		x := shared(a)
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			p, err := a.Manager.Get(req.Context(), req.PathValue("ref"))
			if err != nil {
				if errors.Is(err, project.ErrNotFound) {
					admin.WriteError(w, http.StatusNotFound, "project not found")
				} else {
					admin.WriteError(w, http.StatusInternalServerError, err.Error())
				}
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
	const b = "/api/admin/projects/{ref}/db/catalog"
	registerProj("GET "+b+"/tables", (*api).catTables)
	registerProj("GET "+b+"/columns", (*api).catColumns)
	registerProj("GET "+b+"/graph", (*api).catGraph)
	registerProj("GET "+b+"/functions", (*api).catFunctions)
	registerProj("GET "+b+"/function", (*api).catFunction)
	registerProj("POST "+b+"/function", (*api).catFunctionSave)
	registerProj("DELETE "+b+"/function", (*api).catFunctionDrop)
	registerProj("GET "+b+"/triggers", (*api).catTriggers)
	registerProj("POST "+b+"/triggers", (*api).catTriggerCreate)
	registerProj("PUT "+b+"/triggers/enable", (*api).catTriggerEnable)
	registerProj("DELETE "+b+"/triggers", (*api).catTriggerDrop)
	registerProj("GET "+b+"/types", (*api).catTypes)
	registerProj("POST "+b+"/types", (*api).catTypeCreate)
	registerProj("GET "+b+"/indexes", (*api).catIndexes)
	registerProj("POST "+b+"/indexes", (*api).catIndexCreate)
	registerProj("DELETE "+b+"/indexes", (*api).catIndexDrop)
	registerProj("GET "+b+"/publications", (*api).catPublications)
	registerProj("GET "+b+"/publications/{name}/tables", (*api).catPubTables)
	registerProj("PUT "+b+"/publications/{name}/tables", (*api).catPubTableSet)
	registerProj("PUT "+b+"/publications/{name}", (*api).catPubFlags)
	registerProj("GET "+b+"/roles", (*api).catRoles)
	registerProj("GET "+b+"/settings", (*api).catSettings)
}

// ---- helpers ----

func schemaParam(r *http.Request) string {
	if s := r.URL.Query().Get("schema"); s != "" {
		return s
	}
	return "public"
}

// listJSON runs a query that returns rows and answers {"items": [...]} with each row as a JSON object.
func (x *api) listJSON(w http.ResponseWriter, r *http.Request, p *project.Project, extra map[string]any, sql string, args ...any) {
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	items, err := queryItems(r.Context(), conn, sql, args...)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := map[string]any{"items": items}
	for k, v := range extra {
		out[k] = v
	}
	admin.WriteJSON(w, http.StatusOK, out)
}

// queryItems wraps a query in jsonb_agg so the row shape follows the SELECT list.
func queryItems(ctx context.Context, conn *pgx.Conn, sql string, args ...any) (json.RawMessage, error) {
	var raw []byte
	err := conn.QueryRow(ctx, "select coalesce(jsonb_agg(t), '[]'::jsonb) from ("+sql+") t", args...).Scan(&raw)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// runDDL executes one DDL string as supabase_admin. A Postgres error becomes a 422 with the message.
func (x *api) runDDL(w http.ResponseWriter, r *http.Request, p *project.Project, sql string) bool {
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return false
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if _, err := conn.Exec(ctx, sql); err != nil {
		pe := toPGError(err)
		status := http.StatusUnprocessableEntity
		if pe.Code == "2BP01" {
			status = http.StatusConflict
		}
		admin.WriteJSON(w, status, map[string]any{"message": pe.Message, "error": pe})
		return false
	}
	_, _ = conn.Exec(ctx, "notify pgrst, 'reload schema'")
	return true
}

func cleanIdent(s string) (string, bool) {
	s = strings.TrimSpace(s)
	return s, s != "" && len(s) <= 63 && !strings.ContainsRune(s, 0)
}

// qualified quotes schema.name.
func qualified(schema, name string) string { return pg.QuoteIdent(schema) + "." + pg.QuoteIdent(name) }

func badRequest(w http.ResponseWriter, msg string) { admin.WriteError(w, http.StatusBadRequest, msg) }

// ---- tables and columns ----

func (x *api) catTables(w http.ResponseWriter, r *http.Request, p *project.Project) {
	schema := schemaParam(r)
	x.listJSON(w, r, p, map[string]any{"schema": schema, "system": systemSchemas[schema]}, `
		select c.oid::bigint as oid, c.relname as name,
		  case c.relkind when 'r' then 'table' when 'p' then 'partitioned table' when 'v' then 'view'
		       when 'm' then 'materialized view' when 'f' then 'foreign table' end as kind,
		  c.relrowsecurity as rls,
		  (select count(*) from pg_attribute a where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped) as columns,
		  greatest(c.reltuples, 0)::bigint as est_rows,
		  case when c.relkind in ('r','p','m') then pg_total_relation_size(c.oid) else 0 end as size_bytes,
		  coalesce(obj_description(c.oid, 'pg_class'), '') as comment,
		  exists (select 1 from pg_publication_tables pt where pt.pubname = 'supabase_realtime'
		          and pt.schemaname = n.nspname and pt.tablename = c.relname) as realtime
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and c.relkind in ('r','p','v','m','f')
		order by c.relname`, schema)
}

func (x *api) catColumns(w http.ResponseWriter, r *http.Request, p *project.Project) {
	schema, table := schemaParam(r), r.URL.Query().Get("table")
	if table == "" {
		badRequest(w, "table is required")
		return
	}
	x.listJSON(w, r, p, nil, `
		select a.attnum::int as pos, a.attname as name, format_type(a.atttypid, a.atttypmod) as type,
		  not a.attnotnull as nullable, pg_get_expr(ad.adbin, ad.adrelid) as "default", a.attidentity::text as identity,
		  exists (select 1 from pg_constraint k where k.conrelid = a.attrelid and k.contype = 'p' and a.attnum = any(k.conkey)) as pk,
		  exists (select 1 from pg_constraint k where k.conrelid = a.attrelid and k.contype = 'u'
		          and k.conkey = array[a.attnum]) as "unique",
		  coalesce(col_description(a.attrelid, a.attnum), '') as comment,
		  (select n2.nspname || '.' || c2.relname || '(' || a2.attname || ')'
		   from pg_constraint fk
		   join pg_class c2 on c2.oid = fk.confrelid join pg_namespace n2 on n2.oid = c2.relnamespace
		   join pg_attribute a2 on a2.attrelid = fk.confrelid and a2.attnum = fk.confkey[1]
		   where fk.conrelid = a.attrelid and fk.contype = 'f' and fk.conkey[1] = a.attnum limit 1) as fk
		from pg_attribute a
		join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace
		left join pg_attrdef ad on ad.adrelid = a.attrelid and ad.adnum = a.attnum
		where n.nspname = $1 and c.relname = $2 and a.attnum > 0 and not a.attisdropped
		order by a.attnum`, schema, table)
}

// catGraph returns the tables of a schema with their columns and the foreign keys that start there.
func (x *api) catGraph(w http.ResponseWriter, r *http.Request, p *project.Project) {
	schema := schemaParam(r)
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	tables, err := queryItems(r.Context(), conn, `
		select c.relname as name, c.relkind::text as kind,
		  (select coalesce(jsonb_agg(jsonb_build_object(
		      'name', a.attname, 'type', format_type(a.atttypid, a.atttypmod), 'nullable', not a.attnotnull,
		      'identity', a.attidentity <> '',
		      'pk', exists (select 1 from pg_constraint k where k.conrelid = a.attrelid and k.contype = 'p' and a.attnum = any(k.conkey)),
		      'unique', exists (select 1 from pg_constraint k where k.conrelid = a.attrelid and k.contype = 'u' and k.conkey = array[a.attnum])
		    ) order by a.attnum), '[]'::jsonb)
		   from pg_attribute a where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped) as columns
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and c.relkind in ('r','p','v','m','f') order by c.relname`, schema)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	fks, err := queryItems(r.Context(), conn, `
		select con.conname as name, c.relname as from_table,
		  (select array_agg(a.attname order by k.ord) from unnest(con.conkey) with ordinality k(attnum, ord)
		     join pg_attribute a on a.attrelid = con.conrelid and a.attnum = k.attnum) as from_cols,
		  n2.nspname as to_schema, c2.relname as to_table,
		  (select array_agg(a.attname order by k.ord) from unnest(con.confkey) with ordinality k(attnum, ord)
		     join pg_attribute a on a.attrelid = con.confrelid and a.attnum = k.attnum) as to_cols
		from pg_constraint con
		join pg_class c on c.oid = con.conrelid join pg_namespace n on n.oid = c.relnamespace
		join pg_class c2 on c2.oid = con.confrelid join pg_namespace n2 on n2.oid = c2.relnamespace
		where con.contype = 'f' and n.nspname = $1 order by c.relname, con.conname`, schema)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"schema": schema, "tables": tables, "fks": fks})
}

// ---- functions ----

func (x *api) catFunctions(w http.ResponseWriter, r *http.Request, p *project.Project) {
	schema := schemaParam(r)
	// schema=* lists the functions of every schema that is not a system schema (trigger function picker)
	all := schema == "*"
	x.listJSON(w, r, p, map[string]any{"schema": schema, "system": systemSchemas[schema]}, `
		select p.oid::bigint as oid, p.proname as name, n.nspname as schema,
		  case p.prokind when 'p' then 'procedure' else 'function' end as kind,
		  pg_get_function_identity_arguments(p.oid) as args,
		  case when p.prokind = 'p' then '' else pg_get_function_result(p.oid) end as return_type,
		  p.prosecdef as security_definer, l.lanname as language
		from pg_proc p join pg_namespace n on n.oid = p.pronamespace join pg_language l on l.oid = p.prolang
		where (case when $2 then n.nspname <> all($3) else n.nspname = $1 end) and p.prokind in ('f','p')
		  and not exists (select 1 from pg_depend d where d.objid = p.oid and d.deptype = 'e')
		order by n.nspname, p.proname, p.oid`, schema, all, excludedSchemas())
}

func oidParam(w http.ResponseWriter, r *http.Request) (int64, bool) {
	n, err := strconv.ParseInt(r.URL.Query().Get("oid"), 10, 64)
	if err != nil || n <= 0 {
		badRequest(w, "oid is required")
		return 0, false
	}
	return n, true
}

func (x *api) catFunction(w http.ResponseWriter, r *http.Request, p *project.Project) {
	oid, ok := oidParam(w, r)
	if !ok {
		return
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	var out struct {
		OID        int64  `json:"oid"`
		Schema     string `json:"schema"`
		Name       string `json:"name"`
		Kind       string `json:"kind"`
		Args       string `json:"args"`
		ReturnType string `json:"return_type"`
		Definition string `json:"definition"`
		Language   string `json:"language"`
		Secdef     bool   `json:"security_definer"`
	}
	err := conn.QueryRow(r.Context(), `
		select p.oid::bigint, n.nspname, p.proname, case p.prokind when 'p' then 'procedure' else 'function' end,
		  pg_get_function_identity_arguments(p.oid), case when p.prokind = 'p' then '' else pg_get_function_result(p.oid) end,
		  pg_get_functiondef(p.oid), l.lanname, p.prosecdef
		from pg_proc p join pg_namespace n on n.oid = p.pronamespace join pg_language l on l.oid = p.prolang
		where p.oid = $1 and p.prokind in ('f','p')`, oid).
		Scan(&out.OID, &out.Schema, &out.Name, &out.Kind, &out.Args, &out.ReturnType, &out.Definition, &out.Language, &out.Secdef)
	if errors.Is(err, pgx.ErrNoRows) {
		admin.WriteError(w, http.StatusNotFound, "function not found")
		return
	}
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, out)
}

// catFunctionSave runs a CREATE [OR REPLACE] FUNCTION|PROCEDURE statement. The panel edits the text
// that pg_get_functiondef returned, so Save is CREATE OR REPLACE.
func (x *api) catFunctionSave(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		SQL string `json:"sql"`
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	head := strings.Join(strings.Fields(strings.ToLower(b.SQL)), " ")
	ok := false
	for _, pre := range []string{"create or replace function ", "create function ", "create or replace procedure ", "create procedure "} {
		if strings.HasPrefix(head, pre) {
			ok = true
		}
	}
	if !ok {
		badRequest(w, "The definition must start with CREATE OR REPLACE FUNCTION (or PROCEDURE).")
		return
	}
	if x.runDDL(w, r, p, b.SQL) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (x *api) catFunctionDrop(w http.ResponseWriter, r *http.Request, p *project.Project) {
	oid, ok := oidParam(w, r)
	if !ok {
		return
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	var sig, kind string
	err := conn.QueryRow(r.Context(), `select p.oid::regprocedure::text, case p.prokind when 'p' then 'procedure' else 'function' end
		from pg_proc p where p.oid = $1 and p.prokind in ('f','p')`, oid).Scan(&sig, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		admin.WriteError(w, http.StatusNotFound, "function not found")
		return
	}
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	conn.Close(context.WithoutCancel(r.Context()))
	if x.runDDL(w, r, p, "drop "+kind+" "+sig) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// ---- triggers ----

func (x *api) catTriggers(w http.ResponseWriter, r *http.Request, p *project.Project) {
	schema := schemaParam(r)
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	data, err := queryItems(r.Context(), conn, `
		select t.oid::bigint as oid, t.tgname as name, c.relname as "table", n.nspname as schema,
		  fn.nspname || '.' || f.proname as function,
		  array_remove(array[case when t.tgtype & 4 > 0 then 'INSERT' end, case when t.tgtype & 8 > 0 then 'DELETE' end,
		                     case when t.tgtype & 16 > 0 then 'UPDATE' end, case when t.tgtype & 32 > 0 then 'TRUNCATE' end], null) as events,
		  case when t.tgtype & 2 > 0 then 'BEFORE' when t.tgtype & 64 > 0 then 'INSTEAD OF' else 'AFTER' end as timing,
		  case when t.tgtype & 1 > 0 then 'ROW' else 'STATEMENT' end as orientation,
		  t.tgenabled <> 'D' as enabled, pg_get_triggerdef(t.oid) as definition
		from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_namespace n on n.oid = c.relnamespace
		join pg_proc f on f.oid = t.tgfoid join pg_namespace fn on fn.oid = f.pronamespace
		where not t.tgisinternal and n.nspname = $1 order by c.relname, t.tgname`, schema)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	events, err := queryItems(r.Context(), conn, `
		select e.oid::bigint as oid, e.evtname as name, e.evtevent as event, fn.nspname || '.' || f.proname as function,
		  e.evtenabled <> 'D' as enabled, coalesce(e.evttags, '{}') as tags, pg_get_userbyid(e.evtowner) as owner
		from pg_event_trigger e join pg_proc f on f.oid = e.evtfoid join pg_namespace fn on fn.oid = f.pronamespace
		order by e.evtname`)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"schema": schema, "items": data, "events": events})
}

func (x *api) catTriggerCreate(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		Schema, Table, Name, Timing, Orientation, Function string
		Replace                                            string // name of an existing trigger on the table that this one replaces
		Events                                             []string
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	schema, ok1 := cleanIdent(b.Schema)
	table, ok2 := cleanIdent(b.Table)
	name, ok3 := cleanIdent(b.Name)
	fs, fn, ok4 := strings.Cut(b.Function, ".")
	fs, fn = strings.TrimSpace(fs), strings.TrimSpace(fn)
	if !ok1 || !ok2 || !ok3 || !ok4 || fs == "" || fn == "" {
		badRequest(w, "Name, table and function (schema.name) are required.")
		return
	}
	timing := strings.ToUpper(strings.TrimSpace(b.Timing))
	if timing != "BEFORE" && timing != "AFTER" && timing != "INSTEAD OF" {
		badRequest(w, "Trigger type must be BEFORE, AFTER or INSTEAD OF.")
		return
	}
	orient := strings.ToUpper(strings.TrimSpace(b.Orientation))
	if orient != "ROW" && orient != "STATEMENT" {
		badRequest(w, "Orientation must be ROW or STATEMENT.")
		return
	}
	var evs []string
	for _, e := range b.Events {
		e = strings.ToUpper(strings.TrimSpace(e))
		if e != "INSERT" && e != "UPDATE" && e != "DELETE" && e != "TRUNCATE" {
			badRequest(w, "Unknown event "+e+".")
			return
		}
		evs = append(evs, e)
	}
	if len(evs) == 0 {
		badRequest(w, "Pick at least one event.")
		return
	}
	sql := "create trigger " + pg.QuoteIdent(name) + " " + strings.ToLower(timing) + " " + strings.ToLower(strings.Join(evs, " or ")) +
		" on " + qualified(schema, table) + " for each " + strings.ToLower(orient) + " execute function " + qualified(fs, fn) + "()"
	if old, ok := cleanIdent(b.Replace); ok {
		// drop and create run as one request (one implicit transaction): a failed create keeps the old trigger
		sql = "drop trigger if exists " + pg.QuoteIdent(old) + " on " + qualified(schema, table) + "; " + sql
	}
	if x.runDDL(w, r, p, sql) {
		admin.WriteJSON(w, http.StatusCreated, map[string]any{"sql": sql})
	}
}

func (x *api) catTriggerEnable(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		Schema, Table, Name string
		Enabled             bool
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	schema, ok1 := cleanIdent(b.Schema)
	table, ok2 := cleanIdent(b.Table)
	name, ok3 := cleanIdent(b.Name)
	if !ok1 || !ok2 || !ok3 {
		badRequest(w, "schema, table and name are required")
		return
	}
	verb := "disable"
	if b.Enabled {
		verb = "enable"
	}
	if x.runDDL(w, r, p, "alter table "+qualified(schema, table)+" "+verb+" trigger "+pg.QuoteIdent(name)) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (x *api) catTriggerDrop(w http.ResponseWriter, r *http.Request, p *project.Project) {
	q := r.URL.Query()
	schema, ok1 := cleanIdent(q.Get("schema"))
	table, ok2 := cleanIdent(q.Get("table"))
	name, ok3 := cleanIdent(q.Get("name"))
	if !ok1 || !ok2 || !ok3 {
		badRequest(w, "schema, table and name are required")
		return
	}
	if x.runDDL(w, r, p, "drop trigger "+pg.QuoteIdent(name)+" on "+qualified(schema, table)) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// ---- enumerated types ----

func (x *api) catTypes(w http.ResponseWriter, r *http.Request, p *project.Project) {
	schema := schemaParam(r)
	x.listJSON(w, r, p, map[string]any{"schema": schema, "system": systemSchemas[schema]}, `
		select t.oid::bigint as oid, t.typname as name, coalesce(obj_description(t.oid, 'pg_type'), '') as comment,
		  coalesce((select jsonb_agg(e.enumlabel order by e.enumsortorder) from pg_enum e where e.enumtypid = t.oid), '[]'::jsonb) as values
		from pg_type t join pg_namespace n on n.oid = t.typnamespace
		where t.typtype = 'e' and n.nspname = $1 order by t.typname`, schema)
}

func (x *api) catTypeCreate(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		Schema, Name, Description string
		Values                    []string
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	schema, ok1 := cleanIdent(b.Schema)
	name, ok2 := cleanIdent(b.Name)
	if !ok1 || !ok2 {
		badRequest(w, "A name is required.")
		return
	}
	var lits []string
	seen := map[string]bool{}
	for _, v := range b.Values {
		if strings.TrimSpace(v) == "" {
			continue
		}
		if len(v) > 63 || seen[v] {
			badRequest(w, "Values must be unique and at most 63 characters.")
			return
		}
		seen[v] = true
		lits = append(lits, pg.QuoteLiteral(v))
	}
	if len(lits) == 0 {
		badRequest(w, "Add at least one value.")
		return
	}
	sql := "create type " + qualified(schema, name) + " as enum (" + strings.Join(lits, ", ") + ")"
	if d := strings.TrimSpace(b.Description); d != "" {
		sql += "; comment on type " + qualified(schema, name) + " is " + pg.QuoteLiteral(d)
	}
	if x.runDDL(w, r, p, sql) {
		admin.WriteJSON(w, http.StatusCreated, map[string]any{"sql": sql})
	}
}

// ---- indexes ----

func (x *api) catIndexes(w http.ResponseWriter, r *http.Request, p *project.Project) {
	schema := schemaParam(r)
	x.listJSON(w, r, p, map[string]any{"schema": schema, "system": systemSchemas[schema]}, `
		select i.indexrelid::bigint as oid, ic.relname as name, c.relname as "table", n.nspname as schema,
		  pg_get_indexdef(i.indexrelid) as definition, i.indisunique as "unique", i.indisprimary as "primary", am.amname as method,
		  (select array_agg(pg_get_indexdef(i.indexrelid, k, true) order by k) from generate_series(1, i.indnkeyatts::int) k) as columns,
		  pg_relation_size(i.indexrelid) as size_bytes, coalesce(s.idx_scan, 0) as scans,
		  exists (select 1 from pg_constraint k where k.conindid = i.indexrelid) as constraint_backed
		from pg_index i join pg_class ic on ic.oid = i.indexrelid join pg_class c on c.oid = i.indrelid
		join pg_namespace n on n.oid = c.relnamespace join pg_am am on am.oid = ic.relam
		left join pg_stat_user_indexes s on s.indexrelid = i.indexrelid
		where n.nspname = $1 order by c.relname, ic.relname`, schema)
}

var indexMethods = map[string]bool{"btree": true, "hash": true, "gin": true, "gist": true, "brin": true, "spgist": true}

func (x *api) catIndexCreate(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		Schema, Table, Name, Method string
		Columns                     []string
		Unique                      bool
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	schema, ok1 := cleanIdent(b.Schema)
	table, ok2 := cleanIdent(b.Table)
	if !ok1 || !ok2 {
		badRequest(w, "Pick a table.")
		return
	}
	method := strings.ToLower(strings.TrimSpace(b.Method))
	if method == "" {
		method = "btree"
	}
	if !indexMethods[method] {
		badRequest(w, "Unknown index type "+method+".")
		return
	}
	var cols []string
	var plain []string
	for _, c := range b.Columns {
		c = strings.TrimSpace(c)
		if c == "" || len(c) > 63 {
			continue
		}
		cols = append(cols, pg.QuoteIdent(c))
		plain = append(plain, c)
	}
	if len(cols) == 0 {
		badRequest(w, "Pick at least one column.")
		return
	}
	name := strings.TrimSpace(b.Name)
	if name == "" {
		name = table + "_" + strings.Join(plain, "_") + "_idx"
		if len(name) > 63 {
			name = name[:63]
		}
	}
	if len(name) > 63 {
		badRequest(w, "The index name is longer than 63 characters.")
		return
	}
	uniq := ""
	if b.Unique {
		uniq = "unique "
	}
	sql := "create " + uniq + "index " + pg.QuoteIdent(name) + " on " + qualified(schema, table) + " using " + method + " (" + strings.Join(cols, ", ") + ")"
	if x.runDDL(w, r, p, sql) {
		admin.WriteJSON(w, http.StatusCreated, map[string]any{"sql": sql, "name": name})
	}
}

func (x *api) catIndexDrop(w http.ResponseWriter, r *http.Request, p *project.Project) {
	schema, ok1 := cleanIdent(r.URL.Query().Get("schema"))
	name, ok2 := cleanIdent(r.URL.Query().Get("name"))
	if !ok1 || !ok2 {
		badRequest(w, "schema and name are required")
		return
	}
	if x.runDDL(w, r, p, "drop index "+qualified(schema, name)) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// ---- publications ----

func (x *api) catPublications(w http.ResponseWriter, r *http.Request, p *project.Project) {
	x.listJSON(w, r, p, nil, `
		select p.oid::bigint as oid, p.pubname as name, p.pubinsert as "insert", p.pubupdate as "update", p.pubdelete as "delete",
		  p.pubtruncate as "truncate", p.puballtables as all_tables,
		  (select count(*) from pg_publication_tables t where t.pubname = p.pubname) as tables,
		  pg_get_userbyid(p.pubowner) as owner
		from pg_publication p order by p.pubname`)
}

func (x *api) catPubTables(w http.ResponseWriter, r *http.Request, p *project.Project) {
	name, schema := r.PathValue("name"), schemaParam(r)
	x.listJSON(w, r, p, map[string]any{"schema": schema}, `
		select c.relname as name,
		  exists (select 1 from pg_publication_tables t where t.pubname = $1 and t.schemaname = $2 and t.tablename = c.relname) as enabled
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $2 and c.relkind in ('r','p') order by c.relname`, name, schema)
}

func (x *api) catPubTableSet(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		Schema, Table string
		Enabled       bool
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	pub, ok0 := cleanIdent(r.PathValue("name"))
	schema, ok1 := cleanIdent(b.Schema)
	table, ok2 := cleanIdent(b.Table)
	if !ok0 || !ok1 || !ok2 {
		badRequest(w, "publication, schema and table are required")
		return
	}
	verb := "drop"
	if b.Enabled {
		verb = "add"
	}
	if x.runDDL(w, r, p, "alter publication "+pg.QuoteIdent(pub)+" "+verb+" table "+qualified(schema, table)) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (x *api) catPubFlags(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct{ Insert, Update, Delete, Truncate bool }
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	pub, ok := cleanIdent(r.PathValue("name"))
	if !ok {
		badRequest(w, "publication is required")
		return
	}
	var ev []string
	for _, e := range []struct {
		on   bool
		name string
	}{{b.Insert, "insert"}, {b.Update, "update"}, {b.Delete, "delete"}, {b.Truncate, "truncate"}} {
		if e.on {
			ev = append(ev, e.name)
		}
	}
	if x.runDDL(w, r, p, "alter publication "+pg.QuoteIdent(pub)+" set (publish = "+pg.QuoteLiteral(strings.Join(ev, ", "))+")") {
		w.WriteHeader(http.StatusNoContent)
	}
}

// ---- roles and settings ----

// managedRoles are roles that kilerstack and its services own. The panel shows them as protected.
var managedRoles = map[string]bool{
	"postgres": true, "anon": true, "authenticated": true, "service_role": true, "authenticator": true,
	"supabase_admin": true, "supabase_auth_admin": true, "supabase_storage_admin": true, "supabase_realtime_admin": true,
	"supabase_replication_admin": true, "supabase_read_only_user": true, "dashboard_user": true, "pgbouncer": true,
	"supabase_functions_admin": true, "supabase_etl_admin": true, "pgsodium_keyholder": true, "pgsodium_keyiduser": true,
	"pgsodium_keymaker": true, "pgtle_admin": true,
}

func (x *api) catRoles(w http.ResponseWriter, r *http.Request, p *project.Project) {
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	items, err := queryItems(r.Context(), conn, `
		select r.oid::bigint as oid, r.rolname as name, r.rolcanlogin as can_login, r.rolcreaterole as create_role,
		  r.rolcreatedb as create_db, r.rolbypassrls as bypass_rls, r.rolsuper as superuser, r.rolreplication as replication,
		  r.rolconnlimit as conn_limit,
		  (select count(*) from pg_stat_activity a where a.usename = r.rolname and a.datname = current_database()) as connections
		from pg_roles r where r.rolname !~ '^pg_' order by r.rolcanlogin desc, r.rolname`)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var maxConns string
	var total int
	_ = conn.QueryRow(r.Context(), `show max_connections`).Scan(&maxConns)
	_ = conn.QueryRow(r.Context(), `select count(*) from pg_stat_activity where backend_type = 'client backend'`).Scan(&total)
	mc, _ := strconv.Atoi(maxConns)
	var managed []string
	for k := range managedRoles {
		managed = append(managed, k)
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "max_connections": mc, "active_connections": total, "managed": managed})
}

func (x *api) catSettings(w http.ResponseWriter, r *http.Request, p *project.Project) {
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	out := map[string]any{}
	var version, db string
	var size int64
	_ = conn.QueryRow(r.Context(), `select version(), current_database(), pg_database_size(current_database())`).Scan(&version, &db, &size)
	out["version"], out["database"], out["size_bytes"] = version, db, size
	rows, err := conn.Query(r.Context(), `select name, setting, coalesce(unit, '') from pg_settings
		where name in ('max_connections','shared_buffers','work_mem','statement_timeout','idle_in_transaction_session_timeout',
		  'log_connections','log_disconnections','ssl','timezone','wal_level','max_wal_senders','max_replication_slots','shared_preload_libraries')`)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	type setting struct {
		Name  string `json:"name"`
		Value string `json:"value"`
		Unit  string `json:"unit"`
	}
	list := []setting{}
	for rows.Next() {
		var s setting
		if err := rows.Scan(&s.Name, &s.Value, &s.Unit); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		list = append(list, s)
	}
	out["settings"] = list
	admin.WriteJSON(w, http.StatusOK, out)
}
