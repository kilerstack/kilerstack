package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Prefixes that exist in Supabase but may have no registered handler yet.
// An unregistered one answers 501 instead of 404.
var knownFeatures = map[string]string{
	"/storage/v1":   "storage",
	"/functions/v1": "functions",
	"/realtime/v1":  "realtime",
}

type route struct {
	prefix string
	h      Handler
	skip   func(*http.Request) bool
}

// Gateway resolves the project of a request, checks the apikey and hands the
// request to the REST proxy, the Auth proxy or a registered feature handler.
type Gateway struct {
	app    *app.App
	routes []route // longest prefix first
	cache  *projectCache
	lim    *limiter
}

// New builds the public handler. Every Registrations() factory runs here.
func New(a *app.App) (*Gateway, error) {
	g := &Gateway{app: a, cache: &projectCache{m: map[string]cacheEntry{}}, lim: newLimiter()}
	px := newProxy()
	g.routes = append(g.routes,
		route{prefix: "/rest/v1", h: px.service("/rest/v1", func(p *project.Project) string { return p.RestURL() })},
		route{prefix: "/auth/v1", h: px.serviceWith("/auth/v1", func(p *project.Project) string { return p.AuthURL() },
			func(r *http.Request, p *project.Project) (http.Handler, error) {
				// builtin mode: GoTrue runs in this process
				if p.AuthMode != project.AuthBuiltin {
					return nil, nil
				}
				rt := a.Manager.AuthRuntime()
				if rt == nil {
					return nil, errors.New("builtin auth is not available in this build")
				}
				return rt.Handler(r.Context(), p)
			}),
			skip: authNeedsNoAPIKey},
	)
	for _, r := range Registrations() {
		h, err := r.Factory(a)
		if err != nil {
			return nil, errors.New("gateway " + r.Prefix + ": " + err.Error())
		}
		g.routes = append(g.routes, route{prefix: r.Prefix, h: h, skip: r.NeedsNoAPIKey})
	}
	sort.SliceStable(g.routes, func(i, j int) bool { return len(g.routes[i].prefix) > len(g.routes[j].prefix) })

	// A stop, delete or start must show up at once, not after the cache TTL.
	drop := func(_ context.Context, _ *project.Manager, p *project.Project) error {
		g.cache.drop(p.Ref)
		return nil
	}
	project.OnProjectStart(drop)
	project.OnProjectStop(drop)
	project.OnProjectDelete(drop)
	return g, nil
}

// authNeedsNoAPIKey lists the GoTrue paths a browser opens by redirect. A
// redirect cannot carry the apikey header. Only GET is a redirect: POST
// /auth/v1/verify (OTP check) needs the apikey, so the rate limit applies to it.
func authNeedsNoAPIKey(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	switch strings.TrimSuffix(r.URL.Path, "/") {
	case "/auth/v1/verify", "/auth/v1/callback", "/auth/v1/authorize":
		return true
	}
	return false
}

// IsProjectHost reports whether the Host header names a project in host mode
// (<ref>.<base_domain>). The server sends such requests to the gateway only,
// never to the admin API.
func (g *Gateway) IsProjectHost(r *http.Request) bool {
	_, ok := g.hostRef(r)
	return ok
}

func (g *Gateway) hostRef(r *http.Request) (string, bool) {
	base := strings.ToLower(g.app.Cfg.BaseDomain)
	if base == "" {
		return "", false
	}
	host := strings.ToLower(r.Host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	// "ref.base.example." (fully qualified, trailing dot) is the same host.
	host = strings.TrimSuffix(host, ".")
	suffix := "." + base
	if !strings.HasSuffix(host, suffix) {
		return "", false
	}
	ref := strings.TrimSuffix(host, suffix)
	if ref == "" || strings.Contains(ref, ".") {
		return "", false
	}
	return ref, true
}

// resolve returns the ref and the path inside the project ("/rest/v1/..."),
// still percent-encoded. ok is false when the request names no project.
func (g *Gateway) resolve(r *http.Request) (ref, path string, ok bool) {
	esc := r.URL.EscapedPath()
	if ref, ok := g.hostRef(r); ok {
		return ref, esc, true
	}
	if rest, found := strings.CutPrefix(esc, "/p/"); found {
		ref, path, _ := strings.Cut(rest, "/")
		if ref != "" {
			return ref, "/" + path, true
		}
	}
	return "", "", false
}

// ServeHTTP implements http.Handler.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setCORS(w)
	if isPreflight(r) {
		answerPreflight(w, r)
		return
	}
	ref, path, ok := g.resolve(r)
	if !ok {
		writeErr(w, http.StatusNotFound, "Not found", "Use /p/<ref>/... or <ref>.<base domain>.")
		return
	}
	p, err := g.cache.get(r.Context(), g.app.Manager, ref)
	if err != nil {
		if errors.Is(err, project.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "Project not found", "")
			return
		}
		g.app.Log.Error("gateway: project lookup", "ref", ref, "err", err)
		writeErr(w, http.StatusInternalServerError, "Internal error", "")
		return
	}
	if p.Status != project.StatusRunning {
		writeErr(w, http.StatusServiceUnavailable, "Project is not running", "status: "+p.Status)
		return
	}

	rt := g.match(path)
	if rt == nil {
		if name, known := knownFeatures[firstTwoSegments(path)]; known {
			writeErr(w, http.StatusNotImplemented, name+" is not available on this server", "")
			return
		}
		writeErr(w, http.StatusNotFound, "Not found", "")
		return
	}

	// The handler gets a copy whose path starts at the feature prefix.
	r2 := r.Clone(r.Context())
	r2.URL.RawPath = ""
	r2.URL.Path = unescapePath(path)
	if path != r2.URL.EscapedPath() {
		r2.URL.RawPath = path
	}
	r2.RequestURI = ""

	var afterAuth func(status int) // counts a failed sign-in or code check after the answer
	if rt.skip == nil || !rt.skip(r2) {
		key := apikeyOf(r2)
		if key == "" {
			writeErr(w, http.StatusUnauthorized, "No API key found in request",
				"No `apikey` request header or url param was found.")
			return
		}
		role, err := project.VerifyKey(p.JWTSecret, key)
		if err != nil || (role != "anon" && role != "service_role") {
			writeErr(w, http.StatusUnauthorized, "Invalid authentication credentials", "")
			return
		}
		// Brute-force and mail-flood protection. service_role is a trusted server.
		if role == "anon" {
			src := sourceKey(clientIP(r))
			if bucket, limit := authBucket(r2.Method, r2.URL.Path); bucket != "" {
				if ok, retry := g.lim.allow(ref+"|"+src+"|"+bucket, limit, authWindow, time.Now()); !ok {
					writeRateLimited(w, retry)
					return
				}
			}
			if bucket, limit, global, win := accountBucket(r2.Method, r2.URL.Path, r2.URL.RawQuery); bucket != "" {
				if id := accountID(r2); id != "" {
					pair, all := ref+"|"+id+"|"+bucket+"|"+src, ref+"|"+id+"|"+bucket
					now := time.Now()
					if bucket == "acct-mail" { // every request may send a mail: count it now
						if ok, retry := g.lim.allow(pair, limit, win, now); !ok {
							writeRateLimited(w, retry)
							return
						}
						if ok, retry := g.lim.allow(all, global, win, now); !ok {
							writeRateLimited(w, retry)
							return
						}
					} else { // passwords and codes: only failures count (see accountFailure)
						for _, k := range []struct {
							key   string
							limit int
						}{{pair, limit}, {all, global}} {
							if ok, retry := g.lim.peek(k.key, k.limit, win, now); !ok {
								writeRateLimited(w, retry)
								return
							}
						}
						afterAuth = func(status int) {
							switch {
							case accountFailure(status):
								g.lim.hit(pair, win, time.Now())
								g.lim.hit(all, win, time.Now())
							case status >= 200 && status < 300:
								g.lim.reset(pair)
							}
						}
					}
				}
			}
		}
		if strings.TrimSpace(r2.Header.Get("Authorization")) == "" {
			r2.Header.Set("Authorization", "Bearer "+key)
		}
	}
	rec := NewStatusRecorder(w)
	began := time.Now()
	rt.h.ServeProject(rec, r2, p)
	Stats.Record(ref, ServiceOf(path), rec.Status(), time.Since(began))
	if afterAuth != nil {
		afterAuth(rec.Status())
	}
}

func (g *Gateway) match(path string) *route {
	for i := range g.routes {
		pre := g.routes[i].prefix
		if path == pre || strings.HasPrefix(path, pre+"/") {
			return &g.routes[i]
		}
	}
	return nil
}

func firstTwoSegments(path string) string {
	parts := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 3)
	if len(parts) < 2 {
		return path
	}
	return "/" + parts[0] + "/" + parts[1]
}

func apikeyOf(r *http.Request) string {
	if k := strings.TrimSpace(r.Header.Get("apikey")); k != "" {
		return k
	}
	return strings.TrimSpace(r.URL.Query().Get("apikey"))
}

// writeErr writes the JSON error shape Kong gives in Supabase.
func writeErr(w http.ResponseWriter, status int, msg, hint string) {
	body := map[string]string{"message": msg}
	if hint != "" {
		body["hint"] = hint
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// ---- project cache ----

const cacheTTL = 2 * time.Second

type cacheEntry struct {
	p       *project.Project
	expires time.Time
}

// projectCache keeps project rows for a short time, so a request does not
// cost a meta DB query. Lifecycle hooks drop entries early.
type projectCache struct {
	mu sync.Mutex
	m  map[string]cacheEntry
}

func (c *projectCache) get(ctx context.Context, m *project.Manager, ref string) (*project.Project, error) {
	c.mu.Lock()
	e, ok := c.m[ref]
	c.mu.Unlock()
	if ok && time.Now().Before(e.expires) {
		return e.p, nil
	}
	p, err := m.Get(ctx, ref)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if len(c.m) > 1024 {
		c.m = map[string]cacheEntry{}
	}
	c.m[ref] = cacheEntry{p: p, expires: time.Now().Add(cacheTTL)}
	c.mu.Unlock()
	return p, nil
}

func (c *projectCache) drop(ref string) {
	c.mu.Lock()
	delete(c.m, ref)
	c.mu.Unlock()
}
