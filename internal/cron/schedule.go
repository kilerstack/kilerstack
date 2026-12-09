package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a parsed pg_cron schedule: either a 5-field cron expression or
// an interval of 1-59 seconds ("30 seconds"). Times are UTC (pg_cron's
// default cron.timezone is GMT).
type Schedule struct {
	// Interval is set for "N seconds" schedules.
	Interval time.Duration

	minute uint64 // bit i: minute i
	hour   uint32
	dom    uint32 // bit i: day i (1-31)
	month  uint16 // bit i: month i (1-12)
	dow    uint8  // bit i: weekday i (0 = Sunday)

	lastDay bool // "$" in the day-of-month field
	domStar bool // day-of-month field starts with '*'
	dowStar bool // day-of-week field starts with '*'
}

var (
	monthNames = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
		"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}
	dowNames = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
)

// ParseSchedule parses "N seconds" (N in 1-59) or a 5-field cron expression
// (minute hour day-of-month month day-of-week). Fields accept "*", numbers,
// ranges "a-b", lists "a,b" and steps "*/n" or "a-b/n". Month and weekday
// accept 3-letter English names. Weekday 7 means Sunday. "$" in the
// day-of-month field means the last day of the month.
func ParseSchedule(s string) (*Schedule, error) {
	f := strings.Fields(s)
	if len(f) == 2 && (strings.EqualFold(f[1], "seconds") || strings.EqualFold(f[1], "second")) {
		n, err := strconv.Atoi(f[0])
		if err != nil || n < 1 || n > 59 {
			return nil, fmt.Errorf("invalid schedule: %q (use [1-59] seconds)", s)
		}
		return &Schedule{Interval: time.Duration(n) * time.Second}, nil
	}
	if len(f) != 5 {
		return nil, fmt.Errorf("invalid schedule: %q (use 5 cron fields or '[1-59] seconds')", s)
	}
	sc := &Schedule{}
	var err error
	var v uint64
	if v, _, err = parseField(f[0], 0, 59, nil, false); err != nil {
		return nil, fmt.Errorf("invalid schedule: minute field: %w", err)
	}
	sc.minute = v
	if v, _, err = parseField(f[1], 0, 23, nil, false); err != nil {
		return nil, fmt.Errorf("invalid schedule: hour field: %w", err)
	}
	sc.hour = uint32(v)
	if v, sc.lastDay, err = parseField(f[2], 1, 31, nil, true); err != nil {
		return nil, fmt.Errorf("invalid schedule: day-of-month field: %w", err)
	}
	sc.dom = uint32(v)
	sc.domStar = strings.HasPrefix(f[2], "*")
	if v, _, err = parseField(f[3], 1, 12, monthNames, false); err != nil {
		return nil, fmt.Errorf("invalid schedule: month field: %w", err)
	}
	sc.month = uint16(v)
	if v, _, err = parseField(f[4], 0, 7, dowNames, false); err != nil {
		return nil, fmt.Errorf("invalid schedule: day-of-week field: %w", err)
	}
	if v&(1<<7) != 0 { // 7 is Sunday
		v |= 1
	}
	sc.dow = uint8(v & 0x7f)
	sc.dowStar = strings.HasPrefix(f[4], "*")
	return sc, nil
}

// parseField returns a bit set for one cron field. allowLast permits "$".
func parseField(f string, lo, hi int, names map[string]int, allowLast bool) (bits uint64, last bool, err error) {
	if f == "" {
		return 0, false, fmt.Errorf("empty field")
	}
	for _, part := range strings.Split(f, ",") {
		if part == "" {
			return 0, false, fmt.Errorf("empty list item in %q", f)
		}
		rng, stepS, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			if step, err = strconv.Atoi(stepS); err != nil || step < 1 {
				return 0, false, fmt.Errorf("bad step in %q", part)
			}
		}
		a, b := lo, hi
		switch {
		case rng == "*":
		case allowLast && rng == "$" && !hasStep:
			last = true
			continue
		default:
			x, y, isRange := strings.Cut(rng, "-")
			if a, err = parseValue(x, names); err != nil {
				return 0, false, err
			}
			b = a
			if isRange {
				if b, err = parseValue(y, names); err != nil {
					return 0, false, err
				}
			} else if hasStep {
				b = hi // "5/10" means 5-hi step 10 in Vixie cron
			}
			if a < lo || b > hi || a > b {
				return 0, false, fmt.Errorf("%q is out of range %d-%d", part, lo, hi)
			}
		}
		for i := a; i <= b; i += step {
			bits |= 1 << uint(i)
		}
	}
	return bits, last, nil
}

func parseValue(s string, names map[string]int) (int, error) {
	if n, err := strconv.Atoi(s); err == nil && n >= 0 {
		return n, nil
	}
	if v, ok := names[strings.ToLower(s)]; ok && names != nil {
		return v, nil
	}
	return 0, fmt.Errorf("bad value %q", s)
}

// Next returns the first fire time strictly after t. For interval schedules
// it is t plus the interval. The zero time means "never" (an impossible date
// such as 31 February).
func (s *Schedule) Next(t time.Time) time.Time {
	if s.Interval > 0 {
		return t.Add(s.Interval)
	}
	t = t.UTC().Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(5, 0, 0)
	for t.Before(limit) {
		if s.month&(1<<uint(t.Month())) == 0 {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC)
			continue
		}
		if !s.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, time.UTC)
			continue
		}
		if s.hour&(1<<uint(t.Hour())) == 0 {
			t = t.Truncate(time.Hour).Add(time.Hour)
			continue
		}
		if s.minute&(1<<uint(t.Minute())) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}

// dayMatches follows Vixie cron: when both day fields are restricted a day
// matches if either field matches; otherwise the restricted field decides.
func (s *Schedule) dayMatches(t time.Time) bool {
	domOK := s.dom&(1<<uint(t.Day())) != 0
	if s.lastDay && t.AddDate(0, 0, 1).Month() != t.Month() {
		domOK = true
	}
	dowOK := s.dow&(1<<uint(t.Weekday())) != 0
	if s.domStar || s.dowStar {
		return domOK && dowOK
	}
	return domOK || dowOK
}
