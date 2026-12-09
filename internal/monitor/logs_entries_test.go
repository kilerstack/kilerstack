package monitor

import (
	"testing"
	"time"
)

func TestDetectLevel(t *testing.T) {
	cases := map[string]string{
		"2026-12-08 21:30:17.755 UTC [199] LOG: checkpoint starting: time": "info",
		"2026-12-08 21:30:17.755 UTC [1362] ERROR:  division by zero":      "error",
		"2026-12-08 21:30:17.755 UTC [1362] WARNING:  something":           "warn",
		`time=2026-12-09T00:10:09.516+03:00 level=WARN msg="x"`:            "warn",
		`{"level":"error","msg":"bad"}`:                                    "error",
		`{"status":502,"path":"/x"}`:                                       "error",
		"12:00:00.000 [warning] realtime slow":                             "warn",
		"plain line":                                                       "info",
	}
	for in, want := range cases {
		got := detectLevel(in)
		if got != want {
			t.Errorf("detectLevel(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestShortMsgStripsPostgresPrefix(t *testing.T) {
	in := "2026-12-08 21:30:17.755 UTC [199] LOG:  checkpoint starting: time"
	if got := shortMsg(in); got != "checkpoint starting: time" {
		t.Errorf("shortMsg = %q", got)
	}
	if got := shortMsg(`{"level":"info","msg":"hello"}`); got != "hello" {
		t.Errorf("json shortMsg = %q", got)
	}
}

func TestParseWhen(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	if got, ok := parseWhen("2h", now); !ok || !got.Equal(now.Add(-2*time.Hour)) {
		t.Errorf("2h = %v %v", got, ok)
	}
	if _, ok := parseWhen("soon", now); ok {
		t.Error("soon parsed")
	}
	if got, ok := parseWhen("2026-12-09T10:00:00Z", now); !ok || got.Hour() != 10 {
		t.Errorf("rfc3339 = %v %v", got, ok)
	}
}
