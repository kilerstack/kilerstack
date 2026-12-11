package runner

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed worker.js
var workerJS []byte

//go:embed std_http_server.js
var stdHTTPServerJS []byte

var (
	refRe  = regexp.MustCompile(`^[a-z][a-z0-9]{3,29}$`)
	slugRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,62}$`)
)

const (
	maxEnvHeader  = 128 << 10 // base64 of the project env (the gateway caps the secrets at 32 KB)
	crashWindow   = 10 * time.Second
	crashLimit    = 5
	crashCooldown = 3 * time.Second
	fastExit      = 3 * time.Second // a process that ends sooner than this counts as a crash loop step
)

type reqKey struct{}

type reqInfo struct {
	path    string // decoded
	rawPath string // encoded, "" when equal to path
}

// Supervisor owns the worker processes. Use New, then Serve or ServeHTTP.
type Supervisor struct {
	cfg        Config
	workerPath string
	seq        atomic.Uint64
	outMu      sync.Mutex

	mu      sync.Mutex
	workers map[string]*worker     // current worker per "<ref>/<slug>"
	live    map[*worker]struct{}   // every worker with a process, also retiring ones
	fails   map[string][]time.Time // recent fast exits per function
	closing bool
}

// New prepares the run directory and writes the worker script.
func New(cfg Config) (*Supervisor, error) {
	if len(cfg.SigningKey) == 0 {
		return nil, errors.New("GB_FN_SIGNING_KEY is not set: the runtime cannot check that requests come from the kilerstack gateway")
	}
	if err := os.MkdirAll(cfg.RunDir, 0o700); err != nil {
		return nil, err
	}
	// A restart of the container leaves old sockets behind.
	if old, _ := filepath.Glob(filepath.Join(cfg.RunDir, "w*.sock")); len(old) > 0 {
		for _, f := range old {
			_ = os.Remove(f)
		}
	}
	wp := filepath.Join(cfg.RunDir, "worker.js")
	if err := os.WriteFile(wp, workerJS, 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(cfg.RunDir, stdShimName), stdHTTPServerJS, 0o600); err != nil {
		return nil, err
	}
	return &Supervisor{
		cfg: cfg, workerPath: wp,
		workers: map[string]*worker{}, live: map[*worker]struct{}{}, fails: map[string][]time.Time{},
	}, nil
}

// out writes one line to the container log.
func (s *Supervisor) out(line string) {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	fmt.Fprintln(os.Stdout, line)
}

func (s *Supervisor) logf(format string, a ...any) { s.out("[fnd] " + fmt.Sprintf(format, a...)) }

// Serve listens on cfg.Listen until ctx ends, then stops every worker.
func (s *Supervisor) Serve(ctx context.Context) error {
	srv := &http.Server{Addr: s.cfg.Listen, Handler: s, ReadHeaderTimeout: 15 * time.Second}
	go s.monitor(ctx)
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	s.logf("listening on %s (memory=%dMB timeout=%dms cpu_hard=%dms max_workers=%d idle=%s)",
		s.cfg.Listen, s.cfg.MemoryMB, s.cfg.TimeoutMS, s.cfg.CPUHardMS, s.cfg.MaxWorkers, s.cfg.IdleTimeout)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(sctx)
	s.StopAll()
	return nil
}

// StopAll stops every worker (shutdown).
func (s *Supervisor) StopAll() {
	s.mu.Lock()
	s.closing = true
	all := make([]*worker, 0, len(s.live))
	for w := range s.live {
		all = append(all, w)
	}
	s.mu.Unlock()
	var wg sync.WaitGroup
	for _, w := range all {
		wg.Add(1)
		go func() { defer wg.Done(); w.stop() }()
	}
	wg.Wait()
}

// Workers returns the number of live processes (tests, diagnostics).
func (s *Supervisor) Workers() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.live)
}

// ---- request path ----

// ServeHTTP handles /<ref>/<slug>/<rest> from the kilerstack gateway.
func (s *Supervisor) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/_health" {
		rw.Header().Set("Content-Type", "text/plain")
		_, _ = rw.Write([]byte("ok"))
		return
	}
	esc := r.URL.EscapedPath()
	parts := strings.SplitN(strings.TrimPrefix(esc, "/"), "/", 3)
	ref, slug, rest := "", "", ""
	if len(parts) > 0 {
		ref = parts[0]
	}
	if len(parts) > 1 {
		slug = parts[1]
	}
	if len(parts) > 2 {
		rest = parts[2]
	}
	if !refRe.MatchString(ref) || !slugRe.MatchString(slug) {
		writeErr(rw, http.StatusBadRequest, "BAD_REQUEST", "path must be /<ref>/<function>[/...]")
		return
	}
	// Defence in depth: the gateway names the function it checked verify_jwt for,
	// and no dot segment may climb out of /<ref>/<slug>.
	if r.Header.Get("X-Gb-Fn") != ref+"/"+slug || badRest(rest) {
		writeErr(rw, http.StatusBadRequest, "BAD_REQUEST", "path does not match the checked function")
		return
	}
	funcDir := filepath.Join(s.cfg.FunctionsDir, ref, slug)
	entry, ok := s.findEntry(funcDir)
	if !ok {
		writeErr(rw, http.StatusNotFound, "NOT_FOUND", "Requested function was not found")
		return
	}
	// Only the kilerstack gateway may name a function, its env and its network list (sign.go).
	netHdr := r.Header.Get(NetHeader)
	if !validSig(s.cfg.SigningKey, r.Header.Get("X-Gb-Fn"), r.Header.Get("X-Gb-Version"), r.Header.Get("X-Gb-Env"), netHdr, r.Header.Get(SigHeader)) {
		writeErr(rw, http.StatusForbidden, "FORBIDDEN", "request was not signed by the kilerstack gateway")
		return
	}
	env, err := decodeEnv(r.Header.Get("X-Gb-Env"))
	if err != nil {
		writeErr(rw, http.StatusBadRequest, "BAD_REQUEST", "invalid environment header")
		return
	}
	netList, err := ParseNet(netHdr)
	if err != nil {
		writeErr(rw, http.StatusBadRequest, "BAD_REQUEST", "invalid network list header")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(s.cfg.TimeoutMS)*time.Millisecond)
	defer cancel()
	w, serr := s.acquire(ctx, ref, slug, r.Header.Get("X-Gb-Version"), netList, env, funcDir, entry)
	if serr != nil {
		if r.Context().Err() != nil {
			return // client went away
		}
		if serr.status == http.StatusServiceUnavailable {
			rw.Header().Set("Retry-After", "3")
		}
		writeErr(rw, serr.status, serr.code, serr.msg)
		return
	}
	defer s.release(w, ctx)

	up := "/" + slug
	if rest != "" || strings.HasSuffix(esc, "/") {
		up += "/" + rest
	}
	ri := &reqInfo{path: unescape(up)}
	if up != ri.path {
		ri.rawPath = up
	}
	w.proxy.ServeHTTP(rw, r.WithContext(context.WithValue(ctx, reqKey{}, ri)))
}

func (s *Supervisor) findEntry(dir string) (string, bool) {
	for i := 0; i < 5; i++ { // a deploy swaps the directory: wait a moment
		if e, err := entryFor(dir); err == nil {
			return e, true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return "", false
}

func badRest(rest string) bool {
	if rest == "" {
		return false
	}
	dec := unescape(rest)
	if strings.ContainsAny(rest, "\\") || strings.ContainsAny(dec, "\\") {
		return true
	}
	for _, seg := range strings.Split(dec, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func unescape(p string) string {
	if u, err := url.PathUnescape(p); err == nil {
		return u
	}
	return p
}

func decodeEnv(h string) (map[string]string, error) {
	if h == "" {
		return nil, nil
	}
	if len(h) > maxEnvHeader {
		return nil, errors.New("env header too large")
	}
	raw, err := base64.StdEncoding.DecodeString(h)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		switch t := v.(type) {
		case string:
			out[k] = t
		case nil:
			out[k] = ""
		default:
			b, _ := json.Marshal(t)
			out[k] = string(b)
		}
	}
	return out, nil
}

// writeErr writes the error shape of the old runtime: {"code":"...","message":"..."}.
func writeErr(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "message": msg})
}

// proxyError answers a request whose worker failed.
func (s *Supervisor) proxyError(rw http.ResponseWriter, r *http.Request, w *worker, err error) {
	ctx := r.Context()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		s.logf("limit %s: wall clock %dms", w.key, s.cfg.TimeoutMS)
		writeErr(rw, 546, "WORKER_LIMIT", limitMessage)
		return
	case ctx.Err() != nil:
		return // client went away
	}
	// The connection broke. A short wait shows whether the process died and why.
	w.waitExit(700 * time.Millisecond)
	p := w.p.Load()
	switch {
	case w.limitReason() != "" || (p != nil && p.oom.Load()):
		reason := w.limitReason()
		if reason == "" {
			reason = "memory"
		}
		s.logf("limit %s: %s", w.key, reason)
		writeErr(rw, 546, "WORKER_LIMIT", limitMessage)
	case p != nil && isDone(p):
		how, _ := p.exit.Load().(string)
		s.logf("crash %s: %s", w.key, how)
		writeErr(rw, http.StatusInternalServerError, "WORKER_ERROR", "The function process ended unexpectedly ("+how+")")
	default:
		s.logf("error %s: %v", w.key, err)
		writeErr(rw, http.StatusBadGateway, "WORKER_ERROR", "The function did not answer")
	}
}

func isDone(p *proc) bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// ---- worker table ----

func (s *Supervisor) acquire(ctx context.Context, ref, slug, token string, netList []string, env map[string]string, dir, entry string) (*worker, *startError) {
	key := ref + "/" + slug
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return nil, &startError{503, "SERVICE_UNAVAILABLE", "Function runtime is shutting down"}
	}
	w := s.workers[key]
	if w != nil && w.token == token && sameNet(w.net, netList) && !s.deadLocked(w) {
		w.inflight++
		w.noteBusy()
		s.mu.Unlock()
		return s.await(ctx, w)
	}
	if w != nil { // new version (or a dead process): the old worker finishes its requests and stops
		delete(s.workers, key)
		w.retiring = true
		if w.inflight == 0 || s.deadLocked(w) {
			go s.dropWorker(w, true)
		}
	}
	now := time.Now()
	recent := s.fails[key][:0]
	for _, t := range s.fails[key] {
		if now.Sub(t) < crashWindow {
			recent = append(recent, t)
		}
	}
	s.fails[key] = recent
	if len(recent) >= crashLimit && now.Sub(recent[len(recent)-1]) < crashCooldown {
		s.mu.Unlock()
		return nil, &startError{503, "SERVICE_UNAVAILABLE", "The function keeps failing to start; try again in a few seconds"}
	}
	if len(s.live) >= s.cfg.MaxWorkers && !s.evictLocked() {
		s.mu.Unlock()
		return nil, &startError{503, "SERVICE_UNAVAILABLE", "Too many functions are running; try again in a moment"}
	}
	nw := newWorker(s, ref, slug, token, netList)
	nw.inflight, nw.peak, nw.lastUsed = 1, 1, now
	s.workers[key] = nw
	s.live[nw] = struct{}{}
	s.mu.Unlock()
	go nw.start(env, dir, entry)
	return s.await(ctx, nw)
}

// await waits until the worker listens. On any failure the caller's slot is released.
func (s *Supervisor) await(ctx context.Context, w *worker) (*worker, *startError) {
	select {
	case <-w.ready:
		if w.startErr != nil {
			s.release(w, ctx)
			return nil, w.startErr
		}
		return w, nil
	case <-ctx.Done():
		s.release(w, ctx)
		return nil, &startError{546, "WORKER_LIMIT", limitMessage}
	}
}

func (s *Supervisor) deadLocked(w *worker) bool {
	select {
	case <-w.ready:
	default:
		return false // still starting
	}
	p := w.p.Load()
	return p == nil || isDone(p)
}

// evictLocked stops the idle worker that was used longest ago. It reports whether room was made.
func (s *Supervisor) evictLocked() bool {
	var victim *worker
	for w := range s.live {
		if w.inflight > 0 {
			continue
		}
		select {
		case <-w.ready:
		default:
			continue
		}
		if victim == nil || w.lastUsed.Before(victim.lastUsed) {
			victim = w
		}
	}
	if victim == nil {
		return false
	}
	s.logf("evict %s (too many workers)", victim.key)
	s.removeLocked(victim)
	go victim.stop()
	return true
}

func (s *Supervisor) removeLocked(w *worker) {
	if s.workers[w.key] == w {
		delete(s.workers, w.key)
	}
	delete(s.live, w)
	w.gone = true
}

// dropWorker removes the worker from the tables and, when stop is set, ends its process.
func (s *Supervisor) dropWorker(w *worker, stop bool) {
	s.mu.Lock()
	s.removeLocked(w)
	s.mu.Unlock()
	if stop {
		w.stop()
	}
}

// release gives a request slot back.
func (s *Supervisor) release(w *worker, ctx context.Context) {
	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
	s.mu.Lock()
	w.inflight--
	w.lastUsed = time.Now()
	if w.inflight == 0 {
		w.peak = 0
	}
	stopNow := w.retiring && w.inflight == 0 && !w.gone
	if stopNow {
		s.removeLocked(w)
	}
	s.mu.Unlock()
	if stopNow {
		go w.stop()
		return
	}
	if timedOut {
		// A function stuck in a loop cannot answer: replace it.
		go func() {
			if !w.ping() {
				s.logf("limit %s: no answer after the wall clock limit; killing", w.key)
				w.kill("time")
			}
		}()
	}
}

// noteBusy records the peak of parallel requests. Call with s.mu held.
func (w *worker) noteBusy() {
	if w.inflight > w.peak {
		w.peak = w.inflight
	}
}

// onExit runs when a process ended. A running worker that dies leaves the
// table, so the next request starts a fresh one.
func (s *Supervisor) onExit(w *worker, p *proc) {
	select {
	case <-w.ready:
	default:
		return // the start code handles a process that ends while loading
	}
	if w.p.Load() != p {
		return
	}
	s.mu.Lock()
	if !p.stopped.Load() && time.Since(p.started) < fastExit {
		s.fails[w.key] = append(s.fails[w.key], time.Now())
	}
	s.removeLocked(w)
	s.mu.Unlock()
	how, _ := p.exit.Load().(string)
	if p.stopped.Load() {
		s.logf("stopped %s", w.key)
	} else {
		s.logf("exited %s: %s", w.key, how)
	}
	w.tr.CloseIdleConnections()
}

// ---- limits and idle stop ----

// monitor checks memory and CPU of every busy worker and stops idle ones.
func (s *Supervisor) monitor(ctx context.Context) {
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	n := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		n++
		s.checkLimits()
		if n%4 == 0 {
			s.stopIdle()
		}
	}
}

func (s *Supervisor) checkLimits() {
	type item struct {
		w        *worker
		inflight int
		peak     int
		base     uint64
		busy     bool
	}
	s.mu.Lock()
	items := make([]item, 0, len(s.live))
	for w := range s.live {
		items = append(items, item{w, w.inflight, w.peak, w.cpuBase, w.busy})
	}
	s.mu.Unlock()
	cap := s.cfg.rssCapBytes()
	for _, it := range items {
		p := it.w.p.Load()
		if p == nil || p.pid() == 0 || isDone(p) {
			continue
		}
		cpu, rss, ok := readProc(p.pid())
		if !ok {
			continue
		}
		if rss > cap {
			s.logf("limit %s: resident memory %d MB over the cap of %d MB; killing", it.w.key, rss>>20, cap>>20)
			it.w.kill("memory")
			continue
		}
		if s.cfg.CPUHardMS == 0 && s.cfg.CPUSoftMS == 0 {
			continue
		}
		select {
		case <-it.w.ready: // CPU time of the start (loading modules) does not count
		default:
			continue
		}
		s.mu.Lock()
		switch {
		case it.inflight == 0:
			it.w.busy, it.w.cpuSoft = false, false
		case !it.w.busy:
			it.w.busy, it.w.cpuBase = true, cpu // a busy period starts now
		}
		base, busy, peak := it.w.cpuBase, it.w.busy, it.w.peak
		s.mu.Unlock()
		if !busy {
			continue
		}
		// CPU time of the busy period, per parallel request: the limit is per request,
		// but one process serves several at once, so the budget grows with the peak.
		used := cpu - base
		if peak < 1 {
			peak = 1
		}
		if h := uint64(s.cfg.CPUHardMS) * uint64(peak); s.cfg.CPUHardMS > 0 && used >= h {
			s.logf("limit %s: CPU time %d ms over the limit of %d ms; killing", it.w.key, used, h)
			it.w.kill("cpu")
			continue
		}
		if sf := uint64(s.cfg.CPUSoftMS) * uint64(peak); s.cfg.CPUSoftMS > 0 && used >= sf {
			s.mu.Lock()
			first := !it.w.cpuSoft
			it.w.cpuSoft = true
			s.mu.Unlock()
			if first {
				s.logf("warning %s: CPU time %d ms passed the soft limit of %d ms", it.w.key, used, sf)
			}
		}
	}
}

func (s *Supervisor) stopIdle() {
	now := time.Now()
	var victims []*worker
	s.mu.Lock()
	for w := range s.live {
		if w.inflight > 0 || now.Sub(w.lastUsed) < s.cfg.IdleTimeout {
			continue
		}
		select {
		case <-w.ready:
		default:
			continue
		}
		s.removeLocked(w)
		victims = append(victims, w)
	}
	s.mu.Unlock()
	for _, w := range victims {
		s.logf("idle %s: stopping", w.key)
		go w.stop()
	}
}
