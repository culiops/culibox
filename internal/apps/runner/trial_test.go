package runner

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/permission"
)

// newTrialRig is a rig whose instance is in trial (never approved).
func newTrialRig(t *testing.T) *runRig {
	t.Helper()
	r := newRunRig(t)
	putInTrial(t, r.st, testInst, r.power())
	return r
}

// approve approves the instance for its confirmed needs hash, as Approve does
// after a trial.
func (r *runRig) approve() {
	r.t.Helper()
	approveInStore(r.t, r.st, testInst, "trial-run", r.power())
}

// power is what the instance may do as its project is now, as the record of its
// approval says it.
func (r *runRig) power() permission.Power {
	r.t.Helper()
	in := r.instance()
	p, err := r.runner.cfg.Project(in.Project)
	if err != nil {
		r.t.Fatal(err)
	}
	res, _, err := apps.LiveNeeds(r.app.Manifest, p, in)
	if err != nil {
		return permission.Power{Format: permission.ReadFormat} // choices a test damaged on purpose
	}
	pw, err := apps.PowerOf(r.app.Manifest, res, apps.ProjectSigner(r.runner.cfg.Project), in.Project, in.App, nil)
	if err != nil {
		return permission.Power{Format: permission.ReadFormat} // no account to name: it allows no connection
	}
	return pw
}

// putInTrial gives the instance a new approval record in trial, for the needs
// it is confirmed with, as a confirm does.
func putInTrial(t *testing.T, st *store.Store, id string, power permission.Power) store.Instance {
	t.Helper()
	in, err := st.GetInstance(id)
	if err != nil {
		t.Fatal(err)
	}
	last, err := st.LatestRequest(id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	rid, err := permission.NewID()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRequest(id, last.ID, permission.Void, permission.Request{ID: rid, InstanceID: id, Project: in.Project, App: in.App,
		Mode: permission.Reusable, State: permission.Trial, NeedsHash: in.NeedsHash, Term: permission.TermUntilStopped,
		Power: power, CreatedAt: approvedAt}); err != nil {
		t.Fatal(err)
	}
	return in
}

// approvedAt is before every clock of the tests.
var approvedAt = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

// approveInStore puts it in trial and approves that trial until it is stopped.
func approveInStore(t *testing.T, st *store.Store, id, trialRun string, power permission.Power) {
	t.Helper()
	in := putInTrial(t, st, id, power)
	if ok, err := st.ApproveTrial(id, in.Version, in.NeedsHash, trialRun, "web", "CuliBox", approvedAt); !ok || err != nil {
		t.Fatalf("ApproveTrial = %v %v", ok, err)
	}
}

func (r *runRig) runTrial() store.Run {
	r.t.Helper()
	row, err := r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: store.TriggerTrial})
	if err != nil {
		r.t.Fatalf("Run: %v", err)
	}
	return row
}

// Plan §8 A2: a trial is a real run with every fence but no backfill. Its
// paid source is capped at per_run_requests (20), not the first run's
// backfill_requests (100), although no request was ever paid for.
func TestTrialHasNoBackfill(t *testing.T) {
	r := newTrialRig(t)
	row := r.runTrial()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	if got := r.envs["collect"]; len(got) != 1 || got[0]["APP_PAID_DEMO_PER_RUN"] != "20" {
		t.Fatalf("trial caps %v, want the per-run 20", got)
	}
	// A trial reporting more than per_run is over its cap, as any run is.
	r2 := newTrialRig(t)
	r2.play["collect"] = r2.collectWith(`{"count":3,"paid":{"demo":21}}`)
	wantRun(t, r2.runTrial(), store.StateFailed, ClassBudgetHit)
}

// A trial never uses up the backfill: its charge counts toward the month,
// and the first approved run with a paid charge still gets the backfill cap;
// the run after that gets per_run.
func TestTrialDoesNotConsumeBackfill(t *testing.T) {
	r := newTrialRig(t)
	r.runTrial() // charged 3 requests
	if usd, _ := r.st.MonthUSD(testInst, "2026-12"); usd < 0.0299 || usd > 0.0301 {
		t.Fatalf("month total after the trial %v, want its 0.03", usd)
	}
	r.approve()
	r.runNow()
	r.runNow()
	got := r.envs["collect"]
	if len(got) != 3 || got[1]["APP_PAID_DEMO_PER_RUN"] != "100" || got[2]["APP_PAID_DEMO_PER_RUN"] != "20" {
		t.Fatalf("caps trial, first approved, second approved = %v; want 20, 100, 20", got)
	}
}

// The run row keeps the confirmed needs hash it started under, which Approve
// binds a trial to.
func TestRunRecordsItsNeedsHash(t *testing.T) {
	r := newTrialRig(t)
	want := r.instance().NeedsHash
	row := r.runTrial()
	if row.NeedsHash != want || r.stored(row.ID).NeedsHash != want || row.Trigger != store.TriggerTrial {
		t.Fatalf("run %+v; want needs hash %q and trigger trial", row, want)
	}
}

// Approve (apps) accepts a trial whose step failures are only the agent's
// answer failing its checks; those are this package's words.
func TestApprovableClassesAreTheRunnersCheckClasses(t *testing.T) {
	want := []string{string(ClassCheckFailed), string(ClassSchemaInvalid), string(ClassMissingFile)}
	if got := apps.ApprovableClasses(); !slices.Equal(got, want) {
		t.Fatalf("apps.ApprovableClasses() = %v; want %v", got, want)
	}
}

// Fix round 1, Important 1: a run that is not a trial is refused at the claim
// unless the instance is approved for the hash it runs under, and a trial is
// refused once that hash is approved. Neither readies the box layer (on
// macOS, the VM) nor writes a row.
func TestRunClaimNeedsTheApproval(t *testing.T) {
	r := newTrialRig(t)
	readied := 0
	r.runner.cfg.Ready = func(context.Context, store.Instance, string) error { readied++; return nil }
	ctx := context.Background()
	refused := func(trigger string, want error) {
		t.Helper()
		if _, err := r.runner.Run(ctx, Request{InstanceID: testInst, Trigger: trigger}); !errors.Is(err, want) {
			t.Fatalf("%s: %v; want %v", trigger, err, want)
		}
		if readied != 0 {
			t.Fatalf("%s: the box layer was readied for a refused run", trigger)
		}
		if runs, _ := r.st.ListRuns(testInst, 0); len(runs) != 0 {
			t.Fatalf("%s: rows %+v", trigger, runs)
		}
	}
	for _, trig := range []string{"now", "schedule", "catch_up"} {
		refused(trig, permission.ErrTrialOnly)
	}
	// Approved, then the confirm changed (no carry): the approval is of the
	// old hash.
	r.approve()
	in := r.instance()
	if err := r.st.SetConfirmed(testInst, store.Confirmed{Version: in.Version, ConfirmedNeeds: in.ConfirmedNeeds,
		NeedsHash: in.NeedsHash + "-2", Params: in.Params, Picks: in.Picks, SourcesOn: in.SourcesOn}); err != nil {
		t.Fatal(err)
	}
	refused("now", store.ErrNotApproved)
	// Approved for the hash it is: a trial is refused, a run starts.
	r.confirm()
	r.approve()
	refused(store.TriggerTrial, store.ErrAlreadyApproved)
	wantRun(t, r.runNow(), store.StateSucceeded, ClassOK)
	if readied != 1 {
		t.Fatalf("readied %d times, want 1", readied)
	}
}

// A trial runs under the live needs hash. After the project changed under an
// approval, the gate is closed (live is not the approved hash) and Run trial
// is allowed; the claim takes it (its hash is not the approved one), and its
// first step pauses the instance for a reconfirm, as any run would. Before
// this, the trial was refused as already approved and nothing could run.
func TestTrialRunsUnderTheLiveHash(t *testing.T) {
	r := newRunRig(t) // approved
	stored := r.instance().NeedsHash
	r.setProject(func(p *needs.Project) { p.AWSConnections[0].AccountID = "210987654321" })
	row, err := r.runner.Run(context.Background(), Request{InstanceID: testInst, Trigger: store.TriggerTrial})
	if err != nil {
		t.Fatalf("trial after the project changed: %v", err)
	}
	if row.NeedsHash == "" || row.NeedsHash == stored {
		t.Fatalf("trial hash %q; want the live hash, not the stored %q", row.NeedsHash, stored)
	}
	wantRun(t, row, store.StateFailed, ClassNeedUnmet)
	if in := r.instance(); in.Paused != apps.PausedNeedReconfirm {
		t.Fatalf("paused %q, want need_reconfirm", in.Paused)
	}
}

// E5 fix round 1, Minor 1: the account of an sso_direct connection that could
// not be read stops the run, fail closed, with words that send the person to
// the AWS config. It is need_unmet, which heals itself once the account reads
// again: no reconfirm pause, no new trial. It stops a step that does not use
// the connection too: that one would go on to the confirmed-hash check and
// pause the instance for a reconfirm.
func TestUnreadAccountStopsTheRunWithoutAPause(t *testing.T) {
	for _, collectUses := range []string{"demo", "none"} {
		t.Run("collect uses "+collectUses, func(t *testing.T) {
			r := newRunRig(t)
			r.app.Manifest.Steps[0].Sources = collectUses
			r.setProject(func(p *needs.Project) {
				c := &p.AWSConnections[0]
				c.Kind = needs.KindSSODirect
			})
			r.confirm() // confirmed and approved on the sso_direct connection
			r.setProject(func(p *needs.Project) {
				c := &p.AWSConnections[0]
				c.AccountID, c.AccountUnknown = "", true
			})
			row := r.runNow()
			wantRun(t, row, store.StateFailed, ClassNeedUnmet)
			wantStep(t, r.steps(row.ID)["collect"], store.StateFailed, ClassNeedUnmet, "Can't read the AWS account for main; check the AWS config")
			if len(r.calls) != 0 || len(r.br.grantList()) != 0 {
				t.Fatalf("boxes %v, grants %+v; want none", r.calls, r.br.grantList())
			}
			if in := r.instance(); in.Paused != "" || in.ApprovedHash == "" {
				t.Fatalf("paused %q, approval %q; want neither paused nor sent back to trial", in.Paused, in.ApprovedHash)
			}
			r.setProject(func(p *needs.Project) {
				c := &p.AWSConnections[0]
				c.AccountID, c.AccountUnknown = "123456789012", false
			})
			if collectUses == "demo" {
				wantRun(t, r.runNow(), store.StateSucceeded, ClassOK)
			}
		})
	}
}
