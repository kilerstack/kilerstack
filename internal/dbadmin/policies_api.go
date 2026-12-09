package dbadmin

// Admin API for row level security policies. Every route works on one project
// database. Policies are read from pg_policies and written with plain SQL, so
// what the panel shows is what Postgres holds.
//
//	GET    /api/admin/projects/{ref}/policies            ?schema=public   tables of a schema with their policies
//	GET    /api/admin/projects/{ref}/policies/schemas    schema names for the picker
//	GET    /api/admin/projects/{ref}/policies/roles      role names for "Target roles"
//	GET    /api/admin/projects/{ref}/policies/one        ?schema=&table=&name=
//	POST   /api/admin/projects/{ref}/policies            PolicySpec            create
//	PUT    /api/admin/projects/{ref}/policies            {original, spec}      replace (drop + create in one transaction)
//	DELETE /api/admin/projects/{ref}/policies            ?schema=&table=&name=
//	POST   /api/admin/projects/{ref}/policies/preview    PolicySpec            {sql} or 422 with field errors
//	POST   /api/admin/projects/{ref}/policies/rls        {schema, table, enabled}
//	POST   /api/admin/projects/{ref}/policies/auto-rls   {enabled}             event trigger that enables RLS on new tables

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/project"
)

// PolicyRow is one policy as Postgres stores it.
type PolicyRow struct {
	Name     string   `json:"name"`
	Command  string   `json:"command"`  // ALL, SELECT, INSERT, UPDATE, DELETE
	Behavior string   `json:"behavior"` // permissive or restrictive
	Roles    []string `json:"roles"`
	Using    string   `json:"using"`
	Check    string   `json:"check"`
}

// PolicyTable is a table with its RLS state and policies.
type PolicyTable struct {
	Schema   string      `json:"schema"`
	Name     string      `json:"name"`
	RLS      bool        `json:"rls"`
	Force    bool        `json:"force_rls"`
	Policies []PolicyRow `json:"policies"`
}

func init() {
	r := func(pattern string, f func(*api, http.ResponseWriter, *http.Request, *project.Project)) {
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
	const b = "/api/admin/projects/{ref}/policies"
	r("GET "+b, (*api).policyList)
	r("GET "+b+"/schemas", (*api).policySchemas)
	r("GET "+b+"/roles", (*api).policyRoles)
	r("GET "+b+"/one", (*api).policyOne)
	r("POST "+b, (*api).policyCreate)
	r("PUT "+b, (*api).policyReplace)
	r("DELETE "+b, (*api).policyDelete)
	r("POST "+b+"/preview", (*api).policyPreview)
	r("POST "+b+"/rls", (*api).policyRLS)
	r("POST "+b+"/auto-rls", (*api).policyAutoRLS)
}

const policyCols = `select p.tablename::text, p.policyname::text, p.cmd::text, lower(p.permissive::text), p.roles::text[],
	coalesce(p.qual, ''), coalesce(p.with_check, '')
	from pg_policies p`

func scanPolicy(rows pgx.Rows) (table string, r PolicyRow, err error) {
	err = rows.Scan(&table, &r.Name, &r.Command, &r.Behavior, &r.Roles, &r.Using, &r.Check)
	if r.Roles == nil {
		r.Roles = []string{}
	}
	return
}

func (x *api) policyList(w http.ResponseWriter, r *http.Request, p *project.Project) {
	schema := strings.TrimSpace(r.URL.Query().Get("schema"))
	if schema == "" {
		schema = "public"
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	qualifyNames(r.Context(), conn)
	rows, err := conn.Query(r.Context(), `
		select c.relname::text, c.relrowsecurity, c.relforcerowsecurity
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and c.relkind in ('r', 'p') order by c.relname`, schema)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	tables := []PolicyTable{}
	idx := map[string]int{}
	for rows.Next() {
		t := PolicyTable{Schema: schema, Policies: []PolicyRow{}}
		if err := rows.Scan(&t.Name, &t.RLS, &t.Force); err != nil {
			rows.Close()
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		idx[t.Name] = len(tables)
		tables = append(tables, t)
	}
	rows.Close()
	prow, err := conn.Query(r.Context(), policyCols+` where p.schemaname = $1 order by p.tablename, p.policyname`, schema)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer prow.Close()
	for prow.Next() {
		tn, pr, err := scanPolicy(prow)
		if err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if i, ok := idx[tn]; ok {
			tables[i].Policies = append(tables[i].Policies, pr)
		}
	}
	prow.Close()
	var trig bool
	_ = conn.QueryRow(r.Context(), `select exists(select 1 from pg_event_trigger where evtname = 'ensure_rls')`).Scan(&trig)
	admin.WriteJSON(w, http.StatusOK, map[string]any{"schema": schema, "tables": tables, "auto_rls": trig})
}

func (x *api) policySchemas(w http.ResponseWriter, r *http.Request, p *project.Project) {
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	rows, err := conn.Query(r.Context(), `
		select n.nspname::text from pg_namespace n
		where n.nspname not like 'pg\_%' and n.nspname <> 'information_schema'
		  and exists(select 1 from pg_class c where c.relnamespace = n.oid and c.relkind in ('r', 'p'))
		order by (n.nspname = 'public') desc, n.nspname`)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, s)
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"schemas": out})
}

func (x *api) policyRoles(w http.ResponseWriter, r *http.Request, p *project.Project) {
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	rows, err := conn.Query(r.Context(), `
		select rolname::text from pg_roles
		where rolname not like 'pg\_%' and rolname not like 'supabase\_%' and rolname not in ('authenticator', 'dashboard_user', 'pgbouncer')
		order by (rolname in ('anon', 'authenticated', 'service_role')) desc, rolname`)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, s)
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"roles": out})
}

func (x *api) policyOne(w http.ResponseWriter, r *http.Request, p *project.Project) {
	q := r.URL.Query()
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	qualifyNames(r.Context(), conn)
	rows, err := conn.Query(r.Context(), policyCols+` where p.schemaname = $1 and p.tablename = $2 and p.policyname = $3`,
		q.Get("schema"), q.Get("table"), q.Get("name"))
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	if !rows.Next() {
		admin.WriteError(w, http.StatusNotFound, "policy not found")
		return
	}
	_, pr, err := scanPolicy(rows)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, PolicySpec{Schema: q.Get("schema"), Table: q.Get("table"), Name: pr.Name,
		Command: pr.Command, Behavior: pr.Behavior, Roles: dropPublic(pr.Roles), Using: pr.Using, Check: pr.Check})
}

// qualifyNames makes Postgres print stored expressions with schema names
// (auth.uid(), not uid()), so the text can be saved again from any session.
func qualifyNames(ctx context.Context, conn *pgx.Conn) {
	_, _ = conn.Exec(ctx, `set search_path = pg_catalog`)
}

// dropPublic maps the stored role list {public} back to the form's "no roles".
func dropPublic(r []string) []string {
	out := []string{}
	for _, x := range r {
		if x != "public" {
			out = append(out, x)
		}
	}
	return out
}

// writeSpecError answers a validation failure with the field messages.
func writeSpecError(w http.ResponseWriter, err error) {
	var fe FieldErrors
	if errors.As(err, &fe) {
		admin.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": fe.Error(), "fields": fe})
		return
	}
	admin.WriteError(w, http.StatusUnprocessableEntity, err.Error())
}

// execOne runs one statement through the extended protocol. Postgres refuses
// a second command in the same message, so an expression cannot smuggle one in.
func execOne(ctx context.Context, tx pgx.Tx, sql string) error {
	_, err := tx.Exec(ctx, sql, pgx.QueryExecModeExec)
	return err
}

func (x *api) policyCreate(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var s PolicySpec
	if !admin.ReadJSON(w, r, &s) {
		return
	}
	sql, err := PolicySQL(s)
	if err != nil {
		writeSpecError(w, err)
		return
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	tx, err := conn.Begin(r.Context())
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback(context.WithoutCancel(r.Context()))
	if err := execOne(r.Context(), tx, sql); err != nil {
		admin.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": toPGError(err).Message, "pg": toPGError(err), "sql": sql})
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusCreated, map[string]any{"sql": sql})
}

func (x *api) policyReplace(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		Original string     `json:"original"`
		Spec     PolicySpec `json:"spec"`
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	sql, err := PolicySQL(b.Spec)
	if err != nil {
		writeSpecError(w, err)
		return
	}
	drop, err := DropPolicySQL(b.Spec.Schema, b.Spec.Table, b.Original)
	if err != nil {
		admin.WriteError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	tx, err := conn.Begin(r.Context())
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback(context.WithoutCancel(r.Context()))
	for _, st := range []string{drop, sql} {
		if err := execOne(r.Context(), tx, st); err != nil {
			admin.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": toPGError(err).Message, "pg": toPGError(err), "sql": sql})
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"sql": sql})
}

func (x *api) policyDelete(w http.ResponseWriter, r *http.Request, p *project.Project) {
	q := r.URL.Query()
	sql, err := DropPolicySQL(q.Get("schema"), q.Get("table"), q.Get("name"))
	if err != nil {
		admin.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	tx, err := conn.Begin(r.Context())
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback(context.WithoutCancel(r.Context()))
	if err := execOne(r.Context(), tx, sql); err != nil {
		admin.WriteError(w, http.StatusUnprocessableEntity, toPGError(err).Message)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (x *api) policyPreview(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var s PolicySpec
	if !admin.ReadJSON(w, r, &s) {
		return
	}
	s.Normalize()
	// A draft is not valid yet. Show the statement anyway, with the field messages.
	draft := s
	if draft.Schema == "" {
		draft.Schema = "public"
	}
	if draft.Table == "" {
		draft.Table = "table_name"
	}
	if draft.Name == "" {
		draft.Name = "policy_name"
	}
	verr := s.Validate()
	sql := draftSQL(draft)
	out := map[string]any{"sql": sql, "valid": verr == nil}
	var fe FieldErrors
	if errors.As(verr, &fe) {
		out["fields"] = fe
	}
	admin.WriteJSON(w, http.StatusOK, out)
}

// draftSQL renders a statement for a form that is not complete yet: a missing
// expression shows as a comment. It never runs.
func draftSQL(s PolicySpec) string {
	s.Normalize()
	if UsesUsing(s.Command) && s.Using == "" {
		s.Using = "true"
	}
	if UsesCheck(s.Command) && s.Check == "" && s.Command == "INSERT" {
		s.Check = "true"
	}
	if sql, err := PolicySQL(s); err == nil {
		return sql
	}
	// An expression with a syntax problem: show the statement with the text as typed.
	var b strings.Builder
	b.WriteString("create policy " + quoteLit(s.Name) + "\non " + pgx.Identifier{s.Schema, s.Table}.Sanitize() + "\nas " + s.Behavior + "\nfor " + strings.ToLower(s.Command) + "\nto ")
	if len(s.Roles) == 0 {
		b.WriteString("public")
	} else {
		rs := make([]string, 0, len(s.Roles))
		for _, r := range s.Roles {
			rs = append(rs, quoteRole(r))
		}
		b.WriteString(strings.Join(rs, ", "))
	}
	if s.Using != "" {
		b.WriteString("\nusing (\n  " + indent(s.Using) + "\n)")
	}
	if s.Check != "" {
		b.WriteString("\nwith check (\n  " + indent(s.Check) + "\n)")
	}
	b.WriteString(";")
	return b.String()
}

func (x *api) policyRLS(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		Schema, Table string
		Enabled       bool
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	if b.Schema == "" || b.Table == "" || strings.ContainsAny(b.Schema+b.Table, "\"\x00") {
		admin.WriteError(w, http.StatusBadRequest, "bad table name")
		return
	}
	verb := "disable"
	if b.Enabled {
		verb = "enable"
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	sql := "alter table " + pgx.Identifier{b.Schema, b.Table}.Sanitize() + " " + verb + " row level security"
	if _, err := conn.Exec(r.Context(), sql, pgx.QueryExecModeExec); err != nil {
		admin.WriteError(w, http.StatusUnprocessableEntity, toPGError(err).Message)
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"sql": sql + ";"})
}

const autoRLSFunc = `create or replace function public.rls_auto_enable() returns event_trigger language plpgsql as $fn$
declare cmd record;
begin
  for cmd in select * from pg_event_trigger_ddl_commands()
             where command_tag in ('CREATE TABLE', 'CREATE TABLE AS', 'SELECT INTO') and object_type in ('table', 'partitioned table')
  loop
    if cmd.schema_name = 'public' then
      execute format('alter table if exists %s enable row level security', cmd.object_identity);
    end if;
  end loop;
end
$fn$`

func (x *api) policyAutoRLS(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		Enabled bool `json:"enabled"`
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	tx, err := conn.Begin(r.Context())
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer tx.Rollback(context.WithoutCancel(r.Context()))
	stmts := []string{`drop event trigger if exists ensure_rls`}
	if b.Enabled {
		stmts = []string{autoRLSFunc, `drop event trigger if exists ensure_rls`,
			`create event trigger ensure_rls on ddl_command_end when tag in ('CREATE TABLE', 'CREATE TABLE AS', 'SELECT INTO') execute function public.rls_auto_enable()`}
	}
	for _, st := range stmts {
		if err := execOne(r.Context(), tx, st); err != nil {
			admin.WriteError(w, http.StatusUnprocessableEntity, toPGError(err).Message)
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"enabled": b.Enabled})
}
