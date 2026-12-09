package admin

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/kilerstack/kilerstack/internal/app"
)

// PATCH /api/admin/projects/{ref}  {"name": "New name"}
// Renames a project (the ref never changes). The panel uses it in Settings > General.
func init() {
	Register("PATCH /api/admin/projects/{ref}", func(a *app.App) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var b struct {
				Name string `json:"name"`
			}
			if !ReadJSON(w, r, &b) {
				return
			}
			name := strings.TrimSpace(b.Name)
			if name == "" || utf8.RuneCountInString(name) > 64 {
				WriteError(w, http.StatusBadRequest, "name must have 1 to 64 characters")
				return
			}
			tag, err := a.Manager.Meta.Exec(r.Context(), `update projects set name = $1 where ref = $2`, name, r.PathValue("ref"))
			if err != nil {
				WriteError(w, http.StatusInternalServerError, err.Error())
				return
			}
			if tag.RowsAffected() == 0 {
				WriteError(w, http.StatusNotFound, "project not found")
				return
			}
			WriteJSON(w, http.StatusOK, map[string]any{"ref": r.PathValue("ref"), "name": name})
		})
	})
}
