// Package pgnet is the kilerstack replacement for the pg_net extension.
//
// pg_net installs in a project database but never sends a request there. The
// template migration 0410_pgnet creates the pg_net 0.20 API in schema "net"
// (net.http_get, net.http_post, net.http_delete, net._http_response, ...).
// The functions only queue a request. This package sends it: one worker per
// running project reads net.http_request_queue, sends the request with a
// timeout, a response size limit and an SSRF guard, and writes the answer to
// net._http_response.
//
// The worker starts when `kilerstack serve` builds the admin API, and for every
// project that starts later. The CLI never starts workers.
//
// Settings (environment):
//
//	KILERSTACK_NET_ALLOW        comma-separated host:port list that may be reached
//	                          although it is in a private network (default: none)
//	KILERSTACK_NET_MAX_RESPONSE largest response body kept, in bytes (default 1048576)
package pgnet

import (
	"context"
	_ "embed"
	"net/http"
	"strconv"
	"sync"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/app"
	"github.com/kilerstack/kilerstack/internal/dbschema"
	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/project"
)

//go:embed sql/0410_pgnet.sql
var pgnetSQL string

func init() {
	dbschema.Register(dbschema.Migration{ID: "0410_pgnet", Target: dbschema.Template, SQL: pgnetSQL})
	project.OnProjectStart(svc.onStart)
	project.OnProjectStop(svc.onStop)
	project.OnProjectDelete(svc.onStop)
	admin.Register("GET /api/admin/projects/{ref}/net/requests", func(a *app.App) http.Handler {
		svc.activate(a)
		return http.HandlerFunc(svc.listRequests)
	})
}

type service struct {
	mu      sync.Mutex
	app     *app.App
	ctx     context.Context
	gwIP    string
	workers map[string]*worker
}

var svc = &service{workers: map[string]*worker{}}

// activate turns the service on (once) and starts a worker for every running
// project. It runs when the admin API is built, which only `serve` does.
func (s *service) activate(a *app.App) {
	s.mu.Lock()
	if s.app != nil {
		s.mu.Unlock()
		return
	}
	s.app = a
	s.ctx = context.Background()
	s.gwIP = a.Cluster.GatewayIP(s.ctx)
	s.mu.Unlock()
	go func() {
		ps, err := a.Manager.List(s.ctx)
		if err != nil {
			a.Log.Error("pgnet: cannot list projects", "err", err)
			return
		}
		for _, p := range ps {
			if p.Status == project.StatusRunning {
				s.ensure(p)
			}
		}
	}()
}

func (s *service) onStart(_ context.Context, _ *project.Manager, p *project.Project) error {
	s.ensure(p)
	return nil
}

func (s *service) onStop(_ context.Context, _ *project.Manager, p *project.Project) error {
	s.mu.Lock()
	w := s.workers[p.Ref]
	delete(s.workers, p.Ref)
	s.mu.Unlock()
	if w != nil {
		w.stop()
	}
	return nil
}

// ensure starts the worker of a project if serve is active and none runs.
func (s *service) ensure(p *project.Project) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.app == nil || s.workers[p.Ref] != nil {
		return
	}
	a := s.app
	client := NewClient(PolicyFromEnv(a.Cfg, p.Ref, s.gwIP), envInt("KILERSTACK_NET_MAX_RESPONSE", DefaultMaxResponse), nil)
	w := newWorker(a.Cfg, a.Log, p.Ref, p.DBName, client)
	s.workers[p.Ref] = w
	w.start(s.ctx)
}

func envInt(k string, def int) int {
	if n, err := strconv.Atoi(names.Getenv(k)); err == nil && n > 0 {
		return n
	}
	return def
}
