package store

import (
	"testing"
	"time"

	"github.com/culiops/culibox/internal/permission"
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
	insertTrial(t, s, inst("i1", "proj", "app"))
	now := time.Unix(1_800_000_000, 0)
	r := Run{ID: "r1", InstanceID: "i1", Trigger: TriggerTrial, State: StateRunning, AppVersion: "1.0.0", NeedsHash: "h1", CreatedAt: now}
	if err := s.InsertRun(r); err != nil {
		t.Fatal(err)
	}
	r.State, r.NeedsHash = StateSucceeded, "other"
	if err := s.UpdateRun(r); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRun("r1")
	if err != nil || got.NeedsHash != "h1" || got.Trigger != "trial" {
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

// Fix round 1, Important 1: the claim itself checks the approval, in the same
// write transaction, so a run queued while approved never starts once the
// approval is gone or the confirm changed. A run (any trigger but trial) needs
// approved_hash = needs_hash = the hash it started under; a trial is refused
// when the instance is already approved for that hash.
func TestClaimChecksTheApproval(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "proj", "app") // needs hash h1
	insertTrial(t, s, in)
	n := 0
	claim := func(trigger, hash string) error {
		n++
		r := Run{ID: "r" + string(rune('a'+n)), InstanceID: "i1", Trigger: trigger, State: StateRunning, AppVersion: "1.0.0", NeedsHash: hash}
		err := s.InsertRun(r)
		if err == nil {
			r.State = StateSucceeded
			if uerr := s.UpdateRun(r); uerr != nil {
				t.Fatal(uerr)
			}
		}
		return err
	}
	for _, trig := range []string{"now", "schedule", "catch_up"} {
		if err := claim(trig, "h1"); err != permission.ErrTrialOnly {
			t.Errorf("%s, never approved: %v; want ErrTrialOnly", trig, err)
		}
	}
	// A trial of an instance in trial is claimed.
	if err := claim(TriggerTrial, "h1"); err != nil {
		t.Fatalf("trial in trial: %v", err)
	}
	approve(t, s, in)
	if err := claim("now", "h1"); err != nil {
		t.Fatalf("approved: %v", err)
	}
	if err := claim("now", "h0"); err != ErrNotApproved {
		t.Errorf("started under another hash: %v", err)
	}
	if err := claim(TriggerTrial, "h1"); err != ErrAlreadyApproved {
		t.Errorf("trial of an approved hash: %v; want ErrAlreadyApproved", err)
	}
	// A trial of needs that are not the confirmed ones (the project changed
	// since) is not a trial of the approved hash.
	if err := claim(TriggerTrial, "live-other"); err != nil {
		t.Errorf("trial under other live needs: %v", err)
	}
	// The confirm changed while a run waited: the approval is of the old hash.
	s.SetConfirmed("i1", Confirmed{Version: "1.0.0", ConfirmedNeeds: "{}", NeedsHash: "h2"})
	if err := claim("now", "h2"); err != ErrNotApproved {
		t.Errorf("approval of a replaced hash: %v", err)
	}
	if err := claim(TriggerTrial, "h2"); err != ErrNotApproved {
		t.Errorf("trial after the confirm changed, with no record for it: %v", err)
	}
	s.ClearApproval("i1")
	h2 := in
	h2.NeedsHash = "h2"
	if err := s.ReplaceRequest("i1", "req-i1", "", trialReq("q2", h2)); err != nil {
		t.Fatal(err)
	}
	approve(t, s, h2)
	if err := claim("schedule", "h2"); err != nil {
		t.Errorf("approved for the new hash: %v", err)
	}
	s.ClearApproval("i1")
	if err := claim("schedule", "h2"); err != ErrNotApproved {
		t.Errorf("approval cleared: %v", err)
	}
	// Rows that do not claim (a skipped slot) need no approval.
	if err := s.InsertRun(Run{ID: "skip", InstanceID: "i1", Trigger: "schedule", State: StateSkipped, AppVersion: "1.0.0"}); err != nil {
		t.Fatalf("skipped row: %v", err)
	}
	// Turned off or paused stays ErrNotRunnable, before the approval.
	s.SetEnabled("i1", false)
	if err := claim(TriggerTrial, "h2"); err != ErrNotRunnable {
		t.Errorf("off: %v", err)
	}

	// An empty hash is never an approval, even when every hash is empty: no
	// record is made for one.
	bare := inst("i2", "proj", "bare")
	bare.NeedsHash = ""
	if err := s.InsertInstanceRequest(bare, trialReq("q3", bare)); err == nil {
		t.Error("a record without a needs hash")
	}
	s.InsertInstance(bare)
	if err := s.InsertRun(Run{ID: "e1", InstanceID: "i2", Trigger: "now", State: StateRunning, AppVersion: "1.0.0"}); err != ErrNoRequest {
		t.Errorf("empty hashes: %v; want ErrNoRequest", err)
	}
}

// LatestTrial is the newest trial run of an instance (the order of
// ListRuns: created, then insertion), whatever its state; other triggers and
// other instances do not count. ErrNotFound without one.
func TestLatestTrial(t *testing.T) {
	s, _ := openTemp(t)
	for _, id := range []string{"i1", "i2"} {
		if err := s.InsertInstance(inst(id, "proj-"+id, "app")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.LatestTrial("i1"); err != ErrNotFound {
		t.Fatalf("no trial: %v", err)
	}
	t0 := time.Unix(1_800_000_000, 0)
	for _, r := range []Run{
		{ID: "r1", InstanceID: "i1", Trigger: TriggerTrial, State: StateSucceeded, CreatedAt: t0},
		{ID: "r2", InstanceID: "i1", Trigger: TriggerTrial, State: StateFailed, CreatedAt: t0}, // same second, inserted later
		{ID: "r3", InstanceID: "i1", Trigger: "now", State: StateSucceeded, CreatedAt: t0.Add(time.Hour)},
		{ID: "r4", InstanceID: "i2", Trigger: TriggerTrial, State: StateSucceeded, CreatedAt: t0.Add(2 * time.Hour)},
	} {
		if err := s.InsertRun(r); err != nil {
			t.Fatal(err)
		}
	}
	if r, err := s.LatestTrial("i1"); err != nil || r.ID != "r2" {
		t.Fatalf("latest trial of i1: %+v %v", r, err)
	}
}

// F1 review m4: a step row keeps its principal id (step-<hex>, the egress
// and broker principal of its box), set before the box runs, so a run's
// minted credentials are found by session, not by time. InsertStep writes
// it, UpdateStep leaves it, SetStepPrincipal sets it (ErrNotFound for an
// unknown step key).
func TestStepPrincipal(t *testing.T) {
	s, _ := openTemp(t)
	insertTrial(t, s, inst("i1", "proj", "app"))
	t0 := time.Unix(1_800_000_000, 0)
	if err := s.InsertRun(Run{ID: "r1", InstanceID: "i1", Trigger: TriggerTrial, State: StateRunning, NeedsHash: "h1", CreatedAt: t0}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertStep(Step{RunID: "r1", Step: "collect", Attempt: 1, State: StateRunning, Principal: "step-1111111111111111"}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertStep(Step{RunID: "r1", Step: "think", Attempt: 1, State: StateRunning}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStepPrincipal("r1", "think", 1, "step-2222222222222222"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStepPrincipal("r1", "nope", 1, "step-3333333333333333"); err != ErrNotFound {
		t.Fatalf("unknown step: %v", err)
	}
	if err := s.UpdateStep(Step{RunID: "r1", Step: "collect", Attempt: 1, State: StateSucceeded}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListSteps("r1")
	if err != nil || len(got) != 2 || got[0].Principal != "step-1111111111111111" || got[1].Principal != "step-2222222222222222" ||
		got[0].State != StateSucceeded {
		t.Fatalf("steps %+v %v", got, err)
	}
}
