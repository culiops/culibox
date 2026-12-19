package apps

import (
	"errors"
	"testing"

	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
)

// Approvable is Approve's checks with no shown hash and no write (slice F1):
// the card and the API ask it whether a trial can be approved, so the UI
// never copies the trial-complete rule. For every run it gives the error
// Approve would give, writes no audit row and no approval, and for an
// approvable run returns the live needs hash an Approve must be posted with.
func TestApprovableIsApproveWithoutTheWrite(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	other := r.enable(t, "other")
	now := store.Run{ID: newHex(t), InstanceID: in.ID, Trigger: "now", State: store.StateSucceeded, Class: "ok",
		AppVersion: in.Version, NeedsHash: in.NeedsHash, CreatedAt: testNow}
	if err := r.st.InsertRun(now); err != nil {
		t.Fatal(err)
	}
	stale := func() string {
		run := store.Run{ID: newHex(t), InstanceID: in.ID, Trigger: store.TriggerTrial, State: store.StateSucceeded, Class: "ok",
			AppVersion: in.Version, NeedsHash: "an-older-hash", CreatedAt: testNow}
		if err := r.st.InsertRun(run); err != nil {
			t.Fatal(err)
		}
		for _, s := range fixtureSteps {
			if err := r.st.InsertStep(store.Step{RunID: run.ID, Step: s, Attempt: 1, State: store.StateSucceeded, Class: "ok"}); err != nil {
				t.Fatal(err)
			}
		}
		return run.ID
	}
	trial := func(state, class string, rows map[string]string) func() string {
		return func() string { return r.trialRun(t, in, state, class, rows).ID }
	}
	// Each trial is made just before it is asked about, so it is the newest
	// one (only the newest can be approved; TestApproveOnlyTheNewestTrial).
	cases := []struct {
		name string
		mk   func() string
		want error
	}{
		{"unknown run", func() string { return "0123456789abcdef" }, ErrNotTrialRun},
		{"a Run now run", func() string { return now.ID }, ErrNotTrialRun},
		{"another instance's trial", func() string { return r.trialRun(t, other, store.StateSucceeded, "ok", nil).ID }, ErrNotTrialRun},
		{"a trial still running", trial(store.StateRunning, "", map[string]string{"think": "", "check": "", "report": ""}), ErrTrialIncomplete},
		{"a crashed trial", trial(store.StateFailed, "crash", map[string]string{"collect": "failed/crash",
			"think": "not_run/", "check": "not_run/", "report": "not_run/"}), ErrTrialIncomplete},
		{"a step with no row", trial(store.StateSucceeded, "ok", map[string]string{"report": ""}), ErrTrialIncomplete},
		{"a trial under another hash", stale, ErrTrialOutdated},
		{"check_failed with every step run", trial(store.StateFailed, "check_failed",
			map[string]string{"think": "failed/schema_invalid", "check": "skipped/"}), nil},
		{"a good trial", trial(store.StateSucceeded, "ok", nil), nil},
	}
	var last string
	check := func(label string) {
		t.Helper()
		base := len(r.au.events)
		for _, c := range cases {
			last = c.mk()
			hash, err := r.svc.Approvable("proj", "fixture", last)
			if !errors.Is(err, c.want) || (c.want == nil && err != nil) || errors.Is(err, ErrTrialNotNewest) {
				t.Errorf("%s: %s: Approvable = %v; want %v", label, c.name, err, c.want)
			}
			if c.want == nil && err == nil && hash != in.NeedsHash {
				t.Errorf("%s: %s: hash %q; want the live %q", label, c.name, hash, in.NeedsHash)
			}
			if c.want != nil && hash != "" {
				t.Errorf("%s: %s: a refused run gave a hash", label, c.name)
			}
			// One running run per instance: end it before the next pass.
			if run, err := r.st.GetRun(last); err == nil && run.State == store.StateRunning {
				run.State, run.Class = store.StateFailed, "crash"
				if err := r.st.UpdateRun(run); err != nil {
					t.Fatal(err)
				}
			}
		}
		if got := r.get(t, in.ID); got.ApprovedHash != "" || len(r.au.events) != base {
			t.Fatalf("%s: Approvable approved %q or wrote %v", label, got.ApprovedHash, r.au.actions()[base:])
		}
	}
	check("as enabled")

	// The project changed since the trial: Approve says ErrNeedsChanged, and
	// so does Approvable.
	r.pmu.Lock()
	saved := r.proj
	r.proj.AWSConnections = []needs.AWSConn{{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"}}
	r.pmu.Unlock()
	for i := range cases {
		if cases[i].want == nil {
			cases[i].want = ErrNeedsChanged
		}
	}
	check("project changed")
	r.pmu.Lock()
	r.proj = saved
	r.pmu.Unlock()
	good := last // the good trial, the newest

	// Waiting for a reconfirm comes first, as in Approve.
	if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, "asks for more"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Approvable("proj", "fixture", good); !errors.Is(err, ErrApproveReconfirm) {
		t.Errorf("waiting for a reconfirm: %v", err)
	}
	if err := r.st.SetPaused(in.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	// Unknown instance and project, as Approve.
	if _, err := r.svc.Approvable("proj", "nope", good); !errors.Is(err, ErrNoInstance) {
		t.Errorf("unknown app: %v", err)
	}
	// What Approvable returns is what Approve accepts.
	hash, err := r.svc.Approvable("proj", "fixture", good)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Approve("proj", "fixture", good, hash, "web"); err != nil {
		t.Fatalf("Approve with Approvable's hash: %v", err)
	}
}

// Only the newest trial of an instance can be approved (F1 review m1): the
// person approves what the last trial measured. An older complete trial
// followed by a newer one, crashed or still running, is refused as outdated
// (ErrTrialOutdated, with words that say a newer trial ran), by Approve and
// by Approvable alike; the newer one is judged on its own.
func TestApproveOnlyTheNewestTrial(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	old := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
	crashed := r.trialRun(t, in, store.StateFailed, "crash", map[string]string{"collect": "failed/crash",
		"think": "not_run/", "check": "not_run/", "report": "not_run/"})
	base := len(r.au.events)
	if _, err := r.svc.Approvable("proj", "fixture", old.ID); !errors.Is(err, ErrTrialOutdated) || !errors.Is(err, ErrTrialNotNewest) {
		t.Fatalf("Approvable of an older trial: %v", err)
	}
	if err := r.svc.Approve("proj", "fixture", old.ID, in.NeedsHash, "web"); !errors.Is(err, ErrTrialOutdated) {
		t.Fatalf("Approve of an older trial: %v", err)
	}
	if _, err := r.svc.Approvable("proj", "fixture", crashed.ID); !errors.Is(err, ErrTrialIncomplete) {
		t.Fatalf("the newest, crashed: %v", err)
	}
	if got, _ := r.st.GetInstance(in.ID); got.ApprovedHash != "" || len(r.au.events) != base {
		t.Fatalf("a refused approve wrote: %+v %v", got, r.au.events[base:])
	}
	// A newer trial still running: the older one stays refused.
	running := r.trialRun(t, in, store.StateRunning, "", map[string]string{"collect": "", "think": "", "check": "", "report": ""})
	if err := r.svc.Approve("proj", "fixture", old.ID, in.NeedsHash, "web"); !errors.Is(err, ErrTrialOutdated) {
		t.Fatalf("older trial while a newer one runs: %v", err)
	}
	_ = running
	// The newest complete trial approves.
	good := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
	if err := r.svc.Approve("proj", "fixture", good.ID, in.NeedsHash, "web"); err != nil {
		t.Fatalf("the newest trial: %v", err)
	}
}
