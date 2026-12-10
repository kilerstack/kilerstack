package server

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/app"
)

// Health checks answer GET /healthz/<name> for an external uptime check:
// 200 when fine, 503 when not. The answer is public, so a check returns only
// what an outsider may see (no refs, names or paths). Register from init():
//
//	server.RegisterHealth("backup", func(ctx context.Context, a *app.App) (bool, any) { ... })
type healthFunc func(ctx context.Context, a *app.App) (ok bool, public any)

var (
	healthMu sync.Mutex
	health   = map[string]healthFunc{}
)

// RegisterHealth adds the check /healthz/<name>.
func RegisterHealth(name string, fn func(ctx context.Context, a *app.App) (bool, any)) {
	healthMu.Lock()
	defer healthMu.Unlock()
	health[name] = fn
}

func healthHandler(a *app.App) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		healthMu.Lock()
		fn := health[r.PathValue("name")]
		healthMu.Unlock()
		if fn == nil {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		ok, body := fn(ctx, a)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(body)
	})
}
