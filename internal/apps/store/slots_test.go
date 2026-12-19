package store

import (
	"errors"
	"testing"
	"time"
)

// LastSlot is the latest schedule slot the instance already has an answer
// for: a run or a skipped row with that slot, or a quiet slot (one that passed
// while the instance was turned off or waiting for approval, which records no
// row). The scheduler starts from it after a restart, so a slot that passed
// while the app was off is never caught up as "missed".
func TestLastSlot(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.InsertInstance(inst("i1", "p", "a")); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LastSlot("i1"); err != nil || !got.IsZero() {
		t.Fatalf("no runs: %v, %v; want zero", got, err)
	}
	if _, err := s.LastSlot("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown instance: %v; want ErrNotFound", err)
	}
	t1 := time.Unix(1_800_000_000, 0)
	t2 := t1.Add(7 * 24 * time.Hour)
	t3 := t2.Add(7 * 24 * time.Hour)
	add := func(id string, slot time.Time, state string) {
		t.Helper()
		if err := s.InsertRun(Run{ID: id, InstanceID: "i1", Trigger: "schedule", Slot: slot, State: state, AppVersion: "1"}); err != nil {
			t.Fatal(err)
		}
	}
	add("r1", t2, StateSucceeded)
	add("r2", t1, StateSkipped)
	add("r3", time.Time{}, StateSucceeded) // a run now has no slot
	if got, _ := s.LastSlot("i1"); !got.Equal(t2) {
		t.Fatalf("LastSlot = %v; want %v", got, t2)
	}
	// A quiet slot later than every row moves it on; an older one never moves
	// it back.
	if err := s.NoteQuietSlot("i1", t3); err != nil {
		t.Fatal(err)
	}
	if err := s.NoteQuietSlot("i1", t1); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.LastSlot("i1"); !got.Equal(t3) {
		t.Fatalf("after quiet slot: %v; want %v", got, t3)
	}
	if err := s.NoteQuietSlot("nope", t3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("quiet slot of unknown instance: %v; want ErrNotFound", err)
	}
}

// SetClock moves RunsToday's "today", so a scheduler on a fake clock counts
// the same day the store does.
func TestSetClockMovesToday(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "p", "a"))
	day := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	if err := s.InsertRun(Run{ID: "a", InstanceID: "i1", Trigger: "now", State: StateSucceeded, AppVersion: "1", CreatedAt: day}); err != nil {
		t.Fatal(err)
	}
	s.SetClock(func() time.Time { return day.Add(time.Hour) })
	if n, err := s.RunsToday("i1", "now", time.UTC); err != nil || n != 1 {
		t.Fatalf("same day: %d, %v; want 1", n, err)
	}
	s.SetClock(func() time.Time { return day.Add(24 * time.Hour) })
	if n, _ := s.RunsToday("i1", "now", time.UTC); n != 0 {
		t.Fatalf("next day: %d; want 0", n)
	}
}
