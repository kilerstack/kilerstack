package authbuiltin

import (
	"net/http"
	"strings"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/project"
)

// PUT /api/admin/projects/{ref}/auth-mode {"mode": "builtin"|"container"|"default"}
// GET /api/admin/projects/{ref}/auth-mode
//
// The mode decides where GoTrue runs for the project. Users, identities,
// sessions and refresh tokens live in the project database and stay.
func init() {
	admin.Register("GET /api/admin/projects/{ref}/auth-mode", func(a *app.App) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, err := a.Manager.Get(r.Context(), r.PathValue("ref"))
			if err != nil {
				writeProjectErr(w, err)
				return
			}
			admin.WriteJSON(w, http.StatusOK, modeBody(p, a))
		})
	})
	admin.Register("PUT /api/admin/projects/{ref}/auth-mode", func(a *app.App) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var b struct {
				Mode string `json:"mode"`
			}
			if !admin.ReadJSON(w, r, &b) {
				return
			}
			p, err := a.Manager.SetAuthMode(r.Context(), r.PathValue("ref"), b.Mode)
			if err != nil {
				writeProjectErr(w, err)
				return
			}
			admin.WriteJSON(w, http.StatusOK, modeBody(p, a))
		})
	})
}

// GET /api/admin/projects/{ref}/auth-env
//
// The GOTRUE_* settings the project's GoTrue runs with, whatever the mode.
// Secrets, passwords and the database URL are blanked.
func init() {
	admin.Register("GET /api/admin/projects/{ref}/auth-env", func(a *app.App) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, err := a.Manager.Get(r.Context(), r.PathValue("ref"))
			if err != nil {
				writeProjectErr(w, err)
				return
			}
			env, err := a.Manager.AuthEnvConfigured(r.Context(), p)
			if err != nil {
				admin.WriteError(w, http.StatusInternalServerError, err.Error())
				return
			}
			for k := range env {
				if secretKey(k) {
					env[k] = ""
				}
			}
			admin.WriteJSON(w, http.StatusOK, map[string]any{"ref": p.Ref, "mode": p.AuthMode, "env": env})
		})
	})
}

func secretKey(k string) bool {
	k = strings.ToUpper(k)
	for _, s := range []string{"PASS", "SECRET", "TOKEN", "KEY", "DATABASE_URL", "DB_URL"} {
		if strings.Contains(k, s) {
			return true
		}
	}
	return false
}

func modeBody(p *project.Project, a *app.App) map[string]any {
	return map[string]any{"ref": p.Ref, "mode": p.AuthMode, "stored": p.AuthModeSet, "default": a.Cfg.AuthMode}
}

func writeProjectErr(w http.ResponseWriter, err error) {
	if err == project.ErrNotFound {
		admin.WriteError(w, http.StatusNotFound, "project not found")
		return
	}
	admin.WriteError(w, http.StatusBadRequest, err.Error())
}
