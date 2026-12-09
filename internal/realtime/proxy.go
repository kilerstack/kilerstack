package realtime

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/project"
)

const gatewayPrefix = "/realtime/v1"

type ctxKey struct{}

// upstream is what the proxy needs for one request.
type upstream struct {
	path string // path inside the Realtime container
	host string // Host header: <ref>.<tenantHostSuffix>
}

// mapPath turns a gateway path (/realtime/v1/...) into a Realtime path, like
// Kong does in Supabase: /realtime/v1/websocket -> /socket/websocket and
// /realtime/v1/api/broadcast -> /api/broadcast. Everything else is refused:
// the tenant admin API (/api/tenants, ...) must never be reachable from outside.
func mapPath(p string) (string, bool) {
	rest, ok := strings.CutPrefix(p, gatewayPrefix)
	if !ok {
		return "", false
	}
	switch {
	case rest == "/websocket", rest == "/longpoll":
		return "/socket" + rest, true
	case rest == "/api/broadcast":
		return "/api/broadcast", true
	}
	return "", false
}

type handler struct {
	a  *app.App
	rp *httputil.ReverseProxy
}

func newHandler(a *app.App) (*handler, error) {
	target, err := url.Parse(apiURL(a.Cfg))
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	h := &handler{a: a}
	h.rp = &httputil.ReverseProxy{
		Transport: tr,
		Rewrite: func(pr *httputil.ProxyRequest) {
			u := pr.In.Context().Value(ctxKey{}).(*upstream)
			pr.SetURL(target)
			pr.Out.URL.Path = u.path
			pr.Out.URL.RawPath = ""
			// Realtime reads the tenant from the first label of Host.
			pr.Out.Host = u.host
			pr.SetXForwarded()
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
			writeErr(w, http.StatusBadGateway, "Realtime is unavailable")
		},
	}
	return h, nil
}

// ServeProject implements gateway.Handler.
func (h *handler) ServeProject(w http.ResponseWriter, r *http.Request, p *project.Project) {
	if h.a.Cfg.RealtimeBuiltin() {
		h.serveBuiltin(w, r, p)
		return
	}
	path, ok := mapPath(r.URL.Path)
	if !ok {
		writeErr(w, http.StatusNotFound, "Not found")
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
	err := svc.ensureKnown(ctx, h.a.Manager, p)
	cancel()
	if err != nil {
		h.a.Log.Warn("realtime tenant unavailable", "ref", p.Ref, "err", err)
		writeErr(w, http.StatusServiceUnavailable, "Realtime is not ready for this project")
		return
	}
	u := &upstream{path: path, host: tenantHost(p.Ref)}
	h.rp.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u)))
}

// writeErr writes the JSON error shape the gateway uses.
func writeErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
}
