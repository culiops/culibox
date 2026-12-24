package apps

import (
	"errors"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
)

// Controller ruling (F3 review prep): Reconfirm also accepts a drifted
// instance (its live NeedsHash, LiveNeeds with its own acks, differs from the
// confirmed one) whether or not it is paused. Nothing to confirm is still
// refused. Revised ruling (F3 fix round 1, C1): a confirm keeps the approval
// only when the manifest did not grow AND the project side of every source
// that is on (account, connection kind, full-access acknowledgement, the
// instance's tick, the agent account) is what was confirmed; any project-side
// difference, wider or narrower, sends it back to trial.

func (r *rig) setConns(conns ...needs.AWSConn) {
	r.pmu.Lock()
	r.proj.AWSConnections = conns
	r.pmu.Unlock()
}

func TestReconfirmDriftedAnotherAccountClearsApproval(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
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
	res := r.reconfirmShown(t, nil, nil)
	got := r.get(t, in.ID)
	if got.NeedsHash != res.NeedsHash || got.NeedsHash == in.NeedsHash || got.Paused != "" {
		t.Fatalf("instance %+v", got)
	}
	r.backToTrial(t, got, "back to trial: what it uses changed")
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
	r.au.events = nil
	if err := r.svc.Reconfirm("proj", "fixture", map[string]string{src: "stage"}, nil, picked.NeedsHash, "web"); err != nil {
		t.Fatalf("reconfirm with a pick: %v", err)
	}
	got := r.get(t, in.ID)
	if !strings.Contains(got.Picks, `"stage"`) || got.NeedsHash != picked.NeedsHash {
		t.Fatalf("picks %s needs %q", got.Picks, got.NeedsHash)
	}
	// Another connection is another account: back to trial.
	r.backToTrial(t, got, "")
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
	if a := r.au.appActions(); len(a) != 1 || a[0] != ActionReconfirm || !strings.Contains(r.au.events[0].Detail, "back to trial") {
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
// one too: back to trial (C1: it was "approval kept" before the fix round).
func TestReconfirmPausedProjectChangeClearsApproval(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
	r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"})
	if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, ReasonProjectChanged); err != nil {
		t.Fatal(err)
	}
	r.reconfirmShown(t, nil, nil)
	got := r.get(t, in.ID)
	if got.Paused != "" {
		t.Fatalf("instance %+v", got)
	}
	r.backToTrial(t, got, "back to trial")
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

// ---- C1: every project-side change, wider or narrower, clears the approval ----

// reconfirmShown is the dialog: a preview with picks and ticks, then a
// reconfirm of exactly what it showed. The audit is emptied first.
func (r *rig) reconfirmShown(t *testing.T, picks map[string]string, acked map[string]string) *needs.Resolution {
	t.Helper()
	res, err := r.svc.PreviewAcked("proj", "fixture", picks, acked)
	if err != nil {
		t.Fatal(err)
	}
	r.au.events = nil
	if err := r.svc.ReconfirmAcked("proj", "fixture", picks, acked, nil, res.NeedsHash, "web"); err != nil {
		t.Fatalf("reconfirm: %v", err)
	}
	return res
}

// backToTrial: no approval, the gate waits for a trial, and the one reconfirm
// audit row says so (with want in it when given).
func (r *rig) backToTrial(t *testing.T, got store.Instance, want string) {
	t.Helper()
	if got.ApprovedHash != "" || got.ApprovedTrialRun != "" {
		t.Fatalf("approval kept: %q run %q", got.ApprovedHash, got.ApprovedTrialRun)
	}
	if ok, why := r.gate()(got); ok || why != ReasonWaitingApproval {
		t.Fatalf("gate %v %q", ok, why)
	}
	if a := r.au.appActions(); len(a) != 1 || a[0] != ActionReconfirm || !strings.Contains(r.au.events[0].Detail, "back to trial") ||
		!strings.Contains(r.au.events[0].Detail, want) {
		t.Fatalf("audit %+v", r.au.events)
	}
}

func (r *rig) setAccount(name string) {
	r.pmu.Lock()
	r.proj.Account = name
	r.pmu.Unlock()
}

func ssoConn(digest string) needs.AWSConn {
	return needs.AWSConn{Name: "prod", Kind: needs.KindSSODirect, AccountID: "123456789012", Region: "us-east-1", FullAccessAck: digest}
}

// The reviewer's probe: the same name and account, now sso_direct full access,
// ticked in the dialog.
func TestReconfirmToFullAccessClearsApproval(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
	r.setConns(ssoConn("dg1"))
	r.reconfirmShown(t, nil, map[string]string{"prod": "dg1"})
	got := r.get(t, in.ID)
	if !strings.Contains(got.Acks, "dg1") {
		t.Fatalf("acks %s", got.Acks)
	}
	r.backToTrial(t, got, "")
}

// Credentials acknowledged full access again (a new digest): the old tick no
// longer counts, so it drifted; ticking the new one is a new confirm.
func TestReconfirmNewFullAccessDigestClearsApproval(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	r.setConns(ssoConn("dg1"))
	res, err := r.svc.PreviewAcked("proj", "fixture", nil, map[string]string{"prod": "dg1"})
	if err != nil {
		t.Fatal(err)
	}
	in, err := r.svc.EnableAcked("proj", "fixture", nil, map[string]string{"prod": "dg1"}, nil, res.NeedsHash, "web")
	if err != nil {
		t.Fatal(err)
	}
	r.approve(t, in)
	r.setConns(ssoConn("dg2"))
	r.reconfirmShown(t, nil, map[string]string{"prod": "dg2"})
	r.backToTrial(t, r.get(t, in.ID), "")
}

// The tick is the instance's own choice: adding it (wider) or taking it away
// (narrower) on a confirm both send it back to trial. A pause that is not a
// project change gives the confirm (the hash did not drift).
func TestReconfirmAckChangeClearsApproval(t *testing.T) {
	for _, c := range []struct {
		name        string
		before, now map[string]string
	}{
		{"ack added", nil, map[string]string{"prod": "dg1"}},
		{"ack removed", map[string]string{"prod": "dg1"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, fixtureCatalog(t, nil))
			r.setConns(ssoConn("dg1"))
			res, err := r.svc.PreviewAcked("proj", "fixture", nil, c.before)
			if err != nil {
				t.Fatal(err)
			}
			in, err := r.svc.EnableAcked("proj", "fixture", nil, c.before, nil, res.NeedsHash, "web")
			if err != nil {
				t.Fatal(err)
			}
			r.approve(t, in)
			if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, store.ReasonPaidCapsUnreadable); err != nil {
				t.Fatal(err)
			}
			r.reconfirmShown(t, nil, c.now)
			r.backToTrial(t, r.get(t, in.ID), "")
		})
	}
}

func TestReconfirmAgentAccountChangeClearsApproval(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
	r.setAccount("personal")
	in = r.get(t, in.ID)
	if live, same, _ := r.svc.live(in); !ReconfirmWaits(in, live, same) {
		t.Fatal("another agent account is not a drift")
	}
	r.reconfirmShown(t, nil, nil)
	r.backToTrial(t, r.get(t, in.ID), "")
}

// The one case that keeps it: a version that asks for nothing new, the
// project side as confirmed. Same version, same project: kept too, and the
// audit says neither "v1.0.0 to v1.0.0" nor "project changed" (M3).
func TestReconfirmNoGrowthSameProjectKeepsApproval(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	run := r.approve(t, in)
	if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, store.ReasonPaidCapsUnreadable); err != nil {
		t.Fatal(err)
	}
	r.svc.SetCatalog(moved(t)) // v1.0.1: no growth, not loaded
	res := r.reconfirmShown(t, nil, nil)
	got := r.get(t, in.ID)
	if got.Version != "1.0.1" || got.NeedsHash != res.NeedsHash || got.NeedsHash == in.NeedsHash || got.Paused != "" {
		t.Fatalf("instance %+v", got)
	}
	if got.ApprovedHash != got.NeedsHash || got.ApprovedTrialRun != run.ID {
		t.Fatalf("approval not kept: %q (needs %q) run %q", got.ApprovedHash, got.NeedsHash, got.ApprovedTrialRun)
	}
	if ok, why := r.gate()(got); !ok {
		t.Fatalf("gate closed: %s", why)
	}
	if d := r.au.events[0].Detail; !strings.HasPrefix(d, "approval kept · v1.0.0 to v1.0.1 · ") {
		t.Fatalf("detail %q", d)
	}
	// Same version, project as confirmed.
	if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, store.ReasonPaidCapsUnreadable); err != nil {
		t.Fatal(err)
	}
	r.reconfirmShown(t, nil, nil)
	if got := r.get(t, in.ID); got.ApprovedHash != got.NeedsHash || got.ApprovedTrialRun != run.ID {
		t.Fatalf("same version: approval %q", got.ApprovedHash)
	}
	if d := r.au.events[0].Detail; !strings.HasPrefix(d, "approval kept · v1.0.1 confirmed again · ") {
		t.Fatalf("detail %q", d)
	}
}

// M3: a drift at the same version says "project changed", not "v1.0.0 to v1.0.0".
func TestReconfirmDriftAuditSaysProjectChanged(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	r.enable(t, "proj")
	r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"})
	r.reconfirmShown(t, nil, nil)
	d := r.au.events[0].Detail
	if !strings.HasPrefix(d, "project changed · ") || strings.Contains(d, "v1.0.0 to v1.0.0") {
		t.Fatalf("detail %q (no approval: no approval words)", d)
	}
}

// A paused instance whose source had no connection when it was confirmed
// (off): a connection added since turns it on at the confirm. Wider: back to
// trial.
func TestReconfirmSourceTurnedOnClearsApproval(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	r.setConns()
	res, err := r.svc.Preview("proj", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	in, err := r.svc.Enable("proj", "fixture", nil, nil, res.NeedsHash, "web")
	if err != nil {
		t.Fatal(err)
	}
	r.approve(t, in)
	if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, store.ReasonPaidCapsUnreadable); err != nil {
		t.Fatal(err)
	}
	r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "123456789012", Region: "us-east-1"})
	r.reconfirmShown(t, nil, nil)
	got := r.get(t, in.ID)
	if !strings.Contains(got.SourcesOn, "demo") {
		t.Fatalf("sources on %s", got.SourcesOn)
	}
	r.backToTrial(t, got, "")
}

// projectSideSame on its own: each part of a source's project side, a source
// turned on or off, and a source the new version added or dropped (the
// manifest's, not the project's).
func TestProjectSideSame(t *testing.T) {
	src := func(name, conn, acct, kind string, ackReq, acked bool) needs.SourceState {
		return needs.SourceState{Name: name, On: true, AWS: conn != "", Connection: conn, AccountID: acct, Kind: kind, AckRequired: ackReq, Acked: acked}
	}
	off := func(name string) needs.SourceState { return needs.SourceState{Name: name} }
	res := func(ss ...needs.SourceState) *needs.Resolution { return &needs.Resolution{Sources: ss} }
	base := src("aws", "prod", "123456789012", needs.KindSSODirect, true, true)
	with := func(f func(*needs.SourceState)) needs.SourceState { s := base; f(&s); return s }
	live := res(base, src("web", "", "", "", false, false))
	for _, c := range []struct {
		name string
		next *needs.Resolution
		want bool
	}{
		{"the same", res(base, src("web", "", "", "", false, false)), true},
		{"another connection", res(with(func(s *needs.SourceState) { s.Connection = "stage" }), src("web", "", "", "", false, false)), false},
		{"another account", res(with(func(s *needs.SourceState) { s.AccountID = "210987654321" }), src("web", "", "", "", false, false)), false},
		{"another kind", res(with(func(s *needs.SourceState) { s.Kind = needs.KindAssumeRole }), src("web", "", "", "", false, false)), false},
		{"no longer full access", res(with(func(s *needs.SourceState) { s.AckRequired = false }), src("web", "", "", "", false, false)), false},
		{"tick taken away", res(with(func(s *needs.SourceState) { s.Acked = false }), src("web", "", "", "", false, false)), false},
		{"a source turned off", res(off("aws"), src("web", "", "", "", false, false)), false},
		{"a source with no AWS turned off", res(base, off("web")), false},
		{"a source the new version dropped", res(base), true},
		{"a source the new version added", res(base, src("web", "", "", "", false, false), src("gh", "", "", "", false, false)), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := projectSideSame(live, true, c.next); got != c.want {
				t.Fatalf("projectSideSame = %v, want %v", got, c.want)
			}
		})
	}
	turnedOn := res(off("aws"), src("web", "", "", "", false, false))
	if projectSideSame(turnedOn, true, live) {
		t.Fatal("a source turned on")
	}
	if projectSideSame(live, false, live) || projectSideSame(nil, true, live) || projectSideSame(live, true, nil) {
		t.Fatal("not the confirmed hash, or no answer")
	}
}

// A version that asks for more, the project as confirmed: back to trial with
// the growth's words (the instance waited for a confirm for another reason).
func TestReconfirmGrowthSameProjectClearsApproval(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
	if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, store.ReasonPaidCapsUnreadable); err != nil {
		t.Fatal(err)
	}
	r.svc.SetCatalog(growing(t)) // not loaded
	r.reconfirmShown(t, nil, nil)
	got := r.get(t, in.ID)
	if got.Version != "1.1.0" {
		t.Fatalf("instance %+v", got)
	}
	r.backToTrial(t, got, "back to trial: it asks for more · v1.0.0 to v1.1.0")
}
