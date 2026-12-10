package migrate

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Admin routes (the CLI and the panel use them):
//
//	POST /api/admin/projects/{ref}/db/push        {files:[{name,sql}], dry_run, include_all}
//	GET  /api/admin/projects/{ref}/db/migrations  applied versions
//	POST /api/admin/projects/{ref}/db/import      {source_url, dry_run, clean}
func init() {
	admin.Register("POST /api/admin/projects/{ref}/db/push", func(a *app.App) http.Handler { return pushHandler{a} })
	admin.Register("GET /api/admin/projects/{ref}/db/migrations", func(a *app.App) http.Handler { return historyHandler{a} })
	admin.Register("POST /api/admin/projects/{ref}/db/import", func(a *app.App) http.Handler { return importHandler{a} })
}

// maxPushBody caps the upload of migration files.
const maxPushBody = 64 << 20

func loadProject(a *app.App, w http.ResponseWriter, r *http.Request) *project.Project {
	p, err := a.Manager.Get(r.Context(), r.PathValue("ref"))
	if errors.Is(err, project.ErrNotFound) {
		admin.WriteError(w, http.StatusNotFound, "project not found")
		return nil
	}
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return nil
	}
	return p
}

type pushHandler struct{ a *app.App }

func (h pushHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := loadProject(h.a, w, r)
	if p == nil {
		return
	}
	var body struct {
		Files      []File `json:"files"`
		DryRun     bool   `json:"dry_run"`
		IncludeAll bool   `json:"include_all"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPushBody)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		admin.WriteError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if len(body.Files) == 0 {
		admin.WriteError(w, http.StatusBadRequest, "no files")
		return
	}
	ctx := r.Context()
	conn, err := h.a.Manager.AdminConn(ctx, p.DBName)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, "connect to project DB: "+err.Error())
		return
	}
	defer conn.Close(ctxBackground(r))
	res, err := Push(ctx, conn, p.DBName, body.Files, PushOptions{DryRun: body.DryRun, IncludeAll: body.IncludeAll})
	if err != nil {
		status := http.StatusInternalServerError
		var ooe *OutOfOrderError
		switch {
		case errors.As(err, &ooe):
			status = http.StatusConflict
		case res == nil:
			status = http.StatusBadRequest
		}
		admin.WriteError(w, status, err.Error())
		return
	}
	status := http.StatusOK
	if res.Failed > 0 {
		status = http.StatusUnprocessableEntity
	}
	admin.WriteJSON(w, status, res)
}

type historyHandler struct{ a *app.App }

func (h historyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := loadProject(h.a, w, r)
	if p == nil {
		return
	}
	conn, err := h.a.Manager.AdminConn(r.Context(), p.DBName)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer conn.Close(ctxBackground(r))
	rows, err := conn.Query(r.Context(), `select version, coalesce(name, ''), coalesce(array_length(statements, 1), 0)
		from supabase_migrations.schema_migrations order by version`)
	if err != nil {
		admin.WriteJSON(w, http.StatusOK, map[string]any{"migrations": []any{}})
		return
	}
	defer rows.Close()
	type row struct {
		Version    string `json:"version"`
		Name       string `json:"name"`
		Statements int    `json:"statements"`
	}
	out := []row{}
	for rows.Next() {
		var x row
		if err := rows.Scan(&x.Version, &x.Name, &x.Statements); err != nil {
			admin.WriteError(w, http.StatusInternalServerError, err.Error())
			return
		}
		out = append(out, x)
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"migrations": out})
}

type importHandler struct{ a *app.App }

func (h importHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := loadProject(h.a, w, r)
	if p == nil {
		return
	}
	var opt ImportOptions
	if !admin.ReadJSON(w, r, &opt) {
		return
	}
	// An import runs for minutes. The client waits for the report.
	start := time.Now()
	rep, err := Import(r.Context(), h.a, p, opt)
	status := http.StatusOK
	out := map[string]any{"report": rep, "seconds": int(time.Since(start).Seconds())}
	if err != nil {
		status = http.StatusUnprocessableEntity
		out["message"] = err.Error()
	}
	admin.WriteJSON(w, status, out)
}
