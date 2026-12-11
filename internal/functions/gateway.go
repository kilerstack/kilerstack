package functions

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/functions/runner"
	"github.com/kilerstack/kilerstack/internal/gateway"
	"github.com/kilerstack/kilerstack/internal/project"
)

const prefix = "/functions/v1"

func init() {
	// The gateway checks the apikey for most routes. A function with
	// verify_jwt=false must work without any key, so this route skips the
	// gateway check and handler.ServeProject applies verify_jwt itself.
	gateway.Register(prefix, func(a *app.App) (gateway.Handler, error) {
		return newHandler(shared(a.Manager)), nil
	}, gateway.SkipAPIKey(func(*http.Request) bool { return true }))
}

type handler struct {
	s  *Service
	rp *httputil.ReverseProxy
}

type ctxKey struct{}

type upstream struct {
	port    int
	path    string // decoded
	rawPath string // encoded, "" when equal to path
	token   string
	env     string // base64 JSON for X-Gb-Env
	net     string // X-Gb-Net; "" sends no header (any host)
	fn      string // "<ref>/<slug>" the gateway checked; the runtime verifies the path against it
}

func newHandler(s *Service) *handler {
	h := &handler{s: s}
	tr := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: time.Duration(s.limits.TimeoutMS)*time.Millisecond + 30*time.Second,
		ForceAttemptHTTP2:     false,
	}
	h.rp = &httputil.ReverseProxy{
		Transport:     tr,
		FlushInterval: -1, // stream server-sent events and chunked bodies at once
		Rewrite: func(pr *httputil.ProxyRequest) {
			u := pr.In.Context().Value(ctxKey{}).(*upstream)
			pr.SetURL(&url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", u.port)})
			pr.Out.URL.Path, pr.Out.URL.RawPath = u.path, u.rawPath
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			pr.Out.Host = pr.In.Host
			// Headers that start with x-gb- belong to kilerstack; a client cannot set them.
			for k := range pr.Out.Header {
				if strings.HasPrefix(strings.ToLower(k), "x-gb-") {
					delete(pr.Out.Header, k)
				}
			}
			pr.Out.Header.Set("X-Gb-Version", u.token)
			pr.Out.Header.Set("X-Gb-Env", u.env)
			pr.Out.Header.Set("X-Gb-Fn", u.fn)
			if u.net != "" {
				pr.Out.Header.Set(runner.NetHeader, u.net)
			}
			pr.Out.Header.Set(runner.SigHeader, runner.Sign(s.sigKey, u.fn, u.token, u.env, u.net))
			pr.SetXForwarded()
		},
		ModifyResponse: func(resp *http.Response) error {
			// The gateway owns CORS: functions often add their own headers.
			for k := range resp.Header {
				if strings.HasPrefix(strings.ToLower(k), "access-control-") {
					delete(resp.Header, k)
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil {
				return // client went away
			}
			h.s.markDown() // check the container before the next request
			writeErr(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Function runtime is unavailable")
		},
	}
	return h
}

// ServeProject handles /functions/v1/<slug>[/...] of a running project.
func (h *handler) ServeProject(w http.ResponseWriter, r *http.Request, p *project.Project) {
	esc := strings.TrimPrefix(r.URL.EscapedPath(), prefix)
	slug, tail, _ := strings.Cut(strings.TrimPrefix(esc, "/"), "/")
	if slug == "" || !slugRe.MatchString(slug) {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "Requested function was not found")
		return
	}
	if tail != "" {
		tail = "/" + tail
	}
	// Dot segments would let the runtime (WHATWG URL parsing) run another
	// function than the one verify_jwt was checked for, or one of another
	// project. Refuse them instead of rewriting the path.
	if badTail(tail) {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "Invalid function path")
		return
	}
	if strings.HasSuffix(esc, "/") && tail == "" {
		tail = "/"
	}

	ctx := r.Context()
	fn, err := h.s.lookup(ctx, p.Ref, slug)
	if err != nil {
		h.s.m.Log.Error("functions: lookup", "ref", p.Ref, "slug", slug, "err", err)
		writeErr(w, http.StatusInternalServerError, "INTERNAL", "Internal error")
		return
	}
	if fn == nil {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "Requested function was not found")
		return
	}
	// A UI function of a plugin answers only the plugin UI route (CallOwned), never a client.
	if fn.Owner != "" {
		env, err := h.s.functionEnv(ctx, p, fn)
		if err != nil {
			h.s.m.Log.Error("functions: env", "ref", p.Ref, "err", err)
			writeErr(w, http.StatusInternalServerError, "INTERNAL", "Internal error")
			return
		}
		if env.uiOnly {
			writeErr(w, http.StatusNotFound, "NOT_FOUND", "Requested function was not found")
			return
		}
	}
	// Count the call for the Overview charts (metrics_counter.go).
	began := time.Now()
	rec := gateway.NewStatusRecorder(w)
	w = rec
	defer func() {
		st := rec.Status()
		h.s.metrics.record(p.Ref, slug, r.Method, strings.TrimPrefix(r.URL.Path, prefix+"/"+slug), st, time.Since(began))
	}()

	// A function of a disabled plugin does not run.
	if fn.Disabled {
		writeErr(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "This function is disabled (its plugin is disabled)")
		return
	}
	// Like the apikey check of other routes: no Authorization header means
	// the apikey acts as the bearer token.
	if strings.TrimSpace(r.Header.Get("Authorization")) == "" {
		if k := apikeyOf(r); k != "" {
			r.Header.Set("Authorization", "Bearer "+k)
		}
	}
	if fn.VerifyJWT {
		if status, msg := checkJWT(p.JWTSecret, r.Header.Get("Authorization")); status != 0 {
			writeErr(w, status, status, msg)
			return
		}
	}
	up, gerr := h.s.upstreamFor(ctx, p, fn, tail)
	if gerr != nil {
		writeErr(w, gerr.status, gerr.code, gerr.msg)
		return
	}
	h.rp.ServeHTTP(w, r.WithContext(context.WithValue(ctx, ctxKey{}, up)))
}

// gwError is a refusal of the gateway: status, code and message.
type gwError struct {
	status int
	code   string
	msg    string
}

func (e *gwError) Error() string { return e.msg }

// upstreamFor builds what the runtime needs for one call of fn: the env, the
// network list and the version token. tail is the path after the slug.
func (s *Service) upstreamFor(ctx context.Context, p *project.Project, fn *Function, tail string) (*upstream, *gwError) {
	env, err := s.functionEnv(ctx, p, fn)
	if err != nil {
		s.m.Log.Error("functions: env", "ref", p.Ref, "err", err)
		return nil, &gwError{http.StatusInternalServerError, "INTERNAL", "Internal error"}
	}
	// Only the builtin runtime can hold a function to its network list. The
	// container runtime does not run a function that has one (fail closed).
	if fn.NetAllow != nil && !s.builtin {
		return nil, &gwError{http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE",
			"This function has a network list, which needs KILERSTACK_FUNCTIONS=builtin"}
	}
	var netHdr string
	if s.builtin {
		allow := fn.NetAllow
		if len(env.net) > 0 { // an owned function also reaches what its owner adds (the database)
			allow = append(append([]string{}, fn.NetAllow...), env.net...)
		}
		netHdr = netHeader(allow, s.internalProjectURL(ctx, p.Ref), fn.Isolated)
	}
	if err := s.EnsureRuntime(ctx); err != nil {
		s.m.Log.Error("functions: runtime", "err", err)
		return nil, &gwError{http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Function runtime is unavailable"}
	}
	up := &upstream{port: int(s.port.Load()), token: versionToken(fn, env, netHdr), env: env.header, net: netHdr, fn: p.Ref + "/" + fn.Slug}
	esc := "/" + p.Ref + "/" + fn.Slug + tail
	up.path = unescape(esc)
	if esc != up.path {
		up.rawPath = esc
	}
	return up, nil
}

// checkJWT validates "Bearer <jwt>" against the project secret: HS256
// signature, expiry and a role claim. Any role passes (anon, authenticated,
// service_role), like verify_jwt in Supabase. It returns 0 when the token is fine.
func checkJWT(secret, authorization string) (status int, message string) {
	tok, ok := strings.CutPrefix(strings.TrimSpace(authorization), "Bearer ")
	if !ok {
		tok, ok = strings.CutPrefix(strings.TrimSpace(authorization), "bearer ")
	}
	tok = strings.TrimSpace(tok)
	if authorization == "" {
		return http.StatusUnauthorized, "Missing authorization header"
	}
	if !ok || tok == "" {
		return http.StatusUnauthorized, "Invalid JWT"
	}
	if _, err := project.VerifyKey(secret, tok); err != nil {
		return http.StatusUnauthorized, "Invalid JWT"
	}
	return 0, ""
}

func apikeyOf(r *http.Request) string {
	if k := strings.TrimSpace(r.Header.Get("apikey")); k != "" {
		return k
	}
	return strings.TrimSpace(r.URL.Query().Get("apikey"))
}

// badTail reports whether the part of the path after the function slug has a
// dot segment (".", "..", "%2e%2e", ...), a backslash or a control character.
func badTail(tail string) bool {
	dec := unescape(tail)
	if strings.ContainsAny(tail, "\\") || strings.ContainsAny(dec, "\\") {
		return true
	}
	for _, c := range dec {
		if c < 0x20 || c == 0x7f {
			return true
		}
	}
	for _, seg := range strings.Split(dec, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func unescape(p string) string {
	if u, err := url.PathUnescape(p); err == nil {
		return u
	}
	return p
}

// writeErr writes the error shape Supabase gives. code is a string for
// runtime errors and the status number for JWT errors.
func writeErr(w http.ResponseWriter, status int, code any, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "message": msg})
}
