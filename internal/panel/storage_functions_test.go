package panel

import (
	"strings"
	"testing"
	"time"
)

func TestFileKind(t *testing.T) {
	cases := map[[2]string]string{
		{"image/png", "a"}:                "image",
		{"video/mp4", "a"}:                "video",
		{"audio/mpeg", "a"}:               "audio",
		{"application/pdf", "a"}:          "pdf",
		{"application/json", "a"}:         "text",
		{"", "notes.md"}:                  "text",
		{"", "x.PNG"}:                     "image",
		{"application/octet-stream", "b"}: "file",
	}
	for in, want := range cases {
		if got := fileKind(in[0], in[1]); got != want {
			t.Errorf("fileKind(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}

func TestSplitSize(t *testing.T) {
	for in, want := range map[int64][2]string{
		50 << 20:           {"50", "MB"},
		2 << 30:            {"2", "GB"},
		512 << 10:          {"512", "KB"},
		100 << 10:          {"100", "KB"},
		1536 * 1024 * 1024: {"1536", "MB"},
		500:                {"0.48828125", "KB"},
	} {
		n, u := splitSize(in)
		if n != want[0] || u != want[1] {
			t.Errorf("splitSize(%d) = %s %s, want %s %s", in, n, u, want[0], want[1])
		}
	}
}

func TestCharts(t *testing.T) {
	now := time.Now().Unix() / 60 * 60
	m := &metricsAnswer{Range: "1h", StepSec: 60, Calls: 5, Points: []metricPoint{
		{T: now - 120, Calls: 3, C4: 1, AvgMs: 10, MaxMs: 20},
		{T: now - 60},
		{T: now, Calls: 2, C5: 2, AvgMs: 40, MaxMs: 90},
	}}
	cv := callsChart(m)
	if cv.Empty || cv.Max != "3" {
		t.Fatalf("calls chart %+v", cv)
	}
	classes := map[string]int{}
	for _, b := range cv.Bars {
		classes[b.Class]++
		if b.Y < 0 || b.Y+b.H > chartH+0.2 || b.X < 0 || b.X+b.W > chartW+0.2 {
			t.Errorf("bar outside the chart: %+v", b)
		}
		if !strings.Contains(b.Title, ":") {
			t.Errorf("bar has no title: %+v", b)
		}
	}
	if classes["ok"] != 1 || classes["warn"] != 1 || classes["danger"] != 1 {
		t.Errorf("classes %v", classes)
	}
	pv := perfChart(m)
	if pv.Empty || pv.Max != "90 ms" || len(pv.Bars) != 4 {
		t.Errorf("perf chart %+v", pv)
	}
	if !callsChart(&metricsAnswer{Range: "1h"}).Empty {
		t.Error("no calls must give an empty chart")
	}
}

func TestRatesAndTimes(t *testing.T) {
	if fmtRate(0, 0) != "0%" || fmtRate(0, 4) != "0%" || fmtRate(1, 4) != "25.0%" || fmtRate(1, 5000) != "<0.1%" {
		t.Errorf("fmtRate: %s %s %s %s", fmtRate(0, 0), fmtRate(0, 4), fmtRate(1, 4), fmtRate(1, 5000))
	}
	if fmtMs(12) != "12 ms" || fmtMs(1500) != "1.50 s" {
		t.Errorf("fmtMs: %s %s", fmtMs(12), fmtMs(1500))
	}
	now := time.Now()
	for d, want := range map[time.Duration]string{
		10 * time.Second:     "just now",
		5 * time.Minute:      "5 minutes ago",
		time.Hour:            "1 hour ago",
		3 * 24 * time.Hour:   "3 days ago",
		90 * 24 * time.Hour:  "3 months ago",
		800 * 24 * time.Hour: "2 years ago",
	} {
		if got := relTime(now.Add(-d)); got != want {
			t.Errorf("relTime(-%v) = %q, want %q", d, got, want)
		}
	}
	if relTime(time.Time{}) != "never" {
		t.Error("zero time")
	}
}

func TestDetailTab(t *testing.T) {
	for in, want := range map[string]string{
		"/projects/r/functions/hello":          "overview",
		"/projects/r/functions/hello/logs":     "logs",
		"/projects/r/functions/hello/code":     "code",
		"/projects/r/functions/hello/settings": "settings",
	} {
		if got := detailTab(in); got != want {
			t.Errorf("detailTab(%q) = %q", in, got)
		}
	}
}
