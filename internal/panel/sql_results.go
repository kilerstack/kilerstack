package panel

import (
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

// A SQL result is kept for a short time so that the pages of a big result,
// the statement tabs and the export links need no second query.
type resultEntry struct {
	ref     string
	run     *dbadmin.ExecResult
	created time.Time
	bytes   int
}

type resultCache struct {
	mu sync.Mutex
	m  map[string]*resultEntry
}

func newResultCache() *resultCache { return &resultCache{m: map[string]*resultEntry{}} }

// The cache is limited by memory, not by count: all results together keep at
// most resultBytes of cell text (a run is capped by dbadmin.RunBytes already).
const (
	resultTTL   = 20 * time.Minute
	resultMax   = 64
	resultBytes = 128 << 20
)

func runBytes(run *dbadmin.ExecResult) int {
	n := 0
	for _, s := range run.Statements {
		n += s.ResultBytes()
	}
	return n
}

func (c *resultCache) put(ref string, run *dbadmin.ExecResult) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for k, e := range c.m {
		if now.Sub(e.created) > resultTTL {
			delete(c.m, k)
		}
	}
	size := runBytes(run)
	total := 0
	for _, e := range c.m {
		total += e.bytes
	}
	for len(c.m) > 0 && (len(c.m) >= resultMax || total+size > resultBytes) {
		oldest, ot := "", time.Time{}
		for k, e := range c.m {
			if oldest == "" || e.created.Before(ot) {
				oldest, ot = k, e.created
			}
		}
		total -= c.m[oldest].bytes
		delete(c.m, oldest)
	}
	id := randHex(8)
	c.m[id] = &resultEntry{ref: ref, run: run, created: now, bytes: size}
	return id
}

func (c *resultCache) get(id, ref string) *resultEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.m[id]
	if e == nil || e.ref != ref || time.Since(e.created) > resultTTL {
		return nil
	}
	return e
}
