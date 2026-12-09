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
}

// CreateToken makes an admin token. The returned string is shown once; only
// its hash is stored.
func CreateToken(ctx context.Context, meta *pgxpool.Pool, name string) (string, *Token, error) {
	raw := tokenPrefix + randomToken(32)
	t := &Token{Name: name}
	err := meta.QueryRow(ctx, `insert into admin_tokens(name, token_hash) values($1,$2) returning id, created_at`,
		name, hashToken(raw)).Scan(&t.ID, &t.CreatedAt)
	if err != nil {
		return "", nil, err
	}
	return raw, t, nil
}

// ListTokens returns all tokens, newest first.
func ListTokens(ctx context.Context, meta *pgxpool.Pool) ([]Token, error) {
	rows, err := meta.Query(ctx, `select id, name, created_at, last_used_at from admin_tokens order by id desc`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Token{}
	for rows.Next() {
		var t Token
		if err := rows.Scan(&t.ID, &t.Name, &t.CreatedAt, &t.LastUsedAt); err != nil {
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

func (au *Auth) checkToken(r *http.Request, raw string) (string, bool) {
	var id int64
	var name string
	var last *time.Time
	err := au.a.Manager.Meta.QueryRow(r.Context(),
		`select id, name, last_used_at from admin_tokens where token_hash=$1`, hashToken(raw)).Scan(&id, &name, &last)
	if err != nil {
		return "", false
	}
	if last == nil || time.Since(*last) > time.Minute {
		_, _ = au.a.Manager.Meta.Exec(r.Context(), `update admin_tokens set last_used_at=now() where id=$1`, id)
	}
	return name, true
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
			}
			if !ReadJSON(w, r, &body) {
				return
			}
			if body.Name == "" || len(body.Name) > 64 {
				WriteError(w, http.StatusBadRequest, "name is required (max 64 chars)")
				return
			}
			raw, t, err := CreateToken(r.Context(), a.Manager.Meta, body.Name)
			if err != nil {
				WriteError(w, http.StatusInternalServerError, err.Error())
				return
			}
			WriteJSON(w, http.StatusCreated, map[string]any{"token": raw, "id": t.ID, "name": t.Name, "created_at": t.CreatedAt})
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
