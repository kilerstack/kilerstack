// Package dbadmin is the admin API behind the panel screens that look into a
// project database: SQL editor, table viewer and extensions.
//
//	POST /api/admin/projects/{ref}/sql/run       {sql, role, user_id, limit, run_id}
//	POST /api/admin/projects/{ref}/sql/cancel    {run_id}
//	GET  /api/admin/projects/{ref}/sql/history
//	GET  /api/admin/projects/{ref}/db/schemas
//	GET  /api/admin/projects/{ref}/db/tables     ?schema=
//	GET  /api/admin/projects/{ref}/db/table      ?schema=&name=
//	GET  /api/admin/projects/{ref}/db/rows       ?schema=&table=&page=&size=&sort=&dir=
//	GET  /api/admin/projects/{ref}/db/extensions
//	GET  /api/admin/projects/{ref}/db/extensions/{name}/dependents
//	PUT  /api/admin/projects/{ref}/db/extensions/{name}   {enabled, cascade}
package dbadmin

import (
	"context"
	_ "embed"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/project"
)

//go:embed sql/0600_sql_history.sql
var historySQL string

func init() {
	dbschema.Register(dbschema.Migration{ID: "0600_sql_history", Target: dbschema.Meta, SQL: historySQL})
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
	const b = "/api/admin/projects/{ref}"
	r("POST "+b+"/sql/run", (*api).runSQL)
	r("POST "+b+"/sql/cancel", (*api).cancelSQL)
	r("GET "+b+"/sql/history", (*api).history)
	r("GET "+b+"/db/schemas", (*api).schemas)
	r("GET "+b+"/db/tables", (*api).tables)
	r("GET "+b+"/db/table", (*api).table)
	r("GET "+b+"/db/rows", (*api).rows)
	r("GET "+b+"/db/extensions", (*api).extensions)
	r("GET "+b+"/db/extensions/{name}/dependents", (*api).extDependents)
	r("PUT "+b+"/db/extensions/{name}", (*api).extSet)
}

type api struct {
	a       *app.App
	running runningSet
}

var shared = func() func(*app.App) *api {
	var x *api
	return func(a *app.App) *api {
		if x == nil {
			x = &api{a: a, running: runningSet{m: map[string]int32{}}}
		}
		return x
	}
}()

// open connects to the project DB as supabase_admin.
func (x *api) open(w http.ResponseWriter, ctx context.Context, p *project.Project) *pgx.Conn {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := x.a.Manager.AdminConn(cctx, p.DBName)
	if err != nil {
		admin.WriteError(w, http.StatusServiceUnavailable, "project database is not reachable: "+err.Error())
		return nil
	}
	return conn
}

// PGError is a Postgres error in a form the panel can show.
type PGError struct {
	Message  string `json:"message"`
	Code     string `json:"code,omitempty"`
	Detail   string `json:"detail,omitempty"`
	Hint     string `json:"hint,omitempty"`
	Position int    `json:"position,omitempty"`
	Line     int    `json:"line,omitempty"`
	Column   int    `json:"column,omitempty"`
}

func toPGError(err error) *PGError {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return &PGError{Message: pe.Message, Code: pe.Code, Detail: pe.Detail, Hint: pe.Hint, Position: int(pe.Position)}
	}
	return &PGError{Message: err.Error()}
}
