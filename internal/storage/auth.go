package storage

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"

	"github.com/kilerstack/kilerstack/internal/project"
)

// Database roles a request may use. Any other role claim is refused.
const (
	RoleAnon          = "anon"
	RoleAuthenticated = "authenticated"
	RoleService       = "service_role"
)

// Actor is the caller of a storage request: a database role plus the JWT
// claims that RLS policies read (auth.uid(), auth.jwt()).
type Actor struct {
	Role   string
	Sub    string
	Email  string
	claims string // JSON for request.jwt.claims
}

// ServiceActor is the actor for panel and internal calls. It bypasses RLS.
func ServiceActor() *Actor {
	return &Actor{Role: RoleService, claims: `{"role":"service_role"}`}
}

// apply switches the transaction to the actor's role and claims.
func (a *Actor) apply(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select
		set_config('role', $1, true),
		set_config('request.jwt.claims', $2, true),
		set_config('request.jwt.claim.sub', $3, true),
		set_config('request.jwt.claim.role', $1, true),
		set_config('request.jwt.claim.email', $4, true)`,
		a.Role, a.claims, a.Sub, a.Email)
	return err
}

// ownerArg returns the value for the owner columns: the user id (uuid) or nil.
func (a *Actor) ownerArg() any {
	if a == nil || a.Sub == "" || !uuidRe.MatchString(a.Sub) {
		return nil
	}
	return a.Sub
}

// actorFromRequest builds the actor from the Authorization header. The
// gateway added "Bearer <apikey>" when the client sent no user token, so a
// plain supabase-js call is anon, a signed-in call is authenticated and a
// service key call is service_role. The signature must match the project
// secret. Requests without a header (signed URLs, public objects) are anon.
func actorFromRequest(r *http.Request, p *project.Project) (*Actor, *apiError) {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if h == "" {
		return &Actor{Role: RoleAnon, claims: `{"role":"anon"}`}, nil
	}
	tok, ok := strings.CutPrefix(h, "Bearer ")
	if !ok {
		tok, ok = strings.CutPrefix(h, "bearer ")
	}
	if !ok || strings.TrimSpace(tok) == "" {
		return nil, newErr(http.StatusUnauthorized, "invalid_jwt", "Invalid Authorization header")
	}
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(strings.TrimSpace(tok), claims,
		func(*jwt.Token) (any, error) { return []byte(p.JWTSecret), nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())
	if err != nil {
		return nil, newErr(http.StatusUnauthorized, "invalid_jwt", "Invalid JWT: "+briefJWTError(err))
	}
	role, _ := claims["role"].(string)
	switch role {
	case RoleAnon, RoleAuthenticated, RoleService:
	default:
		return nil, newErr(http.StatusForbidden, "Unauthorized", "The JWT has no usable role claim")
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		return nil, newErr(http.StatusUnauthorized, "invalid_jwt", "Invalid JWT claims")
	}
	a := &Actor{Role: role, claims: string(raw)}
	a.Sub, _ = claims["sub"].(string)
	a.Email, _ = claims["email"].(string)
	return a, nil
}

func briefJWTError(err error) string {
	switch {
	case errors.Is(err, jwt.ErrTokenExpired):
		return "token expired"
	case errors.Is(err, jwt.ErrTokenSignatureInvalid):
		return "signature invalid"
	default:
		return "token not accepted"
	}
}

// ---- signed URL tokens ----

// Token kinds. A download token never works for an upload and the reverse.
const (
	kindDownload = "download"
	kindUpload   = "upload"
)

type signedClaims struct {
	URL    string // "<bucket>/<name>"
	Kind   string
	Owner  string
	Upsert bool
	// Transform is the image options of a signed render URL, as a query string.
	Transform string
}

// signToken makes a signed URL token with the project JWT secret. It has no
// role claim, so the gateway never accepts it as an API key.
func signToken(p *project.Project, c signedClaims, ttl time.Duration) (string, error) {
	now := time.Now()
	m := jwt.MapClaims{
		"url":  c.URL,
		"kind": c.Kind,
		"iat":  now.Unix(),
		"exp":  now.Add(ttl).Unix(),
	}
	if c.Owner != "" {
		m["owner"] = c.Owner
	}
	if c.Upsert {
		m["upsert"] = true
	}
	if c.Transform != "" {
		m["transform"] = c.Transform
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, m).SignedString([]byte(p.JWTSecret))
}

// verifyToken checks signature, expiry, kind and that the token was made for
// exactly this bucket and object.
func verifyToken(p *project.Project, token, kind, bucket, name string) (*signedClaims, *apiError) {
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(token, claims,
		func(*jwt.Token) (any, error) { return []byte(p.JWTSecret), nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())
	if err != nil {
		return nil, newErr(http.StatusUnauthorized, "invalid_jwt", "Invalid token: "+briefJWTError(err))
	}
	got, _ := claims["url"].(string)
	k, _ := claims["kind"].(string)
	if k != kind || got != bucket+"/"+name {
		return nil, newErr(http.StatusUnauthorized, "invalid_jwt", "Invalid token: it was not issued for this object")
	}
	c := &signedClaims{URL: got, Kind: k}
	c.Owner, _ = claims["owner"].(string)
	c.Upsert, _ = claims["upsert"].(bool)
	c.Transform, _ = claims["transform"].(string)
	return c, nil
}
