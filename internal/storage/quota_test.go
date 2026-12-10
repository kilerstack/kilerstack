package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseQuotaMB(t *testing.T) {
	for in, want := range map[string]int64{"": 0, "0": 0, " 5 ": 5 << 20, "1024": 1 << 30} {
		got, err := parseQuotaMB(in)
		if err != nil || got != want {
			t.Errorf("parseQuotaMB(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"-1", "1.5", "10MB", "x"} {
		if _, err := parseQuotaMB(bad); err == nil {
			t.Errorf("parseQuotaMB(%q): want an error", bad)
		}
	}
}

func TestQuotaExceeded(t *testing.T) {
	cases := []struct {
		used, size, limit int64
		want              bool
	}{
		{0, 100, 0, false},   // no limit
		{0, 100, 100, false}, // exactly full
		{1, 100, 100, true},
		{100, -1, 100, false}, // unknown size: only the stored bytes count
		{101, -1, 100, true},
	}
	for _, c := range cases {
		if got := quotaExceeded(c.used, c.size, c.limit); got != c.want {
			t.Errorf("quotaExceeded(%d, %d, %d) = %v", c.used, c.size, c.limit, got)
		}
	}
}

func TestPendingTusBytes(t *testing.T) {
	s := &Service{root: t.TempDir()}
	dir, _ := s.tusDir("proj1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(id string, length int64, created time.Time) {
		b, _ := json.Marshal(tusState{ID: id, Length: length, Created: created})
		if err := os.WriteFile(filepath.Join(dir, id+".json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	id := func(c byte) string {
		b := make([]byte, 48)
		for i := range b {
			b[i] = c
		}
		return string(b)
	}
	write(id('a'), 100, time.Now())
	write(id('b'), 50, time.Now())
	write(id('c'), 999, time.Now().Add(-25*time.Hour)) // expired
	if got := s.pendingTusBytes("proj1", ""); got != 150 {
		t.Fatalf("pending = %d, want 150", got)
	}
	if got := s.pendingTusBytes("proj1", id('a')); got != 50 {
		t.Fatalf("pending without a = %d, want 50", got)
	}
}

func TestErrQuotaShape(t *testing.T) {
	e := errQuota(5 << 20)
	if e.Status != 413 || e.Message != "The project storage quota of 5 MB is exceeded" {
		t.Fatalf("got %+v", e)
	}
}
