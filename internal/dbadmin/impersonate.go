package dbadmin

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/kilerstack/kilerstack/internal/pg"
)

// execQuerier is what pgx.Tx and *pgx.Conn have in common.
type execQuerier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Impersonate switches the open transaction to one of Roles (postgres,
// service_role, authenticated, anon) the way PostgREST does: it sets the JWT
// claims that auth.uid(), auth.jwt() and friends read, then SET LOCAL ROLE.
// Call it inside a transaction: every setting is local to it.
//
// userID only counts for role authenticated. It must be a UUID; when an auth
// user with that id exists, its e-mail goes into the claims. Both the Table Editor and the SQL
// editor use this function, so "run as <role>" means the same in both.
func Impersonate(ctx context.Context, q execQuerier, role, userID string) error {
	return impersonate(ctx, q, role, userID, true)
}

// impersonate sets role and claims for the transaction (local) or the session.
func impersonate(ctx context.Context, q execQuerier, role, userID string, local bool) error {
	scope := "local "
	if !local {
		scope = ""
	}
	if role == "" {
		role = "postgres"
	}
	if !validRole(role) {
		return fmt.Errorf("role must be one of postgres, service_role, authenticated or anon")
	}
	if role != "postgres" {
		claims := map[string]any{"role": role, "aud": "authenticated"}
		if role == "authenticated" && userID != "" {
			if !uuidRe.MatchString(userID) {
				return fmt.Errorf("user id must be a UUID")
			}
			// The e-mail is a convenience for policies that read auth.jwt() ->> 'email'.
			// A UUID with no user row still works: the caller may test an id on purpose.
			var email *string
			if err := q.QueryRow(ctx, `select email from auth.users where id = $1::uuid`, userID).Scan(&email); err != nil && err != pgx.ErrNoRows {
				return err
			}
			claims["sub"] = userID
			if email != nil {
				claims["email"] = *email
			}
		}
		cj, _ := json.Marshal(claims)
		settings := [][2]string{{"request.jwt.claims", string(cj)}, {"request.jwt.claim.role", role}}
		if sub, ok := claims["sub"].(string); ok {
			settings = append(settings, [2]string{"request.jwt.claim.sub", sub})
		}
		if email, ok := claims["email"].(string); ok {
			settings = append(settings, [2]string{"request.jwt.claim.email", email})
		}
		for _, kv := range settings {
			if _, err := q.Exec(ctx, `select set_config($1, $2, $3)`, kv[0], kv[1], local); err != nil {
				return err
			}
		}
	}
	if _, err := q.Exec(ctx, "set "+scope+`search_path = "$user", public, extensions`); err != nil {
		return err
	}
	_, err := q.Exec(ctx, "set "+scope+"role "+pg.QuoteIdent(role))
	return err
}
