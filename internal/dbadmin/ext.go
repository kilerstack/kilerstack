package dbadmin

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/cron"
	"github.com/kilerstack/kilerstack/internal/pg"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Extension is one row of the extension list.
type Extension struct {
	Name      string `json:"name"`
	Version   string `json:"version"` // installed version, else the default version; "shim" for pg_cron and pg_net
	Installed bool   `json:"installed"`
	Schema    string `json:"schema"`
	Comment   string `json:"comment"`
	Shim      bool   `json:"shim"`
}

func isShim(name string) bool {
	for _, s := range cron.ShimExtensions {
		if s == name {
			return true
		}
	}
	return false
}

func (x *api) extensions(w http.ResponseWriter, r *http.Request, p *project.Project) {
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	rows, err := conn.Query(r.Context(), `
		select a.name, coalesce(a.installed_version, a.default_version, ''), a.installed_version is not null,
		       coalesce((select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where e.extname = a.name), ''),
		       coalesce(a.comment, '')
		from pg_available_extensions a order by a.name`)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	out := []Extension{}
	for rows.Next() {
		var e Extension
		if err := rows.Scan(&e.Name, &e.Version, &e.Installed, &e.Schema, &e.Comment); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if isShim(e.Name) {
			e.Shim, e.Version, e.Installed = true, "shim", false
			e.Schema = map[string]string{"pg_cron": "cron", "pg_net": "net"}[e.Name]
			e.Comment = "provided by kilerstack"
		}
		out = append(out, e)
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"extensions": out})
}

func (x *api) available(ctx context.Context, w http.ResponseWriter, name string, conn queryRower) bool {
	if isShim(name) {
		admin.WriteError(w, http.StatusConflict, name+" is provided by kilerstack. See Cron.")
		return false
	}
	var ok bool
	if err := conn.QueryRow(ctx, `select exists(select 1 from pg_available_extensions where name = $1)`, name).Scan(&ok); err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return false
	}
	if !ok {
		admin.WriteError(w, http.StatusNotFound, "extension "+name+" is not available")
		return false
	}
	return true
}

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type pgxBeginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// extDependents reports what a DROP EXTENSION (without CASCADE) would break:
// it tries the drop in a transaction and rolls it back.
func (x *api) extDependents(w http.ResponseWriter, r *http.Request, p *project.Project) {
	name := r.PathValue("name")
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	if !x.available(r.Context(), w, name, conn) {
		return
	}
	n, objs, err := dependents(r.Context(), conn, name)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"count": n, "objects": objs})
}

func dependents(ctx context.Context, conn pgxBeginner, name string) (int, []string, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	_, err = tx.Exec(ctx, "drop extension if exists "+pg.QuoteIdent(name))
	var pe *pgconn.PgError
	if err == nil || !errors.As(err, &pe) || pe.Code != "2BP01" {
		return 0, nil, nil
	}
	var objs []string
	extra := 0
	for _, l := range strings.Split(pe.Detail, "\n") {
		l = strings.TrimSpace(l)
		switch {
		case l == "":
		case strings.HasPrefix(l, "and ") && strings.Contains(l, "other object"):
			var n int
			for _, f := range strings.Fields(l) {
				if v, e := strconv.Atoi(f); e == nil {
					n = v
					break
				}
			}
			extra += n
		default:
			objs = append(objs, l)
		}
	}
	return len(objs) + extra, objs, nil
}

func (x *api) extSet(w http.ResponseWriter, r *http.Request, p *project.Project) {
	name := r.PathValue("name")
	var b struct {
		Enabled bool `json:"enabled"`
		Cascade bool `json:"cascade"`
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	conn := x.open(w, r.Context(), p)
	if conn == nil {
		return
	}
	defer conn.Close(context.WithoutCancel(r.Context()))
	if !x.available(r.Context(), w, name, conn) {
		return
	}
	ctx := r.Context()
	q := pg.QuoteIdent(name)
	var err error
	if b.Enabled {
		_, err = conn.Exec(ctx, "create extension if not exists "+q+" schema extensions cascade")
		var pe *pgconn.PgError
		if err != nil && errors.As(err, &pe) && strings.Contains(pe.Message, "must be installed in schema") {
			// Some extensions have a fixed schema.
			_, err = conn.Exec(ctx, "create extension if not exists "+q+" cascade")
		}
	} else {
		sql := "drop extension if exists " + q
		if b.Cascade {
			sql += " cascade"
		}
		_, err = conn.Exec(ctx, sql)
	}
	if err != nil {
		pe := toPGError(err)
		status := http.StatusUnprocessableEntity
		if pe.Code == "2BP01" {
			status = http.StatusConflict
		}
		admin.WriteJSON(w, status, map[string]any{"message": pe.Message, "error": pe})
		return
	}
	_, _ = conn.Exec(ctx, "notify pgrst, 'reload schema'")
	w.WriteHeader(http.StatusNoContent)
}
