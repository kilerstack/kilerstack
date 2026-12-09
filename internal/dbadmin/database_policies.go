package dbadmin

// Row level security policies of one table (used by the Realtime Policies
// screen and by any screen that embeds the policy editor).
//
//	GET    /api/admin/projects/{ref}/db/catalog/policies?schema=&table=
//	POST   /api/admin/projects/{ref}/db/catalog/policies   {schema, table, name, command, permissive, roles, using, check}
//	DELETE /api/admin/projects/{ref}/db/catalog/policies?schema=&table=&name=

import (
	"context"
	"net/http"
	"strings"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

func init() {
	const b = "/api/admin/projects/{ref}/db/catalog/policies"
	registerProj("GET "+b, (*api).catPolicies)
	registerProj("POST "+b, (*api).catPolicyCreate)
	registerProj("DELETE "+b, (*api).catPolicyDrop)
}

func (x *api) catPolicies(w http.ResponseWriter, r *http.Request, p *project.Project) {
	schema, table := schemaParam(r), r.URL.Query().Get("table")
	if table == "" {
		badRequest(w, "table is required")
		return
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	var exists, rls bool
	_ = conn.QueryRow(r.Context(), `select true, c.relrowsecurity from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and c.relname = $2`, schema, table).Scan(&exists, &rls)
	items, err := queryItems(r.Context(), conn, `
		select po.polname as name,
		  case po.polcmd when 'r' then 'SELECT' when 'a' then 'INSERT' when 'w' then 'UPDATE' when 'd' then 'DELETE' else 'ALL' end as command,
		  po.polpermissive as permissive,
		  coalesce((select array_agg(case when ro = 0 then 'public' else pg_get_userbyid(ro) end) from unnest(po.polroles) ro), '{}') as roles,
		  pg_get_expr(po.polqual, po.polrelid) as "using", pg_get_expr(po.polwithcheck, po.polrelid) as "check"
		from pg_policy po join pg_class c on c.oid = po.polrelid join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and c.relname = $2 order by po.polname`, schema, table)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "exists": exists, "rls": rls, "schema": schema, "table": table})
}

// safeExpr accepts a SQL expression for USING or WITH CHECK. It refuses what could end the
// statement: a semicolon, a comment marker, and quotes or parentheses that do not balance.
func safeExpr(s string) bool {
	if strings.ContainsAny(s, ";\x00") || strings.Contains(s, "--") || strings.Contains(s, "/*") {
		return false
	}
	depth, inStr := 0, false
	for _, r := range s {
		switch {
		case r == '\'':
			inStr = !inStr
		case inStr:
		case r == '(':
			depth++
		case r == ')':
			depth--
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0 && !inStr
}

func (x *api) catPolicyCreate(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		Schema, Table, Name, Command, Using, Check string
		Permissive                                 *bool
		Roles                                      []string
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	schema, ok1 := cleanIdent(b.Schema)
	table, ok2 := cleanIdent(b.Table)
	name, ok3 := cleanIdent(b.Name)
	if !ok1 || !ok2 || !ok3 {
		badRequest(w, "Policy name and table are required.")
		return
	}
	cmd := strings.ToUpper(strings.TrimSpace(b.Command))
	if cmd == "" {
		cmd = "ALL"
	}
	switch cmd {
	case "ALL", "SELECT", "INSERT", "UPDATE", "DELETE":
	default:
		badRequest(w, "Command must be ALL, SELECT, INSERT, UPDATE or DELETE.")
		return
	}
	using, check := strings.TrimSpace(b.Using), strings.TrimSpace(b.Check)
	if !safeExpr(using) || !safeExpr(check) {
		badRequest(w, "The USING and WITH CHECK expressions must be one expression: no semicolon, no comment, balanced quotes and brackets.")
		return
	}
	if cmd == "SELECT" || cmd == "DELETE" {
		check = ""
	}
	if cmd == "INSERT" {
		using = ""
	}
	if using == "" && check == "" {
		badRequest(w, "Write a USING or a WITH CHECK expression.")
		return
	}
	var roles []string
	for _, ro := range b.Roles {
		ro = strings.TrimSpace(ro)
		if ro == "" {
			continue
		}
		if strings.EqualFold(ro, "public") {
			roles = append(roles, "public")
			continue
		}
		if _, ok := cleanIdent(ro); !ok {
			badRequest(w, "Bad role name.")
			return
		}
		roles = append(roles, pg.QuoteIdent(ro))
	}
	sql := "create policy " + pg.QuoteIdent(name) + " on " + qualified(schema, table)
	if b.Permissive != nil && !*b.Permissive {
		sql += " as restrictive"
	}
	sql += " for " + strings.ToLower(cmd)
	if len(roles) > 0 {
		sql += " to " + strings.Join(roles, ", ")
	}
	if using != "" {
		sql += " using (" + using + ")"
	}
	if check != "" {
		sql += " with check (" + check + ")"
	}
	if x.runDDL(w, r, p, sql) {
		admin.WriteJSON(w, http.StatusCreated, map[string]any{"sql": sql})
	}
}

func (x *api) catPolicyDrop(w http.ResponseWriter, r *http.Request, p *project.Project) {
	q := r.URL.Query()
	schema, ok1 := cleanIdent(q.Get("schema"))
	table, ok2 := cleanIdent(q.Get("table"))
	name, ok3 := cleanIdent(q.Get("name"))
	if !ok1 || !ok2 || !ok3 {
		badRequest(w, "schema, table and name are required")
		return
	}
	if x.runDDL(w, r, p, "drop policy "+pg.QuoteIdent(name)+" on "+qualified(schema, table)) {
		w.WriteHeader(http.StatusNoContent)
	}
}
