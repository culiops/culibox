package store

import (
	"testing"
	"time"
)

// E5 (plan §8 A2): an instance starts in trial. InsertInstance never writes an
// approval, whatever the row says; only SetApproval does.
func TestNewInstanceHasNoApproval(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "proj", "app")
	in.ApprovedHash, in.ApprovedTrialRun = "h", "r1"
	if err := s.InsertInstance(in); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetInstance("i1")
	if err != nil {
		t.Fatal(err)
	}
	if got.ApprovedHash != "" || got.ApprovedTrialRun != "" {
		t.Fatalf("new instance approved: %q %q", got.ApprovedHash, got.ApprovedTrialRun)
	}
}

// SetApproval stores the approval only while the instance is still at the
// version and needs hash the trial was approved under, and not waiting for a
// reconfirm.
func TestSetApprovalBoundToConfirm(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "proj", "app") // version 1.0.0, needs hash "h"
	if err := s.InsertInstance(in); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string][2]string{
		"another version": {"1.1.0", in.NeedsHash},
		"another hash":    {in.Version, "h2"},
		"empty hash":      {in.Version, ""},
	} {
		if done, err := s.SetApproval("i1", c[0], c[1], "r1"); err != nil || done {
			t.Errorf("%s: done %v, %v; want refused", name, done, err)
		}
	}
	if done, err := s.SetApproval("nope", in.Version, in.NeedsHash, "r1"); err != nil || done {
		t.Errorf("unknown id: %v, %v", done, err)
	}
	s.SetPaused("i1", "need_reconfirm", "asks for more")
	if done, _ := s.SetApproval("i1", in.Version, in.NeedsHash, "r1"); done {
		t.Error("approved while waiting for a reconfirm")
	}
	s.SetPaused("i1", "budget_ceiling", "limit")
	if done, err := s.SetApproval("i1", in.Version, in.NeedsHash, "r1"); err != nil || !done {
		t.Fatalf("SetApproval: %v, %v", done, err)
	}
	got, _ := s.GetInstance("i1")
	if got.ApprovedHash != in.NeedsHash || got.ApprovedTrialRun != "r1" {
		t.Fatalf("approval %q %q", got.ApprovedHash, got.ApprovedTrialRun)
	}
	if err := s.ClearApproval("i1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetInstance("i1"); got.ApprovedHash != "" || got.ApprovedTrialRun != "" {
		t.Fatalf("after ClearApproval: %q %q", got.ApprovedHash, got.ApprovedTrialRun)
	}
}

// A pause for a reconfirm on growth clears the approval in the same write.
func TestSetPausedClearingApproval(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "proj", "app")
	s.InsertInstance(in)
	s.SetApproval("i1", in.Version, in.NeedsHash, "r1")
	if err := s.SetPausedClearingApproval("i1", "need_reconfirm", "v1.1.0 asks for more"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetInstance("i1")
	if got.Paused != "need_reconfirm" || got.PauseReason != "v1.1.0 asks for more" || got.ApprovedHash != "" || got.ApprovedTrialRun != "" {
		t.Fatalf("instance %+v", got)
	}
	if err := s.SetPausedClearingApproval("nope", "need_reconfirm", "x"); err != ErrNotFound {
		t.Fatalf("unknown id: %v", err)
	}
}

// An upgrade that asks for nothing new carries the approval to its new hash
// (CarryApproval); any other confirm leaves the approval as it is, so a new
// hash no longer matches it.
func TestSetConfirmedCarriesApproval(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "proj", "app")
	s.InsertInstance(in)
	s.SetApproval("i1", in.Version, in.NeedsHash, "r1")

	if err := s.SetConfirmed("i1", Confirmed{Version: "1.0.1", ConfirmedNeeds: "{}", NeedsHash: "h2", CarryApproval: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetInstance("i1"); got.ApprovedHash != "h2" || got.ApprovedTrialRun != "r1" {
		t.Fatalf("carried: %q %q", got.ApprovedHash, got.ApprovedTrialRun)
	}
	if err := s.SetConfirmed("i1", Confirmed{Version: "1.0.2", ConfirmedNeeds: "{}", NeedsHash: "h3"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetInstance("i1"); got.ApprovedHash != "h2" {
		t.Fatalf("a confirm without the carry moved the approval to %q", got.ApprovedHash)
	}
	// An approval of another hash than the confirmed one is not carried.
	if err := s.SetConfirmed("i1", Confirmed{Version: "1.0.3", ConfirmedNeeds: "{}", NeedsHash: "h4", CarryApproval: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetInstance("i1"); got.ApprovedHash != "h2" {
		t.Fatalf("a stale approval was carried to %q", got.ApprovedHash)
	}
	// No approval: nothing to carry.
	s.ClearApproval("i1")
	s.SetConfirmed("i1", Confirmed{Version: "1.0.3", ConfirmedNeeds: "{}", NeedsHash: "h4"})
	s.SetConfirmed("i1", Confirmed{Version: "1.0.4", ConfirmedNeeds: "{}", NeedsHash: "h5", CarryApproval: true})
	if got, _ := s.GetInstance("i1"); got.ApprovedHash != "" {
		t.Fatalf("no approval became %q", got.ApprovedHash)
	}
}

// A run keeps the needs hash it ran under (set at the claim, never updated).
func TestRunKeepsItsNeedsHash(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "proj", "app"))
	now := time.Unix(1_800_000_000, 0)
	r := Run{ID: "r1", InstanceID: "i1", Trigger: TriggerTrial, State: StateRunning, AppVersion: "1.0.0", NeedsHash: "h", CreatedAt: now}
	if err := s.InsertRun(r); err != nil {
		t.Fatal(err)
	}
	r.State, r.NeedsHash = StateSucceeded, "other"
	if err := s.UpdateRun(r); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRun("r1")
	if err != nil || got.NeedsHash != "h" || got.Trigger != "trial" {
		t.Fatalf("run %+v, %v", got, err)
	}
}

// A trial's paid requests count toward the month (they cost money) but never
// use up the backfill: HasLedger counts only charges of other runs.
func TestTrialLedgerKeepsTheBackfill(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "proj", "a"))
	if err := s.AddTrialLedger("i1", "2026-12", "demo", 3, 0.03); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTrialLedger("i1", "2026-12", "demo", 2, 0.02); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.HasLedger("i1", "demo"); err != nil || ok {
		t.Fatalf("after a trial charge: HasLedger %v, %v; want false", ok, err)
	}
	if usd, _ := s.MonthUSD("i1", "2026-12"); usd < 0.0499 || usd > 0.0501 {
		t.Fatalf("month %v, want the trial's 0.05", usd)
	}
	s.AddLedger("i1", "2026-12", "demo", 1, 0.01)
	if ok, _ := s.HasLedger("i1", "demo"); !ok {
		t.Fatal("a charge of an approved run does not count")
	}
	if usd, _ := s.MonthUSD("i1", "2026-12"); usd < 0.0599 || usd > 0.0601 {
		t.Fatalf("month %v, want 0.06", usd)
	}
}
