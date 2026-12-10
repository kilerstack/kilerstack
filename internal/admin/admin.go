package admin

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/dbschema"
)

//go:embed sql/0010_admin_tokens.sql
var adminTokensSQL string

//go:embed sql/0011_admin_token_scopes.sql
var adminTokenScopesSQL string

func init() {
	dbschema.Register(dbschema.Migration{ID: "0010_admin_tokens", Target: dbschema.Meta, SQL: adminTokensSQL})
	dbschema.Register(dbschema.Migration{ID: "0011_admin_token_scopes", Target: dbschema.Meta, SQL: adminTokenScopesSQL})
}

// New builds the /api/admin/ handler: authentication first, then the
// registered routes (core routes use the same Register call as features).
// Only POST /api/admin/login is open.
func New(a *app.App) http.Handler {
	auth := NewAuth(a)
	sharedAuth.Store(auth)
	mux := http.NewServeMux()
	for _, r := range Routes() {
		mux.Handle(r.Pattern, r.Factory(a))
	}
	innerMux.Store(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodPost && r.URL.Path == "/api/admin/login" {
			auth.handleLogin(w, r)
			return
		}
		pr, status, msg := auth.Authenticate(r)
		if pr == nil {
			WriteError(w, status, msg)
			return
		}
		if ok, why := allowedByScope(pr, r); !ok {
			WriteError(w, http.StatusForbidden, why)
			return
		}
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, pr)))
	})
}

type principalKey struct{}

// PrincipalFrom returns who is calling. Handlers always run after
// authentication, so it is never nil there.
func PrincipalFrom(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalKey{}).(*Principal)
	return p
}

// WriteJSON writes v as JSON with a status code.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError writes {"message": msg} with a status code.
func WriteError(w http.ResponseWriter, status int, msg string) {
	WriteJSON(w, status, map[string]string{"message": msg})
}

// ReadJSON decodes a request body of at most 1 MB into v. An empty body is
// an error. On error it has already written the response and returns false.
func ReadJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

// innerMux is the route table that New built. The panel calls it in-process.
var innerMux atomic.Pointer[http.ServeMux]

// ServeLocal runs a registered admin route in this process, without the
// authentication step. The panel calls it after it checked its own session, so
// the panel never copies admin logic. r.URL.Path must be an /api/admin/ path.
func ServeLocal(w http.ResponseWriter, r *http.Request) {
	mux := innerMux.Load()
	if mux == nil {
		WriteError(w, http.StatusServiceUnavailable, "admin API is not ready")
		return
	}
	mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, &Principal{Kind: "panel"})))
}

// Result is the answer of Call.
type Result struct {
	Status int
	Header http.Header
	Body   []byte
}

// OK reports a 2xx status.
func (r *Result) OK() bool { return r.Status >= 200 && r.Status < 300 }

// JSON decodes the body into v.
func (r *Result) JSON(v any) error { return json.Unmarshal(r.Body, v) }

// Message returns the "message" field of an error body, or the raw text.
func (r *Result) Message() string {
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(r.Body, &m) == nil && m.Message != "" {
		return m.Message
	}
	return string(bytes.TrimSpace(r.Body))
}

// Call runs an admin route in-process and returns the whole answer. Pass the
// path with its query string. A nil body sends none. A JSON body is
// the caller's bytes; contentType may be empty for JSON.
func Call(ctx context.Context, method, target string, body []byte, contentType string) *Result {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://admin.local"+target, rd)
	if err != nil {
		return &Result{Status: http.StatusBadRequest, Body: []byte(`{"message":"bad request"}`)}
	}
	if body != nil {
		req.ContentLength = int64(len(body))
		if contentType == "" {
			contentType = "application/json"
		}
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	ServeLocal(rec, req)
	return &Result{Status: rec.Code, Header: rec.Header(), Body: rec.Body.Bytes()}
}

// CallJSON marshals in (when not nil) and calls the route.
func CallJSON(ctx context.Context, method, target string, in any) *Result {
	if in == nil {
		return Call(ctx, method, target, nil, "")
	}
	b, _ := json.Marshal(in)
	return Call(ctx, method, target, b, "application/json")
}
