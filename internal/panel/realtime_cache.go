package panel

import (
	"net/http"
	"sync"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
)

// GET /api/admin/realtime asks Docker for memory use, which takes about two seconds. The
// Realtime pages need it only for a few facts, so the answer is kept for a few seconds
// (the same idea as the Home resources cache).
var rtStat struct {
	mu   sync.Mutex
	at   time.Time
	body []byte
}

const rtStatTTL = 8 * time.Second

// realtimeStat decodes the instance-wide Realtime status into out. A failure becomes a banner.
func (c *Ctx) realtimeStat(out any) *Banner {
	rtStat.mu.Lock()
	body, fresh := rtStat.body, rtStat.body != nil && time.Since(rtStat.at) < rtStatTTL
	rtStat.mu.Unlock()
	if fresh {
		return bannerFor(&admin.Result{Status: http.StatusOK, Body: body}, out)
	}
	res := c.call(http.MethodGet, "/api/admin/realtime", nil)
	if res.OK() {
		rtStat.mu.Lock()
		rtStat.body, rtStat.at = res.Body, time.Now()
		rtStat.mu.Unlock()
	}
	return bannerFor(res, out)
}

// rtStatForget drops the cached answer (after a change that restarts Realtime).
func rtStatForget() {
	rtStat.mu.Lock()
	rtStat.body = nil
	rtStat.mu.Unlock()
}
