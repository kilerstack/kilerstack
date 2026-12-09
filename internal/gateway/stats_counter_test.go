package gateway

import (
	"testing"
	"time"
)

func TestStatStore(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 30, 0, time.UTC)
	s := NewStatStore()
	s.now = func() time.Time { return now }
	s.Record("a", "rest", 200, 0)
	s.Record("a", "rest", 404, 0)
	s.Record("a", "rest", 500, 0)
	now = now.Add(2 * time.Minute)
	s.Record("a", "auth", 200, 0)
	snap := s.Snapshot("a", 5)
	var rest, auth StatSeries
	for _, x := range snap {
		switch x.Service {
		case "rest":
			rest = x
		case "auth":
			auth = x
		}
	}
	if rest.Total != 3 || rest.Warnings != 1 || rest.Errors != 1 {
		t.Errorf("rest = %+v", rest)
	}
	if rest.Requests[2] != 3 || auth.Requests[4] != 1 || len(rest.Requests) != 5 {
		t.Errorf("series: %v %v", rest.Requests, auth.Requests)
	}
	// older than the window drops out
	now = now.Add(2 * time.Hour)
	if s.Snapshot("a", 60)[0].Total != 0 {
		t.Error("old buckets must not count")
	}
	if ServiceOf("/rest/v1/x") != "rest" || ServiceOf("/foo") != "other" || ServiceOf("/realtime/v1/websocket") != "realtime" {
		t.Error("ServiceOf")
	}
}

func TestStatStoreFunctions(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 30, 0, time.UTC)
	s := NewStatStore()
	s.now = func() time.Time { return now }
	s.Record("a", "functions", 200, 20*time.Millisecond)
	s.RecordFn("a", "hello", "POST", "/x", 200, 20*time.Millisecond)
	s.RecordFn("a", "hello", "POST", "/x", 503, 60*time.Millisecond)
	slots, last := s.Slots("a", FnKey("hello"), 3)
	if len(slots) != 3 || slots[2].N != 2 || slots[2].C5 != 1 || slots[2].MaxMs != 60 || slots[2].SumMs != 80 || last.IsZero() {
		t.Errorf("slots = %+v", slots)
	}
	// the function key does not leak into the service counters
	for _, x := range s.Snapshot("a", 3) {
		if x.Service == "functions" && x.Total != 1 {
			t.Errorf("functions service total = %d", x.Total)
		}
	}
	if ev := s.Recent("a", "hello", 5); len(ev) != 2 || ev[0].Status != 503 {
		t.Errorf("recent = %+v", ev)
	}
	for i := 0; i < StatMaxEvents+10; i++ {
		s.RecordFn("a", "hello", "GET", "/", 200, 0)
	}
	if len(s.Recent("a", "hello", 1000)) != StatMaxEvents {
		t.Error("event ring is not capped")
	}
	s.Forget("a", "hello")
	if sl, _ := s.Slots("a", FnKey("hello"), 1); sl[0].N != 0 {
		t.Error("Forget keeps the function")
	}
	s.Forget("a", "")
	if s.Snapshot("a", 1)[3].Total != 0 {
		t.Error("Forget(ref) keeps the project")
	}
}
