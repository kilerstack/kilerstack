package backup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"strconv"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/project"
	"github.com/kilerstack/kilerstack/internal/server"
)

// Admin routes:
//
//	GET    /api/admin/backups[?ref=]               list (all projects or one)
//	GET    /api/admin/projects/{ref}/backups       list of one project
//	POST   /api/admin/projects/{ref}/backups       back up now (?kind=pre-delete marks a backup taken before a delete)
//	POST   /api/admin/backups/run-all              nightly run now (all projects and the meta DB, then prune)
//	GET    /api/admin/backups/status               are the backups current? {ok, problems[]}
//	GET    /api/admin/backups/{id}/download[?part=storage|functions]
//	DELETE /api/admin/backups/{id}
//	POST   /api/admin/backups/{id}/restore         {name, ref?, jwt_secret?} -> new project
func init() {
	reg := func(pattern string, f func(s *Service, w http.ResponseWriter, r *http.Request)) {
		admin.Register(pattern, func(a *app.App) http.Handler {
			s := For(a)
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f(s, w, r) })
		})
	}
	reg("GET /api/admin/backups", func(s *Service, w http.ResponseWriter, r *http.Request) {
		list(s, w, r, r.URL.Query().Get("ref"))
	})
	reg("GET /api/admin/projects/{ref}/backups", func(s *Service, w http.ResponseWriter, r *http.Request) {
		list(s, w, r, r.PathValue("ref"))
	})
	reg("POST /api/admin/projects/{ref}/backups", func(s *Service, w http.ResponseWriter, r *http.Request) {
		kind := KindManual
		if r.URL.Query().Get("kind") == KindPreDelete {
			kind = KindPreDelete // the panel takes this one before it deletes a project
		}
		b, err := s.Run(r.Context(), r.PathValue("ref"), kind)
		if err != nil {
			writeErr(w, err)
			return
		}
		admin.WriteJSON(w, http.StatusCreated, b)
	})
	reg("POST /api/admin/backups/check", func(s *Service, w http.ResponseWriter, r *http.Request) {
		err := Check(r.Context())
		switch {
		case err == nil:
			admin.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
		case err == ErrRemoteOff:
			admin.WriteJSON(w, http.StatusOK, map[string]any{"ok": false, "enabled": false, "message": err.Error()})
		default:
			admin.WriteJSON(w, http.StatusOK, map[string]any{"ok": false, "enabled": true, "message": err.Error()})
		}
	})
	reg("POST /api/admin/backups/run-all", func(s *Service, w http.ResponseWriter, r *http.Request) {
		res, err := s.RunAll(r.Context(), KindNightly)
		if err != nil {
			writeErr(w, err)
			return
		}
		admin.WriteJSON(w, http.StatusOK, map[string]any{"results": res})
	})
	reg("GET /api/admin/backups/{id}/download", download)
	reg("DELETE /api/admin/backups/{id}", func(s *Service, w http.ResponseWriter, r *http.Request) {
		id, ok := backupID(w, r)
		if !ok {
			return
		}
		if err := s.Delete(r.Context(), id); err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	reg("POST /api/admin/backups/{id}/restore", func(s *Service, w http.ResponseWriter, r *http.Request) {
		id, ok := backupID(w, r)
		if !ok {
			return
		}
		var o RestoreOptions
		if !admin.ReadJSON(w, r, &o) {
			return
		}
		p, err := s.Restore(r.Context(), id, o)
		if err != nil {
			out := map[string]any{"message": err.Error()}
			if p != nil {
				out["ref"] = p.Ref
			}
			admin.WriteJSON(w, statusFor(err), out)
			return
		}
		admin.WriteJSON(w, http.StatusCreated, map[string]any{
			"ref": p.Ref, "name": p.Name, "url": s.a.Manager.ProjectURL(p.Ref), "status": p.Status,
		})
	})

	reg("GET /api/admin/backups/status", func(s *Service, w http.ResponseWriter, r *http.Request) {
		st, err := s.Status(r.Context())
		if err != nil {
			writeErr(w, err)
			return
		}
		admin.WriteJSON(w, http.StatusOK, st)
	})

	// The nightly backup runs inside "kilerstack serve".
	server.RegisterBackground("backup", func(ctx context.Context, a *app.App) { For(a).Loop(ctx) })
	// GET /healthz/backup: 503 when a backup is late. Public, so only counts (details: backups/status).
	server.RegisterHealth("backup", func(ctx context.Context, a *app.App) (bool, any) {
		st, err := For(a).Status(ctx)
		if err != nil {
			return false, map[string]any{"ok": false, "error": "status check failed"}
		}
		return st.OK, map[string]any{"ok": st.OK, "problems": len(st.Problems), "max_age_hours": st.MaxAgeH, "checked_at": st.Checked}
	})
}

func list(s *Service, w http.ResponseWriter, r *http.Request, ref string) {
	bs, err := s.List(r.Context(), ref)
	if err != nil {
		writeErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"backups": bs})
}

func backupID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		admin.WriteError(w, http.StatusBadRequest, "bad backup id")
		return 0, false
	}
	return id, true
}

func download(s *Service, w http.ResponseWriter, r *http.Request) {
	id, ok := backupID(w, r)
	if !ok {
		return
	}
	b, err := s.Get(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	rel := b.Path
	switch r.URL.Query().Get("part") {
	case "storage":
		if b.StoragePath == "" {
			admin.WriteError(w, http.StatusNotFound, "this backup has no storage archive")
			return
		}
		rel = b.StoragePath
	case "functions":
		if b.FunctionsPath == "" {
			admin.WriteError(w, http.StatusNotFound, "this backup has no functions archive")
			return
		}
		rel = b.FunctionsPath
	}
	if err := s.ensureLocal(r.Context(), b); err != nil {
		admin.WriteError(w, http.StatusNotFound, err.Error())
		return
	}
	p, err := s.abs(rel)
	if err != nil {
		writeErr(w, err)
		return
	}
	f, err := os.Open(p)
	if err != nil {
		admin.WriteError(w, http.StatusNotFound, "backup file is missing")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", b.Ref+"-"+path.Base(rel)))
	http.ServeContent(w, r, "", st.ModTime(), f)
}

func statusFor(err error) int {
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, project.ErrNotFound):
		return http.StatusNotFound
	default:
		return http.StatusInternalServerError
	}
}

func writeErr(w http.ResponseWriter, err error) {
	admin.WriteError(w, statusFor(err), err.Error())
}
