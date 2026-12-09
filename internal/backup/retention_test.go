package backup

import (
	"testing"
	"time"
)

func TestRetain(t *testing.T) {
	now := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC) // Tuesday, ISO week 50
	var items []Item
	// 40 daily backups at 03:00 (ID = days ago + 1), plus an older backup on the first day.
	for i := 0; i < 40; i++ {
		items = append(items, Item{ID: int64(i + 1), CreatedAt: now.AddDate(0, 0, -i)})
	}
	items = append(items, Item{ID: 100, CreatedAt: now.Add(-time.Hour)})
	keep := Retain(items, now, KeepDays, KeepWeeks)

	for id := int64(1); id <= 7; id++ { // today and 6 days back
		if !keep[id] {
			t.Errorf("daily backup %d must stay", id)
		}
	}
	if keep[100] {
		t.Error("the older backup of a day must go")
	}
	// Weekly: newest of the ISO weeks 50, 49, 48, 47.
	// W49 newest = Sunday 2026-12-06 (ID 3, daily). W48 = Sunday 2026-11-29 (ID 10). W47 = Sunday 2026-11-22 (ID 17).
	for _, id := range []int64{10, 17} {
		if !keep[id] {
			t.Errorf("weekly backup %d must stay", id)
		}
	}
	if keep[8] || keep[11] || keep[18] || keep[24] || keep[40] {
		t.Error("backups outside both rules must go")
	}
	if len(keep) != 7+2 {
		t.Errorf("kept %d, want 9: %v", len(keep), keep)
	}
}

func TestRetainOldBackupsOutsideWindowsGo(t *testing.T) {
	now := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	items := []Item{
		{ID: 1, CreatedAt: now},
		{ID: 2, CreatedAt: now.AddDate(0, 0, -40)},
		{ID: 3, CreatedAt: now.AddDate(0, 0, -45)},
	}
	keep := Retain(items, now, KeepDays, KeepWeeks)
	if !keep[1] || keep[2] || keep[3] {
		t.Fatalf("keep = %v", keep)
	}
}

func TestRetainGapKeepsNewest(t *testing.T) {
	now := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	old := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)
	items := []Item{{ID: 1, CreatedAt: old}, {ID: 2, CreatedAt: old.AddDate(0, 0, 1)}}
	keep := Retain(items, now, KeepDays, KeepWeeks)
	if !keep[2] || keep[1] {
		t.Fatalf("a long gap must keep exactly the newest backup: %v", keep)
	}
	if got := Retain(nil, now, KeepDays, KeepWeeks); len(got) != 0 {
		t.Fatal("no items, nothing to keep")
	}
}

func TestNextRun(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 12, 8, 1, 0, 0, 0, loc)
	if got := NextRun(now, 3); !got.Equal(time.Date(2026, 12, 8, 3, 0, 0, 0, loc)) {
		t.Errorf("before the hour: %v", got)
	}
	now = time.Date(2026, 12, 8, 3, 0, 0, 0, loc)
	if got := NextRun(now, 3); !got.Equal(time.Date(2026, 12, 9, 3, 0, 0, 0, loc)) {
		t.Errorf("at the hour: %v", got)
	}
}
