package realtime

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/project"
)

// POST /api/admin/projects/{ref}/realtime/token {role, user_id}
//
// The panel Inspector connects to the Realtime WebSocket from the browser and
// needs a key for the role it plays:
//
//	postgres       the service_role key (bypasses RLS)
//	anon           the anon key
//	authenticated  the anon key as apikey, and a one-hour user JWT as access token
//
// The route needs the admin session like every admin route. It returns keys
// that the same admin can already read in Connect.

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func init() {
	admin.Register("POST /api/admin/projects/{ref}/realtime/token", func(a *app.App) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var b struct {
				Role   string `json:"role"`
				UserID string `json:"user_id"`
			}
			if !admin.ReadJSON(w, r, &b) {
				return
			}
			p, err := a.Manager.Get(r.Context(), r.PathValue("ref"))
			if err != nil {
				if errors.Is(err, project.ErrNotFound) {
					admin.WriteError(w, http.StatusNotFound, "project not found")
				} else {
					admin.WriteError(w, http.StatusInternalServerError, err.Error())
				}
				return
			}
			out := map[string]any{"role": b.Role}
			switch b.Role {
			case "postgres", "service_role":
				out["role"], out["apikey"], out["access_token"] = "postgres", p.ServiceKey, p.ServiceKey
			case "anon":
				out["apikey"], out["access_token"] = p.AnonKey, p.AnonKey
			case "authenticated":
				uid := b.UserID
				if uid == "" {
					uid = randomUUID()
				}
				if !uuidRe.MatchString(uid) {
					admin.WriteError(w, http.StatusBadRequest, "user_id must be a UUID")
					return
				}
				now := time.Now()
				tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
					"iss": "supabase", "ref": p.Ref, "aud": "authenticated", "role": "authenticated", "sub": uid,
					"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
				}).SignedString([]byte(p.JWTSecret))
				if err != nil {
					admin.WriteError(w, http.StatusInternalServerError, err.Error())
					return
				}
				out["apikey"], out["access_token"], out["user_id"] = p.AnonKey, tok, uid
			default:
				admin.WriteError(w, http.StatusBadRequest, "role must be postgres, anon or authenticated")
				return
			}
			admin.WriteJSON(w, http.StatusOK, out)
		})
	})
}

func randomUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
