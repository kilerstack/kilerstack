// Package admin serves /api/admin/*, the API behind the panel and the CLI.
//
// Feature packages add routes from init():
//
//	func init() {
//		admin.Register("GET /api/admin/projects/{ref}/buckets", func(a *app.App) http.Handler {
//			return bucketsHandler{a}
//		})
//	}
//
// The pattern uses net/http ServeMux syntax. The admin layer checks the admin
// token or session cookie before it calls the handler.
package admin

import (
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/kilerstack/kilerstack/internal/app"
)

// Factory builds a handler when the server starts.
type Factory func(a *app.App) http.Handler

// Route is one registered pattern.
type Route struct {
	Pattern string
	Factory Factory
}

var (
	mu     sync.Mutex
	routes = map[string]Route{}
)

// Register adds a route. It panics on a duplicate pattern or a pattern that
// is outside /api/admin/. Call it from init().
func Register(pattern string, f Factory) {
	_, path, ok := strings.Cut(pattern, " ")
	if !ok {
		path = pattern
	}
	if !strings.HasPrefix(path, "/api/admin/") || f == nil {
		panic("admin: bad route " + pattern)
	}
	mu.Lock()
	defer mu.Unlock()
	if _, dup := routes[pattern]; dup {
		panic("admin: duplicate route " + pattern)
	}
	routes[pattern] = Route{Pattern: pattern, Factory: f}
}

// Routes lists the registered routes, sorted by pattern.
func Routes() []Route {
	mu.Lock()
	defer mu.Unlock()
	out := make([]Route, 0, len(routes))
	for _, r := range routes {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Pattern < out[j].Pattern })
	return out
}
