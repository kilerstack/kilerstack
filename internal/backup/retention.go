package backup

import (
	"fmt"
	"sort"
	"time"
)

// Retention (nightly backups only; manual backups are never pruned):
//
//   - daily: the newest backup of each of the last 7 days (today and 6 days back);
//   - weekly: the newest backup of each of the last 4 ISO weeks (this week and 3 back);
//   - always: the single newest backup, so a long gap never empties the archive.
//
// Days and weeks are UTC. A backup that matches no rule is deleted.
const (
	KeepDays  = 7
	KeepWeeks = 4
)

// Item is the part of a backup that retention needs.
type Item struct {
	ID        int64
	CreatedAt time.Time
}

// Retain returns the IDs to keep. Items may come in any order.
func Retain(items []Item, now time.Time, days, weeks int) map[int64]bool {
	now = now.UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	dayFloor := today.AddDate(0, 0, -(days - 1))
	monday := today.AddDate(0, 0, -((int(today.Weekday()) + 6) % 7))
	weekFloor := monday.AddDate(0, 0, -7*(weeks-1))

	sorted := append([]Item(nil), items...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].CreatedAt.After(sorted[j].CreatedAt) })
	keep := map[int64]bool{}
	if len(sorted) > 0 {
		keep[sorted[0].ID] = true
	}
	seenDay, seenWeek := map[string]bool{}, map[string]bool{}
	for _, it := range sorted { // newest first: the first item of a bucket is its newest
		t := it.CreatedAt.UTC()
		if !t.Before(dayFloor) {
			if d := t.Format("2006-01-02"); !seenDay[d] {
				seenDay[d] = true
				keep[it.ID] = true
			}
		}
		if !t.Before(weekFloor) {
			y, w := t.ISOWeek()
			if k := fmt.Sprintf("%d-W%02d", y, w); !seenWeek[k] {
				seenWeek[k] = true
				keep[it.ID] = true
			}
		}
	}
	return keep
}

// NextRun returns the next time of day (hour:00, local time) after now.
func NextRun(now time.Time, hour int) time.Time {
	next := time.Date(now.Year(), now.Month(), now.Day(), hour, 0, 0, 0, now.Location())
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	return next
}
