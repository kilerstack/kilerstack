package plugin

// The user picker of a ui form (field type "user"): the panel searches
// auth.users by e-mail or id. The search runs as the plugin login in a
// read-only transaction, so it finds only what the plugin's read permission
// grants: a plugin without read:auth.users gets a plain uuid field.

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/admin"
)

func init() {
	route("GET /api/admin/projects/{ref}/plugins/{id}/users", (*Service).apiUsers)
}

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// UserAccess says what the plugin may read of auth.users: ids, and e-mails.
func UserAccess(m *Manifest) (ids, emails bool) {
	for _, p := range m.Perms() {
		if p.Kind != PermRead || p.QualifiedTable() != "auth.users" {
			continue
		}
		if p.Columns == nil {
			return true, true
		}
		ids = ids || slices.Contains(p.Columns, "id")
		emails = emails || slices.Contains(p.Columns, "email")
	}
	return ids, ids && emails
}

// UserHit is one found user.
type UserHit struct {
	ID    string `json:"id"`
	Email string `json:"email,omitempty"`
}

// SearchUsers finds at most 10 users by e-mail (part of it) or exact id.
func (s *Service) SearchUsers(ctx context.Context, ref, id, q string) ([]UserHit, bool, error) {
	p, err := s.m.Get(ctx, ref)
	if err != nil {
		return nil, false, err
	}
	rec, err := s.installed(ctx, ref, id)
	if err != nil {
		return nil, false, err
	}
	ids, emails := UserAccess(rec.Manifest)
	if !ids {
		return nil, false, refuse(403, "plugin %s has no read:auth.users permission: its user fields take a user id", id)
	}
	q = strings.TrimSpace(q)
	out := []UserHit{}
	if q == "" || len(q) > 200 || (!emails && !uuidRe.MatchString(q)) {
		return out, emails, nil
	}
	if err := s.ensureLoginFresh(ctx, p, id); err != nil {
		return nil, false, err
	}
	err = s.withLogin(ctx, p, id, 5*time.Second, func(conn *pgx.Conn) error {
		return pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			var rows pgx.Rows
			var err error
			switch {
			case uuidRe.MatchString(q) && emails:
				rows, err = tx.Query(ctx, `select id::text, coalesce(email, '') from auth.users where id = $1::uuid`, q)
			case uuidRe.MatchString(q):
				rows, err = tx.Query(ctx, `select id::text, '' from auth.users where id = $1::uuid`, q)
			default:
				pat := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(q) + "%"
				rows, err = tx.Query(ctx, `select id::text, coalesce(email, '') from auth.users where email ilike $1 order by email limit 10`, pat)
			}
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var h UserHit
				if err := rows.Scan(&h.ID, &h.Email); err != nil {
					return err
				}
				out = append(out, h)
			}
			return rows.Err()
		})
	})
	if err != nil {
		return nil, false, refuse(400, "user search: %s", sqlMessage(err))
	}
	return out, emails, nil
}

// GET /api/admin/projects/{ref}/plugins/{id}/users?q=<e-mail part or id>
// A read: it runs as the plugin login, read-only.
func (s *Service) apiUsers(w http.ResponseWriter, r *http.Request) {
	id, ok := pluginID(w, r)
	if !ok {
		return
	}
	if s.project(w, r) == nil {
		return
	}
	hits, emails, err := s.SearchUsers(r.Context(), r.PathValue("ref"), id, r.URL.Query().Get("q"))
	if err != nil {
		s.writeErr(w, err)
		return
	}
	admin.WriteJSON(w, http.StatusOK, map[string]any{"users": hits, "email": emails})
}
