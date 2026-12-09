// Package builtin is kilerstack's own Realtime server: the Phoenix channel
// protocol that realtime-js speaks, postgres_changes through logical
// decoding, broadcast, presence and private channels. It replaces the shared
// Supabase Realtime container when KILERSTACK_REALTIME=builtin.
//
// The package does not depend on the project manager. The caller registers a
// tenant (one per project) with a database DSN and the project's JWT secret,
// and hands every WebSocket upgrade or broadcast request to the Server.
package builtin

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"log/slog"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Limits are the per-tenant settings of the panel (Realtime > Settings).
type Limits struct {
	MaxConcurrentUsers   int
	MaxEventsPerSecond   int
	MaxJoinsPerSecond    int
	MaxChannelsPerClient int
	PrivateOnly          bool
	PresenceEnabled      bool // presence on for every channel, whatever the client asks
}

// DefaultLimits are generous: a tenant is one personal project.
func DefaultLimits() Limits {
	return Limits{MaxConcurrentUsers: 500, MaxEventsPerSecond: 500, MaxJoinsPerSecond: 200, MaxChannelsPerClient: 100}
}

// TenantConfig describes one project.
type TenantConfig struct {
	Ref       string
	JWTSecret string
	DSN       string // supabase_admin on the project database
	DBName    string
	SlotName  string // logical replication slot of this project
	Limits    Limits
}

// Server holds every tenant of this process.
type Server struct {
	Log *slog.Logger
	// ErrorBackoff delays a failed join reply. It throttles clients that
	// rejoin in a loop; the Elixir server waits 5 s.
	ErrorBackoff time.Duration
	// IdleStop is how long a tenant without channels keeps its database
	// connections and replication slot.
	IdleStop time.Duration
	// PollInterval is the tick of the WAL watcher.
	PollInterval time.Duration

	noDB bool // tests: no database, so no listener for database broadcasts

	mu      sync.RWMutex
	tenants map[string]*Tenant
	closed  bool
}

// NewServer returns a Server with defaults.
func NewServer(log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	return &Server{Log: log, ErrorBackoff: time.Second, IdleStop: 30 * time.Second, PollInterval: 10 * time.Millisecond, tenants: map[string]*Tenant{}}
}

// Register creates the tenant or updates its settings. Open sockets stay.
func (s *Server) Register(cfg TenantConfig) *Tenant {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.tenants[cfg.Ref]; ok {
		t.setConfig(cfg)
		return t
	}
	t := newTenant(s, cfg)
	s.tenants[cfg.Ref] = t
	return t
}

// Tenant returns the registered tenant or nil.
func (s *Server) Tenant(ref string) *Tenant {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.tenants[ref]
}

// Remove closes every socket of the tenant, stops its replication and
// forgets it. The caller drops the slot afterwards.
func (s *Server) Remove(ref string) {
	s.mu.Lock()
	t := s.tenants[ref]
	delete(s.tenants, ref)
	s.mu.Unlock()
	if t != nil {
		t.shutdown(closeServiceStart, "tenant stopped")
	}
}

// Close stops all tenants.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	ts := make([]*Tenant, 0, len(s.tenants))
	for _, t := range s.tenants {
		ts = append(ts, t)
	}
	s.tenants = map[string]*Tenant{}
	s.mu.Unlock()
	for _, t := range ts {
		t.shutdown(closeGoingAway, "server stopping")
	}
}

// TenantStats is what the admin status shows per tenant.
type TenantStats struct {
	Ref       string `json:"ref"`
	Sockets   int    `json:"sockets"`
	Channels  int    `json:"channels"`
	Bindings  int    `json:"postgres_changes"`
	Streaming bool   `json:"streaming"` // a replication slot is open
}

// Stats lists the tenants, sorted by ref.
func (s *Server) Stats() []TenantStats {
	s.mu.RLock()
	ts := make([]*Tenant, 0, len(s.tenants))
	for _, t := range s.tenants {
		ts = append(ts, t)
	}
	s.mu.RUnlock()
	out := make([]TenantStats, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.stats())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out
}

// Tenant is one project inside the server.
type Tenant struct {
	srv *Server
	ref string

	cfgMu sync.RWMutex
	cfg   TenantConfig

	mu     sync.Mutex // conns, topics, lifecycle
	conns  map[*Conn]struct{}
	topics map[string]*topic
	down   bool

	nextBind atomic.Int64

	// per-second counters for the limits
	events, joins rateCounter

	db      *tenantDB
	cdc     *cdcWorker
	msgs    *msgListener
	idleTim *time.Timer
}

func newTenant(s *Server, cfg TenantConfig) *Tenant {
	if cfg.Limits == (Limits{}) {
		cfg.Limits = DefaultLimits()
	}
	t := &Tenant{srv: s, ref: cfg.Ref, cfg: cfg, conns: map[*Conn]struct{}{}, topics: map[string]*topic{}}
	t.db = newTenantDB(t)
	return t
}

func (t *Tenant) setConfig(cfg TenantConfig) {
	if cfg.Limits == (Limits{}) {
		cfg.Limits = DefaultLimits()
	}
	t.cfgMu.Lock()
	t.cfg = cfg
	t.cfgMu.Unlock()
}

func (t *Tenant) config() TenantConfig {
	t.cfgMu.RLock()
	defer t.cfgMu.RUnlock()
	return t.cfg
}

// JWTSecret returns the secret tokens are checked against.
func (t *Tenant) JWTSecret() string { return t.config().JWTSecret }

func (t *Tenant) log() *slog.Logger { return t.srv.Log.With("ref", t.ref) }

func (t *Tenant) stats() TenantStats {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := TenantStats{Ref: t.ref, Sockets: len(t.conns)}
	for c := range t.conns {
		c.mu.Lock()
		st.Channels += len(c.channels)
		for _, ch := range c.channels {
			st.Bindings += len(ch.bindings)
		}
		c.mu.Unlock()
	}
	st.Streaming = t.cdc != nil && t.cdc.running()
	return st
}

// shutdown closes every socket and releases the database.
func (t *Tenant) shutdown(code int, reason string) {
	t.mu.Lock()
	t.down = true
	conns := make([]*Conn, 0, len(t.conns))
	for c := range t.conns {
		conns = append(conns, c)
	}
	cdc, msgs := t.cdc, t.msgs
	t.cdc, t.msgs = nil, nil
	if t.idleTim != nil {
		t.idleTim.Stop()
	}
	t.mu.Unlock()
	for _, c := range conns {
		c.closeWith(code, reason)
	}
	if cdc != nil {
		cdc.stop()
	}
	if msgs != nil {
		msgs.stop()
	}
	t.db.close()
}

func (t *Tenant) addConn(c *Conn) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.down {
		return false
	}
	t.conns[c] = struct{}{}
	if t.idleTim != nil {
		t.idleTim.Stop()
		t.idleTim = nil
	}
	return true
}

func (t *Tenant) connCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.conns)
}

func (t *Tenant) removeConn(c *Conn) {
	t.mu.Lock()
	delete(t.conns, c)
	empty := len(t.conns) == 0 && !t.down
	if empty && t.idleTim == nil && t.srv.IdleStop > 0 {
		t.idleTim = time.AfterFunc(t.srv.IdleStop, t.stopIdle)
	}
	t.mu.Unlock()
}

// stopIdle releases connections and the slot of a tenant nobody uses.
func (t *Tenant) stopIdle() {
	t.mu.Lock()
	if t.down || len(t.conns) > 0 {
		t.mu.Unlock()
		return
	}
	cdc, msgs := t.cdc, t.msgs
	t.cdc, t.msgs = nil, nil
	t.idleTim = nil
	t.mu.Unlock()
	if cdc != nil {
		cdc.stop()
	}
	if msgs != nil {
		msgs.stop()
	}
	t.db.close()
}

// ensureMsgs starts the listener for database broadcasts and waits until it
// listens, so a broadcast sent right after SUBSCRIBED is not missed.
func (t *Tenant) ensureMsgs(ctx context.Context) {
	if t.srv.noDB {
		return
	}
	t.mu.Lock()
	if t.down {
		t.mu.Unlock()
		return
	}
	if t.msgs == nil {
		t.msgs = newMsgListener(t)
		t.msgs.start()
	}
	l := t.msgs
	t.mu.Unlock()
	select {
	case <-l.ready:
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		t.log().Warn("realtime: message listener is not ready")
	}
}

// ensureCDC returns the replication worker, starting it when needed. The
// caller must call w.release() when its routes are registered: a worker with
// no routes and no pending joins stops after IdleStop.
func (t *Tenant) ensureCDC() *cdcWorker {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.down {
		return nil
	}
	if t.cdc == nil {
		t.cdc = newCDC(t)
		t.cdc.start()
	}
	t.cdc.pending.Add(1)
	t.cdc.cancelIdle()
	return t.cdc
}

// retireCDC stops a worker that nobody uses. It runs from the idle timer.
func (t *Tenant) retireCDC(w *cdcWorker) {
	t.mu.Lock()
	w.routesMu.RLock()
	idle := len(w.routes) == 0 && w.pending.Load() == 0
	w.routesMu.RUnlock()
	if !idle || t.cdc != w {
		t.mu.Unlock()
		return
	}
	t.cdc = nil
	t.mu.Unlock()
	t.log().Debug("realtime: replication stopped, no subscribers")
	w.stop()
}

// ---- topics ----

// topicKey separates public and private channels of the same name.
func topicKey(topic string, private bool) string {
	if private {
		return "p:" + topic
	}
	return "u:" + topic
}

type topic struct {
	key  string
	mu   sync.RWMutex
	mem  map[*Channel]struct{}
	pres map[string][]*presMeta // presence key -> metas, in join order
}

func (t *Tenant) topic(key string, create bool) *topic {
	t.mu.Lock()
	defer t.mu.Unlock()
	tp := t.topics[key]
	if tp == nil && create {
		tp = &topic{key: key, mem: map[*Channel]struct{}{}, pres: map[string][]*presMeta{}}
		t.topics[key] = tp
	}
	return tp
}

// dropTopicIfEmpty forgets a topic nobody uses.
func (t *Tenant) dropTopicIfEmpty(tp *topic) {
	tp.mu.RLock()
	empty := len(tp.mem) == 0
	tp.mu.RUnlock()
	if !empty {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	tp.mu.RLock()
	defer tp.mu.RUnlock()
	if len(tp.mem) == 0 && t.topics[tp.key] == tp {
		delete(t.topics, tp.key)
	}
}

// ---- helpers ----

// rateCounter counts events in the current second.
type rateCounter struct {
	mu    sync.Mutex
	sec   int64
	count int
}

// allow reports whether another event fits into limit per second.
func (r *rateCounter) allow(limit int) bool {
	if limit <= 0 {
		return true
	}
	now := time.Now().Unix()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sec != now {
		r.sec, r.count = now, 0
	}
	r.count++
	return r.count <= limit
}

func randID(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	const hex = "0123456789abcdef"
	out := make([]byte, 0, 36)
	for i, v := range b {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			out = append(out, '-')
		}
		out = append(out, hex[v>>4], hex[v&15])
	}
	return string(out)
}

var _ = context.Background
