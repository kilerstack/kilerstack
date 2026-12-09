package server

import (
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/project"
)

// tlsAsk answers Caddy's on-demand TLS "ask" request: 200 when kilerstack
// serves the domain, 404 otherwise. Caddy then issues a certificate only for
// the panel host and for existing projects, so nobody can make it request
// certificates for random names.
//
// Caddy calls this endpoint itself, without proxy headers. A request that
// came through Caddy from the internet carries X-Forwarded-For, so it is
// refused. Containers reach kilerstack over the Docker bridge, not loopback.
func tlsAsk(a *app.App) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		peer, _, _ := net.SplitHostPort(r.RemoteAddr)
		if ip := net.ParseIP(peer); ip == nil || !ip.IsLoopback() || r.Header.Get("X-Forwarded-For") != "" {
			http.NotFound(w, r)
			return
		}
		if allowedDomain(r, a) {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	}
}

func allowedDomain(r *http.Request, a *app.App) bool {
	base := strings.ToLower(a.Cfg.BaseDomain)
	domain := strings.ToLower(strings.TrimSuffix(r.URL.Query().Get("domain"), "."))
	if base == "" || domain == "" {
		return false
	}
	if domain == base {
		return true
	}
	ref, ok := strings.CutSuffix(domain, "."+base)
	if !ok || ref == "" || strings.Contains(ref, ".") {
		return false
	}
	_, err := a.Manager.Get(r.Context(), ref)
	if err != nil && !errors.Is(err, project.ErrNotFound) {
		a.Log.Error("tls ask: project lookup", "ref", ref, "err", err)
	}
	return err == nil
}
