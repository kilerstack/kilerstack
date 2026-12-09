package project

import (
	"context"
	"sync"
)

// Hook runs on a project lifecycle event. m gives access to the config and
// to admin connections (m.AdminConn). A hook must not call Create, Delete,
// Start or Stop on the manager.
type Hook func(ctx context.Context, m *Manager, p *Project) error

var (
	hookMu      sync.Mutex
	createHooks []Hook
	startHooks  []Hook
	stopHooks   []Hook
	deleteHooks []Hook
)

// OnProjectCreate registers a hook that runs once, after a new project is up
// (DB created, GoTrue and PostgREST healthy). An error rolls the project back.
// Register from init().
func OnProjectCreate(h Hook) { hookMu.Lock(); createHooks = append(createHooks, h); hookMu.Unlock() }

// OnProjectStart registers a hook that runs each time a project becomes
// running: after create, after Start and for every running project when kilerstack
// starts (reconcile). It must be idempotent. Errors are logged, not fatal.
func OnProjectStart(h Hook) { hookMu.Lock(); startHooks = append(startHooks, h); hookMu.Unlock() }

// OnProjectStop registers a hook that runs after a project is stopped.
func OnProjectStop(h Hook) { hookMu.Lock(); stopHooks = append(stopHooks, h); hookMu.Unlock() }

// OnProjectDelete registers a hook that runs before a project is removed. The
// project DB still exists. Errors are logged and deletion continues.
func OnProjectDelete(h Hook) { hookMu.Lock(); deleteHooks = append(deleteHooks, h); hookMu.Unlock() }

func snapshot(src *[]Hook) []Hook {
	hookMu.Lock()
	defer hookMu.Unlock()
	return append([]Hook(nil), (*src)...)
}

// runHooks runs hooks in registration order. With stopOnErr it returns the
// first error; otherwise it logs and continues.
func (m *Manager) runHooks(ctx context.Context, name string, hooks []Hook, p *Project, stopOnErr bool) error {
	for _, h := range hooks {
		if err := h(ctx, m, p); err != nil {
			if stopOnErr {
				return err
			}
			m.Log.Error("project hook failed", "event", name, "ref", p.Ref, "err", err)
		}
	}
	return nil
}
