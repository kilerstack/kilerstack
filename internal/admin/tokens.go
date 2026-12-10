package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kilerstack/kilerstack/internal/app"
)

func itoa(n int) string { return strconv.Itoa(n) }

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

// Token is the public part of an admin token.
type Token struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	ReadOnly   bool       `json:"read_only"`
	Projects   []string   `json:"projects"` // empty: every project
}

// TokenScope limits what a new token may do (scope.go). The zero value is a full token.
type TokenScope struct {
	ReadOnly bool     `json:"read_only"`
	Projects []string `json:"projects"`
}

// CreateToken makes an admin token. The returned string is shown once; only
// its hash is stored.
func CreateToken(ctx context.Context, meta *pgxpool.Pool, name string, scope TokenScope) (string, *Token, error) {
	raw := tokenPrefix + randomToken(32)
	t := &Token{Name: name, ReadOnly: scope.ReadOnly, Projects: scope.Projects}
	var projects []string
	if len(scope.Projects) > 0 {
		projects = scope.Projects
	}
	err := meta.QueryRow(ctx, `insert into admin_tokens(name, token_hash, read_only, projects) values($1,$2,$3,$4) returning id, created_at`,
		name, hashToken(raw), scope.ReadOnly, projects).Scan(&t.ID, &t.CreatedAt)
	if err != nil {
		return "", nil, err
	}
	return raw, t, nil
}

// ListTokens returns all tokens, newest first.
func ListTokens(ctx context.Context, meta *pgxpool.Pool) ([]Token, error) {
	rows, err := meta.Query(ctx, `select id, name, created_at, last_used_at, read_only, coalesce(projects, '{}') from admin_tokens order by id desc`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Token{}
	for rows.Next() {
		var t Token
		if err := rows.Scan(&t.ID, &t.Name, &t.CreatedAt, &t.LastUsedAt, &t.ReadOnly, &t.Projects); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeToken deletes a token. It reports whether one existed.
func RevokeToken(ctx context.Context, meta *pgxpool.Pool, id int64) (bool, error) {
	tag, err := meta.Exec(ctx, `delete from admin_tokens where id=$1`, id)
	return tag.RowsAffected() > 0, err
}

func (au *Auth) checkToken(r *http.Request, raw string) (*Principal, bool) {
	var id int64
	var last *time.Time
	p := &Principal{Kind: "token"}
	err := au.a.Manager.Meta.QueryRow(r.Context(),
		`select id, name, last_used_at, read_only, coalesce(projects, '{}') from admin_tokens where token_hash=$1`, hashToken(raw)).
		Scan(&id, &p.Name, &last, &p.ReadOnly, &p.Projects)
	if err != nil {
		return nil, false
	}
	if last == nil || time.Since(*last) > time.Minute {
		_, _ = au.a.Manager.Meta.Exec(r.Context(), `update admin_tokens set last_used_at=now() where id=$1`, id)
	}
	return p, true
}

func init() {
	Register("GET /api/admin/tokens", func(a *app.App) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ts, err := ListTokens(r.Context(), a.Manager.Meta)
			if err != nil {
				WriteError(w, http.StatusInternalServerError, err.Error())
				return
			}
			WriteJSON(w, http.StatusOK, map[string]any{"tokens": ts})
		})
	})
	Register("POST /api/admin/tokens", func(a *app.App) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Name string `json:"name"`
				TokenScope
			}
			if !ReadJSON(w, r, &body) {
				return
			}
			if body.Name == "" || len(body.Name) > 64 {
				WriteError(w, http.StatusBadRequest, "name is required (max 64 chars)")
				return
			}
			for _, ref := range body.Projects {
				if _, err := a.Manager.Get(r.Context(), ref); err != nil {
					WriteError(w, http.StatusBadRequest, "unknown project "+ref)
					return
				}
			}
			raw, t, err := CreateToken(r.Context(), a.Manager.Meta, body.Name, body.TokenScope)
			if err != nil {
				WriteError(w, http.StatusInternalServerError, err.Error())
				return
			}
			WriteJSON(w, http.StatusCreated, map[string]any{"token": raw, "id": t.ID, "name": t.Name, "created_at": t.CreatedAt,
				"read_only": t.ReadOnly, "projects": t.Projects})
		})
	})
	Register("DELETE /api/admin/tokens/{id}", func(a *app.App) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil {
				WriteError(w, http.StatusBadRequest, "bad token id")
				return
			}
			ok, err := RevokeToken(r.Context(), a.Manager.Meta, id)
			switch {
			case err != nil:
				WriteError(w, http.StatusInternalServerError, err.Error())
			case !ok:
				WriteError(w, http.StatusNotFound, "token not found")
			default:
				w.WriteHeader(http.StatusNoContent)
			}
		})
	})
}
