package apps

import (
	"errors"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/needs"
)

// Controller ruling (F3 review prep): Reconfirm also accepts a drifted
// instance (its live NeedsHash, LiveNeeds with its own acks, differs from the
// confirmed one) whether or not it is paused, with the upgrade path's
// approval rule (plan §8 A3): needs that grew clear the approval, otherwise
// the approval moves to the new hash. Nothing to confirm is still refused.

func (r *rig) setConns(conns ...needs.AWSConn) {
	r.pmu.Lock()
	r.proj.AWSConnections = conns
	r.pmu.Unlock()
}

func TestReconfirmDriftedNoGrowthKeepsApproval(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	run := r.approve(t, in)
	in = r.get(t, in.ID)
	// The connection now reaches another account: drifted, not paused.
	r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"})
	if ok, why := r.gate()(in); ok || why != ReasonChangedSinceApproval {
		t.Fatalf("drift: gate %v %q", ok, why)
	}
	live, same, err := r.svc.live(in)
	if err != nil || same || !ReconfirmWaits(in, live, same) || ReconfirmWaits(in, live, true) || ReconfirmWaits(in, nil, false) {
		t.Fatalf("ReconfirmWaits: drifted waits, the same hash or no live answer does not (%v)", err)
	}
	res, err := r.svc.Preview("proj", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.au.events = nil
	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, res.NeedsHash, "web"); err != nil {
		t.Fatalf("drifted reconfirm: %v", err)
	}
	got := r.get(t, in.ID)
	if got.NeedsHash != res.NeedsHash || got.NeedsHash == in.NeedsHash || got.Paused != "" {
		t.Fatalf("instance %+v", got)
	}
	if got.ApprovedHash != got.NeedsHash || got.ApprovedTrialRun != run.ID {
		t.Fatalf("approval not kept: %q (needs %q) run %q", got.ApprovedHash, got.NeedsHash, got.ApprovedTrialRun)
	}
	if ok, why := r.gate()(got); !ok {
		t.Fatalf("gate closed after the reconfirm: %s", why)
	}
	if a := r.au.actions(); len(a) != 1 || a[0] != ActionReconfirm || r.au.events[0].Name != "proj/fixture" ||
		!strings.Contains(r.au.events[0].Detail, "approval kept") {
		t.Fatalf("audit %+v", r.au.events)
	}
}

// A gone connection with others left: the person picks one (the dialog's
// Choose a connection) and the instance is confirmed without a pause.
func TestReconfirmDriftedPicksAnotherConnection(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
	r.setConns(needs.AWSConn{Name: "dev", Kind: needs.KindAssumeRole, AccountID: "111122223333", Region: "us-east-1"},
		needs.AWSConn{Name: "stage", Kind: needs.KindAssumeRole, AccountID: "444455556666", Region: "us-east-1"})
	open, err := r.svc.Preview("proj", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(open.Picks) != 1 {
		t.Fatalf("picks %+v", open.Picks)
	}
	src := open.Picks[0].Source
	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, open.NeedsHash, "web"); !errors.Is(err, ErrNeedsPick) {
		t.Fatalf("no pick: %v", err)
	}
	picked, err := r.svc.Preview("proj", "fixture", map[string]string{src: "stage"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Reconfirm("proj", "fixture", map[string]string{src: "stage"}, nil, picked.NeedsHash, "web"); err != nil {
		t.Fatalf("reconfirm with a pick: %v", err)
	}
	got := r.get(t, in.ID)
	if !strings.Contains(got.Picks, `"stage"`) || got.ApprovedHash != got.NeedsHash {
		t.Fatalf("picks %s approval %q needs %q", got.Picks, got.ApprovedHash, got.NeedsHash)
	}
}

func TestReconfirmDriftedGrowthClearsApproval(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
	// A version that asks for more is in the catalog (not loaded yet, so not
	// paused), and the project drifted.
	r.svc.SetCatalog(growing(t))
	r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"})
	res, err := r.svc.Preview("proj", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.au.events = nil
	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, res.NeedsHash, "web"); err != nil {
		t.Fatalf("reconfirm: %v", err)
	}
	got := r.get(t, in.ID)
	if got.Version != "1.1.0" || got.NeedsHash != res.NeedsHash {
		t.Fatalf("instance %+v", got)
	}
	if got.ApprovedHash != "" || got.ApprovedTrialRun != "" {
		t.Fatalf("approval kept after growth: %q %q", got.ApprovedHash, got.ApprovedTrialRun)
	}
	if ok, why := r.gate()(got); ok || why != ReasonWaitingApproval {
		t.Fatalf("gate %v %q", ok, why)
	}
	if a := r.au.actions(); len(a) != 1 || a[0] != ActionReconfirm || !strings.Contains(r.au.events[0].Detail, "back to trial") {
		t.Fatalf("audit %+v", r.au.events)
	}
	// The approval is cleared before the confirm is stored: with the audit
	// down nothing changes.
	r2 := newRig(t, fixtureCatalog(t, nil))
	in2 := r2.enable(t, "proj")
	r2.approve(t, in2)
	in2 = r2.get(t, in2.ID)
	r2.svc.SetCatalog(growing(t))
	r2.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"})
	res2, _ := r2.svc.Preview("proj", "fixture", nil)
	r2.au.failOn = ActionReconfirm
	if err := r2.svc.Reconfirm("proj", "fixture", nil, nil, res2.NeedsHash, "web"); err == nil {
		t.Fatal("reconfirmed with the audit down")
	}
	if g := r2.get(t, in2.ID); g.NeedsHash != in2.NeedsHash || g.ApprovedHash != in2.ApprovedHash {
		t.Fatalf("changed with the audit down: %+v", g)
	}
}

// A paused instance whose pause came from the project changing is a drifted
// one too: the same rule (no growth: the approval is kept).
func TestReconfirmPausedProjectChangeKeepsApproval(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	run := r.approve(t, in)
	r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"})
	if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, ReasonProjectChanged); err != nil {
		t.Fatal(err)
	}
	res, _ := r.svc.Preview("proj", "fixture", nil)
	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, res.NeedsHash, "web"); err != nil {
		t.Fatal(err)
	}
	got := r.get(t, in.ID)
	if got.Paused != "" || got.ApprovedHash != got.NeedsHash || got.ApprovedTrialRun != run.ID {
		t.Fatalf("instance %+v", got)
	}
}

func TestReconfirmRefusesWithNothingToConfirm(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
	res, _ := r.svc.Preview("proj", "fixture", nil)
	r.au.events = nil
	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, res.NeedsHash, "web"); !errors.Is(err, ErrNotPaused) {
		t.Fatalf("not drifted, not paused: %v", err)
	}
	if len(r.au.events) != 0 {
		t.Fatalf("a refusal wrote audit rows: %v", r.au.actions())
	}
	if live, same, _ := r.svc.live(r.get(t, in.ID)); ReconfirmWaits(r.get(t, in.ID), live, same) {
		t.Fatal("ReconfirmWaits on the same hash")
	}
	// A project that cannot be read is an error, not "nothing to confirm".
	r.pmu.Lock()
	r.known["proj"] = false
	r.pmu.Unlock()
	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, res.NeedsHash, "web"); errors.Is(err, ErrNotPaused) || err == nil {
		t.Fatalf("project gone: %v", err)
	}
}

// An sso_direct account the host's AWS config does not give changes the hash
// only because it is unknown: the fix is the config (check_aws_config), so a
// confirm is not offered and Reconfirm refuses.
func TestReconfirmRefusesAnUnreadAccount(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindSSODirect, AccountUnknown: true, Region: "us-east-1"})
	live, same, err := r.svc.live(in)
	if err != nil || same || live == nil {
		t.Fatalf("live %v same %v err %v", live, same, err)
	}
	if ReconfirmWaits(in, live, same) {
		t.Fatal("an unread account waits for a confirm")
	}
	res, _ := r.svc.Preview("proj", "fixture", nil)
	if err := r.svc.Reconfirm("proj", "fixture", nil, nil, res.NeedsHash, "web"); !errors.Is(err, ErrNotPaused) {
		t.Fatalf("unread account: %v", err)
	}
}
