// Package server runs `kilerstack serve`.
package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/gateway"
	"github.com/kilerstack/kilerstack/internal/panel"
)

// Run reconciles projects and serves HTTP until ctx ends. Project containers
// keep running after Run returns.
func Run(ctx context.Context, a *app.App) error {
	if err := a.Manager.Reconcile(ctx); err != nil {
		a.Log.Error("reconcile finished with errors", "err", err)
	}
	gw, err := gateway.New(a)
	if err != nil {
		return err
	}
	startBackground(ctx, a)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.Handle("GET /healthz/{name}", healthHandler(a))
	mux.Handle("GET /api/internal/tls-ask", tlsAsk(a))
	mux.Handle("/api/admin/", admin.New(a))
	mux.Handle("/p/", panelOriginSandbox(gw))
	mux.Handle("/", panel.New(a))
	// A project host (<ref>.<base domain>) goes to the gateway only. It must
	// never reach /api/admin or other panel routes, whatever the path says.
	top := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gw.IsProjectHost(r) {
			gw.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
	srv := &http.Server{Handler: top, ReadHeaderTimeout: 15 * time.Second}

	listeners, err := listeners(ctx, a)
	if err != nil {
		return err
	}
	errc := make(chan error, len(listeners))
	for _, l := range listeners {
		a.Log.Info("listening", "addr", l.Addr().String())
		go func(l net.Listener) { errc <- srv.Serve(l) }(l)
	}
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(sctx)
}

// listeners opens the main address. On Linux it also listens on the Docker
// bridge gateway of the instance network, because a container cannot reach
// the host's 127.0.0.1 there (KILERSTACK_INTERNAL_URL points at that address).
func listeners(ctx context.Context, a *app.App) ([]net.Listener, error) {
	var lc net.ListenConfig
	main, err := lc.Listen(ctx, "tcp", a.Cfg.Listen)
	if err != nil {
		return nil, err
	}
	out := []net.Listener{main}
	host, _, _ := net.SplitHostPort(a.Cfg.Listen)
	if runtime.GOOS != "linux" || host == "0.0.0.0" || host == "::" || host == "" {
		return out, nil
	}
	ip := a.Cluster.GatewayIP(ctx)
	if ip == "" || ip == host {
		return out, nil
	}
	extra, err := lc.Listen(ctx, "tcp", net.JoinHostPort(ip, strconv.Itoa(a.Cfg.ListenPort())))
	if err != nil {
		a.Log.Warn("cannot listen on the docker bridge address; containers cannot reach kilerstack", "ip", ip, "err", err)
		return out, nil
	}
	return append(out, extra), nil
}

// panelOriginSandbox serves path-mode project URLs (/p/<ref>/...) that arrive on
// the panel host. There a response shares the panel's origin: an HTML page
// from an Edge Function (or any project route) could run script that calls
// /api/admin with the panel session cookie. The sandbox CSP gives such a page
// an opaque origin (no cookies, no storage of the panel). API clients
// (supabase-js, fetch) ignore CSP, so nothing else changes. Project hosts
// (<ref>.<base domain>) do not pass here: they have their own origin.
func panelOriginSandbox(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Content-Security-Policy", "sandbox allow-scripts allow-forms allow-popups allow-downloads")
		next.ServeHTTP(w, r)
	})
}
