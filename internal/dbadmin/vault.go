package dbadmin

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/project"
)

// GET /api/admin/projects/{ref}/db/vault
// Lists the secrets of the Postgres vault (name, description, dates). It never
// reads the secret value. {"installed": false} when the extension is off.
func init() {
	admin.Register("GET /api/admin/projects/{ref}/db/vault", func(a *app.App) http.Handler {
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
			x := shared(a)
			conn := x.open(w, req.Context(), p)
			if conn == nil {
				return
			}
			ctx, cancel := context.WithTimeout(req.Context(), 10*time.Second)
			defer cancel()
			defer conn.Close(context.WithoutCancel(ctx))
			type secret struct {
				ID          string    `json:"id"`
				Name        string    `json:"name"`
				Description string    `json:"description"`
				CreatedAt   time.Time `json:"created_at"`
				UpdatedAt   time.Time `json:"updated_at"`
			}
			secrets := []secret{}
			var installed bool
			if err := conn.QueryRow(ctx, `select exists(select 1 from pg_extension where extname = 'supabase_vault')
				and to_regclass('vault.secrets') is not null`).Scan(&installed); err != nil || !installed {
				admin.WriteJSON(w, http.StatusOK, map[string]any{"installed": false, "secrets": secrets})
				return
			}
			rows, err := conn.Query(ctx, `select id::text, coalesce(name, ''), coalesce(description, ''), created_at, updated_at
				from vault.secrets order by updated_at desc limit 200`)
			if err != nil {
				admin.WriteJSON(w, http.StatusOK, map[string]any{"installed": true, "secrets": secrets, "error": err.Error()})
				return
			}
			defer rows.Close()
			for rows.Next() {
				var s secret
				if rows.Scan(&s.ID, &s.Name, &s.Description, &s.CreatedAt, &s.UpdatedAt) == nil {
					secrets = append(secrets, s)
				}
			}
			admin.WriteJSON(w, http.StatusOK, map[string]any{"installed": true, "secrets": secrets})
		})
	})
}
