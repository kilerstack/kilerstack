// Package gateway routes public requests to the right project service.
//
// Feature packages (storage, functions, realtime) plug in from init():
//
//	func init() {
//		gateway.Register("/storage/v1", func(a *app.App) (gateway.Handler, error) {
//			return newStorage(a), nil
//		}, gateway.SkipAPIKey(isPublicObject))
//	}
//
// The gateway resolves the project (host mode <ref>.<base_domain> or path
// mode /p/<ref>), checks the apikey, adds the Authorization header and then
// calls the handler. The handler sees the path with the project prefix
// removed, so it still starts with the registered prefix.
package gateway

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/project"
)

// Handler serves one request of one project.
type Handler interface {
	ServeProject(w http.ResponseWriter, r *http.Request, p *project.Project)
}

// HandlerFunc adapts a function to Handler.
type HandlerFunc func(w http.ResponseWriter, r *http.Request, p *project.Project)

// ServeProject calls f.
func (f HandlerFunc) ServeProject(w http.ResponseWriter, r *http.Request, p *project.Project) {
	f(w, r, p)
}

// Factory builds a handler when the server starts.
type Factory func(a *app.App) (Handler, error)

// Registration is one registered route prefix.
type Registration struct {
	Prefix  string
	Factory Factory
	// NeedsNoAPIKey reports requests that skip apikey checks (public objects,
	// signed URLs). Nil means every request needs the apikey.
	NeedsNoAPIKey func(r *http.Request) bool
}

// Option changes a registration.
type Option func(*Registration)

// SkipAPIKey sets the predicate for requests that need no apikey.
func SkipAPIKey(f func(r *http.Request) bool) Option {
	return func(r *Registration) { r.NeedsNoAPIKey = f }
}

var (
	mu   sync.Mutex
	regs = map[string]Registration{}
)

// Register adds a route prefix such as "/storage/v1". It panics on a
// duplicate or malformed prefix. Call it from init().
func Register(prefix string, f Factory, opts ...Option) {
	if !strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/") || f == nil {
		panic(fmt.Sprintf("gateway: bad registration %q", prefix))
	}
	r := Registration{Prefix: prefix, Factory: f}
	for _, o := range opts {
		o(&r)
	}
	mu.Lock()
	defer mu.Unlock()
	if _, dup := regs[prefix]; dup {
		panic("gateway: duplicate prefix " + prefix)
	}
	regs[prefix] = r
}

// Registrations lists the registered prefixes, sorted.
func Registrations() []Registration {
	mu.Lock()
	defer mu.Unlock()
	out := make([]Registration, 0, len(regs))
	for _, r := range regs {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Prefix < out[j].Prefix })
	return out
}
