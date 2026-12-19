package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/config"
)

// trialRig is the rig with the real E5 gate (apps.ApprovalGate) over a
// project the test can change.
type trialRig struct {
	*rig
	mu   sync.Mutex
	proj needs.Project
}

func newTrialRig(t *testing.T, start time.Time) *trialRig {
	t.Helper()
	tr := &trialRig{rig: newRig(t, "catch_up_once", start), proj: needs.Project{Account: "work", EffectiveEgress: needs.Egress{Open: true}}}
	// One agent step, so the project's agent account is in the needs hash.
	tr.app.Manifest.Steps = []manifest.Step{{ID: "think", Kind: "agent"}}
	project := func(string) (needs.Project, error) {
		tr.mu.Lock()
		defer tr.mu.Unlock()
		return tr.proj, nil
	}
	tr.live, tr.decide = apps.LiveApproval(project), apps.ApprovalDecision
	tr.run.live = func(in store.Instance) string {
		p, _ := project(in.Project)
		res, _, err := apps.LiveNeeds(tr.app.Manifest, p, in)
		if err != nil {
			return in.NeedsHash
		}
		return res.NeedsHash
	}
	return tr
}

// addConfirmed adds an instance confirmed as a person's Enable stores it: the
// app's manifest and the needs hash of the project now. It starts in trial.
func (tr *trialRig) addConfirmed(id string, created time.Time) store.Instance {
	tr.t.Helper()
	b, err := json.Marshal(tr.app.Manifest)
	if err != nil {
		tr.t.Fatal(err)
	}
	res, err := needs.Resolve(tr.app.Manifest, tr.proj, nil)
	if err != nil {
		tr.t.Fatal(err)
	}
	project := "p" // the first instance; the others get their own project
	if !strings.HasSuffix(id, "1") {
		project = "p-" + id[len(id)-1:]
	}
	in := store.Instance{ID: id, Project: project, App: "cost", Version: "1.0.0", Enabled: true,
		ConfirmedNeeds: string(b), NeedsHash: res.NeedsHash, ScheduleHHMM: "07:00", CreatedAt: created}
	if err := tr.st.InsertInstance(in); err != nil {
		tr.t.Fatal(err)
	}
	got, _ := tr.st.GetInstance(id)
	return got
}

func (tr *trialRig) approve(in store.Instance) {
	tr.t.Helper()
	if done, err := tr.st.SetApproval(in.ID, in.Version, in.NeedsHash, "0123456789abcdef"); err != nil || !done {
		tr.t.Fatalf("SetApproval: %v, %v", done, err)
	}
}

// Plan §8 A2: schedule slots of an instance in trial run nothing and record
// nothing; once a trial is approved the next slot runs; when what the app may
// do changes (the live hash), the slots lock again.
func TestScheduleLockedUntilApproved(t *testing.T) {
	tr := newTrialRig(t, mon7)
	in := tr.addConfirmed("aaaaaaaaaaaaaaa1", mon7.Add(-24*time.Hour))
	tr.sch.tick()
	tr.noStart()
	if rows := tr.runs(in.ID); len(rows) != 0 {
		t.Fatalf("locked slot wrote rows %+v", rows)
	}
	tr.approve(in)
	tr.clock.set(mon7.Add(week))
	tr.sch.tick()
	if req := tr.waitStarted(); req.Trigger != TriggerSchedule || !req.Slot.Equal(mon7.Add(week)) {
		t.Fatalf("approved slot request %+v", req)
	}
	tr.sch.runWG.Wait()
	// The project now names another agent account: the live hash is not the
	// approved one, and the next slot is locked again, with no row.
	tr.mu.Lock()
	tr.proj.Account = "other"
	tr.mu.Unlock()
	tr.clock.set(mon7.Add(2 * week))
	tr.sch.tick()
	tr.noStart()
	if rows := notSkipped(tr.runs(in.ID)); len(rows) != 1 || len(tr.runs(in.ID)) != 1 {
		t.Fatalf("rows %+v; want only the approved run", tr.runs(in.ID))
	}
}

// Run now of an instance in trial is refused with the card's words, audited
// as an app_run_now refusal; approved, it runs.
func TestRunNowRefusedUntilApproved(t *testing.T) {
	tr := newTrialRig(t, mon7.Add(time.Hour))
	in := tr.addConfirmed("aaaaaaaaaaaaaaa1", mon7)
	err := tr.sch.RunNow(in.ID, "web")
	var ref *Refused
	if !errors.As(err, &ref) || ref.Reason != "Waiting for your trial and approval" {
		t.Fatalf("Run now in trial: %v", err)
	}
	tr.noStart()
	ev := tr.audit.events()
	if len(ev) != 1 || ev[0].Action != apps.ActionRunNow || ev[0].Detail != "refused: Waiting for your trial and approval" ||
		ev[0].Name != "p/cost" || ev[0].Actor != "web" {
		t.Fatalf("audit %+v", ev)
	}
	tr.approve(in)
	if err := tr.sch.RunNow(in.ID, "web"); err != nil {
		t.Fatalf("Run now approved: %v", err)
	}
	if req := tr.waitStarted(); req.Trigger != TriggerNow {
		t.Fatalf("request %+v", req)
	}
}

// Run trial is a new entry: trigger trial, allowed only while the instance is
// not approved for its live hash, audited like Run now (app_run_trial). It
// goes through the pause check and the one-running claim, never through the
// approval gate.
func TestRunTrialOnlyWhileInTrial(t *testing.T) {
	tr := newTrialRig(t, mon7.Add(time.Hour))
	in := tr.addConfirmed("aaaaaaaaaaaaaaa1", mon7)
	tr.run.block = make(chan struct{})
	if err := tr.sch.RunTrial(in.ID, "web"); err != nil {
		t.Fatalf("Run trial: %v", err)
	}
	if TriggerTrial != store.TriggerTrial {
		t.Fatalf("TriggerTrial %q", TriggerTrial)
	}
	if req := tr.waitStarted(); req.Trigger != TriggerTrial || !req.Slot.IsZero() {
		t.Fatalf("trial request %+v", req)
	}
	// One run at a time.
	err := tr.sch.RunTrial(in.ID, "web")
	var ref *Refused
	if !errors.As(err, &ref) || !strings.Contains(ref.Reason, "already running") {
		t.Fatalf("second trial while running: %v", err)
	}
	close(tr.run.block)
	tr.sch.runWG.Wait()
	tr.run.block = nil
	ev := tr.audit.events()
	if len(ev) != 2 || ev[0].Action != apps.ActionRunTrial || ev[0].Detail != "started · 1 of 3 today" ||
		ev[1].Action != apps.ActionRunTrial || !strings.HasPrefix(ev[1].Detail, "refused: ") {
		t.Fatalf("audit %+v", ev)
	}
	rows := tr.runs(in.ID)
	if len(rows) != 1 || rows[0].Trigger != store.TriggerTrial {
		t.Fatalf("rows %+v", rows)
	}

	// Paused: refused with the pause's words.
	tr.st.SetPaused(in.ID, apps.PausedNeedReconfirm, "")
	if err := tr.sch.RunTrial(in.ID, "web"); !errors.As(err, &ref) || !strings.Contains(ref.Reason, "waiting for you to confirm") {
		t.Fatalf("trial while paused: %v", err)
	}
	tr.st.SetPaused(in.ID, apps.PausedMigrationFailed, "the state migration to v1.0.0 failed")
	if err := tr.sch.RunTrial(in.ID, "web"); !errors.As(err, &ref) || !strings.Contains(ref.Reason, "migration") {
		t.Fatalf("trial while migration_failed: %v", err)
	}
	tr.st.SetPaused(in.ID, "", "")
	tr.st.SetEnabled(in.ID, false)
	if err := tr.sch.RunTrial(in.ID, "web"); !errors.As(err, &ref) || !strings.Contains(ref.Reason, "turned off") {
		t.Fatalf("trial while off: %v", err)
	}
	tr.st.SetEnabled(in.ID, true)
	tr.noStart()

	// Approved for the live hash: Run trial is refused, Run now is the way.
	tr.approve(in)
	if err := tr.sch.RunTrial(in.ID, "web"); !errors.As(err, &ref) || !strings.Contains(ref.Reason, "already approved") {
		t.Fatalf("trial when approved: %v", err)
	}
	tr.noStart()
	last := tr.audit.events()[len(tr.audit.events())-1]
	if last.Action != apps.ActionRunTrial || !strings.HasPrefix(last.Detail, "refused: ") {
		t.Fatalf("refusal row %+v", last)
	}
	// What the app may do changed since: in trial again, a trial may run.
	tr.mu.Lock()
	tr.proj.Account = "other"
	tr.mu.Unlock()
	if err := tr.sch.RunTrial(in.ID, "web"); err != nil {
		t.Fatalf("trial after the live hash changed: %v", err)
	}
	tr.waitStarted()
}

// A trial is a manual run: it counts toward the Run now limit of 3 a day,
// which bounds cost, and Run now's count includes trials.
func TestTrialCountsTowardRunNowLimit(t *testing.T) {
	tr := newTrialRig(t, time.Date(2026, 12, 17, 9, 0, 0, 0, ict))
	in := tr.addConfirmed("aaaaaaaaaaaaaaa1", mon7)
	for i := 0; i < 2; i++ {
		if err := tr.sch.RunTrial(in.ID, "web"); err != nil {
			t.Fatalf("trial %d: %v", i+1, err)
		}
		tr.waitStarted()
		tr.sch.runWG.Wait()
	}
	if left, err := tr.sch.RunNowLeft(in.ID); err != nil || left != 1 {
		t.Fatalf("left after 2 trials: %d, %v", left, err)
	}
	tr.approve(in)
	if err := tr.sch.RunNow(in.ID, "web"); err != nil {
		t.Fatalf("third manual run: %v", err)
	}
	tr.waitStarted()
	tr.sch.runWG.Wait()
	err := tr.sch.RunNow(in.ID, "web")
	var ref *Refused
	if !errors.As(err, &ref) || !strings.Contains(ref.Reason, "3 runs a day") {
		t.Fatalf("fourth manual run: %v", err)
	}
	// In trial again, a trial is refused by the same limit, naming it.
	tr.mu.Lock()
	tr.proj.Account = "other"
	tr.mu.Unlock()
	if err := tr.sch.RunTrial(in.ID, "web"); !errors.As(err, &ref) || !strings.Contains(ref.Reason, "3 runs a day") {
		t.Fatalf("fourth manual run as a trial: %v", err)
	}
	tr.noStart()
	if left, _ := tr.sch.RunNowLeft(in.ID); left != 0 {
		t.Fatalf("left %d", left)
	}
}

// A queued trial that CuliBox stops before it starts gets its "not started"
// row, under its own action; the runner refusing it does too.
func TestLostTrialAudited(t *testing.T) {
	tr := newTrialRig(t, mon7.Add(time.Hour))
	tr.sch = tr.newScheduler(Config{MaxRuns: 1})
	a := tr.addConfirmed("aaaaaaaaaaaaaaa1", mon7)
	b := tr.addConfirmed("aaaaaaaaaaaaaaa2", mon7)
	tr.run.block = make(chan struct{})
	if err := tr.sch.RunTrial(a.ID, "web"); err != nil {
		t.Fatal(err)
	}
	tr.waitStarted()
	if err := tr.sch.RunTrial(b.ID, "web"); err != nil {
		t.Fatal(err)
	}
	tr.sch.Halt()
	close(tr.run.block)
	tr.sch.Stop()
	var lost bool
	for _, e := range tr.audit.events() {
		if e.Name == "p-2/cost" && e.Action == apps.ActionRunTrial && strings.HasPrefix(e.Detail, "not started: ") {
			lost = true
		}
	}
	if !lost {
		t.Fatalf("no not-started trial row: %+v", tr.audit.events())
	}

	tr2 := newTrialRig(t, mon7.Add(time.Hour))
	c := tr2.addConfirmed("aaaaaaaaaaaaaaa3", mon7)
	tr2.run.err = errors.New("the app is not in the catalog")
	if err := tr2.sch.RunTrial(c.ID, "web"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		ev := tr2.audit.events()
		if len(ev) == 2 && ev[1].Action == apps.ActionRunTrial && strings.HasPrefix(ev[1].Detail, "not started: ") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("audit %+v", ev)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Fix round 1, Important 1: a run queued while the instance was approved is
// checked again at its claim, in the claim's own write: once the approval is
// gone it never starts. A queued Run now ends as a lost Run now (audited); a
// queued schedule slot stays quiet, as the closed gate would have left it.
func TestQueuedRunRechecksTheApproval(t *testing.T) {
	for _, trigger := range []string{TriggerNow, TriggerSchedule} {
		t.Run(trigger, func(t *testing.T) {
			tr := newTrialRig(t, mon7.Add(-time.Minute))
			tr.sch = tr.newScheduler(Config{MaxRuns: 2})
			ins := []store.Instance{
				tr.addConfirmed("aaaaaaaaaaaaaaa1", mon7.Add(-24*time.Hour)),
				tr.addConfirmed("aaaaaaaaaaaaaaa2", mon7.Add(-24*time.Hour)),
				tr.addConfirmed("aaaaaaaaaaaaaaa3", mon7.Add(-24*time.Hour)),
			}
			for _, in := range ins {
				tr.approve(in)
			}
			c := ins[2]
			tr.run.block = make(chan struct{})
			if trigger == TriggerNow {
				for _, in := range ins {
					if err := tr.sch.RunNow(in.ID, "web"); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				tr.clock.set(mon7)
				tr.sch.tick()
			}
			tr.waitStarted()
			tr.waitStarted()
			tr.noStart() // the third waits for a place
			// A growth and reconfirm while it waits: the approval is gone.
			if err := tr.st.ClearApproval(c.ID); err != nil {
				t.Fatal(err)
			}
			close(tr.run.block)
			tr.sch.runWG.Wait()
			for _, r := range tr.runs(c.ID) {
				t.Errorf("a row for the unapproved instance: %+v", r)
			}
			var lost bool
			for _, e := range tr.audit.events() {
				if e.Name == "p-3/cost" && e.Action == apps.ActionRunNow && strings.HasPrefix(e.Detail, "not started: ") {
					lost = true
				}
			}
			if lost != (trigger == TriggerNow) {
				t.Fatalf("lost Run now row %v; audit %+v", lost, tr.audit.events())
			}
		})
	}
}

// E5 fix round 1, Important 2 (b): the gate's live half reads the project
// (for an sso_direct account, the host's AWS files), so the scheduler calls
// it without its lock. A read that hangs holds up only its own caller: Halt,
// which takes the lock, still finishes. Before, the read ran under the lock
// and Halt waited for it.
func TestGateReadsTheProjectOutsideTheLock(t *testing.T) {
	for _, path := range []string{"tick", "RunNow", "CheckSignIns"} {
		t.Run(path, func(t *testing.T) {
			tr := newTrialRig(t, mon7.Add(-time.Minute))
			tr.sch = tr.newScheduler(Config{
				SignInConns: func(store.Instance) ([]config.AWSConnection, error) { return nil, nil },
			})
			a := tr.addConfirmed("aaaaaaaaaaaaaaa1", mon7.Add(-24*time.Hour))
			tr.approve(a)
			entered, release := make(chan struct{}, 8), make(chan struct{})
			inner := tr.live
			tr.live = func(in store.Instance) apps.Live {
				entered <- struct{}{}
				<-release
				return inner(in)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				switch path {
				case "tick":
					tr.clock.set(mon7)
					tr.sch.tick()
				case "RunNow":
					tr.sch.RunNow(a.ID, "web")
				case "CheckSignIns":
					tr.sch.CheckSignIns(context.Background())
				}
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("the live half was never asked")
			}
			halted := make(chan struct{})
			go func() { tr.sch.Halt(); close(halted) }()
			select {
			case <-halted:
			case <-time.After(2 * time.Second):
				close(release)
				t.Fatal("Halt waited for a project read: it ran under the scheduler's lock")
			}
			close(release)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s did not return", path)
			}
			tr.noStart() // halted: nothing starts after the read
		})
	}
}

// Minor 1: an instance whose sso_direct account cannot be read is held, with
// those words (not the trial's): Run now and Run trial are both refused with
// them, and its slots run nothing.
func TestHeldInstanceIsRefusedWithTheHoldWords(t *testing.T) {
	const hold = "Can't read the AWS account for prod; check the AWS config"
	tr := newTrialRig(t, mon7.Add(-time.Minute))
	in := tr.addConfirmed("aaaaaaaaaaaaaaa1", mon7.Add(-24*time.Hour))
	tr.live = func(store.Instance) apps.Live { return apps.Live{Hold: hold} }
	var ref *Refused
	if err := tr.sch.RunTrial(in.ID, "web"); !errors.As(err, &ref) || ref.Reason != hold {
		t.Fatalf("trial: %v; want refused with %q", err, hold)
	}
	tr.approve(in)
	if err := tr.sch.RunNow(in.ID, "web"); !errors.As(err, &ref) || ref.Reason != hold {
		t.Fatalf("Run now: %v; want refused with %q", err, hold)
	}
	tr.clock.set(mon7)
	tr.sch.tick()
	tr.noStart()
}

// The live half is read before the lock, so manualRun reads the instance
// again under it: a turn-off that lands during the read is seen.
func TestRunNowRereadsTheInstanceAfterTheLiveRead(t *testing.T) {
	tr := newTrialRig(t, mon7.Add(-time.Minute))
	in := tr.addConfirmed("aaaaaaaaaaaaaaa1", mon7.Add(-24*time.Hour))
	tr.approve(in)
	inner := tr.live
	tr.live = func(x store.Instance) apps.Live {
		if err := tr.st.SetEnabled(x.ID, false); err != nil {
			t.Error(err)
		}
		return inner(x)
	}
	var ref *Refused
	if err := tr.sch.RunNow(in.ID, "web"); !errors.As(err, &ref) || !strings.Contains(ref.Reason, "turned off") {
		t.Fatalf("Run now: %v; want refused as turned off", err)
	}
	tr.noStart()
}
