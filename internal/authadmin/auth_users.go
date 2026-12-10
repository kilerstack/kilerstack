package authadmin

// User list and detail with search field, sort, ban, password recovery and the
// audit log. Extra routes (all under /api/admin/projects/{ref}/auth):
//
//	GET  users             ?field=email|id|phone|unified&q=&sort=&dir=&page=&per_page=
//	GET  users/{id}        row + identities + sessions
//	POST users/{id}/ban    {duration: "none" | "<hours>h"}
//	POST users/{id}/recover  sends the password reset e-mail (needs SMTP)
//	GET  audit-logs        ?page=&per_page=
//	GET  hook-functions    SQL functions a Postgres auth hook can call

import (
	"context"
	"encoding/json"
	"github.com/kilerstack/kilerstack/internal/config"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/project"
)

type routeFn = func(pattern string, f func(*api, http.ResponseWriter, *http.Request, *project.Project))

func registerMore(r routeFn, b string) {
	r("POST "+b+"/users/{id}/ban", (*api).ban)
	r("POST "+b+"/users/{id}/recover", (*api).recover)
	r("GET "+b+"/audit-logs", (*api).auditLogs)
	r("GET "+b+"/hook-functions", (*api).hookFunctions)
	registerTemplates(r, b)
}

// User is one row of the user list.
type User struct {
	ID           string     `json:"id"`
	Email        string     `json:"email"`
	Phone        string     `json:"phone"`
	DisplayName  string     `json:"display_name"`
	Providers    []string   `json:"providers"`
	ProviderType string     `json:"provider_type"` // Social, Email, Phone or Anonymous
	Confirmed    bool       `json:"confirmed"`
	Anonymous    bool       `json:"anonymous"`
	CreatedAt    time.Time  `json:"created_at"`
	LastSignIn   *time.Time `json:"last_sign_in_at"`
	BannedUntil  *time.Time `json:"banned_until"`
}

var likeEsc = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// sort columns the list accepts. The SQL is fixed text, never built from input.
var userSorts = map[string]string{
	"created_at":      "u.created_at",
	"last_sign_in_at": "u.last_sign_in_at",
	"email":           "u.email",
	"id":              "u.id",
}

const userSelect = `u.id::text, coalesce(u.email, ''), coalesce(u.phone, ''),
	coalesce(u.raw_user_meta_data->>'full_name', u.raw_user_meta_data->>'name', ''),
	array(select i.provider from auth.identities i where i.user_id = u.id order by i.created_at),
	(u.email_confirmed_at is not null or u.phone_confirmed_at is not null), coalesce(u.is_anonymous, false),
	u.created_at, u.last_sign_in_at, u.banned_until`

func providerType(u *User) string {
	for _, p := range u.Providers {
		if p != "email" && p != "phone" && p != "anonymous" {
			return "Social"
		}
	}
	switch {
	case u.Anonymous:
		return "Anonymous"
	case len(u.Providers) > 0 && u.Providers[0] == "phone":
		return "Phone"
	case len(u.Providers) > 0:
		return "Email"
	}
	return ""
}

func (x *api) list(w http.ResponseWriter, r *http.Request, p *project.Project) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	per, _ := strconv.Atoi(q.Get("per_page"))
	if per < 1 || per > 200 {
		per = 50
	}
	search := likeEsc.Replace(strings.TrimSpace(q.Get("q")))
	var where string
	switch q.Get("field") {
	case "id":
		where = `u.id::text ilike '%' || $1 || '%'`
	case "phone":
		where = `u.phone ilike '%' || $1 || '%'`
	case "unified":
		where = `(u.id::text ilike '%' || $1 || '%' or u.email ilike '%' || $1 || '%' or u.phone ilike '%' || $1 || '%'
			or u.raw_user_meta_data->>'full_name' ilike '%' || $1 || '%' or u.raw_user_meta_data->>'name' ilike '%' || $1 || '%')`
	default:
		where = `u.email ilike '%' || $1 || '%'`
	}
	if search == "" {
		where = "true"
	}
	order := userSorts[q.Get("sort")]
	if order == "" {
		order = "u.created_at"
	}
	dir := "desc"
	if q.Get("dir") == "asc" {
		dir = "asc"
	}
	args := []any{}
	if search != "" {
		args = append(args, search)
	}
	conn, err := x.a.Manager.AdminConn(r.Context(), p.DBName)
	if err != nil {
		admin.WriteError(w, http.StatusServiceUnavailable, "project database is not reachable")
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	var total int
	if err := conn.QueryRow(r.Context(), `select count(*) from auth.users u where `+where, args...).Scan(&total); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	n := len(args)
	args = append(args, per, (page-1)*per)
	rows, err := conn.Query(r.Context(), `select `+userSelect+` from auth.users u where `+where+
		` order by `+order+` `+dir+` nulls last, u.id limit $`+strconv.Itoa(n+1)+` offset $`+strconv.Itoa(n+2), args...)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Email, &u.Phone, &u.DisplayName, &u.Providers, &u.Confirmed, &u.Anonymous, &u.CreatedAt, &u.LastSignIn, &u.BannedUntil); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		u.ProviderType = providerType(&u)
		out = append(out, u)
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"users": out, "total": total, "page": page, "per_page": per})
}

// Identity is one linked sign-in method of a user.
type Identity struct {
	Provider   string     `json:"provider"`
	CreatedAt  time.Time  `json:"created_at"`
	LastSignIn *time.Time `json:"last_sign_in_at"`
}

// Session is one open session of a user.
type Session struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	UserAgent string    `json:"user_agent"`
	IP        string    `json:"ip"`
}

func (x *api) get(w http.ResponseWriter, r *http.Request, p *project.Project) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		admin.WriteError(w, http.StatusBadRequest, "bad user id")
		return
	}
	conn, err := x.a.Manager.AdminConn(r.Context(), p.DBName)
	if err != nil {
		admin.WriteError(w, http.StatusServiceUnavailable, "project database is not reachable")
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	var u User
	var appMeta, userMeta json.RawMessage
	var confirmedAt, invitedAt, recoverySentAt *time.Time
	err = conn.QueryRow(r.Context(), `select `+userSelect+`,
		coalesce(u.raw_app_meta_data, '{}'::jsonb), coalesce(u.raw_user_meta_data, '{}'::jsonb),
		coalesce(u.email_confirmed_at, u.phone_confirmed_at), u.invited_at, u.recovery_sent_at
		from auth.users u where u.id = $1::uuid`, id).
		Scan(&u.ID, &u.Email, &u.Phone, &u.DisplayName, &u.Providers, &u.Confirmed, &u.Anonymous, &u.CreatedAt, &u.LastSignIn, &u.BannedUntil,
			&appMeta, &userMeta, &confirmedAt, &invitedAt, &recoverySentAt)
	if err != nil {
		if strings.Contains(err.Error(), "no rows") {
			admin.WriteError(w, http.StatusNotFound, "user not found")
		} else {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	u.ProviderType = providerType(&u)
	idents := []Identity{}
	if rows, err := conn.Query(r.Context(), `select provider, created_at, last_sign_in_at from auth.identities where user_id = $1::uuid order by created_at`, id); err == nil {
		for rows.Next() {
			var i Identity
			if rows.Scan(&i.Provider, &i.CreatedAt, &i.LastSignIn) == nil {
				idents = append(idents, i)
			}
		}
		rows.Close()
	}
	sessions := []Session{}
	var nSessions int
	_ = conn.QueryRow(r.Context(), `select count(*) from auth.sessions where user_id = $1::uuid`, id).Scan(&nSessions)
	if rows, err := conn.Query(r.Context(), `select id::text, created_at, coalesce(updated_at, created_at), coalesce(user_agent, ''), coalesce(ip::text, '')
		from auth.sessions where user_id = $1::uuid order by coalesce(updated_at, created_at) desc limit 10`, id); err == nil {
		for rows.Next() {
			var s Session
			if rows.Scan(&s.ID, &s.CreatedAt, &s.UpdatedAt, &s.UserAgent, &s.IP) == nil {
				sessions = append(sessions, s)
			}
		}
		rows.Close()
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{
		"id": u.ID, "email": u.Email, "phone": u.Phone, "display_name": u.DisplayName, "providers": u.Providers, "provider_type": u.ProviderType,
		"confirmed": u.Confirmed, "confirmed_at": confirmedAt, "created_at": u.CreatedAt, "last_sign_in_at": u.LastSignIn,
		"invited_at": invitedAt, "recovery_sent_at": recoverySentAt, "anonymous": u.Anonymous,
		"app_metadata": appMeta, "user_metadata": userMeta, "sessions": nSessions, "recent_sessions": sessions,
		"identities": idents, "banned_until": u.BannedUntil,
	})
}

var banRe = regexp.MustCompile(`^(none|[0-9]{1,6}h)$`)

func (x *api) ban(w http.ResponseWriter, r *http.Request, p *project.Project) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		admin.WriteError(w, http.StatusBadRequest, "bad user id")
		return
	}
	var b struct {
		Duration string `json:"duration"`
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	if !banRe.MatchString(b.Duration) {
		admin.WriteError(w, http.StatusUnprocessableEntity, `duration must be "none" or hours such as "24h"`)
		return
	}
	st, data, err := x.gotrue(r.Context(), p, http.MethodPut, "/admin/users/"+id, map[string]any{"ban_duration": b.Duration})
	if err != nil {
		admin.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	if st >= 300 {
		relay(w, st, data)
		return
	}
	var u struct {
		BannedUntil *time.Time `json:"banned_until"`
	}
	_ = json.Unmarshal(data, &u)
	admin.WriteJSON(w, http.StatusOK, map[string]any{"banned_until": u.BannedUntil})
}

func (x *api) recover(w http.ResponseWriter, r *http.Request, p *project.Project) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		admin.WriteError(w, http.StatusBadRequest, "bad user id")
		return
	}
	env, err := x.a.Manager.ProjectEnv(r.Context(), p.Ref, project.ScopeAuth)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	env = config.WithSMTPDefault(env) // the shared mail server counts as SMTP
	if env["GOTRUE_SMTP_HOST"] == "" {
		admin.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": "SMTP is not configured", "code": "smtp_missing"})
		return
	}
	conn, err := x.a.Manager.AdminConn(r.Context(), p.DBName)
	if err != nil {
		admin.WriteError(w, http.StatusServiceUnavailable, "project database is not reachable")
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	var email string
	if err := conn.QueryRow(r.Context(), `select coalesce(email, '') from auth.users where id = $1::uuid`, id).Scan(&email); err != nil {
		admin.WriteError(w, http.StatusNotFound, "user not found")
		return
	}
	if email == "" {
		admin.WriteError(w, http.StatusUnprocessableEntity, "This user has no e-mail address.")
		return
	}
	st, data, err := x.gotrue(r.Context(), p, http.MethodPost, "/recover", map[string]any{"email": email})
	if err != nil {
		admin.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	if st >= 300 {
		relay(w, st, data)
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"email": email})
}

// AuditEntry is one row of auth.audit_log_entries.
type AuditEntry struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Action    string    `json:"action"`
	Actor     string    `json:"actor"`
	LogType   string    `json:"log_type"`
	IP        string    `json:"ip"`
}

func (x *api) auditLogs(w http.ResponseWriter, r *http.Request, p *project.Project) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	if per < 1 || per > 200 {
		per = 50
	}
	conn, err := x.a.Manager.AdminConn(r.Context(), p.DBName)
	if err != nil {
		admin.WriteError(w, http.StatusServiceUnavailable, "project database is not reachable")
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	var total int
	if err := conn.QueryRow(r.Context(), `select count(*) from auth.audit_log_entries`).Scan(&total); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	rows, err := conn.Query(r.Context(), `select id::text, created_at, coalesce(payload->>'action', ''),
		coalesce(payload->>'actor_username', payload->>'actor_id', ''), coalesce(payload->>'log_type', ''), coalesce(ip_address, '')
		from auth.audit_log_entries order by created_at desc, id limit $1 offset $2`, per, (page-1)*per)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ID, &e.CreatedAt, &e.Action, &e.Actor, &e.LogType, &e.IP); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, e)
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"entries": out, "total": total, "page": page, "per_page": per})
}

// hookFunctions lists the SQL functions that can serve as a Postgres auth hook
// (they take and return jsonb) in the public schema and in custom schemas.
func (x *api) hookFunctions(w http.ResponseWriter, r *http.Request, p *project.Project) {
	conn, err := x.a.Manager.AdminConn(r.Context(), p.DBName)
	if err != nil {
		admin.WriteError(w, http.StatusServiceUnavailable, "project database is not reachable")
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	rows, err := conn.Query(r.Context(), `
		select n.nspname::text, p.proname::text from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where p.prorettype = 'jsonb'::regtype and p.pronargs = 1 and p.proargtypes[0] = 'jsonb'::regtype
		  and n.nspname not in ('pg_catalog', 'information_schema', 'auth', 'storage', 'realtime', 'extensions', 'graphql', 'graphql_public', 'vault', 'net', 'cron')
		order by 1, 2 limit 200`)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	type fn struct {
		Schema string `json:"schema"`
		Name   string `json:"name"`
	}
	out := []fn{}
	for rows.Next() {
		var f fn
		if err := rows.Scan(&f.Schema, &f.Name); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, f)
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"functions": out})
}
