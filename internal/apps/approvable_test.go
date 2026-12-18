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
	stale := store.Run{ID: newHex(t), InstanceID: in.ID, Trigger: store.TriggerTrial, State: store.StateSucceeded, Class: "ok",
		AppVersion: in.Version, NeedsHash: "an-older-hash", CreatedAt: testNow}
	if err := r.st.InsertRun(stale); err != nil {
		t.Fatal(err)
	}
	for _, s := range fixtureSteps {
		if err := r.st.InsertStep(store.Step{RunID: stale.ID, Step: s, Attempt: 1, State: store.StateSucceeded, Class: "ok"}); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name string
		run  string
		want error
	}{
		{"unknown run", "0123456789abcdef", ErrNotTrialRun},
		{"a Run now run", now.ID, ErrNotTrialRun},
		{"another instance's trial", r.trialRun(t, other, store.StateSucceeded, "ok", nil).ID, ErrNotTrialRun},
		{"a trial still running", r.trialRun(t, in, store.StateRunning, "", map[string]string{"think": "", "check": "", "report": ""}).ID, ErrTrialIncomplete},
		{"a crashed trial", r.trialRun(t, in, store.StateFailed, "crash", map[string]string{"collect": "failed/crash",
			"think": "not_run/", "check": "not_run/", "report": "not_run/"}).ID, ErrTrialIncomplete},
		{"a step with no row", r.trialRun(t, in, store.StateSucceeded, "ok", map[string]string{"report": ""}).ID, ErrTrialIncomplete},
		{"a trial under another hash", stale.ID, ErrTrialOutdated},
		{"check_failed with every step run", r.trialRun(t, in, store.StateFailed, "check_failed",
			map[string]string{"think": "failed/schema_invalid", "check": "skipped/"}).ID, nil},
		{"a good trial", r.trialRun(t, in, store.StateSucceeded, "ok", nil).ID, nil},
	}
	check := func(label string) {
		t.Helper()
		base := len(r.au.events)
		for _, c := range cases {
			hash, err := r.svc.Approvable("proj", "fixture", c.run)
			if !errors.Is(err, c.want) || (c.want == nil && err != nil) {
				t.Errorf("%s: %s: Approvable = %v; want %v", label, c.name, err, c.want)
			}
			if c.want == nil && err == nil && hash != in.NeedsHash {
				t.Errorf("%s: %s: hash %q; want the live %q", label, c.name, hash, in.NeedsHash)
			}
			if c.want != nil && hash != "" {
				t.Errorf("%s: %s: a refused run gave a hash", label, c.name)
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

	// Waiting for a reconfirm comes first, as in Approve.
	if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, "asks for more"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Approvable("proj", "fixture", cases[len(cases)-1].run); !errors.Is(err, ErrApproveReconfirm) {
		t.Errorf("waiting for a reconfirm: %v", err)
	}
	if err := r.st.SetPaused(in.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	// Unknown instance and project, as Approve.
	if _, err := r.svc.Approvable("proj", "nope", cases[0].run); !errors.Is(err, ErrNoInstance) {
		t.Errorf("unknown app: %v", err)
	}
	// What Approvable returns is what Approve accepts.
	good := cases[len(cases)-1].run
	hash, err := r.svc.Approvable("proj", "fixture", good)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Approve("proj", "fixture", good, hash, "web"); err != nil {
		t.Fatalf("Approve with Approvable's hash: %v", err)
	}
}
