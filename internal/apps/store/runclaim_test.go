package store

import (
	"errors"
	"testing"
)

func claim(id, instance, state string) Run {
	return Run{ID: id, InstanceID: instance, Trigger: "schedule", State: state, AppVersion: "1", NeedsHash: "h1"}
}

// A run claims only an instance that exists, is on and is not paused: a run
// cannot start under a delete, a turn-off or a pause that already happened.
func TestInsertRunningClaimsOnlyALiveInstance(t *testing.T) {
	s, _ := openTemp(t)

	// No such instance (deleted, or never there).
	if err := s.InsertRun(claim("r0", "gone", StateRunning)); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown instance: %v, want ErrNotFound", err)
	}
	if _, err := s.GetRun("r0"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a run row was written for an unknown instance: %v", err)
	}

	// Turned off.
	off := inst("off", "proj", "off")
	off.Enabled = false
	s.InsertInstance(off)
	if err := s.InsertRun(claim("r1", "off", StateRunning)); !errors.Is(err, ErrNotRunnable) {
		t.Errorf("disabled: %v, want ErrNotRunnable", err)
	}

	// Paused, whatever the reason.
	for i, reason := range []string{"need_reconfirm", "migration_failed", "budget_ceiling"} {
		id := "p" + string(rune('a'+i))
		in := inst(id, "proj", id)
		in.Paused = reason
		s.InsertInstance(in)
		if err := s.InsertRun(claim("rp"+id, id, StateRunning)); !errors.Is(err, ErrNotRunnable) {
			t.Errorf("paused %s: %v, want ErrNotRunnable", reason, err)
		}
		// A skipped slot is still recorded for a paused instance (skipped_reconfirm).
		sk := claim("sk"+id, id, StateSkipped)
		sk.Class = ClassSkippedReconf
		if err := s.InsertRun(sk); err != nil {
			t.Errorf("skipped row for paused %s: %v", reason, err)
		}
	}
	// ... and for a turned-off one.
	if err := s.InsertRun(claim("skoff", "off", StateSkipped)); err != nil {
		t.Errorf("skipped row for a disabled instance: %v", err)
	}
	// ... but not for one that does not exist.
	if err := s.InsertRun(claim("skgone", "gone", StateSkipped)); !errors.Is(err, ErrNotFound) {
		t.Errorf("skipped row for an unknown instance: %v, want ErrNotFound", err)
	}

	// A live instance claims as before.
	insertApproved(t, s, inst("live", "proj", "live"))
	if err := s.InsertRun(claim("rl", "live", StateRunning)); err != nil {
		t.Errorf("live instance: %v", err)
	}
	if err := s.InsertRun(claim("rl2", "live", StateRunning)); !errors.Is(err, ErrBusy) {
		t.Errorf("second claim: %v, want ErrBusy", err)
	}
}

// Delete and claim are one write each, so whichever comes second sees the
// other: after DeleteInstance returns, no run can claim the instance.
func TestInsertRunAfterDeleteInstanceIsRefused(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "proj", "app"))
	if err := s.DeleteInstance("i1", "2026-12"); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertRun(claim("r1", "i1", StateRunning)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if runs, _ := s.ListRuns("i1", 0); len(runs) != 0 {
		t.Fatalf("orphan runs: %+v", runs)
	}
}
