package realtime

import (
	"context"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/project"
	"github.com/kilerstack/kilerstack/internal/realtime/builtin"
)

// Built-in mode (KILERSTACK_REALTIME=builtin): the Go server in package
// builtin runs inside the kilerstack process. No container, no Realtime meta
// database. The lifecycle is the same as in container mode: a project start
// registers the tenant, a stop or delete removes it together with its slot.

var (
	eng     = builtin.NewServer(nil)
	engOnce sync.Once
)

// builtinEngine returns the process-wide server, wired to the manager's logger.
func builtinEngine(m *project.Manager) *builtin.Server {
	engOnce.Do(func() {
		if m.Log != nil {
			eng.Log = m.Log
		}
	})
	return eng
}

// slotNameBuiltin is the temporary slot of a project (same name as the
// container uses, so cleanup code and the panel slot monitor see one pattern).
func slotNameBuiltin(ref string) string { return slotName(ref) + "_" }

// builtinConfig builds the tenant description of a project, with the saved
// panel overrides on top of the defaults.
func builtinConfig(ctx context.Context, m *project.Manager, p *project.Project) builtin.TenantConfig {
	lim := builtin.DefaultLimits()
	for k, v := range loadOverrides(ctx, m, p.Ref) {
		n, isNum := v.(float64)
		b, isBool := v.(bool)
		switch k {
		case "max_concurrent_users":
			if isNum {
				lim.MaxConcurrentUsers = int(n)
			}
		case "max_events_per_second":
			if isNum {
				lim.MaxEventsPerSecond = int(n)
			}
		case "max_joins_per_second":
			if isNum {
				lim.MaxJoinsPerSecond = int(n)
			}
		case "max_channels_per_client":
			if isNum {
				lim.MaxChannelsPerClient = int(n)
			}
		case "private_only":
			if isBool {
				lim.PrivateOnly = b
			}
		case "presence_enabled":
			if isBool {
				lim.PresenceEnabled = b
			}
		}
	}
	return builtin.TenantConfig{
		Ref: p.Ref, JWTSecret: p.JWTSecret, DSN: m.Cfg.HostDSN(p.DBName), DBName: p.DBName,
		SlotName: slotNameBuiltin(p.Ref), Limits: lim,
	}
}

// registerBuiltin installs the schema in the project database and registers
// the tenant. It is idempotent. The caller holds s.mu.
func (s *service) registerBuiltin(ctx context.Context, m *project.Manager, p *project.Project, lazy bool) error {
	s.knownMu.Lock()
	if lazy && s.gone[p.Ref] {
		s.knownMu.Unlock()
		return fmt.Errorf("project %s is being deleted", p.Ref)
	}
	if !lazy {
		delete(s.gone, p.Ref)
	}
	s.knownMu.Unlock()
	srv := builtinEngine(m)
	s.retireContainer(ctx, m)
	conn, err := m.AdminConn(ctx, p.DBName)
	if err != nil {
		return err
	}
	err = builtin.EnsureSchema(ctx, conn)
	conn.Close(context.WithoutCancel(ctx))
	if err != nil {
		return err
	}
	srv.Register(builtinConfig(ctx, m, p))
	s.markKnown(p.Ref, true)
	m.Log.Info("realtime tenant ready", "ref", p.Ref, "mode", "builtin")
	return nil
}

// retireContainer stops the Elixir container once per process when the
// built-in server takes over: both would use the same replication slot names.
// The container is stopped, not removed; switching back starts it again.
func (s *service) retireContainer(ctx context.Context, m *project.Manager) {
	s.knownMu.Lock()
	done := s.retired
	s.retired = true
	s.knownMu.Unlock()
	if done {
		return
	}
	if info, err := m.Docker.Inspect(ctx, containerName(m.Cfg)); err == nil && info != nil && info.Running {
		m.Log.Info("realtime: built-in server is on, stopping the Realtime container", "name", containerName(m.Cfg))
		if err := m.Docker.Stop(ctx, containerName(m.Cfg)); err != nil {
			m.Log.Warn("realtime: cannot stop the Realtime container", "err", err)
		}
	}
}

// dropBuiltin closes the sockets of a project and removes its slots.
func (s *service) dropBuiltin(ctx context.Context, m *project.Manager, p *project.Project, fence bool) error {
	s.knownMu.Lock()
	if fence {
		s.gone[p.Ref] = true
	}
	s.knownMu.Unlock()
	s.markKnown(p.Ref, false)
	builtinEngine(m).Remove(p.Ref)
	var errs []error
	if fence {
		if err := fenceDatabase(ctx, m, p.DBName); err != nil {
			errs = append(errs, err)
		}
	}
	if err := dropSlots(ctx, m, p.DBName); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return fmt.Errorf("%v", errs)
	}
	m.Log.Info("realtime tenant removed", "ref", p.Ref, "mode", "builtin")
	return nil
}

// serveBuiltin routes a gateway request to the Go server.
func (h *handler) serveBuiltin(w http.ResponseWriter, r *http.Request, p *project.Project) {
	rest, ok := strings.CutPrefix(r.URL.EscapedPath(), gatewayPrefix)
	if !ok {
		writeErr(w, http.StatusNotFound, "Not found")
		return
	}
	isWS := rest == "/websocket"
	isBroadcast := rest == "/api/broadcast" || strings.HasPrefix(rest, "/api/broadcast/")
	if !isWS && !isBroadcast {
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
	srv := builtinEngine(h.a.Manager)
	// A rotated JWT secret reaches the tenant at the next request.
	if t := srv.Tenant(p.Ref); t != nil && t.JWTSecret() != p.JWTSecret {
		srv.Register(builtinConfig(r.Context(), h.a.Manager, p))
	}
	if isWS {
		srv.ServeWS(w, r, p.Ref)
		return
	}
	srv.ServeBroadcast(w, r, p.Ref, strings.TrimPrefix(rest, "/api/broadcast"))
}

// builtinMemory describes the memory of this process. The server has no
// container of its own; its sockets and channels live in the kilerstack heap.
func builtinMemory() string {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return fmt.Sprintf("%.1fMiB heap (kilerstack process)", float64(ms.HeapAlloc)/(1<<20))
}
