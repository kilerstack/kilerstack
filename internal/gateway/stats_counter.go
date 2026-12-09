package gateway

import (
	"bufio"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// In-memory request counters of the gateway: the one counting mechanism of
// the process. The panel Home ("requests per service") and the Edge Functions
// Overview and Logs (per function, with latency and recent calls) read the
// same store. Nothing is stored on disk: a restart of kilerstack starts from
// zero. One ring of 24 hours of one-minute buckets per project and key. A key
// is a service name ("rest", "auth", ...) or "functions/<slug>" for one
// function.

// StatWindow is how many minutes the counters remember.
const StatWindow = 24 * 60

// StatServices lists the service names the counters use.
var StatServices = []string{"rest", "auth", "storage", "functions", "realtime", "other"}

const (
	statMaxKeys   = 4096 // rings per process that carry a per-function key
	StatMaxEvents = 200  // recent calls kept per function
)

// FnKey is the counter key of one Edge Function.
func FnKey(slug string) string { return "functions/" + slug }

type statCell struct {
	minute          int64
	total, warn, er int64
	sumMs           int64
	maxMs           int64
}

type statRing struct {
	cells  [StatWindow]statCell
	last   time.Time
	events []Invocation // newest last; only keys that ask for it (functions)
}

// Stats is the process-wide counter set (the gateway and the functions
// service write, the monitor API and the panel read).
var Stats = NewStatStore()

// NewStatStore returns an empty store.
func NewStatStore() *StatStore {
	return &StatStore{m: map[string]map[string]*statRing{}, since: time.Now()}
}

// StatStore holds the rings.
type StatStore struct {
	mu    sync.Mutex
	m     map[string]map[string]*statRing // ref -> key -> ring
	now   func() time.Time                // tests replace it
	since time.Time
}

// Invocation is one recent call of a function (Logs tab). The query string is
// not kept: it may hold tokens.
type Invocation struct {
	Time       time.Time `json:"time"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Status     int       `json:"status"`
	DurationMS int64     `json:"duration_ms"`
}

// ServiceOf names the service a project path (starting at the prefix) belongs to.
func ServiceOf(path string) string {
	for _, s := range []string{"rest", "auth", "storage", "functions", "realtime"} {
		if strings.HasPrefix(path, "/"+s+"/v1") {
			return s
		}
	}
	return "other"
}

func (s *StatStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// Since is when counting started (the last restart of kilerstack).
func (s *StatStore) Since() time.Time { return s.since }

func (s *StatStore) ring(ref, key string) *statRing {
	keys := s.m[ref]
	if keys == nil {
		keys = map[string]*statRing{}
		s.m[ref] = keys
	}
	r := keys[key]
	if r == nil {
		r = &statRing{}
		keys[key] = r
	}
	return r
}

func (s *StatStore) count(r *statRing, now time.Time, status int, d time.Duration) {
	min := now.Unix() / 60
	c := &r.cells[min%StatWindow]
	if c.minute != min {
		*c = statCell{minute: min}
	}
	c.total++
	switch {
	case status >= 500:
		c.er++
	case status >= 400:
		c.warn++
	}
	ms := d.Milliseconds()
	if ms < 0 {
		ms = 0
	}
	c.sumMs += ms
	if ms > c.maxMs {
		c.maxMs = ms
	}
	r.last = now
}

// Record counts one finished request of a service. 4xx is a warning, 5xx an error.
func (s *StatStore) Record(ref, service string, status int, d time.Duration) {
	now := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count(s.ring(ref, service), now, status, d)
}

// RecordFn counts one finished call of an Edge Function and keeps it in the
// recent-calls list. It does not touch the "functions" service counter: the
// gateway counts that one for every request.
func (s *StatStore) RecordFn(ref, slug, method, path string, status int, d time.Duration) {
	now := s.clock()
	key := FnKey(slug)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m[ref][key] == nil && s.fnKeys() >= statMaxKeys {
		return
	}
	r := s.ring(ref, key)
	s.count(r, now, status, d)
	if len(path) > 300 {
		path = path[:300]
	}
	if len(r.events) >= StatMaxEvents {
		copy(r.events, r.events[1:])
		r.events = r.events[:StatMaxEvents-1]
	}
	ms := d.Milliseconds()
	if ms < 0 {
		ms = 0
	}
	r.events = append(r.events, Invocation{Time: now, Method: method, Path: path, Status: status, DurationMS: ms})
}

func (s *StatStore) fnKeys() int {
	n := 0
	for _, keys := range s.m {
		for k := range keys {
			if strings.HasPrefix(k, "functions/") {
				n++
			}
		}
	}
	return n
}

// Recent returns the newest calls of a function first, at most limit.
func (s *StatStore) Recent(ref, slug string, limit int) []Invocation {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Invocation{}
	r := s.m[ref][FnKey(slug)]
	if r == nil {
		return out
	}
	for i := len(r.events) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, r.events[i])
	}
	return out
}

// Forget drops the counters of one function (slug set) or of a whole project (slug "").
func (s *StatStore) Forget(ref, slug string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slug != "" {
		delete(s.m[ref], FnKey(slug))
		return
	}
	delete(s.m, ref)
}

// Slot is the sum of one minute.
type Slot struct {
	Minute int64 // unix minute
	N      int64
	C4, C5 int64
	SumMs  int64
	MaxMs  int64
}

// Slots returns the last `minutes` minutes (1..StatWindow) of one key,
// oldest first, one entry per minute (empty minutes have N == 0), and the
// time of the last call.
func (s *StatStore) Slots(ref, key string, minutes int) ([]Slot, time.Time) {
	if minutes < 1 || minutes > StatWindow {
		minutes = StatWindow
	}
	now := s.clock().Unix() / 60
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Slot, minutes)
	r := s.m[ref][key]
	for i := range out {
		m := now - int64(minutes-1-i)
		out[i].Minute = m
		if r == nil {
			continue
		}
		if c := r.cells[m%StatWindow]; c.minute == m {
			out[i] = Slot{Minute: m, N: c.total, C4: c.warn, C5: c.er, SumMs: c.sumMs, MaxMs: c.maxMs}
		}
	}
	if r == nil {
		return out, time.Time{}
	}
	return out, r.last
}

// StatSeries is the answer for one service.
type StatSeries struct {
	Service  string  `json:"service"`
	Total    int64   `json:"total"`
	Warnings int64   `json:"warnings"`
	Errors   int64   `json:"errors"`
	Requests []int64 `json:"requests"` // oldest first, one value per minute
	Failed   []int64 `json:"failed"`   // 4xx + 5xx per minute
}

// Snapshot returns the last `minutes` minutes of a project (1..StatWindow), one entry per service.
func (s *StatStore) Snapshot(ref string, minutes int) []StatSeries {
	if minutes < 1 || minutes > StatWindow {
		minutes = StatWindow
	}
	now := s.clock().Unix() / 60
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]StatSeries, 0, len(StatServices))
	for _, svc := range StatServices {
		ss := StatSeries{Service: svc, Requests: make([]int64, minutes), Failed: make([]int64, minutes)}
		if r := s.m[ref][svc]; r != nil {
			for i := 0; i < minutes; i++ {
				m := now - int64(minutes-1-i)
				c := r.cells[m%StatWindow]
				if c.minute == m {
					ss.Requests[i] = c.total
					ss.Failed[i] = c.warn + c.er
					ss.Total += c.total
					ss.Warnings += c.warn
					ss.Errors += c.er
				}
			}
		}
		out = append(out, ss)
	}
	return out
}

// StatusRecorder remembers the status code of a response (Status reads it). It keeps WebSocket upgrades and
// flushing working (http.ResponseController finds them through Unwrap).
type StatusRecorder struct {
	http.ResponseWriter
	code int
}

// NewStatusRecorder wraps w.
func NewStatusRecorder(w http.ResponseWriter) *StatusRecorder {
	return &StatusRecorder{ResponseWriter: w}
}

func (w *StatusRecorder) WriteHeader(code int) {
	if w.code == 0 && (code >= 200 || code == http.StatusSwitchingProtocols) {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *StatusRecorder) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *StatusRecorder) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *StatusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("hijack not supported")
	}
	if w.code == 0 {
		w.code = http.StatusSwitchingProtocols
	}
	return h.Hijack()
}

func (w *StatusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *StatusRecorder) Status() int {
	if w.code == 0 {
		return http.StatusOK
	}
	return w.code
}
