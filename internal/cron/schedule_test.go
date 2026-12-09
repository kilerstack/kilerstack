package cron

import (
	"testing"
	"time"
)

func ts(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04:05", s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestParseScheduleErrors(t *testing.T) {
	for _, s := range []string{"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * 32 * *",
		"* * * 13 *", "* * * * 8", "5-1 * * * *", "*/0 * * * *", "a * * * *", "0 seconds", "60 seconds", "1.5 seconds",
		"1,,2 * * * *", "*/x * * * *", "* * $/2 * *"} {
		if _, err := ParseSchedule(s); err == nil {
			t.Errorf("ParseSchedule(%q): want error", s)
		}
	}
}

func TestInterval(t *testing.T) {
	s, err := ParseSchedule(" 2  seconds ")
	if err != nil || s.Interval != 2*time.Second {
		t.Fatalf("got %v %v", s, err)
	}
	if got := s.Next(ts("2026-01-01 00:00:00")); !got.Equal(ts("2026-01-01 00:00:02")) {
		t.Fatalf("next %v", got)
	}
	if _, err := ParseSchedule("1 second"); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseSchedule("59 SECONDS"); err != nil {
		t.Fatal(err)
	}
}

func TestNext(t *testing.T) {
	cases := []struct{ expr, from, want string }{
		{"* * * * *", "2026-03-01 10:00:00", "2026-03-01 10:01:00"},
		{"* * * * *", "2026-03-01 10:00:30", "2026-03-01 10:01:00"},
		{"*/15 * * * *", "2026-03-01 10:00:00", "2026-03-01 10:15:00"},
		{"*/15 * * * *", "2026-03-01 10:50:00", "2026-03-01 11:00:00"},
		{"7,22,37,52 * * * *", "2026-03-01 10:23:10", "2026-03-01 10:37:00"},
		{"0 9 * * *", "2026-03-01 09:00:00", "2026-03-02 09:00:00"},
		{"30 2 * * 1", "2026-03-01 00:00:00", "2026-03-02 02:30:00"}, // 2026-03-02 is a Monday
		{"0 0 1 1 *", "2026-03-01 00:00:00", "2027-01-01 00:00:00"},
		{"0 0 29 2 *", "2026-03-01 00:00:00", "2028-02-29 00:00:00"},
		{"0 0 $ * *", "2026-02-10 00:00:00", "2026-02-28 00:00:00"},
		{"0 0 $ * *", "2024-02-10 00:00:00", "2024-02-29 00:00:00"},
		{"0 12 * * mon-fri", "2026-03-06 12:00:00", "2026-03-09 12:00:00"}, // Friday -> Monday
		{"0 12 * * 7", "2026-03-01 12:00:00", "2026-03-08 12:00:00"},       // Sunday as 7
		{"0 0 * JAN,jun *", "2026-02-01 00:00:00", "2026-06-01 00:00:00"},
		{"10-12 8 * * *", "2026-03-01 08:11:00", "2026-03-01 08:12:00"},
		{"5/20 * * * *", "2026-03-01 10:00:00", "2026-03-01 10:05:00"},
		// Both day fields restricted: either matches (Vixie cron).
		{"0 0 15 * 1", "2026-03-01 00:00:00", "2026-03-02 00:00:00"},
	}
	for _, c := range cases {
		s, err := ParseSchedule(c.expr)
		if err != nil {
			t.Errorf("%q: %v", c.expr, err)
			continue
		}
		if got := s.Next(ts(c.from)); !got.Equal(ts(c.want)) {
			t.Errorf("%q from %s: got %s want %s", c.expr, c.from, got.Format(time.DateTime), c.want)
		}
	}
}

func TestNextNever(t *testing.T) {
	s, err := ParseSchedule("0 0 31 2 *")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Next(ts("2026-01-01 00:00:00")); !got.IsZero() {
		t.Fatalf("want zero, got %v", got)
	}
}
