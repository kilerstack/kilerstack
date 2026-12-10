// Package authbuiltin runs GoTrue inside the kilerstack process, one API per
// project, instead of one container per project.
//
// The code of GoTrue is the fork in third_party/auth (supabase/auth v2.199.0,
// MIT). This package owns what upstream's serve command owns for a single
// process: configuration, migrations, the database pool, the background worker
// and the logger. Each project has its own of each. The mode is per project
// (project.AuthBuiltin or project.AuthContainer); see docs/auth-builtin.md.
//
// The runtime builds an instance on first use and again whenever the project's
// auth settings change (the gateway checks every 2 s), so a settings change in
// the panel or a switch of mode made by another process takes effect without
// a restart.
package authbuiltin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	kauth "github.com/supabase/auth/kilerstack"

	"github.com/kilerstack/kilerstack/internal/project"
)

const (
	recheckEvery = 2 * time.Second  // how often a request re-reads the project's auth settings
	swapGrace    = 30 * time.Second // an old instance serves in-flight requests this long
	sweepEvery   = time.Minute
	migrateLimit = 3 * time.Minute
	logLines     = 1000
)

func init() {
	project.RegisterAuthRuntime(func(m *project.Manager) project.AuthRuntime { return newRuntime(m) })
}

type entry struct {
	inst    *kauth.Instance
	hash    string
	checked time.Time
}

type runtime struct {
	m *project.Manager

	mu    sync.Mutex
	ents  map[string]*entry
	locks map[string]*sync.Mutex // one apply at a time per project
	logs  map[string]*ring
}

var globalLogOnce sync.Once

func newRuntime(m *project.Manager) *runtime {
	// GoTrue still logs a few lines through the process-wide logger. Keep
	// warnings and errors, drop the rest.
	globalLogOnce.Do(func() {
		kauth.SetGlobalLog(func(level, line string) {
			if strings.Contains(line, "DEPRECATION NOTICE") {
				return // kilerstack sets those two settings on purpose
			}
			switch level {
			case "warning", "error", "fatal", "panic":
				m.Log.Warn("auth (global)", "level", level, "line", strings.TrimSpace(line))
			}
		})
	})
	r := &runtime{m: m, ents: map[string]*entry{}, locks: map[string]*sync.Mutex{}, logs: map[string]*ring{}}
	go r.sweepLoop()
	return r
}

// sweepLoop stops instances whose project left builtin mode or was deleted
// in another process (the CLI switches modes without this process knowing).
func (r *runtime) sweepLoop() {
	for range time.Tick(sweepEvery) {
		for _, ref := range r.Running() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			p, err := r.m.Get(ctx, ref)
			cancel()
			// A project that is still being created (or started) is not "stopped": its instance was just built
			// and the creation is waiting for it. Only a deleted, stopped or switched project loses its instance.
			if shouldSweep(p, err) {
				r.m.Log.Info("builtin auth: stopping instance of a project that left builtin mode", "ref", ref)
				r.Remove(ref)
			}
		}
	}
}

func (r *runtime) lockFor(ref string) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.locks[ref]
	if l == nil {
		l = &sync.Mutex{}
		r.locks[ref] = l
	}
	return l
}

func (r *runtime) ringFor(ref string) *ring {
	r.mu.Lock()
	defer r.mu.Unlock()
	g := r.logs[ref]
	if g == nil {
		g = &ring{max: logLines}
		r.logs[ref] = g
	}
	return g
}

func hashEnv(env map[string]string) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		h.Write([]byte(k + "=" + env[k] + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// Apply implements project.AuthRuntime.
func (r *runtime) Apply(ctx context.Context, p *project.Project) error {
	l := r.lockFor(p.Ref)
	l.Lock()
	defer l.Unlock()
	return r.applyLocked(ctx, p)
}

func (r *runtime) applyLocked(ctx context.Context, p *project.Project) error {
	env, err := r.m.AuthEnv(ctx, p)
	if err != nil {
		return err
	}
	h := hashEnv(env)
	r.mu.Lock()
	cur := r.ents[p.Ref]
	r.mu.Unlock()
	if cur != nil && cur.hash == h {
		r.mu.Lock()
		cur.checked = time.Now()
		r.mu.Unlock()
		return nil
	}
	if err := kauth.Check(env); err != nil {
		return err
	}
	opt := kauth.Options{Env: env, Log: r.sink(p.Ref)}
	if cur == nil {
		mctx, cancel := context.WithTimeout(ctx, migrateLimit)
		err := kauth.Migrate(mctx, opt)
		cancel()
		if err != nil {
			return err
		}
	}
	inst, err := kauth.Start(ctx, opt)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.ents[p.Ref] = &entry{inst: inst, hash: h, checked: time.Now()}
	r.mu.Unlock()
	if cur != nil {
		old := cur.inst
		time.AfterFunc(swapGrace, old.Close)
		r.m.Log.Info("builtin auth reconfigured", "ref", p.Ref)
	} else {
		r.m.Log.Info("builtin auth started", "ref", p.Ref)
	}
	return nil
}

// Handler implements project.AuthRuntime.
func (r *runtime) Handler(ctx context.Context, p *project.Project) (http.Handler, error) {
	r.mu.Lock()
	e := r.ents[p.Ref]
	fresh := e != nil && time.Since(e.checked) < recheckEvery
	r.mu.Unlock()
	if fresh {
		return e.inst, nil
	}
	l := r.lockFor(p.Ref)
	l.Lock()
	defer l.Unlock()
	// The caller's row may be up to 2 s old (gateway cache). Settings must
	// not go back to an older key or mode, so read the row again.
	if fresh, err := r.m.Get(ctx, p.Ref); err == nil {
		p = fresh
	}
	if err := r.applyLocked(ctx, p); err != nil {
		// Keep serving with the old settings when a new set does not load.
		r.mu.Lock()
		e = r.ents[p.Ref]
		r.mu.Unlock()
		if e == nil {
			return nil, err
		}
		r.m.Log.Error("builtin auth: new settings failed; keeping the old", "ref", p.Ref, "err", err)
		r.mu.Lock()
		e.checked = time.Now()
		r.mu.Unlock()
		return e.inst, nil
	}
	r.mu.Lock()
	e = r.ents[p.Ref]
	r.mu.Unlock()
	if e == nil {
		return nil, errors.New("auth instance missing")
	}
	return e.inst, nil
}

// Remove implements project.AuthRuntime.
func (r *runtime) Remove(ref string) {
	l := r.lockFor(ref)
	l.Lock()
	defer l.Unlock()
	r.mu.Lock()
	e := r.ents[ref]
	delete(r.ents, ref)
	delete(r.logs, ref)
	r.mu.Unlock()
	if e != nil {
		e.inst.Close()
		r.m.Log.Info("builtin auth stopped", "ref", ref)
	}
}

// Healthy implements project.AuthRuntime.
func (r *runtime) Healthy(ref string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ents[ref] == nil {
		return errors.New("no instance")
	}
	return nil
}

// Running implements project.AuthRuntime.
func (r *runtime) Running() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.ents))
	for ref := range r.ents {
		out = append(out, ref)
	}
	sort.Strings(out)
	return out
}

// Logs implements project.AuthRuntime.
func (r *runtime) Logs(ref string, tail int) string {
	r.mu.Lock()
	g := r.logs[ref]
	r.mu.Unlock()
	if g == nil {
		return ""
	}
	return g.tail(tail)
}

// LogsTimed implements project.AuthRuntime.
func (r *runtime) LogsTimed(ref string) string {
	r.mu.Lock()
	g := r.logs[ref]
	r.mu.Unlock()
	if g == nil {
		return ""
	}
	return g.timed()
}

// sink returns the log function of one project: every line goes to the ring
// buffer (panel: Logs > auth); errors also go to the kilerstack log.
func (r *runtime) sink(ref string) func(level, line string) {
	g := r.ringFor(ref)
	return func(level, line string) {
		g.add(line)
		if level == "error" || level == "fatal" || level == "panic" {
			r.m.Log.Error("auth", "ref", ref, "line", strings.TrimSpace(line))
		}
	}
}

type ring struct {
	mu    sync.Mutex
	lines []string
	times []time.Time
	max   int
}

func (g *ring) add(line string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lines = append(g.lines, strings.TrimRight(line, "\n"))
	g.times = append(g.times, time.Now())
	if over := len(g.lines) - g.max; over > 0 {
		g.lines = append([]string(nil), g.lines[over:]...)
		g.times = append([]time.Time(nil), g.times[over:]...)
	}
}

// timed returns every line with its time in front.
func (g *ring) timed() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var sb strings.Builder
	for i, l := range g.lines {
		sb.WriteString(g.times[i].UTC().Format(time.RFC3339Nano) + " " + l + "\n")
	}
	return sb.String()
}

func (g *ring) tail(n int) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	lines := g.lines
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

// shouldSweep says whether the builtin auth instance of a project must stop.
func shouldSweep(p *project.Project, err error) bool {
	if errors.Is(err, project.ErrNotFound) {
		return true
	}
	if err != nil || p == nil {
		return false // a lookup error is no reason to stop a running service
	}
	return p.AuthMode != project.AuthBuiltin || p.Status == project.StatusStopped
}
