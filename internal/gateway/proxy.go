package gateway

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/project"
)

type ctxKey struct{}

// target is what the proxy needs for one request.
type target struct {
	// inproc, when set, serves the request in this process instead of
	// dialing base (builtin auth).
	inproc  http.Handler
	base    *url.URL
	path    string // upstream path, decoded
	rawPath string // upstream path, encoded ("" when equal to path)
}

// proxy is one ReverseProxy shared by REST and Auth. The target travels in
// the request context. ReverseProxy passes WebSocket upgrades through.
type proxy struct{ rp *httputil.ReverseProxy }

func newProxy() *proxy {
	tr := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
		ForceAttemptHTTP2:     false,
	}
	px := &proxy{}
	px.rp = &httputil.ReverseProxy{
		Transport: inprocTransport{next: tr},
		Rewrite: func(pr *httputil.ProxyRequest) {
			t := pr.In.Context().Value(ctxKey{}).(*target)
			pr.SetURL(t.base)
			pr.Out.URL.Path = t.path
			pr.Out.URL.RawPath = t.rawPath
			pr.Out.URL.RawQuery = dropAPIKeyParam(pr.In.URL.RawQuery)
			setForwarded(pr)
		},
		ModifyResponse: func(resp *http.Response) error {
			// The gateway owns CORS. Two sets of headers would break browsers.
			for k := range resp.Header {
				if strings.HasPrefix(strings.ToLower(k), "access-control-") {
					resp.Header.Del(k)
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() != nil {
				return // client went away
			}
			writeErr(w, http.StatusBadGateway, "Upstream service unavailable", "")
		},
	}
	return px
}

// service returns a Handler that proxies to the container of a project. The
// stripPrefix ("/rest/v1") is removed: PostgREST and GoTrue serve at "/".
func (px *proxy) service(stripPrefix string, base func(*project.Project) string) Handler {
	return px.serviceWith(stripPrefix, base, nil)
}

// serviceWith is service with an optional in-process handler per project. When
// inproc returns a handler, the request goes to it through the same reverse
// proxy (same headers, same CORS and X-Forwarded-* rules) and not to base.
func (px *proxy) serviceWith(stripPrefix string, base func(*project.Project) string,
	inproc func(*http.Request, *project.Project) (http.Handler, error)) Handler {
	return HandlerFunc(func(w http.ResponseWriter, r *http.Request, p *project.Project) {
		u, err := url.Parse(base(p))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "Internal error", "")
			return
		}
		esc := strings.TrimPrefix(r.URL.EscapedPath(), stripPrefix)
		if esc == "" {
			esc = "/"
		}
		t := &target{base: u, path: unescapePath(esc)}
		if inproc != nil {
			h, err := inproc(r, p)
			if err != nil {
				writeErr(w, http.StatusBadGateway, "Upstream service unavailable", "")
				return
			}
			t.inproc = h
		}
		if esc != t.path {
			t.rawPath = esc
		}
		px.rp.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, t)))
	})
}

// dropAPIKeyParam removes apikey=... from a raw query. PostgREST would take
// it for a column filter. Other parameters keep their exact bytes.
func dropAPIKeyParam(raw string) string {
	if raw == "" || !strings.Contains(raw, "apikey=") {
		return raw
	}
	parts := strings.Split(raw, "&")
	out := parts[:0]
	for _, p := range parts {
		if !strings.HasPrefix(p, "apikey=") {
			out = append(out, p)
		}
	}
	return strings.Join(out, "&")
}

// setForwarded sets X-Forwarded-*. When the peer is a loopback proxy (Caddy
// on the same host) its X-Forwarded-* headers are kept and extended. A
// direct client cannot forge them.
func setForwarded(pr *httputil.ProxyRequest) {
	peer, _, _ := net.SplitHostPort(pr.In.RemoteAddr)
	if ip := net.ParseIP(peer); ip != nil && ip.IsLoopback() && pr.In.Header.Get("X-Forwarded-For") != "" {
		pr.Out.Header["X-Forwarded-For"] = []string{pr.In.Header.Get("X-Forwarded-For") + ", " + peer}
		for _, h := range []string{"X-Forwarded-Host", "X-Forwarded-Proto"} {
			if v := pr.In.Header.Get(h); v != "" {
				pr.Out.Header.Set(h, v)
			}
		}
		return
	}
	pr.SetXForwarded()
}

// inprocTransport sends a request to its in-process handler when the target
// has one, and to the network otherwise.
type inprocTransport struct{ next http.RoundTripper }

func (t inprocTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if tg, ok := req.Context().Value(ctxKey{}).(*target); ok && tg.inproc != nil {
		return project.HandlerTransport{H: tg.inproc}.RoundTrip(req)
	}
	return t.next.RoundTrip(req)
}
