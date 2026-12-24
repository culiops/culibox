package apps

import (
	"errors"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/permission"
)

// gate is the rig's approval gate, on the rig's project reader.
func (r *rig) gate() func(store.Instance) (bool, string) {
	return ApprovalGate(r.svc.Live)
}

func (r *rig) get(t *testing.T, id string) store.Instance {
	t.Helper()
	in, err := r.st.GetInstance(id)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// fixtureSteps are the step ids of the fixture app, in order.
var fixtureSteps = []string{"collect", "think", "check", "report"}

// trialRun records an ended trial run of in (trigger trial, at its version and
// needs hash) with one row per step: every step succeeded unless rows says
// otherwise ("state/class", "" = no row for that step).
func (r *rig) trialRun(t *testing.T, in store.Instance, state, class string, rows map[string]string) store.Run {
	t.Helper()
	run := store.Run{ID: newHex(t), InstanceID: in.ID, Trigger: store.TriggerTrial, State: state, Class: class,
		AppVersion: in.Version, NeedsHash: in.NeedsHash, CreatedAt: testNow, StartedAt: testNow, EndedAt: testNow}
	if q, err := r.st.LatestRequest(in.ID); err == nil {
		run.RequestID = q.ID // as its claim does
	}
	if err := r.st.InsertRun(run); err != nil {
		t.Fatal(err)
	}
	for _, s := range fixtureSteps {
		sc, ok := rows[s]
		if !ok {
			sc = "succeeded/ok"
		}
		if sc == "" {
			continue
		}
		st, cl, _ := strings.Cut(sc, "/")
		if err := r.st.InsertStep(store.Step{RunID: run.ID, Step: s, Attempt: 1, State: st, Class: cl}); err != nil {
			t.Fatal(err)
		}
	}
	return run
}

func newHex(t *testing.T) string {
	t.Helper()
	id, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// approve runs a good trial of in and approves it with the live hash.
func (r *rig) approve(t *testing.T, in store.Instance) store.Run {
	t.Helper()
	run := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
	if err := r.svc.Approve(in.Project, in.App, run.ID, in.NeedsHash, "web"); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	return run
}

// Plan §8 A2: every new instance starts in trial. Its gate is closed with the
// card's words until a trial is approved.
func TestNewInstanceIsTrial(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	if in.ApprovedHash != "" || in.ApprovedTrialRun != "" {
		t.Fatalf("new instance approved: %q %q", in.ApprovedHash, in.ApprovedTrialRun)
	}
	if ReasonWaitingApproval != "Waiting for your trial and approval" {
		t.Fatalf("the card's words are %q", ReasonWaitingApproval)
	}
	ok, why := r.gate()(in)
	if ok || why != ReasonWaitingApproval {
		t.Fatalf("gate of a new instance = %v %q", ok, why)
	}
	// Turned off and on again, it is the same instance and still in trial.
	if err := r.svc.Disable("proj", "fixture", "web"); err != nil {
		t.Fatal(err)
	}
	again := r.enable(t, "proj")
	if ok, _ := r.gate()(again); ok || again.ApprovedHash != "" {
		t.Fatalf("re-enabled instance: gate open %v, approved %q", ok, again.ApprovedHash)
	}
	// Approved, the gate opens and the instance keeps the run and hash.
	run := r.approve(t, again)
	got := r.get(t, in.ID)
	if got.ApprovedHash != got.NeedsHash || got.ApprovedTrialRun != run.ID {
		t.Fatalf("approval %q %q", got.ApprovedHash, got.ApprovedTrialRun)
	}
	if ok, why := r.gate()(got); !ok {
		t.Fatalf("approved instance gate closed: %s", why)
	}
}

// Approve needs a trial of this instance that ended with every step started:
// succeeded, or check_failed with every step run. A trial that ended crash,
// need_unmet, auth, quota or budget_hit measured nothing.
func TestApproveNeedsEndedTrial(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	refuse := func(name, runID string, want error) {
		t.Helper()
		err := r.svc.Approve("proj", "fixture", runID, in.NeedsHash, "web")
		if !errors.Is(err, want) {
			t.Errorf("%s: Approve = %v; want %v", name, err, want)
		}
		if got := r.get(t, in.ID); got.ApprovedHash != "" {
			t.Fatalf("%s: approved", name)
		}
	}
	refuse("unknown run", "0123456789abcdef", ErrNotTrialRun)
	now := store.Run{ID: newHex(t), InstanceID: in.ID, Trigger: "now", State: store.StateSucceeded, Class: "ok",
		AppVersion: in.Version, NeedsHash: in.NeedsHash, CreatedAt: testNow}
	r.st.InsertRun(now)
	refuse("a Run now run", now.ID, ErrNotTrialRun)
	other := r.enable(t, "other")
	refuse("another instance's trial", r.trialRun(t, other, store.StateSucceeded, "ok", nil).ID, ErrNotTrialRun)

	running := r.trialRun(t, in, store.StateRunning, "", map[string]string{"think": "", "check": "", "report": ""})
	refuse("a trial still running", running.ID, ErrTrialIncomplete)
	running.State, running.Class = store.StateFailed, "crash"
	r.st.UpdateRun(running)
	for _, class := range []string{"crash", "need_unmet", "auth", "quota", "budget_hit", "timeout", "denied_tool"} {
		run := r.trialRun(t, in, store.StateFailed, class, map[string]string{"collect": "failed/" + class,
			"think": "not_run/", "check": "not_run/", "report": "not_run/"})
		refuse("a trial that ended "+class, run.ID, ErrTrialIncomplete)
	}
	// check_failed first, then a later step that did not start: the run's
	// class is the first failure, the steps tell the rest.
	late := r.trialRun(t, in, store.StateFailed, "check_failed", map[string]string{"think": "failed/check_failed", "report": "failed/budget_hit"})
	refuse("check_failed, then a step refused", late.ID, ErrTrialIncomplete)
	notRun := r.trialRun(t, in, store.StateFailed, "check_failed", map[string]string{"think": "failed/schema_invalid", "report": "not_run/"})
	refuse("check_failed, then a step not run", notRun.ID, ErrTrialIncomplete)
	missing := r.trialRun(t, in, store.StateSucceeded, "ok", map[string]string{"report": ""})
	refuse("a step with no row", missing.ID, ErrTrialIncomplete)
	// Every step ran, but the run itself could not be recorded (the store
	// failed at its end): the run's class decides.
	unrecorded := r.trialRun(t, in, store.StateFailed, "crash", nil)
	refuse("a run that ended crash after its steps", unrecorded.ID, ErrTrialIncomplete)
	skippedRow := r.trialRun(t, in, store.StateSkipped, "skipped_missed", nil)
	refuse("a skipped row", skippedRow.ID, ErrTrialIncomplete)
	if len(r.au.appActions()) != 2 {
		t.Fatalf("refused approvals wrote audit rows: %v", r.au.actions())
	}

	// A when-false step (skipped) and an answer the checks refused both count
	// as run: the trial measured the whole app.
	checked := r.trialRun(t, in, store.StateFailed, "check_failed", map[string]string{"think": "failed/schema_invalid", "check": "skipped/"})
	if err := r.svc.Approve("proj", "fixture", checked.ID, in.NeedsHash, "web"); err != nil {
		t.Fatalf("check_failed trial with every step run: %v", err)
	}
	if got := r.get(t, in.ID); got.ApprovedTrialRun != checked.ID {
		t.Fatalf("approved run %q", got.ApprovedTrialRun)
	}
}

// Approve is bound to the hash: the hash shown must be the live NeedsHash
// now, the trial must have run under it and at this version, and the approval
// is audited (app_approved, with the run and the hash) before it is stored.
func TestApproveBoundToHash(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	run := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
	base := len(r.au.events)
	for name, h := range map[string]string{"empty": "", "another": strings.Repeat("0", 64), "a prefix": in.NeedsHash[:12]} {
		if err := r.svc.Approve("proj", "fixture", run.ID, h, "web"); !errors.Is(err, ErrNeedsChanged) {
			t.Errorf("%s hash: %v", name, err)
		}
	}
	// The project changed since the trial: the live hash is another one.
	r.pmu.Lock()
	saved := r.proj
	r.proj.AWSConnections = []needs.AWSConn{{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"}}
	r.pmu.Unlock()
	if err := r.svc.Approve("proj", "fixture", run.ID, in.NeedsHash, "web"); !errors.Is(err, ErrNeedsChanged) {
		t.Errorf("project changed: %v", err)
	}
	r.pmu.Lock()
	r.proj = saved
	r.pmu.Unlock()
	// A trial that ran under another confirm or another version is not this
	// one (each the newest trial when asked about: not ErrTrialNotNewest).
	stale := store.Run{ID: newHex(t), InstanceID: in.ID, Trigger: store.TriggerTrial, State: store.StateSucceeded, Class: "ok",
		AppVersion: in.Version, NeedsHash: "an-older-hash", CreatedAt: testNow}
	r.st.InsertRun(stale)
	for _, s := range fixtureSteps {
		r.st.InsertStep(store.Step{RunID: stale.ID, Step: s, Attempt: 1, State: store.StateSucceeded, Class: "ok"})
	}
	if err := r.svc.Approve("proj", "fixture", stale.ID, in.NeedsHash, "web"); !errors.Is(err, ErrTrialOutdated) || errors.Is(err, ErrTrialNotNewest) {
		t.Errorf("trial under another hash: %v", err)
	}
	old := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
	if err := r.st.SetConfirmed(in.ID, store.Confirmed{Version: "0.9.0", ConfirmedNeeds: in.ConfirmedNeeds, NeedsHash: in.NeedsHash,
		Params: in.Params, Picks: in.Picks, SourcesOn: in.SourcesOn, Acks: in.Acks}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Approve("proj", "fixture", old.ID, in.NeedsHash, "web"); !errors.Is(err, ErrTrialOutdated) || errors.Is(err, ErrTrialNotNewest) {
		t.Errorf("trial at another version: %v", err)
	}
	r.st.SetConfirmed(in.ID, store.Confirmed{Version: in.Version, ConfirmedNeeds: in.ConfirmedNeeds, NeedsHash: in.NeedsHash,
		Params: in.Params, Picks: in.Picks, SourcesOn: in.SourcesOn, Acks: in.Acks})
	// Waiting for a reconfirm: confirm first, then a new trial.
	r.st.SetPaused(in.ID, PausedNeedReconfirm, "asks for more")
	if err := r.svc.Approve("proj", "fixture", run.ID, in.NeedsHash, "web"); !errors.Is(err, ErrApproveReconfirm) {
		t.Errorf("waiting for a reconfirm: %v", err)
	}
	r.st.SetPaused(in.ID, "", "")
	if got := r.get(t, in.ID); got.ApprovedHash != "" || len(r.au.events) != base {
		t.Fatalf("refusals approved %q or wrote audit rows %v", got.ApprovedHash, r.au.actions())
	}
	// The audit row first: when it cannot be written nothing is approved.
	run = r.trialRun(t, in, store.StateSucceeded, "ok", nil) // the newest trial again
	r.au.failOn = ActionApproved
	if err := r.svc.Approve("proj", "fixture", run.ID, in.NeedsHash, "web"); err == nil {
		t.Fatal("approved with the audit down")
	}
	if got := r.get(t, in.ID); got.ApprovedHash != "" {
		t.Fatal("approved with no audit row")
	}
	r.au.failOn = ""
	if err := r.svc.Approve("proj", "fixture", run.ID, in.NeedsHash, "web"); err != nil {
		t.Fatal(err)
	}
	e := r.au.events[len(r.au.events)-1]
	if e.Action != "app_approved" || e.Kind != "app" || e.Name != "proj/fixture" || e.Actor != "web" ||
		!strings.Contains(e.Detail, run.ID) || !strings.Contains(e.Detail, in.NeedsHash) || len(e.Detail) > 200 {
		t.Fatalf("audit row %+v", e)
	}
	if got := r.get(t, in.ID); got.ApprovedHash != in.NeedsHash || got.ApprovedTrialRun != run.ID {
		t.Fatalf("approval %q %q", got.ApprovedHash, got.ApprovedTrialRun)
	}
}

// Plan §8 A3: an upgrade that asks for more sends the instance back to trial.
// The approval is cleared with the pause, so a later shrink back to the
// version that was approved does not reopen it.
func TestGrowthClearsApproval(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
	r.svc.SetCatalog(growing(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	got := r.get(t, in.ID)
	if got.Paused != PausedNeedReconfirm || got.ApprovedHash != "" || got.ApprovedTrialRun != "" {
		t.Fatalf("after growth: paused %q, approval %q %q", got.Paused, got.ApprovedHash, got.ApprovedTrialRun)
	}
	if ok, _ := r.gate()(got); ok {
		t.Fatal("gate open after growth")
	}
	// The catalog goes back to the approved version: the pause ends, the
	// approval does not come back.
	r.svc.SetCatalog(fixtureCatalog(t, nil))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	got = r.get(t, in.ID)
	if got.Paused != "" || got.NeedsHash != in.NeedsHash {
		t.Fatalf("after the shrink back: %+v", got)
	}
	if ok, _ := r.gate()(got); ok || got.ApprovedHash != "" {
		t.Fatalf("shrink back reopened the old approval: %q", got.ApprovedHash)
	}

	// Already waiting for a reconfirm (the project changed) when a growth
	// comes: the approval is cleared too.
	r2 := newRig(t, fixtureCatalog(t, nil))
	in2 := r2.enable(t, "proj")
	r2.approve(t, in2)
	r2.st.SetPaused(in2.ID, PausedNeedReconfirm, ReasonProjectChanged)
	r2.svc.SetCatalog(growing(t))
	if err := r2.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	if got := r2.get(t, in2.ID); got.ApprovedHash != "" || got.PauseReason != ReasonProjectChanged {
		t.Fatalf("growth while waiting: approval %q, reason %q", got.ApprovedHash, got.PauseReason)
	}
}

// An upgrade that asks for nothing new keeps the approval, also when its hash
// changes (here the time of day the summary words).
func TestNoGrowthKeepsApproval(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	run := r.approve(t, in)
	r.svc.SetCatalog(moved(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	got := r.get(t, in.ID)
	if got.Version != "1.0.1" || got.Paused != "" || got.NeedsHash == in.NeedsHash {
		t.Fatalf("after the upgrade: %+v (the fixture's time change must change the hash)", got)
	}
	if got.ApprovedHash != got.NeedsHash || got.ApprovedTrialRun != run.ID {
		t.Fatalf("approval %q (needs %q) run %q", got.ApprovedHash, got.NeedsHash, got.ApprovedTrialRun)
	}
	if ok, why := r.gate()(got); !ok {
		t.Fatalf("gate closed after an upgrade asking for nothing new: %s", why)
	}
}

// The gate closes only on a definite answer: no approval, or a live hash
// that is not the approved one. When the live hash cannot be worked out it
// stays open; the runner refuses that run with its own words.
func TestApprovalGateOpensUnlessDefinite(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
	in = r.get(t, in.ID)
	g := r.gate()
	if ok, _ := g(in); !ok {
		t.Fatal("approved: closed")
	}
	// The project moved the connection to another account: another live hash.
	r.pmu.Lock()
	saved := r.proj
	r.proj.AWSConnections = []needs.AWSConn{{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"}}
	r.pmu.Unlock()
	if ok, why := g(in); ok || why != ReasonChangedSinceApproval {
		t.Fatalf("live hash changed: %v %q", ok, why)
	}
	r.pmu.Lock()
	r.proj = saved
	r.known["proj"] = false
	r.pmu.Unlock()
	if ok, _ := g(in); !ok {
		t.Fatal("project gone: the gate closed on no answer")
	}
	r.pmu.Lock()
	r.known["proj"] = true
	r.pmu.Unlock()
	bad := in
	bad.ConfirmedNeeds = "not json"
	if ok, _ := g(bad); !ok {
		t.Fatal("confirmed needs unreadable: the gate closed on no answer")
	}
	bad = in
	bad.Picks = "{"
	if ok, _ := g(bad); !ok {
		t.Fatal("stored choices unreadable: the gate closed on no answer")
	}
	if ok, _ := ApprovalGate(nil)(in); ok {
		t.Fatal("nothing reads the approval's record: the gate opened")
	}
	// Never approved stays closed whatever else is wrong.
	none := in
	none.ApprovedHash = ""
	r.pmu.Lock()
	r.known["proj"] = false
	r.pmu.Unlock()
	if ok, _ := g(none); ok {
		t.Fatal("not approved, project gone: open")
	}
}

// Carry HIGH (slice D): a confirm carries the person's full-access ticks, and
// the hash it stores is the one resolved with them, so the first run does not
// pause and the approval is bound to the ack. The same needs with another
// ack set give another hash, which closes the gate.
func TestConfirmHashesTheFullAccessAck(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	r.proj.AWSConnections = []needs.AWSConn{{Name: "sso", Kind: needs.KindSSODirect, AccountID: "123456789012", Region: "us-east-1", FullAccessAck: "d1"}}
	plain, err := r.svc.PreviewAcked("proj", "fixture", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ticked, err := r.svc.PreviewAcked("proj", "fixture", nil, map[string]string{"sso": "d1"})
	if err != nil {
		t.Fatal(err)
	}
	if plain.NeedsHash == ticked.NeedsHash || !ticked.Sources[0].Acked || plain.Sources[0].Acked {
		t.Fatalf("the tick is not in the preview: plain %s ticked %s", plain.NeedsHash, ticked.NeedsHash)
	}
	// A tick for a connection with no acknowledgement, or one the project does
	// not have, covers nothing.
	if odd, _ := r.svc.PreviewAcked("proj", "fixture", nil, map[string]string{"nope": "d1", "prod": "d1"}); odd.NeedsHash != plain.NeedsHash {
		t.Fatal("a tick on nothing changed the hash")
	}
	// The confirm is bound to the ticks shown.
	if _, err := r.svc.EnableAcked("proj", "fixture", nil, nil, nil, ticked.NeedsHash, "web"); !errors.Is(err, ErrNeedsChanged) {
		t.Fatalf("enable without the tick shown: %v", err)
	}
	in, err := r.svc.EnableAcked("proj", "fixture", nil, map[string]string{"sso": "d1"}, nil, ticked.NeedsHash, "web")
	if err != nil {
		t.Fatal(err)
	}
	if in.Acks != `{"sso":"d1"}` || in.NeedsHash != ticked.NeedsHash {
		t.Fatalf("stored acks %s hash %s; want the tick and its hash", in.Acks, in.NeedsHash)
	}
	m, _ := ConfirmedManifest(in)
	if _, same, err := LiveNeeds(m, r.proj, in); err != nil || !same {
		t.Fatalf("live needs of the acked confirm: same %v, %v", same, err)
	}
	r.approve(t, in)
	in = r.get(t, in.ID)
	if ok, _ := r.gate()(in); !ok {
		t.Fatal("approved acked instance: closed")
	}
	// The connection is acknowledged again (another permission set): the
	// stored ack no longer holds, the live hash changes, the gate closes.
	r.pmu.Lock()
	r.proj.AWSConnections[0].FullAccessAck = "d2"
	r.pmu.Unlock()
	if ok, _ := r.gate()(in); ok {
		t.Fatal("another ack set: the gate stayed open")
	}
	r.pmu.Lock()
	r.proj.AWSConnections[0].FullAccessAck = "d1"
	r.pmu.Unlock()
	// The same needs with no ack is another hash too.
	noAck := in
	noAck.Acks = "{}"
	if ok, _ := r.gate()(noAck); ok {
		t.Fatal("no ack: the gate stayed open")
	}

	// Reconfirm carries the ticks the same way.
	r.svc.SetCatalog(growing(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	res, err := r.svc.PreviewAcked("proj", "fixture", nil, map[string]string{"sso": "d1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.ReconfirmAcked("proj", "fixture", nil, map[string]string{"sso": "d1"}, nil, res.NeedsHash, "web"); err != nil {
		t.Fatal(err)
	}
	if got := r.get(t, in.ID); got.Acks != `{"sso":"d1"}` || got.NeedsHash != res.NeedsHash {
		t.Fatalf("after reconfirm: acks %s hash %s", got.Acks, got.NeedsHash)
	}
}

// Carry (E1/E5): a migration_failed pause had no way out. A catalog with a new
// version of the app ends it (audited), so the new version's migration runs at
// the next run; the same version leaves it.
func TestCatalogVersionClearsMigrationFailed(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.st.SetPaused(in.ID, PausedMigrationFailed, "the state migration to v1.0.0 failed")
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	if got := r.get(t, in.ID); got.Paused != PausedMigrationFailed {
		t.Fatalf("same version: paused %q", got.Paused)
	}
	// The audit row first: when it cannot be written the pause stays.
	r.svc.SetCatalog(moved(t))
	r.au.failOn = ActionResumed
	if err := r.svc.OnCatalogLoad(); err == nil {
		t.Fatal("no error with the audit down")
	}
	if got := r.get(t, in.ID); got.Paused != PausedMigrationFailed || got.Version != "1.0.0" {
		t.Fatalf("audit down: %+v", got)
	}
	r.au.failOn = ""
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	got := r.get(t, in.ID)
	if got.Paused != "" || got.PauseReason != "" || got.Version != "1.0.1" {
		t.Fatalf("new version: %+v", got)
	}
	var resumed bool
	for _, e := range r.au.events {
		if e.Action == ActionResumed && strings.Contains(e.Detail, "1.0.1") {
			resumed = true
		}
	}
	if !resumed {
		t.Fatalf("no app_resumed row naming the version: %v", r.au.events)
	}

	// A new version that asks for more ends the migration pause in a
	// reconfirm pause: it still waits for the person.
	r2 := newRig(t, fixtureCatalog(t, nil))
	in2 := r2.enable(t, "proj")
	r2.st.SetPaused(in2.ID, PausedMigrationFailed, "the state migration to v1.0.0 failed")
	r2.svc.SetCatalog(growing(t))
	if err := r2.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	if got := r2.get(t, in2.ID); got.Paused != PausedNeedReconfirm {
		t.Fatalf("growing new version: paused %q", got.Paused)
	}
}

// approvedPair is an instance approved for "h1" and what completes a Live with
// the record that approval has.
func approvedPair() (store.Instance, func(Live) Live) {
	pw := permission.Power{Format: permission.ReadFormat, Targets: []permission.Target{{Provider: "example", Connection: "prod",
		Account: "123456789012", Identity: "reader", NarrowedBy: permission.PerTask, Actions: []string{"read"}}}}
	req := permission.Request{ID: "r1", InstanceID: "i1", Mode: permission.Reusable, State: permission.Approved, NeedsHash: "h1", TrialRun: "t1",
		Term: permission.Term90Days, StartsAt: testNow, EndsAt: ninety(testNow), Power: pw}
	return store.Instance{ID: "i1", Enabled: true, NeedsHash: "h1", ApprovedHash: "h1", ApprovedTrialRun: "t1"}, func(lv Live) Live {
		lv.Request, lv.Power, lv.PowerKnown, lv.Now = &req, pw, true, testNow
		return lv
	}
}

// E5 fix round 1, Important 2 (b): the gate is two halves. LiveApproval reads
// the live project (the host's AWS files for an sso_direct account), so the
// scheduler calls it without its lock; ApprovalDecision only compares, under
// the lock. ApprovalGate is the two together.
func TestApprovalDecision(t *testing.T) {
	in, lvOf := approvedPair()
	const hold = "Can't read the AWS account for prod; check the AWS config"
	for _, c := range []struct {
		name     string
		approved string
		lv       Live
		open     bool
		why      string
	}{
		{"approved, live is the approved", "h1", Live{Hash: "h1"}, true, ""},
		{"approved, live unknown", "h1", Live{}, true, ""},
		{"approved, live another", "h1", Live{Hash: "h2"}, false, ReasonChangedSinceApproval},
		{"never approved", "", Live{Hash: "h1"}, false, ReasonWaitingApproval},
		{"never approved, live unknown", "", Live{}, false, ReasonWaitingApproval},
		{"approved for a replaced confirm", "h0", Live{Hash: "h0"}, false, ReasonWaitingApproval},
		{"approved, an account unread", "h1", Live{Hash: "h2", Hold: hold}, false, hold},
		{"never approved, an account unread", "", Live{Hold: hold}, false, hold},
	} {
		x := in
		x.ApprovedHash = c.approved
		if open, why := ApprovalDecision(x, lvOf(c.lv)); open != c.open || why != c.why {
			t.Errorf("%s: %v %q; want %v %q", c.name, open, why, c.open, c.why)
		}
	}
	// An empty hash is never an approval, even when every hash is empty.
	if open, _ := ApprovalDecision(store.Instance{}, Live{}); open {
		t.Error("empty hashes: open")
	}
}

// Slice E review m2: an approved instance whose project changed since (the
// live hash differs from the approved one, which is still its confirm) waits
// with its own words, not the trial's: the person did approve, and the fix is
// a new trial. An approval of a replaced confirm is still "waiting for your
// trial" (the confirm changed, so no approval applies).
func TestApprovalDecisionProjectChangedSinceApproval(t *testing.T) {
	// F3 fix round 1 (I1): the fix is the confirm on the card (Reconfirm takes
	// a drifted instance), which then sends it back to trial; the trial's words
	// (ReasonWaitingApproval) come after that confirm.
	if ReasonChangedSinceApproval != "This project changed since you approved the app: review and confirm what it uses now" {
		t.Fatalf("the words are %q", ReasonChangedSinceApproval)
	}
	in, lvOf := approvedPair()
	if open, why := ApprovalDecision(in, lvOf(Live{Hash: "h2"})); open || why != ReasonChangedSinceApproval {
		t.Fatalf("approved, project changed: %v %q", open, why)
	}
	in.ApprovedHash = "h0"
	if open, why := ApprovalDecision(in, lvOf(Live{Hash: "h2"})); open || why != ReasonWaitingApproval {
		t.Fatalf("approval of a replaced confirm, project changed: %v %q", open, why)
	}
}

// LiveApproval gives the live hash, or "" when it cannot be worked out, and
// the words of an sso_direct account that cannot be read (Minor 1): that is
// not "Waiting for your trial and approval", approved or not.
func TestLiveApprovalHoldsAnUnreadAccount(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	live := r.svc.Live
	if lv := live(in); lv.Hash != in.NeedsHash || lv.Hold != "" {
		t.Fatalf("live %+v; want the confirmed hash %q", lv, in.NeedsHash)
	}
	r.approve(t, in)
	in = r.get(t, in.ID)
	r.pmu.Lock()
	saved := r.proj
	conns := append([]needs.AWSConn(nil), r.proj.AWSConnections...)
	for i := range conns {
		conns[i].Kind, conns[i].AccountID, conns[i].AccountUnknown = needs.KindSSODirect, "", true
	}
	r.proj.AWSConnections = conns
	r.pmu.Unlock()
	lv := live(in)
	if !strings.HasPrefix(lv.Hold, "Can't read the AWS account for ") || !strings.HasSuffix(lv.Hold, "; check the AWS config") {
		t.Fatalf("hold %q", lv.Hold)
	}
	if ok, why := r.gate()(in); ok || why != lv.Hold {
		t.Fatalf("gate %v %q; want closed with %q", ok, why, lv.Hold)
	}
	r.pmu.Lock()
	r.proj = saved
	r.known["proj"] = false
	r.pmu.Unlock()
	if lv := live(in); lv.Hash != "" || lv.Hold != "" || lv.PowerKnown {
		t.Fatalf("project gone: %+v; want nothing known", lv)
	}
}

// E5 fix round 1, Minor 4: a new catalog version ends a migration_failed
// pause only when the upgrade to it is written. One that fails (here the
// project cannot be read) leaves the instance paused at its old version, with
// no app_resumed row: before, the pause was cleared first and the instance
// was left unpaused at the version whose migration failed. The approval of an
// upgrade that asks for nothing new is carried as before.
func TestMigrationPauseEndsOnlyWithTheUpgrade(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
	r.st.SetPaused(in.ID, PausedMigrationFailed, "the state migration to v1.0.0 failed")
	r.svc.SetCatalog(moved(t))
	r.au.events = nil
	r.pmu.Lock()
	r.known["proj"] = false
	r.pmu.Unlock()
	if err := r.svc.OnCatalogLoad(); err == nil {
		t.Fatal("no error with the project unreadable")
	}
	got := r.get(t, in.ID)
	if got.Paused != PausedMigrationFailed || got.Version != "1.0.0" {
		t.Fatalf("failed upgrade: paused %q at v%s; want migration_failed at v1.0.0", got.Paused, got.Version)
	}
	for _, e := range r.au.events {
		if e.Action == ActionResumed || e.Action == ActionUpgrade {
			t.Fatalf("a failed upgrade wrote %s: %+v", e.Action, e)
		}
	}
	// The upgrade's own audit row cannot be written: still paused.
	r.pmu.Lock()
	r.known["proj"] = true
	r.pmu.Unlock()
	r.au.failOn = ActionUpgrade
	if err := r.svc.OnCatalogLoad(); err == nil {
		t.Fatal("no error with the audit down")
	}
	if got := r.get(t, in.ID); got.Paused != PausedMigrationFailed || got.Version != "1.0.0" {
		t.Fatalf("upgrade audit down: %+v", got)
	}
	r.au.failOn = ""
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	got = r.get(t, in.ID)
	if got.Paused != "" || got.PauseReason != "" || got.Version != "1.0.1" || got.ApprovedHash != got.NeedsHash {
		t.Fatalf("upgraded: %+v", got)
	}
}
