package panel

import (
	"fmt"
	"strconv"
	"time"
)

// Server-side SVG bar charts for the function Overview. The template draws the
// rects; no chart library, no inline style.

type barView struct {
	X, Y, W, H float64
	Class      string // ok, warn, danger, accent
	Title      string
}

type chartView struct {
	Bars     []barView
	Max      string // label of the top of the scale
	From, To string
	Empty    bool
	Label    string // accessible name
	Width    int
	Height   int
}

const (
	chartW = 600
	chartH = 120
)

type metricPoint struct {
	T     int64  `json:"t"`
	Calls uint32 `json:"calls"`
	C4    uint32 `json:"c4xx"`
	C5    uint32 `json:"c5xx"`
	AvgMs uint32 `json:"avg_ms"`
	MaxMs uint32 `json:"max_ms"`
}

type metricsAnswer struct {
	Range   string        `json:"range"`
	StepSec int           `json:"step_sec"`
	Calls   uint64        `json:"calls"`
	C4      uint64        `json:"c4xx"`
	C5      uint64        `json:"c5xx"`
	AvgMs   float64       `json:"avg_ms"`
	MaxMs   uint32        `json:"max_ms"`
	Points  []metricPoint `json:"points"`
	Since   time.Time     `json:"counting_since"`
	Day     struct {
		Calls uint64 `json:"calls"`
		C4    uint64 `json:"c4xx"`
		C5    uint64 `json:"c5xx"`
	} `json:"last_24h"`
	LastCall *time.Time `json:"last_call"`
}

func timeLabel(t time.Time, rng string) string {
	if rng == "1d" {
		return t.Local().Format("Jan 2 15:04")
	}
	return t.Local().Format("15:04")
}

func axisLabels(m *metricsAnswer) (string, string) {
	if len(m.Points) == 0 {
		return "", ""
	}
	first := time.Unix(m.Points[0].T, 0)
	last := time.Unix(m.Points[len(m.Points)-1].T+int64(m.StepSec), 0)
	return timeLabel(first, m.Range), timeLabel(last, m.Range)
}

// callsChart stacks 2xx, 4xx and 5xx counts per bar.
func callsChart(m *metricsAnswer) chartView {
	cv := chartView{Width: chartW, Height: chartH, Label: "Invocations over time", Empty: m.Calls == 0}
	cv.From, cv.To = axisLabels(m)
	var max uint32 = 1
	for _, p := range m.Points {
		if p.Calls > max {
			max = p.Calls
		}
	}
	cv.Max = strconv.Itoa(int(max))
	n := len(m.Points)
	if n == 0 {
		return cv
	}
	slot := float64(chartW) / float64(n)
	bw := slot * 0.72
	for i, p := range m.Points {
		if p.Calls == 0 {
			continue
		}
		x := float64(i)*slot + (slot-bw)/2
		ok := p.Calls - p.C4 - p.C5
		y := float64(chartH)
		when := timeLabel(time.Unix(p.T, 0), m.Range)
		add := func(count uint32, class, what string) {
			if count == 0 {
				return
			}
			h := float64(count) / float64(max) * float64(chartH)
			if h < 2 {
				h = 2
			}
			y -= h
			cv.Bars = append(cv.Bars, barView{X: round1(x), Y: round1(y), W: round1(bw), H: round1(h), Class: class,
				Title: fmt.Sprintf("%s: %d %s", when, count, what)})
		}
		add(ok, "ok", "ok")
		add(p.C4, "warn", "4xx")
		add(p.C5, "danger", "5xx")
	}
	return cv
}

// perfChart draws the average run time per bar.
func perfChart(m *metricsAnswer) chartView {
	cv := chartView{Width: chartW, Height: chartH, Label: "Execution time over time", Empty: m.Calls == 0}
	cv.From, cv.To = axisLabels(m)
	var max uint32 = 1
	for _, p := range m.Points {
		if p.MaxMs > max {
			max = p.MaxMs
		}
	}
	cv.Max = fmtMs(float64(max))
	n := len(m.Points)
	if n == 0 {
		return cv
	}
	slot := float64(chartW) / float64(n)
	bw := slot * 0.72
	for i, p := range m.Points {
		if p.Calls == 0 {
			continue
		}
		x := float64(i)*slot + (slot-bw)/2
		when := timeLabel(time.Unix(p.T, 0), m.Range)
		hmax := float64(p.MaxMs) / float64(max) * float64(chartH)
		if hmax < 2 {
			hmax = 2
		}
		cv.Bars = append(cv.Bars, barView{X: round1(x), Y: round1(float64(chartH) - hmax), W: round1(bw), H: round1(hmax), Class: "soft",
			Title: fmt.Sprintf("%s: max %s", when, fmtMs(float64(p.MaxMs)))})
		havg := float64(p.AvgMs) / float64(max) * float64(chartH)
		if havg < 2 {
			havg = 2
		}
		cv.Bars = append(cv.Bars, barView{X: round1(x), Y: round1(float64(chartH) - havg), W: round1(bw), H: round1(havg), Class: "accent",
			Title: fmt.Sprintf("%s: average %s", when, fmtMs(float64(p.AvgMs)))})
	}
	return cv
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

func fmtMs(ms float64) string {
	if ms >= 1000 {
		return strconv.FormatFloat(ms/1000, 'f', 2, 64) + " s"
	}
	return strconv.FormatFloat(ms, 'f', 0, 64) + " ms"
}

func fmtRate(part, total uint64) string {
	if total == 0 || part == 0 {
		return "0%"
	}
	r := float64(part) * 100 / float64(total)
	if r > 0 && r < 0.1 {
		return "<0.1%"
	}
	return strconv.FormatFloat(r, 'f', 1, 64) + "%"
}

// relTime says how long ago t was: "3 minutes ago".
func relTime(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	plural := func(n int, unit string) string {
		if n == 1 {
			return "1 " + unit + " ago"
		}
		return strconv.Itoa(n) + " " + unit + "s ago"
	}
	switch {
	case d < 45*time.Second:
		return "just now"
	case d < time.Hour:
		return plural(int(d.Minutes()+0.5), "minute")
	case d < 24*time.Hour:
		return plural(int(d.Hours()+0.5), "hour")
	case d < 30*24*time.Hour:
		return plural(int(d.Hours()/24+0.5), "day")
	case d < 365*24*time.Hour:
		return plural(int(d.Hours()/24/30), "month")
	}
	return plural(int(d.Hours()/24/365), "year")
}
