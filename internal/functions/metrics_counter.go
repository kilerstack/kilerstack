package functions

// Invocation counters for the Overview charts and the Logs tab. They live in
// the gateway counter store (gateway.Stats), the single counting mechanism of
// the process: one key per function ("functions/<slug>"), one bucket per
// minute, kept for 24 hours. A restart of kilerstack resets them. This file only
// turns buckets into the chart shapes the panel reads.

import (
	"time"

	"github.com/kilerstack/kilerstack/internal/gateway"
)

// Invocation is one recent request (Logs tab).
type Invocation = gateway.Invocation

type fnMetrics struct{ st *gateway.StatStore }

func newMetrics() *fnMetrics { return &fnMetrics{st: gateway.Stats} }

// record counts one finished request.
func (fm *fnMetrics) record(ref, slug, method, path string, status int, d time.Duration) {
	fm.st.RecordFn(ref, slug, method, path, status, d)
}

// recent returns the newest requests first, at most limit.
func (fm *fnMetrics) recent(ref, slug string, limit int) []Invocation {
	return fm.st.Recent(ref, slug, limit)
}

// forget drops the counters of one function (slug "" = every function of the project).
func (fm *fnMetrics) forget(ref, slug string) { fm.st.Forget(ref, slug) }

// MetricPoint is one bar of a chart.
type MetricPoint struct {
	T     int64  `json:"t"` // unix seconds, start of the bar
	Calls uint32 `json:"calls"`
	C4    uint32 `json:"c4xx"`
	C5    uint32 `json:"c5xx"`
	AvgMs uint32 `json:"avg_ms"`
	MaxMs uint32 `json:"max_ms"`
}

// MetricsView is the answer for one function and time range.
type MetricsView struct {
	Range    string        `json:"range"`
	StepSec  int           `json:"step_sec"`
	Calls    uint64        `json:"calls"`
	C4       uint64        `json:"c4xx"`
	C5       uint64        `json:"c5xx"`
	AvgMs    float64       `json:"avg_ms"`
	MaxMs    uint32        `json:"max_ms"`
	Points   []MetricPoint `json:"points"`
	Since    time.Time     `json:"counting_since"`
	Day      MetricsDay    `json:"last_24h"`
	LastCall *time.Time    `json:"last_call"`
}

// MetricsDay sums the last 24 hours (the "errors" card).
type MetricsDay struct {
	Calls uint64 `json:"calls"`
	C4    uint64 `json:"c4xx"`
	C5    uint64 `json:"c5xx"`
}

// metricRanges maps a range name to minutes and bar width in minutes.
var metricRanges = map[string][2]int{
	"15m": {15, 1},
	"1h":  {60, 1},
	"3h":  {180, 3},
	"1d":  {1440, 24},
}

// NormalizeMetricsRange returns a known range name (default 1h).
func NormalizeMetricsRange(r string) string {
	if _, ok := metricRanges[r]; ok {
		return r
	}
	return "1h"
}

// view builds the chart data of one function.
func (fm *fnMetrics) view(ref, slug, rng string) MetricsView {
	rng = NormalizeMetricsRange(rng)
	cfg := metricRanges[rng]
	minutes, step := cfg[0], cfg[1]
	v := MetricsView{Range: rng, StepSec: step * 60, Points: []MetricPoint{}, Since: fm.st.Since()}
	key := gateway.FnKey(slug)
	slots, last := fm.st.Slots(ref, key, minutes)
	bars := minutes / step
	type acc struct {
		n, c4, c5 int64
		sum, max  int64
	}
	buckets := make([]acc, bars)
	var sumAll int64
	for idx, sl := range slots {
		if sl.N == 0 {
			continue
		}
		i := idx / step
		if i >= bars {
			i = bars - 1
		}
		b := &buckets[i]
		b.n += sl.N
		b.c4 += sl.C4
		b.c5 += sl.C5
		b.sum += sl.SumMs
		if sl.MaxMs > b.max {
			b.max = sl.MaxMs
		}
		v.Calls += uint64(sl.N)
		v.C4 += uint64(sl.C4)
		v.C5 += uint64(sl.C5)
		sumAll += sl.SumMs
		if uint32(sl.MaxMs) > v.MaxMs {
			v.MaxMs = uint32(sl.MaxMs)
		}
	}
	if v.Calls > 0 {
		v.AvgMs = float64(sumAll) / float64(v.Calls)
	}
	start := slots[0].Minute
	for i, b := range buckets {
		p := MetricPoint{T: (start + int64(i*step)) * 60, Calls: uint32(b.n), C4: uint32(b.c4), C5: uint32(b.c5), MaxMs: uint32(b.max)}
		if b.n > 0 {
			p.AvgMs = uint32(b.sum / b.n)
		}
		v.Points = append(v.Points, p)
	}
	day, _ := fm.st.Slots(ref, key, gateway.StatWindow)
	for _, sl := range day {
		v.Day.Calls += uint64(sl.N)
		v.Day.C4 += uint64(sl.C4)
		v.Day.C5 += uint64(sl.C5)
	}
	if !last.IsZero() {
		t := last
		v.LastCall = &t
	}
	return v
}
