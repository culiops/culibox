package apps

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/permission"
)

// ---- the rig ----

const (
	otherRole = "arn:aws:iam::123456789012:role/other"
	appRole   = "arn:aws:iam::123456789012:role/agentbox-app"
)

var ninety = permission.Term90Days.End

// exec changes the store the way an older CuliBox does: the instance alone, by
// SQL, since it does not know the records.
func (r *rig) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(r.data, "apps", "apps.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

// approvedElsewhere is an approval an older CuliBox gave for a trial of its own.
func (r *rig) approvedElsewhere(t *testing.T, id string) {
	t.Helper()
	r.exec(t, `UPDATE instances SET approved_hash = needs_hash, approved_trial_run = 'elsewhere' WHERE id = ?`, id)
}

func (r *rig) latest(t *testing.T, id string) permission.Request {
	t.Helper()
	q, err := r.svc.Request(id)
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	return q
}

func (r *rig) records(t *testing.T, id string) []permission.Request {
	t.Helper()
	list, err := r.st.ListRequests(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// shown is what the turn-on or confirm dialog has on screen.
func (r *rig) shown(t *testing.T, picks, acked map[string]string) Shown {
	t.Helper()
	res, pw, err := r.svc.PreviewPower("proj", "fixture", picks, acked)
	if err != nil {
		t.Fatalf("PreviewPower: %v", err)
	}
	return Shown{NeedsHash: res.NeedsHash, PowerDigest: pw.Digest()}
}

// card is what the card of a running app has on screen.
func (r *rig) card(t *testing.T, id string) Shown {
	t.Helper()
	lv := r.svc.Live(r.get(t, id))
	if !lv.PowerKnown {
		t.Fatalf("the live power is not known: %+v", lv)
	}
	return Shown{NeedsHash: lv.Hash, PowerDigest: lv.Power.Digest()}
}

func (r *rig) turnOn(t *testing.T, term permission.Term) store.Instance {
	t.Helper()
	in, err := r.svc.EnableTerm("proj", "fixture", nil, nil, nil, r.shown(t, nil, nil), term, "web")
	if err != nil {
		t.Fatalf("EnableTerm: %v", err)
	}
	return in
}

func (r *rig) stop(t *testing.T) {
	t.Helper()
	if err := r.svc.Disable("proj", "fixture", "web"); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) tick(t *testing.T) {
	t.Helper()
	if err := r.svc.Tick(r.clock()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
}

func (r *rig) confirm(t *testing.T) {
	t.Helper()
	if err := r.svc.ReconfirmShown("proj", "fixture", nil, nil, nil, r.shown(t, nil, nil), "web"); err != nil {
		t.Fatalf("ReconfirmShown: %v", err)
	}
}

func (r *rig) load(t *testing.T, c *catalog.Catalog) {
	t.Helper()
	r.svc.SetCatalog(c)
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatalf("OnCatalogLoad: %v", err)
	}
}

// signsAs points the project's connection at another role of the same account.
func (r *rig) signsAs(identity string) {
	r.pmu.Lock()
	defer r.pmu.Unlock()
	r.proj.AWSConnections = slices.Clone(r.proj.AWSConnections)
	r.proj.AWSConnections[0].Identity = identity
}

func (r *rig) grantCount() int {
	r.au.mu.Lock()
	defer r.au.mu.Unlock()
	return len(r.au.events)
}

type signerFunc func(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error)

func (f signerFunc) Target(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error) {
	return f(project, connection, app, actions, prev)
}

// premade answers a role that allows only the app's reads, on every connection.
func (r *rig) premade() Signer {
	base := r.svc.cfg.Signer
	return signerFunc(func(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error) {
		t, err := base.Target(project, connection, app, actions, prev)
		t.Identity, t.NarrowedBy = appRole, permission.PremadeRole
		return t, err
	})
}

// is checks the newest record, the approval of the instance and the gate.
type is struct {
	state      permission.State
	start, end time.Time
	trialRun   string
	approved   bool // the instance holds an approval of what it confirmed
	open       bool
}

func (r *rig) want(t *testing.T, id string, w is) permission.Request {
	t.Helper()
	in, q := r.get(t, id), r.latest(t, id)
	if q.State != w.state || !q.StartsAt.Equal(w.start) || !q.EndsAt.Equal(w.end) || q.TrialRun != w.trialRun {
		t.Errorf("record %s start %v end %v trial %q; want %s %v %v %q", q.State, q.StartsAt, q.EndsAt, q.TrialRun, w.state, w.start, w.end, w.trialRun)
	}
	if got := in.ApprovedHash != "" && in.ApprovedHash == in.NeedsHash; got != w.approved || (!w.approved && in.ApprovedHash != "") {
		t.Errorf("approved_hash %q, needs_hash %q; want approved %v", in.ApprovedHash, in.NeedsHash, w.approved)
	}
	if ok, why := r.gate()(in); ok != w.open {
		t.Errorf("gate open %v (%s), want %v", ok, why, w.open)
	}
	// The credential check and the claim say the same as the gate.
	err := r.svc.Approvals().Check(broker.StepApproval{RequestID: q.ID, NeedsHash: in.NeedsHash}, firstTarget(q), r.clock())
	if (err == nil) != w.open {
		t.Errorf("Check of the newest record = %v, want allowed %v", err, w.open)
	}
	return q
}

func firstTarget(q permission.Request) permission.Target {
	if len(q.Power.Targets) == 0 {
		return permission.Target{}
	}
	return q.Power.Targets[0]
}

// into brings a new app to a state of its newest record; the app is on. It
// returns the instance and the trial run of its approval ("" for none).
func (r *rig) into(t *testing.T, s permission.State) (store.Instance, string) {
	t.Helper()
	in := r.turnOn(t, permission.Term90Days)
	if s == permission.Trial {
		return in, ""
	}
	run := r.approve(t, in).ID
	switch s {
	case permission.Approved:
	case permission.Ended:
		r.at(ninety(r.clock()))
		r.tick(t)
	case permission.Stopped:
		r.stop(t)
		r.exec(t, `UPDATE instances SET enabled = 1 WHERE id = ?`, in.ID) // turned on by an older CuliBox
	case permission.Void:
		if err := r.st.SetPausedClearingApproval(in.ID, PausedNeedReconfirm, "test"); err != nil {
			t.Fatal(err)
		}
		run = ""
	default:
		t.Fatalf("no way into %q", s)
	}
	if q := r.latest(t, in.ID); q.State != s {
		t.Fatalf("record %q, want %q", q.State, s)
	}
	return r.get(t, in.ID), run
}

// retold is v1.0.1: the same needs, one more typical request, so another hash.
func retold(t *testing.T) *catalog.Catalog {
	return fixtureCatalog(t, func(y string) string {
		y = replaceOnce(t, y, "version: 1.0.0", "version: 1.0.1")
		return replaceOnce(t, y, "typical_requests: 6", "typical_requests: 7")
	})
}

// ---- the life of a request, one test for each row ----

func TestRequestRows(t *testing.T) {
	later := testNow.Add(10 * 24 * time.Hour)
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, r *rig)
	}{
		{"1 turn on, first time", func(t *testing.T, r *rig) {
			in := r.turnOn(t, permission.TermUntilStopped)
			q := r.want(t, in.ID, is{state: permission.Trial})
			if q.Term != permission.TermUntilStopped || q.NeedsHash != in.NeedsHash || q.Mode != permission.Reusable ||
				q.Project != "proj" || q.App != "fixture" || len(r.records(t, in.ID)) != 1 {
				t.Errorf("record %+v", q)
			}
		}},
		{"2 turn on again, approved for what is shown", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Approved)
			r.stop(t)
			r.at(later)
			r.turnOn(t, permission.TermUntilStopped)
			r.want(t, in.ID, is{state: permission.Approved, start: later, trialRun: run, approved: true, open: true})
		}},
		{"2 turn on again after the end", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Ended)
			r.stop(t)
			r.turnOn(t, permission.Term90Days)
			r.want(t, in.ID, is{state: permission.Approved, start: r.clock(), end: ninety(r.clock()), trialRun: run, approved: true, open: true})
		}},
		{"3 turn on again, other needs", func(t *testing.T, r *rig) {
			in, _ := r.into(t, permission.Approved)
			r.stop(t)
			r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "111122223333", Region: "us-east-1"})
			r.turnOn(t, permission.Term90Days)
			r.want(t, in.ID, is{state: permission.Trial})
		}},
		{"4 confirm again, the same", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Approved)
			old := r.latest(t, in.ID)
			if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, ReasonProjectChanged); err != nil {
				t.Fatal(err)
			}
			r.at(later)
			r.svc.SetCatalog(retold(t)) // moves the hash, asks for no more
			r.confirm(t)
			q := r.want(t, in.ID, is{state: permission.Approved, start: testNow, end: ninety(testNow), trialRun: run, approved: true, open: true})
			if q.ID == old.ID || q.NeedsHash == old.NeedsHash {
				t.Error("the confirm kept the old record")
			}
			if o, _ := r.st.GetRequest(old.ID); o.State != permission.Void {
				t.Errorf("old record %q", o.State)
			}
		}},
		{"5 confirm again, another account", func(t *testing.T, r *rig) {
			in, _ := r.into(t, permission.Approved)
			old := r.latest(t, in.ID)
			r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "111122223333", Region: "us-east-1"})
			r.confirm(t)
			r.want(t, in.ID, is{state: permission.Trial})
			if o, _ := r.st.GetRequest(old.ID); o.State != permission.Void {
				t.Errorf("old record %q", o.State)
			}
		}},
		{"6 app update", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Approved)
			old := r.latest(t, in.ID)
			r.at(later)
			r.load(t, fixtureCatalog(t, func(y string) string { // one read less
				y = replaceOnce(t, y, "version: 1.0.0", "version: 1.0.1")
				return replaceOnce(t, y, "        - ce:GetTags\n", "")
			}))
			q := r.want(t, in.ID, is{state: permission.Approved, start: testNow, end: ninety(testNow), trialRun: run, approved: true, open: true})
			if q.ID != old.ID || q.NeedsHash == old.NeedsHash || len(q.Power.Targets[0].Actions) != 1 {
				t.Errorf("record %+v; want the same one with the new hash and one read", q)
			}
		}},
		{"7 app update after the end", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Ended)
			old := r.latest(t, in.ID)
			r.load(t, retold(t))
			q := r.want(t, in.ID, is{state: permission.Ended, start: testNow, end: ninety(testNow), trialRun: run, approved: true})
			if q.ID != old.ID || q.NeedsHash != old.NeedsHash {
				t.Error("the ended record was touched")
			}
		}},
		{"7 app update after a stop", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Approved)
			r.stop(t)
			r.load(t, retold(t))
			r.want(t, in.ID, is{state: permission.Stopped, start: testNow, end: ninety(testNow), trialRun: run, approved: true})
		}},
		{"8 pause, it grew", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Approved)
			r.load(t, growing(t))
			r.want(t, in.ID, is{state: permission.Void, start: testNow, end: ninety(testNow), trialRun: run})
			if got := r.get(t, in.ID); got.Paused != PausedNeedReconfirm {
				t.Errorf("paused %q", got.Paused)
			}
		}},
		{"8 pause, another identity", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Approved)
			r.signsAs(otherRole)
			r.tick(t)
			r.want(t, in.ID, is{state: permission.Void, start: testNow, end: ninety(testNow), trialRun: run})
			if got := r.get(t, in.ID); got.Paused != PausedNeedReconfirm || got.PauseReason != ReasonSigningChanged {
				t.Errorf("paused %q %q", got.Paused, got.PauseReason)
			}
		}},
		{"9 pause, the project changed and asks for no more", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Approved)
			r.pmu.Lock()
			r.proj.Account = "personal" // the agent account: in the hash, no power
			r.pmu.Unlock()
			r.load(t, retold(t))
			got := r.get(t, in.ID)
			if got.Paused != PausedNeedReconfirm || got.ApprovedHash == "" || got.ApprovedHash != got.NeedsHash {
				t.Fatalf("instance %+v", got)
			}
			if q := r.latest(t, in.ID); q.State != permission.Approved || q.TrialRun != run {
				t.Errorf("record %+v", q)
			}
		}},
		{"10 approve the trial", func(t *testing.T, r *rig) {
			in := r.turnOn(t, permission.Term90Days)
			run := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
			r.at(later) // the days start at the press, not at the turn on
			if err := r.svc.ApproveShown("proj", "fixture", run.ID, r.card(t, in.ID), "web"); err != nil {
				t.Fatal(err)
			}
			q := r.want(t, in.ID, is{state: permission.Approved, start: later, end: ninety(later), trialRun: run.ID, approved: true, open: true})
			if q.ApprovedBy != "web" || q.ApprovedWhere != "CuliBox" {
				t.Errorf("approved by %q in %q", q.ApprovedBy, q.ApprovedWhere)
			}
		}},
		{"11 renew before the end", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Approved)
			old := r.latest(t, in.ID)
			at := ninety(testNow).Add(-13 * 24 * time.Hour)
			r.at(at)
			if err := r.svc.Renew("proj", "fixture", r.card(t, in.ID), permission.Term90Days, "web"); err != nil {
				t.Fatal(err)
			}
			r.want(t, in.ID, is{state: permission.Approved, start: at, end: ninety(at), trialRun: run, approved: true, open: true})
			if o, _ := r.st.GetRequest(old.ID); o.State != permission.Ended {
				t.Errorf("old record %q", o.State)
			}
		}},
		{"11 renew after the end", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Ended)
			if err := r.svc.Renew("proj", "fixture", r.card(t, in.ID), permission.TermUntilStopped, "web"); err != nil {
				t.Fatal(err)
			}
			r.want(t, in.ID, is{state: permission.Approved, start: r.clock(), trialRun: run, approved: true, open: true})
		}},
		{"11 renew one that was stopped", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Stopped)
			if err := r.svc.Renew("proj", "fixture", r.card(t, in.ID), permission.Term90Days, "web"); err != nil {
				t.Fatal(err)
			}
			r.want(t, in.ID, is{state: permission.Approved, start: testNow, end: ninety(testNow), trialRun: run, approved: true, open: true})
		}},
		{"11 renew one that starts in the future", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Approved)
			back := testNow.Add(-48 * time.Hour)
			r.at(back)
			if ok, why := r.gate()(r.get(t, in.ID)); ok || why != ReasonNotYet {
				t.Fatalf("gate %v %q", ok, why)
			}
			if err := r.svc.Renew("proj", "fixture", r.card(t, in.ID), permission.Term90Days, "web"); err != nil {
				t.Fatal(err)
			}
			r.want(t, in.ID, is{state: permission.Approved, start: back, end: ninety(back), trialRun: run, approved: true, open: true})
		}},
		{"12 new way of signing, held", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Approved)
			old := r.latest(t, in.ID)
			r.at(later)
			r.svc.cfg.Signer = r.premade()
			if err := r.svc.Resign("prod", "web", "test"); err != nil {
				t.Fatal(err)
			}
			q := r.want(t, in.ID, is{state: permission.Approved, start: testNow, end: ninety(testNow), trialRun: run, approved: true, open: true})
			if tg := q.Power.Targets[0]; tg.Identity != appRole || tg.NarrowedBy != permission.PremadeRole || len(tg.Actions) != 2 {
				t.Errorf("target %+v", tg)
			}
			if o, _ := r.st.GetRequest(old.ID); o.State != permission.Void {
				t.Errorf("old record %q", o.State)
			}
			// Once more: nothing is left to change.
			if err := r.svc.Resign("prod", "web", "test"); err != nil || len(r.records(t, in.ID)) != 2 {
				t.Errorf("again: %v, %d records", err, len(r.records(t, in.ID)))
			}
		}},
		{"12 new way of signing, in trial", func(t *testing.T, r *rig) {
			in, _ := r.into(t, permission.Trial)
			r.svc.cfg.Signer = r.premade()
			if err := r.svc.Resign("prod", "web", "test"); err != nil {
				t.Fatal(err)
			}
			if q := r.want(t, in.ID, is{state: permission.Trial}); q.Power.Targets[0].Identity != appRole {
				t.Errorf("target %+v", q.Power.Targets[0])
			}
		}},
		{"13 stop", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Approved)
			r.stop(t)
			r.want(t, in.ID, is{state: permission.Stopped, start: testNow, end: ninety(testNow), trialRun: run, approved: true})
		}},
		{"13 stop in trial", func(t *testing.T, r *rig) {
			in, _ := r.into(t, permission.Trial)
			r.stop(t)
			r.want(t, in.ID, is{state: permission.Stopped})
		}},
		{"the end", func(t *testing.T, r *rig) {
			in, run := r.into(t, permission.Approved)
			r.at(ninety(testNow))
			if ok, why := r.gate()(r.get(t, in.ID)); ok || why != EndedWords(ninety(testNow)) {
				t.Errorf("before the tick: gate %v %q", ok, why)
			}
			r.tick(t)
			r.want(t, in.ID, is{state: permission.Ended, start: testNow, end: ninety(testNow), trialRun: run, approved: true})
		}},
		{"app update in trial", func(t *testing.T, r *rig) {
			in := r.turnOn(t, permission.TermUntilStopped)
			old := r.latest(t, in.ID)
			r.load(t, retold(t))
			q := r.want(t, in.ID, is{state: permission.Trial})
			if q.ID == old.ID || q.NeedsHash != r.get(t, in.ID).NeedsHash || q.Term != permission.TermUntilStopped {
				t.Errorf("record %+v", q)
			}
		}},
		{"app update in trial that grew", func(t *testing.T, r *rig) {
			in, _ := r.into(t, permission.Trial)
			r.load(t, growing(t))
			r.want(t, in.ID, is{state: permission.Void})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.run(t, newRig(t, fixtureCatalog(t, nil))) })
	}
}

func TestEndedWords(t *testing.T) {
	end := time.Date(2027, 3, 24, 12, 0, 0, 0, time.Local)
	for got, want := range map[string]string{
		EndedWords(end):      "The approval ended on 24 Mar 2027: renew it to let the app run again",
		ReasonNotYet:         "The approval starts in the future, so this computer's clock may be wrong: check the date",
		ReasonSigningChanged: "How this app signs in to AWS changed since you approved it: confirm it again",
		ErrRunning.Error():   "This app is running now: try again when it is done",
	} {
		if got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// ---- reconcile ----

func TestReconcileRows(t *testing.T) {
	later := testNow.Add(24 * time.Hour)
	fresh := is{state: permission.Approved, start: later, end: ninety(later), trialRun: "elsewhere", approved: true, open: true}
	// before is an app an older CuliBox turned on: no record at all.
	before := func(t *testing.T, r *rig) store.Instance {
		in := r.turnOn(t, permission.Term90Days)
		r.exec(t, `DELETE FROM permission_requests`)
		return in
	}
	for _, tc := range []struct {
		name string
		prep func(t *testing.T, r *rig) store.Instance
		want is
		none bool // no record afterwards
		not  bool // the record is not open, whatever else
	}{
		{name: "approved, no record", want: fresh, prep: func(t *testing.T, r *rig) store.Instance {
			in := before(t, r)
			r.approvedElsewhere(t, in.ID)
			return in
		}},
		{name: "approved, no record, the project drifted", none: true, prep: func(t *testing.T, r *rig) store.Instance {
			in := before(t, r)
			r.approvedElsewhere(t, in.ID)
			r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "111122223333", Region: "us-east-1"})
			return in
		}},
		{name: "approved, no record, the project cannot be read", none: true, prep: func(t *testing.T, r *rig) store.Instance {
			in := before(t, r)
			r.approvedElsewhere(t, in.ID)
			r.perr = errors.New("disk")
			return in
		}},
		{name: "approved, no record, the identity cannot be read", none: true, prep: func(t *testing.T, r *rig) store.Instance {
			in := before(t, r)
			r.approvedElsewhere(t, in.ID)
			r.svc.cfg.Signer = signerFunc(func(string, string, string, []string, *permission.Target) (permission.Target, error) {
				return permission.Target{}, errors.New("unreadable")
			})
			return in
		}},
		{name: "in trial here, approved there", want: fresh, prep: func(t *testing.T, r *rig) store.Instance {
			in, _ := r.into(t, permission.Trial)
			r.approvedElsewhere(t, in.ID)
			return in
		}},
		{name: "ended here, approved again there", want: fresh, prep: func(t *testing.T, r *rig) store.Instance {
			in, _ := r.into(t, permission.Ended)
			r.approvedElsewhere(t, in.ID)
			return in
		}},
		{name: "approved, the same trial run", want: is{state: permission.Approved, start: testNow, end: ninety(testNow), trialRun: "run", approved: true, open: true},
			prep: func(t *testing.T, r *rig) store.Instance { in, _ := r.into(t, permission.Approved); return in }},
		{name: "stopped here, turned on there", want: is{state: permission.Stopped, start: testNow, end: ninety(testNow), trialRun: "run", approved: true},
			prep: func(t *testing.T, r *rig) store.Instance { in, _ := r.into(t, permission.Stopped); return in }},
		{name: "the approval was cleared there", want: is{state: permission.Trial}, prep: func(t *testing.T, r *rig) store.Instance {
			in, _ := r.into(t, permission.Approved)
			r.exec(t, `UPDATE instances SET approved_hash = '', approved_trial_run = NULL`)
			return in
		}},
		{name: "not approved, no record", want: is{state: permission.Trial}, prep: before},
		{name: "not approved, stopped here, turned on there", want: is{state: permission.Trial}, prep: func(t *testing.T, r *rig) store.Instance {
			in, _ := r.into(t, permission.Trial)
			r.stop(t)
			r.exec(t, `UPDATE instances SET enabled = 1`)
			return in
		}},
		{name: "in trial for another hash", want: is{state: permission.Trial}, prep: func(t *testing.T, r *rig) store.Instance {
			in, _ := r.into(t, permission.Trial)
			r.exec(t, `UPDATE permission_requests SET needs_hash = 'older'`)
			return in
		}},
		{name: "off, live here", want: is{state: permission.Stopped, start: testNow, end: ninety(testNow), trialRun: "run", approved: true},
			prep: func(t *testing.T, r *rig) store.Instance {
				in, _ := r.into(t, permission.Approved)
				r.exec(t, `UPDATE instances SET enabled = 0`)
				return in
			}},
		{name: "waits for a confirm, no record", none: true, prep: func(t *testing.T, r *rig) store.Instance {
			in := before(t, r)
			r.approvedElsewhere(t, in.ID)
			r.st.SetPaused(in.ID, PausedNeedReconfirm, "test")
			return in
		}},
		{name: "waits for a confirm, the approval was cleared there", not: true,
			want: is{state: permission.Void, start: testNow, end: ninety(testNow), trialRun: "run"}, prep: func(t *testing.T, r *rig) store.Instance {
				in, _ := r.into(t, permission.Approved)
				r.exec(t, `UPDATE instances SET approved_hash = '', approved_trial_run = NULL, paused = 'need_reconfirm'`)
				return in
			}},
		{name: "updated there, asks for no more", want: is{state: permission.Approved, start: testNow, end: ninety(testNow), trialRun: "run", approved: true, open: true},
			prep: func(t *testing.T, r *rig) store.Instance {
				in, _ := r.into(t, permission.Approved)
				r.updatedElsewhere(t, retold(t))
				return in
			}},
		{name: "updated there, and it signs in as another role now", want: is{state: permission.Trial}, prep: func(t *testing.T, r *rig) store.Instance {
			in, _ := r.into(t, permission.Approved)
			r.updatedElsewhere(t, retold(t))
			r.signsAs(otherRole)
			return in
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, fixtureCatalog(t, nil))
			in := tc.prep(t, r)
			r.at(later)
			if tc.want.state == permission.Ended || strings.HasPrefix(tc.name, "ended") {
				r.at(ninety(testNow).Add(time.Hour))
				tc.want.start, tc.want.end = r.clock(), ninety(r.clock())
				if tc.want.state == permission.Trial {
					tc.want.start, tc.want.end = time.Time{}, time.Time{}
				}
			}
			if tc.want.trialRun == "run" {
				tc.want.trialRun = r.latest(t, in.ID).TrialRun
			}
			if err := r.svc.Reconcile(); err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
			check := func() {
				t.Helper()
				if tc.none {
					if list := r.records(t, in.ID); len(list) != 0 {
						t.Errorf("records %+v, want none", list)
					}
					if ok, _ := r.gate()(r.get(t, in.ID)); ok {
						t.Error("the gate is open without a record")
					}
					return
				}
				r.want(t, in.ID, tc.want)
			}
			check()
			n, rows := len(allRecords(r, in.ID)), r.grantCount()
			if err := r.svc.Reconcile(); err != nil {
				t.Fatalf("Reconcile again: %v", err)
			}
			check()
			if len(allRecords(r, in.ID)) != n || r.grantCount() != rows {
				t.Errorf("the second Reconcile changed something: %d records and %d rows, before %d and %d", len(allRecords(r, in.ID)), r.grantCount(), n, rows)
			}
		})
	}
}

func allRecords(r *rig, id string) []permission.Request {
	list, _ := r.st.ListRequests(id, 0) // a damaged one is in the list too
	return list
}

// updatedElsewhere is the app update of an older CuliBox: its own SQL moves the
// version, the confirmed needs and both hashes, and leaves the record.
func (r *rig) updatedElsewhere(t *testing.T, next *catalog.Catalog) {
	t.Helper()
	other := newRig(t, next)
	in := other.turnOn(t, permission.Term90Days)
	r.exec(t, `UPDATE instances SET version = ?, confirmed_needs = ?,
  approved_hash = CASE WHEN approved_hash <> '' AND approved_hash = needs_hash THEN ? ELSE approved_hash END, needs_hash = ?`,
		in.Version, in.ConfirmedNeeds, in.NeedsHash, in.NeedsHash)
	r.svc.SetCatalog(next)
}

func TestEndedStaysEndedAcrossAnAppUpdate(t *testing.T) {
	for name, update := range map[string]func(t *testing.T, r *rig){
		"here":                func(t *testing.T, r *rig) { r.load(t, retold(t)) },
		"in an older CuliBox": func(t *testing.T, r *rig) { r.updatedElsewhere(t, retold(t)) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, fixtureCatalog(t, nil))
			in, run := r.into(t, permission.Ended)
			old := r.get(t, in.ID).NeedsHash
			update(t, r)
			if got := r.get(t, in.ID); got.NeedsHash == old || got.ApprovedHash != got.NeedsHash {
				t.Fatalf("the update did not move the hash: %+v", got)
			}
			for range 2 {
				if err := r.svc.Reconcile(); err != nil {
					t.Fatal(err)
				}
				r.tick(t)
				r.want(t, in.ID, is{state: permission.Ended, start: testNow, end: ninety(testNow), trialRun: run, approved: true})
			}
		})
	}
}

// ---- what gives no approval ----

func TestNoApprovalFromNothing(t *testing.T) {
	states := []permission.State{permission.Trial, permission.Void, permission.Ended, permission.Stopped}
	paused := func(t *testing.T, r *rig, id string) {
		t.Helper()
		if err := r.st.SetPaused(id, PausedNeedReconfirm, "test"); err != nil {
			t.Fatal(err)
		}
	}
	for _, op := range []struct {
		name    string
		allowed []permission.State // the row lets these through
		run     func(t *testing.T, r *rig, id string)
	}{
		{"turn on again", []permission.State{permission.Ended, permission.Stopped}, func(t *testing.T, r *rig, id string) {
			r.stop(t)
			r.turnOn(t, permission.Term90Days)
		}},
		{"confirm", nil, func(t *testing.T, r *rig, id string) {
			paused(t, r, id)
			r.confirm(t)
		}},
		{"confirm a new version", nil, func(t *testing.T, r *rig, id string) {
			paused(t, r, id)
			r.svc.SetCatalog(retold(t))
			r.confirm(t)
		}},
		{"update", nil, func(t *testing.T, r *rig, id string) { r.load(t, retold(t)) }},
		{"renew", []permission.State{permission.Ended, permission.Stopped}, func(t *testing.T, r *rig, id string) {
			if err := r.svc.Renew("proj", "fixture", r.card(t, id), permission.Term90Days, "web"); err == nil {
				t.Error("Renew worked")
			}
		}},
		{"new way of signing", nil, func(t *testing.T, r *rig, id string) {
			r.svc.cfg.Signer = r.premade()
			if err := r.svc.Resign("prod", "web", "test"); err != nil {
				t.Error(err)
			}
		}},
	} {
		for _, from := range states {
			if slices.Contains(op.allowed, from) {
				continue
			}
			t.Run(op.name+" from "+string(from), func(t *testing.T) {
				r := newRig(t, fixtureCatalog(t, nil))
				in, _ := r.into(t, from)
				had := map[string]bool{}
				for _, q := range r.records(t, in.ID) {
					had[q.ID] = true
				}
				op.run(t, r, in.ID)
				for _, q := range r.records(t, in.ID) {
					if q.State == permission.Approved || (!had[q.ID] && (q.TrialRun != "" || !q.StartsAt.IsZero())) {
						t.Errorf("record %+v", q)
					}
				}
				if ok, _ := r.gate()(r.get(t, in.ID)); ok {
					t.Error("the gate is open")
				}
			})
		}
	}
}

func TestUpdateDoesNotAbsorbARoleChange(t *testing.T) {
	for _, from := range []permission.State{permission.Trial, permission.Approved, permission.Ended} {
		r := newRig(t, fixtureCatalog(t, nil))
		in, _ := r.into(t, from)
		r.signsAs(otherRole)
		r.load(t, retold(t))
		got := r.get(t, in.ID)
		if got.Paused != PausedNeedReconfirm || got.ApprovedHash != "" {
			t.Errorf("%s: instance %+v", from, got)
		}
		for _, q := range r.records(t, in.ID) {
			if q.Power.Targets[0].Identity == otherRole || q.State == permission.Approved || q.State == permission.Trial {
				t.Errorf("%s: record %+v", from, q)
			}
		}
		// Neither does the next start, at the version that waits.
		r.load(t, retold(t))
		if got := r.get(t, in.ID); got.Paused != PausedNeedReconfirm {
			t.Errorf("%s: the next start ended the wait", from)
		}
	}
	// The same version, paused for the role: a restart does not end the wait.
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	r.signsAs(otherRole)
	r.tick(t)
	r.load(t, fixtureCatalog(t, nil))
	if got := r.get(t, in.ID); got.Paused != PausedNeedReconfirm || r.latest(t, in.ID).State != permission.Void {
		t.Errorf("a restart took the new role in: %+v", got)
	}
}

func TestRenewRefusesAnotherRole(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Ended)
	old := r.card(t, in.ID)
	r.signsAs(otherRole)
	for name, sh := range map[string]Shown{"the old list": old, "the list with the new role": r.card(t, in.ID)} {
		if err := r.svc.Renew("proj", "fixture", sh, permission.Term90Days, "web"); !errors.Is(err, ErrRenewChanged) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if q := r.latest(t, in.ID); q.State != permission.Ended {
		t.Errorf("record %+v", q)
	}
	// The app is not stuck: it asks for a confirm, which is a new trial.
	r.tick(t)
	r.confirm(t)
	r.want(t, in.ID, is{state: permission.Trial})
}

func TestRenewRefusals(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	renew := func(sh Shown, term permission.Term) error { return r.svc.Renew("proj", "fixture", sh, term, "web") }
	good := r.card(t, in.ID)
	if err := renew(good, permission.Term90Days); !errors.Is(err, ErrRenewEarly) {
		t.Errorf("not due: %v", err)
	}
	r.at(ninety(testNow).Add(-14 * 24 * time.Hour))
	for name, sh := range map[string]Shown{"nothing shown": {}, "another hash": {"x", good.PowerDigest}, "another power": {good.NeedsHash, "x"}, "no power": {good.NeedsHash, ""}} {
		if err := renew(sh, permission.Term90Days); !errors.Is(err, ErrRenewChanged) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := renew(good, "forever"); !errors.Is(err, ErrBadParam) {
		t.Errorf("term: %v", err)
	}
	run := store.Run{ID: newHex(t), InstanceID: in.ID, Trigger: "now", State: store.StateRunning, AppVersion: in.Version, NeedsHash: in.NeedsHash}
	if err := r.st.InsertRun(run); err != nil {
		t.Fatal(err)
	}
	if err := renew(good, permission.Term90Days); !errors.Is(err, ErrRunning) {
		t.Errorf("a run going: %v", err)
	}
	run.State = store.StateSucceeded
	r.st.UpdateRun(run)
	r.st.SetPaused(in.ID, PausedNeedReconfirm, "test")
	if err := renew(good, permission.Term90Days); !errors.Is(err, ErrApproveReconfirm) {
		t.Errorf("waits for a confirm: %v", err)
	}
	r.st.SetPaused(in.ID, "", "")
	if err := renew(good, permission.Term90Days); err != nil {
		t.Errorf("nothing in the way: %v", err)
	}
	r.stop(t)
	if err := renew(good, permission.Term90Days); !errors.Is(err, ErrNoInstance) {
		t.Errorf("off: %v", err)
	}
}

func TestSSOPermissionSetChanged(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	sso := needs.AWSConn{Name: "prod", Kind: needs.KindSSODirect, AccountID: "123456789012", Region: "us-east-1", Identity: "AWSReservedSSO_ReadOnly"}
	r.setConns(sso)
	in, _ := r.into(t, permission.Approved)
	if tg := r.latest(t, in.ID).Power.Targets[0]; tg.NarrowedBy != permission.NotNarrowed || tg.Identity != sso.Identity {
		t.Fatalf("target %+v", tg)
	}
	sso.Identity = "AWSReservedSSO_Wider"
	r.setConns(sso)
	got := r.get(t, in.ID)
	if lv := r.svc.Live(got); lv.Hash != got.NeedsHash {
		t.Fatal("the hash moved: this test wants a change the hash does not see")
	}
	if ok, why := r.gate()(got); ok || why != ReasonSigningChanged {
		t.Errorf("gate %v %q", ok, why)
	}
	r.tick(t)
	if q := r.latest(t, in.ID); q.State != permission.Void || r.get(t, in.ID).ApprovedHash != "" {
		t.Errorf("record %q", q.State)
	}
}

func TestStopAfterARoleChange(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	r.signsAs(otherRole)
	r.tick(t)
	r.stop(t)
	r.turnOn(t, permission.Term90Days)
	r.want(t, in.ID, is{state: permission.Trial})
	// The same without the pause in between: the record is stopped, not void.
	r = newRig(t, fixtureCatalog(t, nil))
	in, _ = r.into(t, permission.Approved)
	r.stop(t)
	r.signsAs(otherRole)
	r.turnOn(t, permission.Term90Days)
	r.want(t, in.ID, is{state: permission.Trial})
}

// Rights the power does not name are judged by the rule a confirm always had.
func TestConfirmWithMoreRights(t *testing.T) {
	const ack = "digest-one"
	sso := needs.AWSConn{Name: "prod", Kind: needs.KindSSODirect, AccountID: "123456789012", Region: "us-east-1", FullAccessAck: ack}
	for name, tc := range map[string]struct {
		change func(t *testing.T, r *rig)
		acked  map[string]string
	}{
		"a full-access tick added": {func(*testing.T, *rig) {}, map[string]string{"prod": ack}},
		"another agent account": {func(t *testing.T, r *rig) {
			r.pmu.Lock()
			r.proj.Account = "personal"
			r.pmu.Unlock()
		}, nil},
		"a higher step limit": {func(t *testing.T, r *rig) {
			r.svc.SetCatalog(fixtureCatalog(t, func(y string) string {
				y = replaceOnce(t, y, "version: 1.0.0", "version: 1.1.0")
				return replaceOnce(t, y, "usd: 1.5", "usd: 4")
			}))
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, fixtureCatalog(t, nil))
			r.setConns(sso)
			in, _ := r.into(t, permission.Approved)
			r.st.SetPaused(in.ID, PausedNeedReconfirm, "test")
			tc.change(t, r)
			if err := r.svc.ReconfirmShown("proj", "fixture", nil, tc.acked, nil, r.shown(t, nil, tc.acked), "web"); err != nil {
				t.Fatal(err)
			}
			r.want(t, in.ID, is{state: permission.Trial})
		})
	}
	// Off when the step limit went up and nothing compared it yet.
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	r.stop(t)
	r.svc.SetCatalog(fixtureCatalog(t, func(y string) string {
		y = replaceOnce(t, y, "version: 1.0.0", "version: 1.1.0")
		return replaceOnce(t, y, "usd: 1.5", "usd: 4")
	}))
	r.turnOn(t, permission.Term90Days)
	r.want(t, in.ID, is{state: permission.Trial})
}

func TestLifeOfAnotherProvider(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "example-project", Region: "north"})
	r.svc.cfg.Signer = signerFunc(func(_, connection, _ string, actions []string, _ *permission.Target) (permission.Target, error) {
		return permission.Target{Provider: "example", Connection: connection, Account: "example-project", Identity: "reader@example",
			NarrowedBy: permission.PerTask, Actions: actions}, nil
	})
	in, run := r.into(t, permission.Approved)
	q := r.want(t, in.ID, is{state: permission.Approved, start: testNow, end: ninety(testNow), trialRun: run, approved: true, open: true})
	if tg := q.Power.Targets[0]; tg.Provider != "example" || tg.Account != "example-project" || tg.Identity != "reader@example" {
		t.Fatalf("target %+v", tg)
	}
	aws := q.Power.Targets[0]
	aws.Provider = permission.ProviderAWS
	if err := r.svc.Approvals().Check(broker.StepApproval{RequestID: q.ID, NeedsHash: in.NeedsHash}, aws, testNow); !errors.Is(err, permission.ErrOtherPower) {
		t.Errorf("the same words of another provider: %v", err)
	}
	at := ninety(testNow).Add(-24 * time.Hour)
	r.at(at)
	r.tick(t)
	if err := r.svc.Renew("proj", "fixture", r.card(t, in.ID), permission.Term90Days, "web"); err != nil {
		t.Fatal(err)
	}
	r.want(t, in.ID, is{state: permission.Approved, start: at, end: ninety(at), trialRun: run, approved: true, open: true})
	r.stop(t)
	r.want(t, in.ID, is{state: permission.Stopped, start: at, end: ninety(at), trialRun: run, approved: true})
}

func TestApproveNeedsBoth(t *testing.T) {
	for name, break_ := range map[string]string{
		"an approval without a record":       `DELETE FROM permission_requests`,
		"an approval with a stopped record":  `UPDATE permission_requests SET state = 'stopped'`,
		"an approval with a damaged record":  `UPDATE permission_requests SET power = '{'`,
		"a record without the approval":      `UPDATE instances SET approved_hash = '', approved_trial_run = NULL`,
		"an approval of another trial":       `UPDATE instances SET approved_trial_run = 'elsewhere'`,
		"a record for another hash":          `UPDATE permission_requests SET needs_hash = 'older'`,
		"an approval of an older confirm":    `UPDATE instances SET approved_hash = 'older'`,
		"a 90 day record that lost its end":  `UPDATE permission_requests SET ends_at = 0`,
		"a record with a term nobody knows":  `UPDATE permission_requests SET term = 'x', ends_at = 0`,
		"a record that forgot its trial run": `UPDATE permission_requests SET trial_run = ''`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, fixtureCatalog(t, nil))
			in, _ := r.into(t, permission.Approved)
			q := r.latest(t, in.ID)
			r.exec(t, break_)
			if ok, _ := r.gate()(r.get(t, in.ID)); ok {
				t.Error("the gate is open")
			}
			if err := r.svc.Approvals().Check(broker.StepApproval{RequestID: q.ID, NeedsHash: in.NeedsHash}, firstTarget(q), testNow); err == nil {
				t.Error("a credential is allowed")
			}
			if _, err := r.st.ClaimRun(store.Run{ID: newHex(t), InstanceID: in.ID, Trigger: "now", State: store.StateRunning,
				AppVersion: in.Version, NeedsHash: in.NeedsHash}); err == nil {
				t.Error("a run was claimed")
			}
		})
	}
}

// A press is for the list that was on screen.
func TestPressesNeedTheShownPower(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	old := r.shown(t, nil, nil)
	r.signsAs(otherRole) // the hash does not see it
	for name, sh := range map[string]Shown{"the power before": old, "no power": {NeedsHash: old.NeedsHash}} {
		if _, err := r.svc.EnableTerm("proj", "fixture", nil, nil, nil, sh, permission.Term90Days, "web"); !errors.Is(err, ErrNeedsChanged) {
			t.Errorf("turn on, %s: %v", name, err)
		}
	}
	if _, err := r.svc.EnableTerm("proj", "fixture", nil, nil, nil, r.shown(t, nil, nil), "", "web"); !errors.Is(err, ErrBadParam) {
		t.Errorf("no term: %v", err)
	}
	in := r.turnOn(t, permission.Term90Days)
	run := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
	if err := r.svc.ApproveShown("proj", "fixture", run.ID, old, "web"); !errors.Is(err, ErrNeedsChanged) {
		t.Errorf("approve: %v", err)
	}
	// The trial ran as one role and the app would run as another.
	r.signsAs("arn:aws:iam::123456789012:role/third")
	if err := r.svc.ApproveShown("proj", "fixture", run.ID, r.card(t, in.ID), "web"); !errors.Is(err, ErrTrialOutdated) {
		t.Errorf("approve another role than the trial's: %v", err)
	}
	r.want(t, in.ID, is{state: permission.Trial})
	r.st.SetPaused(in.ID, PausedNeedReconfirm, "test")
	if err := r.svc.ReconfirmShown("proj", "fixture", nil, nil, nil, old, "web"); !errors.Is(err, ErrNeedsChanged) {
		t.Errorf("confirm: %v", err)
	}
}

// ---- the audit ----

func TestGivingNeedsAudit(t *testing.T) {
	for name, tc := range map[string]struct {
		from permission.State
		run  func(t *testing.T, r *rig, in store.Instance) error
	}{
		"approve": {permission.Trial, func(t *testing.T, r *rig, in store.Instance) error {
			run := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
			sh := r.card(t, in.ID)
			r.au.failOn = "*"
			return r.svc.ApproveShown("proj", "fixture", run.ID, sh, "web")
		}},
		"renew": {permission.Ended, func(t *testing.T, r *rig, in store.Instance) error {
			sh := r.card(t, in.ID)
			r.au.failOn = "*"
			return r.svc.Renew("proj", "fixture", sh, permission.Term90Days, "web")
		}},
		"resign": {permission.Approved, func(t *testing.T, r *rig, in store.Instance) error {
			r.svc.cfg.Signer = r.premade()
			r.au.failOn = "*"
			return r.svc.Resign("prod", "web", "test")
		}},
		"turn on again": {permission.Stopped, func(t *testing.T, r *rig, in store.Instance) error {
			r.stop(t)
			sh := r.shown(t, nil, nil)
			r.au.failOn = ActionPermissionRenewed
			_, err := r.svc.EnableTerm("proj", "fixture", nil, nil, nil, sh, permission.Term90Days, "web")
			return err
		}},
		"an approval of an older CuliBox": {permission.Trial, func(t *testing.T, r *rig, in store.Instance) error {
			r.approvedElsewhere(t, in.ID)
			r.au.failOn = "*"
			return r.svc.Reconcile()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, fixtureCatalog(t, nil))
			in, _ := r.into(t, tc.from)
			before := r.records(t, in.ID)
			if err := tc.run(t, r, in); err == nil {
				t.Fatal("it worked with the audit down")
			}
			after := r.records(t, in.ID)
			if len(after) != len(before) || after[0].ID != before[0].ID || after[0].State != before[0].State {
				t.Errorf("records %+v, before %+v", after, before)
			}
		})
	}
	// Turning on, with either of its rows failing.
	for _, action := range []string{ActionEnable, ActionPermissionAsked} {
		r := newRig(t, fixtureCatalog(t, nil))
		sh := r.shown(t, nil, nil)
		r.au.failOn = action
		if _, err := r.svc.EnableTerm("proj", "fixture", nil, nil, nil, sh, permission.Term90Days, "web"); err == nil {
			t.Errorf("%s: turned on with the audit down", action)
		}
		if list, _ := r.st.ListInstances(); len(list) != 0 {
			t.Errorf("%s: %+v", action, list)
		}
	}
}

func TestTakingHoldsWithoutAudit(t *testing.T) {
	for name, tc := range map[string]struct {
		run  func(t *testing.T, r *rig) error
		want permission.State
	}{
		"pause": {func(t *testing.T, r *rig) error { r.svc.SetCatalog(growing(t)); return r.svc.OnCatalogLoad() }, permission.Void},
		"void":  {func(t *testing.T, r *rig) error { r.signsAs(otherRole); return r.svc.Tick(r.clock()) }, permission.Void},
		"end":   {func(t *testing.T, r *rig) error { r.at(ninety(testNow)); return r.svc.Tick(r.clock()) }, permission.Ended},
		"stop":  {func(t *testing.T, r *rig) error { return r.svc.Disable("proj", "fixture", "web") }, permission.Stopped},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, fixtureCatalog(t, nil))
			in, _ := r.into(t, permission.Approved)
			r.au.failOn = "*"
			err := tc.run(t, r)
			if err == nil {
				t.Error("the missing audit row was not reported")
			}
			if got := errors.Is(err, ErrOffNotRecorded); got != (name == "stop") {
				t.Errorf("%v: turned off, not recorded: %v", err, got)
			}
			if q := r.latest(t, in.ID); q.State != tc.want {
				t.Errorf("record %q, want %q", q.State, tc.want)
			}
			if ok, _ := r.gate()(r.get(t, in.ID)); ok {
				t.Error("the gate is open")
			}
		})
	}
}

// The rows name the record and its end.
func TestPermissionRowsNameTheRecord(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Ended)
	first := r.latest(t, in.ID)
	if err := r.svc.Renew("proj", "fixture", r.card(t, in.ID), permission.Term90Days, "web"); err != nil {
		t.Fatal(err)
	}
	second := r.latest(t, in.ID)
	r.signsAs(otherRole)
	r.tick(t)
	for action, q := range map[string]permission.Request{ActionPermissionAsked: first, ActionPermissionEnded: first,
		ActionPermissionRenewed: second, ActionPermissionVoid: second} {
		at := slices.IndexFunc(r.au.events, func(e broker.CredEvent) bool { return e.Action == action })
		if at < 0 {
			t.Errorf("no %s row", action)
			continue
		}
		d := r.au.events[at].Detail
		if !strings.Contains(d, q.ID) || (action != ActionPermissionAsked && !strings.Contains(d, q.EndsAt.Local().Format("2 Jan 2006"))) {
			t.Errorf("%s: %q", action, d)
		}
	}
}

// ---- the credential check ----

func TestApprovalsCheck(t *testing.T) {
	sso := needs.AWSConn{Name: "prod", Kind: needs.KindSSODirect, AccountID: "123456789012", Region: "us-east-1"}
	type ask struct {
		a   broker.StepApproval
		t   permission.Target
		now time.Time
	}
	for name, tc := range map[string]struct {
		sso  bool
		prep func(t *testing.T, r *rig, id string)
		ask  func(*ask)
		want error
	}{
		"allowed":                         {},
		"fewer actions":                   {ask: func(q *ask) { q.t.Actions = q.t.Actions[:1] }},
		"unknown id":                      {ask: func(q *ask) { q.a.RequestID = "none" }, want: store.ErrNoRequest},
		"no id":                           {ask: func(q *ask) { q.a.RequestID = "" }, want: store.ErrNoRequest},
		"stopped":                         {prep: func(t *testing.T, r *rig, _ string) { r.stop(t) }, want: errStopped},
		"void":                            {prep: func(t *testing.T, r *rig, id string) { r.st.ClearApproval(id) }, want: errVoid},
		"ended":                           {ask: func(q *ask) { q.now = ninety(testNow) }, want: permission.ErrEnded},
		"ended, and noted":                {prep: func(t *testing.T, r *rig, _ string) { r.at(ninety(testNow)); r.tick(t) }, want: permission.ErrEnded},
		"not yet":                         {ask: func(q *ask) { q.now = testNow.Add(-time.Hour) }, want: permission.ErrNotYet},
		"a trial under an approval":       {ask: func(q *ask) { q.a.Trial = true }, want: permission.ErrNotApproved},
		"other needs":                     {ask: func(q *ask) { q.a.NeedsHash = "other" }, want: permission.ErrOtherPower},
		"no needs":                        {ask: func(q *ask) { q.a.NeedsHash = "" }, want: permission.ErrOtherPower},
		"a connection it does not name":   {ask: func(q *ask) { q.t.Connection = "dev" }, want: permission.ErrOtherPower},
		"another identity":                {ask: func(q *ask) { q.t.Identity = otherRole }, want: permission.ErrOtherPower},
		"another account":                 {ask: func(q *ask) { q.t.Account = "111122223333" }, want: permission.ErrOtherPower},
		"one more action":                 {ask: func(q *ask) { q.t.Actions = append(q.t.Actions, "ce:GetDimensionValues") }, want: permission.ErrOtherPower},
		"not narrowed, approved per task": {ask: func(q *ask) { q.t.NarrowedBy = permission.NotNarrowed }, want: permission.ErrOtherPower},
		"per task, approved not narrowed": {sso: true, ask: func(q *ask) { q.t.NarrowedBy = permission.PerTask }, want: permission.ErrOtherPower},
		"a store error":                   {prep: func(t *testing.T, r *rig, _ string) { r.st.Close() }, want: errAny},
		"a damaged record": {prep: func(t *testing.T, r *rig, _ string) {
			r.exec(t, `UPDATE permission_requests SET power = '{'`)
		}, want: errAny},
		"the app is off": {prep: func(t *testing.T, r *rig, _ string) { r.exec(t, `UPDATE instances SET enabled = 0`) }, want: permission.ErrNotApproved},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, fixtureCatalog(t, nil))
			if tc.sso {
				r.setConns(sso)
			}
			in, _ := r.into(t, permission.Approved)
			q := r.latest(t, in.ID)
			a := ask{broker.StepApproval{RequestID: q.ID, NeedsHash: in.NeedsHash}, firstTarget(q), testNow}
			a.t.Actions = slices.Clone(a.t.Actions)
			if tc.prep != nil {
				tc.prep(t, r, in.ID)
			}
			if tc.ask != nil {
				tc.ask(&a)
			}
			err := r.svc.Approvals().Check(a.a, a.t, a.now)
			switch {
			case tc.want == nil && err != nil:
				t.Errorf("refused: %v", err)
			case tc.want == errAny && err == nil:
				t.Error("allowed")
			case tc.want != nil && tc.want != errAny && !errors.Is(err, tc.want):
				t.Errorf("%v, want %v", err, tc.want)
			}
			said := slices.ContainsFunc([]error{permission.ErrEnded, permission.ErrNotYet, permission.ErrNotApproved, permission.ErrTrialOnly,
				permission.ErrOtherPower}, func(e error) bool { return errors.Is(err, e) })
			if said != (tc.want != nil && tc.want != errAny) {
				t.Errorf("a permission error: %v; %v", said, err)
			}
			var ref *Refusal
			if tc.want != nil && (!errors.As(err, &ref) || ref.Words == "") {
				t.Errorf("no words for the person: %v", err)
			}
		})
	}
	// A trial record allows a trial and nothing else.
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Trial)
	q := r.latest(t, in.ID)
	c := r.svc.Approvals()
	if err := c.Check(broker.StepApproval{RequestID: q.ID, NeedsHash: in.NeedsHash, Trial: true}, firstTarget(q), testNow); err != nil {
		t.Errorf("a trial: %v", err)
	}
	if err := c.Check(broker.StepApproval{RequestID: q.ID, NeedsHash: in.NeedsHash}, firstTarget(q), testNow); !errors.Is(err, permission.ErrTrialOnly) {
		t.Errorf("a run in trial: %v", err)
	}
}

var errAny = errors.New("any error")

// A credential is asked for at any time, also while a press reads the project:
// the answer comes from the store alone.
func TestApprovalsDoNotWaitForAPress(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	q, c := r.latest(t, in.ID), r.svc.Approvals()
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	r.pmu.Lock() // a read of the project would wait here
	defer r.pmu.Unlock()
	done := make(chan error, 1)
	go func() {
		_, err := c.Narrowing(q.ID, "prod")
		done <- errors.Join(err, c.Check(broker.StepApproval{RequestID: q.ID, NeedsHash: in.NeedsHash}, firstTarget(q), testNow))
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("it waited for the press")
	}
}

// Before a step of a run starts: the record the run was claimed under must still
// allow it, and what the app signs in with must be what that record says.
func TestBeforeStep(t *testing.T) {
	const paused, unpaid = PausedNeedReconfirm, "a paid step was not counted"
	// What the runner does to its own app, whose other steps go on.
	waits := func(r *rig, in store.Instance) { r.st.SetPaused(in.ID, paused, unpaid) }
	for name, tc := range map[string]struct {
		trial  bool
		change func(t *testing.T, r *rig, in store.Instance)
		ask    func(*broker.StepApproval)
		words  string // "": the step may start
		paused string
		state  permission.State // "": as it was
	}{
		"allowed":    {},
		"in a trial": {trial: true},
		"paused for its budget by this run": {change: func(t *testing.T, r *rig, in store.Instance) {
			r.st.SetPaused(in.ID, PausedBudgetCeiling, "x")
		}, paused: PausedBudgetCeiling},
		"stopped": {change: func(t *testing.T, r *rig, _ store.Instance) { r.stop(t) }, words: ReasonStopped, state: permission.Stopped},
		"ended": {change: func(t *testing.T, r *rig, _ store.Instance) { r.at(ninety(testNow)) },
			words: EndedWords(ninety(testNow))},
		"ended, and noted": {change: func(t *testing.T, r *rig, _ store.Instance) { r.at(ninety(testNow)); r.tick(t) },
			words: EndedWords(ninety(testNow)), state: permission.Ended},
		"the clock went back": {change: func(t *testing.T, r *rig, _ store.Instance) { r.at(testNow.Add(-time.Hour)) }, words: ReasonNotYet},
		"replaced by a new one": {change: func(t *testing.T, r *rig, in store.Instance) {
			r.at(ninety(testNow).Add(-time.Hour))
			if err := r.svc.Renew("proj", "fixture", r.card(t, in.ID), permission.Term90Days, "web"); err != nil {
				t.Fatal(err)
			}
		}, words: ReasonReplaced, state: permission.Approved},
		"unknown":             {ask: func(a *broker.StepApproval) { a.RequestID = "none" }, words: ReasonWaitingApproval},
		"started under other": {ask: func(a *broker.StepApproval) { a.NeedsHash = "other" }, words: ReasonOtherPower},
		"another role": {change: func(t *testing.T, r *rig, _ store.Instance) { r.signsAs(otherRole) },
			words: ReasonSigningChanged, paused: paused, state: permission.Void},
		"another role in a trial": {trial: true, change: func(t *testing.T, r *rig, _ store.Instance) { r.signsAs(otherRole) },
			words: ReasonSigningChanged, paused: paused, state: permission.Void},
		"another role, seen a minute ago": {change: func(t *testing.T, r *rig, _ store.Instance) { r.signsAs(otherRole); r.tick(t) },
			words: ReasonSigningChanged, paused: paused, state: permission.Void},
		"another role, and no audit log": {change: func(t *testing.T, r *rig, _ store.Instance) { r.signsAs(otherRole); r.au.failOn = "*" },
			words: ReasonSigningChanged, paused: paused, state: permission.Void},
		// The app waits for a confirm already, for something else.
		"waiting, and allowed": {change: func(t *testing.T, r *rig, in store.Instance) { waits(r, in) }, paused: paused},
		"another role while it waits": {change: func(t *testing.T, r *rig, in store.Instance) { waits(r, in); r.signsAs(otherRole) },
			words: ReasonSigningChanged, paused: paused, state: permission.Void},
		"another role while it waits, seen a minute ago": {change: func(t *testing.T, r *rig, in store.Instance) {
			waits(r, in)
			r.signsAs(otherRole)
			r.tick(t)
			if q := r.latest(t, in.ID); q.State != permission.Void {
				t.Errorf("after the tick: record %q, want void", q.State)
			}
		}, words: ReasonSigningChanged, paused: paused, state: permission.Void},
		"another role for a moment while it waits": {change: func(t *testing.T, r *rig, in store.Instance) {
			own := r.proj.AWSConnections[0].Identity
			waits(r, in)
			r.signsAs(otherRole)
			r.tick(t)
			r.signsAs(own)
		}, words: unpaid, paused: paused, state: permission.Void},
		"stopped while it waits": {change: func(t *testing.T, r *rig, in store.Instance) { waits(r, in); r.stop(t) },
			words: ReasonStopped, paused: paused, state: permission.Stopped},
		"ended while it waits": {change: func(t *testing.T, r *rig, in store.Instance) { waits(r, in); r.at(ninety(testNow)) },
			words: EndedWords(ninety(testNow)), paused: paused},
		"ended while it waits, and then another role": {change: func(t *testing.T, r *rig, in store.Instance) {
			waits(r, in)
			r.at(ninety(testNow))
			r.tick(t)
			r.signsAs(otherRole)
		}, words: EndedWords(ninety(testNow)), paused: paused, state: permission.Ended},
		"ended while the project was read": {change: func(t *testing.T, r *rig, _ store.Instance) {
			project := r.svc.cfg.Project
			r.svc.cfg.Project = func(name string) (needs.Project, error) { defer r.at(ninety(testNow)); return project(name) }
		}, words: EndedWords(ninety(testNow))},
		"ended before the clock went back": {change: func(t *testing.T, r *rig, _ store.Instance) {
			r.at(ninety(testNow))
			r.tick(t)
			r.at(testNow)
		}, words: EndedWords(time.Time{}), state: permission.Ended},
		"another account": {change: func(t *testing.T, r *rig, _ store.Instance) {
			r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"})
		}, words: ReasonProjectChanged, paused: paused, state: permission.Void},
		// Nothing is taken for what cannot be read, and nothing starts on it.
		"an identity that cannot be read": {change: func(t *testing.T, r *rig, _ store.Instance) {
			r.svc.cfg.Signer = signerFunc(func(string, string, string, []string, *permission.Target) (permission.Target, error) {
				return permission.Target{}, errAny
			})
		}, words: ReasonSigningUnknown},
		"a store error": {change: func(t *testing.T, r *rig, _ store.Instance) {
			r.exec(t, `UPDATE permission_requests SET power = '{'`)
		}, words: ReasonUnread},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, fixtureCatalog(t, nil))
			state := permission.Approved
			if tc.trial {
				state = permission.Trial
			}
			in, _ := r.into(t, state)
			q := r.latest(t, in.ID)
			a := broker.StepApproval{RequestID: q.ID, NeedsHash: in.NeedsHash, Trial: tc.trial}
			if tc.change != nil {
				tc.change(t, r, in)
			}
			if tc.ask != nil {
				tc.ask(&a)
			}
			for range 2 { // the next step of the run is told the same
				err := r.svc.BeforeStep(a)
				var ref *Refusal
				if tc.words == "" && err != nil || tc.words != "" && (!errors.As(err, &ref) || ref.Words != tc.words) {
					t.Fatalf("BeforeStep = %v; want %q", err, tc.words)
				}
			}
			if got := r.get(t, in.ID); got.Paused != tc.paused || tc.state == permission.Void && got.ApprovedHash != "" {
				t.Errorf("paused %q, approved %q; want paused %q", got.Paused, got.ApprovedHash, tc.paused)
			}
			if tc.state != "" {
				state = tc.state
			}
			if list, _ := r.st.ListRequests(in.ID, 0); list[0].State != state { // its error is the damaged record
				t.Errorf("record %q, want %q", list[0].State, state)
			}
		})
	}
}

// The project is read once for a look at it, the account and the identity
// included: they are of the same moment, and a slow disk is waited for once.
func TestBeforeStepReadsTheProjectOnce(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	reads, project := 0, r.svc.cfg.Project
	r.svc.cfg.Project = func(name string) (needs.Project, error) { reads++; return project(name) }
	r.svc.cfg.Signer = ProjectSigner(r.svc.cfg.Project)
	if err := r.svc.BeforeStep(broker.StepApproval{RequestID: r.latest(t, in.ID).ID, NeedsHash: in.NeedsHash}); err != nil || reads != 1 {
		t.Fatalf("BeforeStep = %v, %d reads; want one", err, reads)
	}
}

func TestRefusalWords(t *testing.T) {
	end := time.Date(2027, 3, 24, 9, 0, 0, 0, time.Local)
	for _, c := range []struct {
		err  error
		want string
	}{
		{permission.ErrEnded, "The approval ended on 24 Mar 2027: renew it to let the app run again"},
		{permission.ErrNotYet, ReasonNotYet},
		{errStopped, ReasonStopped},
		{errVoid, ReasonOtherPower},
		{fmt.Errorf("%w: x", permission.ErrOtherPower), ReasonOtherPower},
		{permission.ErrTrialOnly, ReasonWaitingApproval},
		{store.ErrNoRequest, ReasonWaitingApproval},
		{errAny, ReasonUnread},
	} {
		var ref *Refusal
		if err := Refused(c.err, end); !errors.As(err, &ref) || ref.Words != c.want || !errors.Is(err, c.err) {
			t.Errorf("%v: %v; want %q", c.err, err, c.want)
		}
	}
	if Refused(nil, end) != nil {
		t.Error("nil became a refusal")
	}
}

func TestApprovalsNarrowing(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindSSODirect, AccountID: "123456789012", Region: "us-east-1"})
	in, run := r.into(t, permission.Approved)
	q, c := r.latest(t, in.ID), r.svc.Approvals()
	narrowing := func(want permission.Narrowing) {
		t.Helper()
		if n, err := c.Narrowing(q.ID, "prod"); err != nil || n != want {
			t.Errorf("Narrowing = %q, %v; want %q", n, err, want)
		}
	}
	narrowing(permission.NotNarrowed)
	for _, bad := range [][2]string{{"none", "prod"}, {q.ID, "dev"}} {
		if n, err := c.Narrowing(bad[0], bad[1]); err == nil || n != "" {
			t.Errorf("Narrowing(%v) = %q, %v", bad, n, err)
		}
		if err := c.Narrowed(bad[0], bad[1]); err == nil {
			t.Errorf("Narrowed(%v) worked", bad)
		}
	}
	if err := c.Narrowed(q.ID, "prod"); err != nil {
		t.Fatal(err)
	}
	narrowing(permission.PerTask)
	// The same record goes on, and what the app signs in with now agrees with it.
	if got := r.want(t, in.ID, is{state: permission.Approved, start: testNow, end: ninety(testNow), trialRun: run, approved: true, open: true}); got.ID != q.ID {
		t.Error("another record")
	}
	r.tick(t)
	// It is kept by a renewal, and lost with another permission set.
	r.at(ninety(testNow))
	if err := r.svc.Renew("proj", "fixture", r.card(t, in.ID), permission.Term90Days, "web"); err != nil {
		t.Fatal(err)
	}
	if tg := r.latest(t, in.ID).Power.Targets[0]; tg.NarrowedBy != permission.PerTask {
		t.Errorf("after a renewal: %+v", tg)
	}
	r.stop(t)
	if _, err := c.Narrowing(r.latest(t, in.ID).ID, "prod"); err == nil {
		t.Error("the narrowing of a stopped record")
	}
}

// ---- many apps, and two callers at once ----

func TestTickEndsTheOthersBesideADamagedRecord(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	other := r.enable(t, "other")
	r.approve(t, other)
	r.exec(t, `UPDATE permission_requests SET power = '{' WHERE instance_id = ?`, in.ID)
	r.at(ninety(testNow))
	if err := r.svc.Tick(r.clock()); err == nil {
		t.Error("the damaged record was not reported")
	}
	if q := r.latest(t, other.ID); q.State != permission.Ended {
		t.Errorf("the other record is %q", q.State)
	}
	if ok, _ := r.gate()(r.get(t, in.ID)); ok {
		t.Error("the damaged one is open")
	}
}

// An app that waits for a confirm stays as it is while its project, or how it
// signs in, cannot be read: nothing starts, it waits for the same thing, and its
// record stays.
// The first look that can be made judges it again.
func TestTickOnAWaitingAppThatCannotBeRead(t *testing.T) {
	const why = "a paid step was not counted"
	for name, breaks := range map[string]func(*rig){
		"the project":       func(r *rig) { r.perr = errors.New("disk") },
		"a project gone":    func(r *rig) { r.known = map[string]bool{} },
		"how it signs in":   func(r *rig) { r.svc.cfg.Signer = signerFunc(noTarget) },
		"the account of it": func(r *rig) { r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, Region: "us-east-1"}) },
	} {
		for _, state := range []permission.State{permission.Trial, permission.Approved, permission.Ended, permission.Void} {
			t.Run(name+", "+string(state), func(t *testing.T) {
				r := newRig(t, fixtureCatalog(t, nil))
				in, _ := r.into(t, state)
				if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, why); err != nil {
					t.Fatal(err)
				}
				before, record, rows := r.get(t, in.ID), r.latest(t, in.ID), r.grantCount()
				signer, conns := r.svc.cfg.Signer, r.proj.AWSConnections
				breaks(r)
				openWas, _ := r.gate()(before)
				for range 2 {
					r.tick(t)
				}
				if got := r.get(t, in.ID); got != before {
					t.Errorf("the app changed from %+v to %+v", before, got)
				}
				if got := r.records(t, in.ID); len(got) != 1 || !reflect.DeepEqual(got[0], record) {
					t.Errorf("the record %+v became %+v", record, got)
				}
				if n := r.grantCount(); n != rows {
					t.Errorf("%d new audit rows", n-rows)
				}
				// The gate judges the approval alone; the pause is what holds the app.
				if ok, _ := r.gate()(r.get(t, in.ID)); ok != openWas {
					t.Errorf("the gate is open: %v, before %v", ok, openWas)
				}
				if _, err := r.st.ClaimRun(store.Run{ID: newHex(t), InstanceID: in.ID, Trigger: "now", State: store.StateRunning, NeedsHash: in.NeedsHash}); !errors.Is(err, store.ErrNotRunnable) {
					t.Errorf("a run: %v", err)
				}
				// It can be read again, and signs in as somebody else.
				r.perr, r.known, r.svc.cfg.Signer = nil, map[string]bool{"proj": true}, signer
				r.setConns(conns...)
				r.signsAs(otherRole)
				r.tick(t)
				want := state
				if isLive(&record) {
					want = permission.Void
				}
				if got, q := r.get(t, in.ID), r.latest(t, in.ID); got.Paused != PausedNeedReconfirm || q.State != want {
					t.Errorf("read again: paused %q, record %q; want %q", got.Paused, q.State, want)
				}
			})
		}
	}
}

func noTarget(string, string, string, []string, *permission.Target) (permission.Target, error) {
	return permission.Target{}, errors.New("unreadable")
}

func TestResignChangesAllOrNothing(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	other := r.enable(t, "other")
	base := r.premade()
	r.svc.cfg.Signer = signerFunc(func(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error) {
		if project == "other" {
			return permission.Target{}, errors.New("no role")
		}
		return base.Target(project, connection, app, actions, prev)
	})
	if err := r.svc.Resign("prod", "web", "test"); err == nil || !strings.Contains(err.Error(), "other/fixture") {
		t.Fatalf("Resign = %v; want the name of the app in the way", err)
	}
	for _, id := range []string{in.ID, other.ID} {
		if len(r.records(t, id)) != 1 {
			t.Errorf("%s was re-signed", id)
		}
	}
	// A damaged or stale record is settled first, and is not in the way.
	r.svc.cfg.Signer = base
	r.exec(t, `UPDATE permission_requests SET needs_hash = 'older' WHERE instance_id = ?`, other.ID)
	if err := r.svc.Resign("prod", "web", "test"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{in.ID, other.ID} {
		if q := r.latest(t, id); q.Power.Targets[0].Identity != appRole {
			t.Errorf("%s: %+v", id, q.Power.Targets[0])
		}
	}
	if q := r.latest(t, other.ID); q.State != permission.Trial || q.NeedsHash != other.NeedsHash {
		t.Errorf("record %+v", q)
	}
}

// An approval goes to the role made for the app and back to who it signed in as
// before, and nowhere else: another identity on the way stays for the person.
func TestResignBackAndForth(t *testing.T) {
	const readOnly, admin = "AWSReservedSSO_ReadOnly", "AWSReservedSSO_Admin"
	sso := needs.AWSConn{Name: "prod", Kind: needs.KindSSODirect, AccountID: "123456789012", Region: "us-east-1", Identity: readOnly}
	resign := func(t *testing.T, r *rig, sg Signer) {
		t.Helper()
		r.svc.cfg.Signer = sg
		if err := r.svc.Resign("prod", "web", "test"); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		sso, narrowed bool
		away          string // who the connection signs in as meanwhile
		back          bool
	}{
		"a role and back":                  {back: true},
		"another role meanwhile":           {away: otherRole},
		"an SSO sign-in and back":          {sso: true, back: true},
		"a narrowed SSO sign-in and back":  {sso: true, narrowed: true, back: true},
		"another permission set meanwhile": {sso: true, narrowed: true, away: admin},
	} {
		for _, state := range []permission.State{permission.Trial, permission.Approved} {
			t.Run(name+", "+string(state), func(t *testing.T) {
				r := newRig(t, fixtureCatalog(t, nil))
				if tc.sso {
					r.setConns(sso)
				}
				in, _ := r.into(t, state)
				first := r.latest(t, in.ID)
				if tc.narrowed {
					if err := r.svc.Approvals().Narrowed(first.ID, "prod"); err != nil {
						t.Fatal(err)
					}
					first = r.latest(t, in.ID)
				}
				own := r.svc.cfg.Signer
				resign(t, r, r.premade())
				role := r.latest(t, in.ID)
				if role.State != state || role.Power.Targets[0].Identity != appRole {
					t.Fatalf("record %+v", role)
				}
				if tc.away != "" {
					r.signsAs(tc.away)
				}
				resign(t, r, own)
				q := r.latest(t, in.ID)
				if !tc.back {
					if q.ID != role.ID {
						t.Errorf("carried to %+v", q.Power.Targets[0])
					}
					if ok, _ := r.gate()(r.get(t, in.ID)); ok {
						t.Error("the gate is open")
					}
					r.tick(t)
					if q := r.latest(t, in.ID); q.State != permission.Void || r.get(t, in.ID).Paused != PausedNeedReconfirm {
						t.Errorf("record %q, paused %q; want the person asked", q.State, r.get(t, in.ID).Paused)
					}
					return
				}
				if q.ID == role.ID || q.State != state || q.Power.Digest() != first.Power.Digest() || !q.EndsAt.Equal(first.EndsAt) {
					t.Errorf("record %+v; want what was approved first", q)
				}
				if ok, why := r.gate()(r.get(t, in.ID)); ok != (state == permission.Approved) {
					t.Errorf("gate %v %q", ok, why)
				}
			})
		}
	}
}

// An approval of the role made for the app does not go back to a sign-in that
// was only tried, or tried and dropped, and never approved.
func TestResignBackOnlyToWhatWasApproved(t *testing.T) {
	for name, before := range map[string]func(t *testing.T, r *rig){
		"only ever a trial": func(t *testing.T, r *rig) { r.turnOn(t, permission.Term90Days) },
		"approved, then another role only tried": func(t *testing.T, r *rig) {
			r.into(t, permission.Approved)
			r.signsAs(otherRole)
			r.tick(t)
			r.confirm(t)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, fixtureCatalog(t, nil))
			before(t, r)
			in, err := r.st.FindInstance("proj", "fixture")
			if err != nil {
				t.Fatal(err)
			}
			own := r.svc.cfg.Signer
			r.svc.cfg.Signer = r.premade()
			if err := r.svc.Resign("prod", "web", "test"); err != nil {
				t.Fatal(err)
			}
			r.approve(t, in)
			role := r.latest(t, in.ID)
			if role.State != permission.Approved || role.Power.Targets[0].Identity != appRole {
				t.Fatalf("record %+v", role)
			}
			r.svc.cfg.Signer = own
			if err := r.svc.Resign("prod", "web", "test"); err != nil {
				t.Fatal(err)
			}
			if q := r.latest(t, in.ID); q.ID != role.ID {
				t.Errorf("carried to %+v", q.Power.Targets[0])
			}
			if ok, _ := r.gate()(r.get(t, in.ID)); ok {
				t.Error("the gate is open")
			}
			r.tick(t)
			if q := r.latest(t, in.ID); q.State != permission.Void || r.get(t, in.ID).Paused != PausedNeedReconfirm {
				t.Errorf("record %q, paused %q; want the person asked", q.State, r.get(t, in.ID).Paused)
			}
		})
	}
}

// What AWS narrowed never goes back to the whole permission set by a new way of
// signing, with this permission set or another.
func TestResignNeverWidens(t *testing.T) {
	for name, identity := range map[string]string{"another permission set": "AWSReservedSSO_Admin", "the same": "AWSReservedSSO_ReadOnly"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, fixtureCatalog(t, nil))
			r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindSSODirect, AccountID: "123456789012", Region: "us-east-1", Identity: "AWSReservedSSO_ReadOnly"})
			in, _ := r.into(t, permission.Approved)
			if err := r.svc.Approvals().Narrowed(r.latest(t, in.ID).ID, "prod"); err != nil {
				t.Fatal(err)
			}
			q := r.latest(t, in.ID)
			r.signsAs(identity)
			base := r.svc.cfg.Signer
			r.svc.cfg.Signer = signerFunc(func(project, connection, app string, actions []string, _ *permission.Target) (permission.Target, error) {
				return base.Target(project, connection, app, actions, nil) // it forgot the narrowing
			})
			if err := r.svc.Resign("prod", "web", "test"); err != nil {
				t.Fatal(err)
			}
			if got := r.latest(t, in.ID); got.ID != q.ID {
				t.Errorf("carried to %+v", got.Power.Targets[0])
			}
			if ok, _ := r.gate()(r.get(t, in.ID)); ok {
				t.Error("the gate is open")
			}
		})
	}
}

// Another account is never a new way of signing, whatever role is in it.
func TestResignLeavesAnotherAccount(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	q, base := r.latest(t, in.ID), r.premade()
	r.svc.cfg.Signer = signerFunc(func(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error) {
		t, err := base.Target(project, connection, app, actions, prev)
		t.Account = "111122223333"
		return t, err
	})
	if err := r.svc.Resign("prod", "web", "test"); err != nil {
		t.Fatal(err)
	}
	if got := r.latest(t, in.ID); got.ID != q.ID {
		t.Errorf("carried to %+v", got.Power.Targets[0])
	}
}

// A trial record for other needs than the instance's is not re-signed. Only an
// app that waits for a confirm still has one after Resign settled it.
func TestResignLeavesATrialOfOtherNeeds(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Trial)
	q := r.latest(t, in.ID)
	r.exec(t, `UPDATE instances SET needs_hash = 'newer', paused = ? WHERE id = ?`, PausedNeedReconfirm, in.ID)
	r.svc.cfg.Signer = r.premade()
	if err := r.svc.Resign("prod", "web", "test"); err != nil {
		t.Fatal(err)
	}
	if got := r.latest(t, in.ID); got.ID != q.ID {
		t.Errorf("record %+v", got)
	}
}

// ---- which trial approves ----

// A trial approves the record it ran under, not one made after it: the needs
// hash is the same for another role.
func TestAnOldTrialDoesNotApprove(t *testing.T) {
	for name, again := range map[string]func(t *testing.T, r *rig){
		"confirm after a role change": func(t *testing.T, r *rig) { r.signsAs(otherRole); r.tick(t); r.confirm(t) },
		"stop and turn on after a role change": func(t *testing.T, r *rig) {
			r.signsAs(otherRole)
			r.stop(t)
			r.turnOn(t, permission.Term90Days)
		},
	} {
		for _, state := range []permission.State{permission.Trial, permission.Approved} {
			t.Run(name+", "+string(state), func(t *testing.T) {
				r := newRig(t, fixtureCatalog(t, nil))
				in := r.turnOn(t, permission.Term90Days)
				run := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
				if state == permission.Approved {
					if err := r.svc.Approve("proj", "fixture", run.ID, in.NeedsHash, "web"); err != nil {
						t.Fatal(err)
					}
				}
				again(t, r)
				if got := r.get(t, in.ID); got.NeedsHash != in.NeedsHash {
					t.Fatal("the hash moved: this test shows nothing")
				}
				if _, err := r.svc.Approvable("proj", "fixture", run.ID); !errors.Is(err, ErrTrialOutdated) {
					t.Errorf("Approvable = %v, want ErrTrialOutdated", err)
				}
				if err := r.svc.ApproveShown("proj", "fixture", run.ID, r.card(t, in.ID), "web"); !errors.Is(err, ErrTrialOutdated) {
					t.Errorf("ApproveShown = %v, want ErrTrialOutdated", err)
				}
				r.want(t, in.ID, is{state: permission.Trial})
				// Its own trial approves it.
				run = r.trialRun(t, r.get(t, in.ID), store.StateSucceeded, "ok", nil)
				if err := r.svc.ApproveShown("proj", "fixture", run.ID, r.card(t, in.ID), "web"); err != nil {
					t.Error(err)
				}
			})
		}
	}
}

// A new way of signing keeps the trial that waits for its approval.
func TestResignKeepsTheTrialRun(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.turnOn(t, permission.Term90Days)
	run := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
	before := r.card(t, in.ID)
	r.svc.cfg.Signer = r.premade()
	if err := r.svc.Resign("prod", "web", "test"); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.ApproveShown("proj", "fixture", run.ID, before, "web"); !errors.Is(err, ErrNeedsChanged) {
		t.Errorf("what was on screen before: %v, want ErrNeedsChanged", err)
	}
	if err := r.svc.ApproveShown("proj", "fixture", run.ID, r.card(t, in.ID), "web"); err != nil {
		t.Fatal(err)
	}
	r.want(t, in.ID, is{state: permission.Approved, start: testNow, end: ninety(testNow), trialRun: run.ID, approved: true, open: true})
}

// An app that waited for its approval when CuliBox was updated need not run its
// trial again. That holds for the first record only.
func TestATrialFromBeforeTheRecords(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.turnOn(t, permission.Term90Days)
	run := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
	r.exec(t, `DELETE FROM permission_requests`)
	r.exec(t, `UPDATE runs SET request_id = ''`)
	if err := r.svc.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Approvable("proj", "fixture", run.ID); err != nil {
		t.Errorf("the trial that waited: %v", err)
	}
	// A run an older CuliBox adds beside a record is a trial of none.
	late := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
	r.exec(t, `UPDATE runs SET request_id = '' WHERE id = ?`, late.ID)
	if err := r.svc.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Approvable("proj", "fixture", late.ID); !errors.Is(err, ErrTrialOutdated) {
		t.Errorf("a trial beside a record: %v, want ErrTrialOutdated", err)
	}
}

// ---- guards ----

// The hash does not see the role, so the confirm looks at the record too.
func TestConfirmAfterARoleChange(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, ReasonProjectChanged); err != nil {
		t.Fatal(err)
	}
	r.signsAs(otherRole)
	r.confirm(t)
	r.want(t, in.ID, is{state: permission.Trial})
}

// A confirm after the end is a new trial, also before a Tick noted the end.
func TestConfirmAfterTheEnd(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, ReasonProjectChanged); err != nil {
		t.Fatal(err)
	}
	r.at(ninety(testNow))
	r.confirm(t)
	r.want(t, in.ID, is{state: permission.Trial})
}

// An approval that ended follows no update of an older CuliBox, also before a
// Tick noted the end.
func TestReconcileLeavesAnUpdateAfterTheEnd(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	q := r.latest(t, in.ID)
	r.exec(t, `UPDATE permission_requests SET needs_hash = 'older' WHERE id = ?`, q.ID)
	r.at(ninety(testNow))
	if err := r.svc.Reconcile(); err != nil {
		t.Errorf("Reconcile: %v", err)
	}
	if got := r.latest(t, in.ID); got.ID != q.ID || got.NeedsHash != "older" {
		t.Errorf("record %+v", got)
	}
}

// An approval on another trial run than the record's, which an older CuliBox
// gave, is not that record's to renew, to turn on again or to carry.
func TestAnotherTrialRunIsAnotherApproval(t *testing.T) {
	other := func(t *testing.T, r *rig, s permission.State) store.Instance {
		t.Helper()
		in, _ := r.into(t, s)
		r.approvedElsewhere(t, in.ID)
		return in
	}
	t.Run("renew", func(t *testing.T) {
		r := newRig(t, fixtureCatalog(t, nil))
		in := other(t, r, permission.Ended)
		if err := r.svc.Renew("proj", "fixture", r.card(t, in.ID), permission.Term90Days, "web"); !errors.Is(err, ErrRenewChanged) {
			t.Errorf("Renew = %v, want ErrRenewChanged", err)
		}
	})
	t.Run("turn on again", func(t *testing.T) {
		r := newRig(t, fixtureCatalog(t, nil))
		in := other(t, r, permission.Stopped)
		r.exec(t, `UPDATE instances SET enabled = 0 WHERE id = ?`, in.ID)
		r.turnOn(t, permission.Term90Days)
		r.want(t, in.ID, is{state: permission.Trial})
	})
	t.Run("app update", func(t *testing.T) {
		r := newRig(t, fixtureCatalog(t, nil))
		in := other(t, r, permission.Ended)
		r.load(t, retold(t))
		r.want(t, in.ID, is{state: permission.Trial})
	})
}

// The agent account is in the hash and in no power.
func TestRenewRefusesAChangedProject(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Ended)
	sh := r.card(t, in.ID)
	r.pmu.Lock()
	r.proj.Account = "personal"
	r.pmu.Unlock()
	if err := r.svc.Renew("proj", "fixture", sh, permission.Term90Days, "web"); !errors.Is(err, ErrRenewChanged) {
		t.Errorf("Renew = %v, want ErrRenewChanged", err)
	}
}

// A signer that answers another account than the one on screen gives no power.
func TestPowerOfAnotherAccountIsNotKnown(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	base := r.svc.cfg.Signer
	r.svc.cfg.Signer = signerFunc(func(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error) {
		t, err := base.Target(project, connection, app, actions, prev)
		t.Account = "111122223333"
		return t, err
	})
	if _, _, err := r.svc.PreviewPower("proj", "fixture", nil, nil); !errors.Is(err, ErrPowerUnknown) {
		t.Errorf("PreviewPower = %v, want ErrPowerUnknown", err)
	}
}

// A run that starts while Renew works keeps its record.
func TestRenewAgainstAStartingRun(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	q := r.latest(t, in.ID)
	r.at(ninety(testNow).Add(-24 * time.Hour))
	sh, base, asked := r.card(t, in.ID), r.svc.cfg.Signer, 0
	r.svc.cfg.Signer = signerFunc(func(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error) {
		if asked++; asked == 1 { // Renew has looked for runs already
			if _, err := r.st.ClaimRun(store.Run{ID: newHex(t), InstanceID: in.ID, Trigger: "now", State: store.StateRunning,
				AppVersion: in.Version, NeedsHash: in.NeedsHash}); err != nil {
				t.Error(err)
			}
		}
		return base.Target(project, connection, app, actions, prev)
	})
	if err := r.svc.Renew("proj", "fixture", sh, permission.Term90Days, "web"); !errors.Is(err, ErrRunning) {
		t.Errorf("Renew = %v, want ErrRunning", err)
	}
	if got := r.latest(t, in.ID); got.ID != q.ID || got.State != permission.Approved {
		t.Errorf("record %+v", got)
	}
}

// The same trial approved again in an older CuliBox, over a record that is void:
// the app is in trial again, not stuck.
func TestReconcileAVoidRecordApprovedAgain(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, run := r.into(t, permission.Approved)
	if err := r.st.ClearApproval(in.ID); err != nil {
		t.Fatal(err)
	}
	r.exec(t, `UPDATE instances SET approved_hash = needs_hash, approved_trial_run = ? WHERE id = ?`, run, in.ID)
	for range 2 {
		if err := r.svc.Reconcile(); err != nil {
			t.Fatal(err)
		}
		r.want(t, in.ID, is{state: permission.Trial})
		if n := len(r.records(t, in.ID)); n != 2 {
			t.Errorf("%d records, want 2", n)
		}
	}
}

// A run whose approval was replaced is told so, and no end to come is said to
// have been.
func TestAReplacedApprovalSaysSo(t *testing.T) {
	words := func(t *testing.T, r *rig, q permission.Request, want string) {
		t.Helper()
		c := r.svc.Approvals()
		_, nerr := c.Narrowing(q.ID, "prod")
		for _, err := range []error{nerr, c.Check(broker.StepApproval{RequestID: q.ID, NeedsHash: q.NeedsHash}, firstTarget(q), r.clock())} {
			var ref *Refusal
			if !errors.As(err, &ref) || ref.Words != want {
				t.Errorf("%v; want %q", err, want)
			}
		}
	}
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	q := r.latest(t, in.ID)
	r.at(ninety(testNow).Add(-24 * time.Hour))
	if err := r.svc.Renew("proj", "fixture", r.card(t, in.ID), permission.Term90Days, "web"); err != nil {
		t.Fatal(err)
	}
	words(t, r, q, ReasonReplaced)
	q = r.latest(t, in.ID)
	own := r.svc.cfg.Signer
	r.svc.cfg.Signer = r.premade()
	if err := r.svc.Resign("prod", "web", "test"); err != nil {
		t.Fatal(err)
	}
	words(t, r, q, ReasonReplaced)
	// Nothing took its place: its own words.
	q = r.latest(t, in.ID)
	r.stop(t)
	words(t, r, q, ReasonStopped)
	r.svc.cfg.Signer = own
	r.turnOn(t, permission.Term90Days)
	r.want(t, in.ID, is{state: permission.Trial}) // no next run on it yet
	words(t, r, q, ReasonStopped)

	// Ended, and then the clock went back.
	r = newRig(t, fixtureCatalog(t, nil))
	in, _ = r.into(t, permission.Ended)
	r.at(testNow.Add(24 * time.Hour))
	want := EndedWords(time.Time{})
	words(t, r, r.latest(t, in.ID), want)
	if ok, why := r.gate()(r.get(t, in.ID)); ok || why != want {
		t.Errorf("gate %v %q, want %q", ok, why, want)
	}
}

// Another role of the connection is no new way of signing: nobody was asked.
func TestResignDoesNotAbsorbARoleChange(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	r.signsAs(otherRole)
	if err := r.svc.Resign("prod", "web", "test"); err != nil {
		t.Fatal(err)
	}
	if q := r.latest(t, in.ID); q.State != permission.Approved || q.Power.Targets[0].Identity == otherRole {
		t.Errorf("record %+v", q)
	}
}

func TestResignAgainstApprove(t *testing.T) {
	for i := range 20 {
		r := newRig(t, fixtureCatalog(t, nil))
		in := r.turnOn(t, permission.Term90Days)
		run := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
		var mu sync.Mutex
		signer, next := r.svc.cfg.Signer, r.premade()
		r.svc.cfg.Signer = signerFunc(func(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error) {
			mu.Lock()
			s := signer
			mu.Unlock()
			return s.Target(project, connection, app, actions, prev)
		})
		sh := r.card(t, in.ID)
		var approved error
		var wg sync.WaitGroup
		wg.Go(func() { approved = r.svc.ApproveShown("proj", "fixture", run.ID, sh, "web") })
		wg.Go(func() {
			mu.Lock()
			signer = next
			mu.Unlock()
			if err := r.svc.Resign("prod", "web", "test"); err != nil {
				t.Errorf("Resign: %v", err)
			}
		})
		wg.Wait()
		// An approval that was given is still there, under the new signing; one
		// that came too late changed nothing.
		w := is{state: permission.Trial}
		if approved == nil {
			w = is{state: permission.Approved, start: testNow, end: ninety(testNow), trialRun: run.ID, approved: true, open: true}
		}
		if q := r.want(t, in.ID, w); q.Power.Targets[0].Identity != appRole {
			t.Errorf("round %d: %+v", i, q.Power.Targets[0])
		}
	}
}

// ---- before a trial ----

func TestAChangedProjectPausesBeforeTheTrial(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(r *rig)
		reason string
		void   bool
	}{
		"another account": {func(r *rig) {
			r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "111122223333", Region: "us-east-1"})
		}, ReasonProjectChanged, true},
		"another agent account": {func(r *rig) { r.pmu.Lock(); r.proj.Account = "personal"; r.pmu.Unlock() }, ReasonProjectChanged, false},
		"another role":          {func(r *rig) { r.signsAs(otherRole) }, ReasonSigningChanged, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, fixtureCatalog(t, nil))
			in, _ := r.into(t, permission.Trial)
			if err := r.svc.BeforeTrial(in); err != nil || r.get(t, in.ID).Paused != "" {
				t.Fatalf("nothing changed: %v, paused %q", err, r.get(t, in.ID).Paused)
			}
			tc.change(r)
			if err := r.svc.BeforeTrial(in); err != nil {
				t.Fatal(err)
			}
			if got := r.get(t, in.ID); got.Paused != PausedNeedReconfirm || got.PauseReason != tc.reason {
				t.Errorf("paused %q %q", got.Paused, got.PauseReason)
			}
			if q := r.latest(t, in.ID); (q.State == permission.Void) != tc.void {
				t.Errorf("record %q", q.State)
			}
		})
	}
	// An account that cannot be read is no change.
	r := newRig(t, fixtureCatalog(t, nil))
	r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindSSODirect, AccountID: "123456789012", Region: "us-east-1"})
	in, _ := r.into(t, permission.Trial)
	r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindSSODirect, AccountUnknown: true, Region: "us-east-1"})
	if err := r.svc.BeforeTrial(in); err != nil || r.get(t, in.ID).Paused != "" {
		t.Errorf("unread account: %v, paused %q", err, r.get(t, in.ID).Paused)
	}
}

// ---- a connection AWS limited, and does not limit any more ----

const ssoIdentity = "AWSReservedSSO_ReadOnly"

// ssoApp is the app on an sso_direct connection, in state s, whose record says
// that AWS limits it.
func ssoApp(t *testing.T, s permission.State) (*rig, store.Instance, permission.Request) {
	t.Helper()
	r := newRig(t, fixtureCatalog(t, nil))
	r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindSSODirect, AccountID: "123456789012", Identity: ssoIdentity, Region: "us-east-1"})
	start := s
	if s != permission.Trial {
		start = permission.Approved
	}
	in, _ := r.into(t, start)
	if err := r.svc.Approvals().Narrowed(r.latest(t, in.ID).ID, "prod"); err != nil {
		t.Fatal(err)
	}
	switch s {
	case permission.Ended:
		r.at(ninety(testNow))
		r.tick(t)
	case permission.Stopped:
		r.stop(t)
		r.exec(t, `UPDATE instances SET enabled = 1 WHERE id = ?`, in.ID)
	}
	q := r.latest(t, in.ID)
	if q.State != s || firstTarget(q).NarrowedBy != permission.PerTask {
		t.Fatalf("record %+v", q)
	}
	return r, r.get(t, in.ID), q
}

// lastRun is a run of the app's newest record that ended, with marks on its first
// step.
func (r *rig) lastRun(t *testing.T, in store.Instance, reason string, n store.NoLimit) store.Run {
	t.Helper()
	in, q := r.get(t, in.ID), r.latest(t, in.ID)
	run := store.Run{ID: newHex(t), InstanceID: in.ID, Trigger: "now", State: store.StateFailed, Class: "need_unmet", Reason: "step collect: " + reason,
		AppVersion: in.Version, NeedsHash: in.NeedsHash, RequestID: q.ID, CreatedAt: r.clock()}
	if q.State == permission.Trial {
		run.Trigger = store.TriggerTrial
	}
	if err := r.st.InsertRun(run); err != nil {
		t.Fatal(err)
	}
	if err := r.st.InsertStep(store.Step{RunID: run.ID, Step: "collect", Attempt: 1, State: store.StateFailed, Class: "need_unmet", Reason: reason, NoLimit: n}); err != nil {
		t.Fatal(err)
	}
	return run
}

var lostProd = store.NoLimit{Connection: "prod", Code: "AccessDenied", Lost: true}

func (r *rig) lostLimit(t *testing.T, in store.Instance) (LostLimit, bool) {
	t.Helper()
	l, ok, err := r.svc.LostLimit(in, r.svc.Live(in))
	if err != nil {
		t.Fatal(err)
	}
	return l, ok
}

// offer is what the card has on screen beside "allow it without the limit",
// after a run that did not get it.
func (r *rig) offer(t *testing.T, in store.Instance) (requestID string, s Shown) {
	t.Helper()
	r.lastRun(t, in, "words", lostProd)
	l, ok := r.lostLimit(t, in)
	if !ok || !l.Offered || l.Connection != "prod" || l.RequestID != r.latest(t, in.ID).ID ||
		firstTarget(permission.Request{Power: l.Power}).NarrowedBy != permission.NotNarrowed {
		t.Fatalf("LostLimit = %+v, %v", l, ok)
	}
	return l.RequestID, Shown{NeedsHash: in.NeedsHash, PowerDigest: l.Power.Digest()}
}

// without is the digest of q without its limit, whatever is offered.
func without(q permission.Request) string {
	pw := q.Power
	pw.Targets = slices.Clone(pw.Targets)
	pw.Targets[0].NarrowedBy = permission.NotNarrowed
	return pw.Digest()
}

func (r *rig) lastRow(t *testing.T) string {
	t.Helper()
	r.au.mu.Lock()
	defer r.au.mu.Unlock()
	e := r.au.events[len(r.au.events)-1]
	return e.Action + " " + e.Detail
}

func TestAcceptNotNarrowed(t *testing.T) {
	r, in, old := ssoApp(t, permission.Approved)
	r.at(testNow.Add(24 * time.Hour))
	id, s := r.offer(t, in)
	rows := r.grantCount()
	if err := r.svc.AcceptNotNarrowed("proj", "fixture", id, s, "web"); err != nil {
		t.Fatal(err)
	}
	q := r.want(t, in.ID, is{state: permission.Approved, start: testNow, end: ninety(testNow), trialRun: old.TrialRun, approved: true, open: true})
	if q.ID == old.ID || firstTarget(q).NarrowedBy != permission.NotNarrowed || firstTarget(q).Identity != ssoIdentity || q.Term != old.Term ||
		!q.ApprovedAt.Equal(r.clock()) || q.ApprovedBy != "web" || q.ApprovedWhere != approvedHere {
		t.Fatalf("record %+v", q)
	}
	if was, err := r.st.GetRequest(old.ID); err != nil || was.State != permission.Ended {
		t.Fatalf("the old record: %+v, %v", was, err)
	}
	if n := r.grantCount(); n != rows+1 {
		t.Fatalf("%d audit rows, want 1", n-rows)
	}
	if row := r.lastRow(t); !strings.HasPrefix(row, ActionPermissionNotNarrowed) || !strings.Contains(row, q.ID) || !strings.Contains(row, old.ID) ||
		!strings.Contains(row, `"prod"`) {
		t.Fatalf("row %s", row)
	}
	// Nobody is asked again for it, and a run under the old record gets nothing.
	r.tick(t)
	if got := r.latest(t, in.ID); got.ID != q.ID || r.get(t, in.ID).Paused != "" {
		t.Fatalf("after a tick: %+v", got)
	}
	if _, ok := r.lostLimit(t, in); ok {
		t.Error("it is still said to be lost")
	}
	if err := r.svc.Approvals().Check(broker.StepApproval{RequestID: old.ID, NeedsHash: in.NeedsHash}, firstTarget(q), r.clock()); err == nil {
		t.Error("the old record allows a credential")
	}
	// The same press again, also when AWS limits the connection anew: it was for
	// the record on screen then.
	again := func(when string) {
		t.Helper()
		if err := r.svc.AcceptNotNarrowed("proj", "fixture", id, s, "web"); !errors.Is(err, ErrRenewChanged) {
			t.Errorf("%s: %v, want ErrRenewChanged", when, err)
		}
	}
	again("a second press")
	if err := r.svc.Approvals().Narrowed(q.ID, "prod"); err != nil {
		t.Fatal(err)
	}
	again("limited anew")
	r.lastRun(t, in, "words", lostProd)
	again("lost anew")
	if got := r.latest(t, in.ID); got.ID != q.ID || firstTarget(got).NarrowedBy != permission.PerTask {
		t.Errorf("record %+v", got)
	}
}

// In trial the press starts the trial anew without the limit: nothing is approved
// by it, and no trial from before it can be.
func TestAcceptNotNarrowedInTrial(t *testing.T) {
	r, in, old := ssoApp(t, permission.Trial)
	r.exec(t, `UPDATE permission_requests SET term = ?`, permission.TermUntilStopped)
	good := r.trialRun(t, in, store.StateSucceeded, "ok", nil)
	id, s := r.offer(t, in)
	if err := r.svc.AcceptNotNarrowed("proj", "fixture", id, s, "web"); err != nil {
		t.Fatal(err)
	}
	q := r.want(t, in.ID, is{state: permission.Trial})
	if q.ID == old.ID || q.Term != permission.TermUntilStopped || firstTarget(q).NarrowedBy != permission.NotNarrowed || q.ApprovedBy != "" || !q.ApprovedAt.IsZero() {
		t.Fatalf("record %+v", q)
	}
	if was, err := r.st.GetRequest(old.ID); err != nil || was.State != permission.Void {
		t.Fatalf("the old record: %+v, %v", was, err)
	}
	if row := r.lastRow(t); !strings.HasPrefix(row, ActionPermissionNotNarrowed) {
		t.Fatalf("row %s", row)
	}
	r.exec(t, `DELETE FROM runs WHERE id <> ?`, good.ID) // so that it is the newest, and only its record is in the way
	if err := r.svc.Approve("proj", "fixture", good.ID, in.NeedsHash, "web"); !errors.Is(err, ErrTrialOutdated) {
		t.Errorf("a trial from before the press: %v, want ErrTrialOutdated", err)
	}
	r.tick(t)
	r.want(t, in.ID, is{state: permission.Trial})
	r.approve(t, r.get(t, in.ID)) // a new trial can be
}

// Only a record in force, and only what was on screen.
func TestAcceptNotNarrowedRefusals(t *testing.T) {
	for _, s := range []permission.State{permission.Ended, permission.Stopped, permission.Void} {
		t.Run(string(s), func(t *testing.T) {
			from := s
			if s == permission.Void {
				from = permission.Trial
			}
			r, in, q := ssoApp(t, from)
			r.lastRun(t, in, "words", lostProd)
			if s == permission.Void {
				r.exec(t, `UPDATE permission_requests SET state = 'void'`)
			}
			if l, ok := r.lostLimit(t, in); ok {
				t.Errorf("it is said: %+v", l)
			}
			if err := r.svc.AcceptNotNarrowed("proj", "fixture", q.ID, Shown{in.NeedsHash, without(q)}, "web"); !errors.Is(err, permission.ErrNotApproved) {
				t.Errorf("%v, want ErrNotApproved", err)
			}
			if got := r.latest(t, in.ID); got.ID != q.ID || firstTarget(got).NarrowedBy != permission.PerTask {
				t.Errorf("record %+v", got)
			}
		})
	}
	type press struct {
		id string
		Shown
	}
	for name, tc := range map[string]struct {
		change func(t *testing.T, r *rig, in store.Instance, p *press)
		want   error
	}{
		"off":                  {func(t *testing.T, r *rig, _ store.Instance, _ *press) { r.stop(t) }, ErrNoInstance},
		"no digest":            {func(_ *testing.T, _ *rig, _ store.Instance, p *press) { p.PowerDigest = "" }, ErrRenewChanged},
		"no record named":      {func(_ *testing.T, _ *rig, _ store.Instance, p *press) { p.id = "" }, ErrRenewChanged},
		"another record named": {func(t *testing.T, _ *rig, _ store.Instance, p *press) { p.id = newHex(t) }, ErrRenewChanged},
		"other needs":          {func(_ *testing.T, _ *rig, _ store.Instance, p *press) { p.NeedsHash = "other" }, ErrRenewChanged},
		"a later run got it":   {func(t *testing.T, r *rig, in store.Instance, _ *press) { r.lastRun(t, in, "words", store.NoLimit{}) }, ErrRenewChanged},
		"the digest with it": {func(t *testing.T, r *rig, in store.Instance, p *press) {
			p.PowerDigest = r.latest(t, in.ID).Power.Digest()
		}, ErrRenewChanged},
		"the runs were removed": {func(t *testing.T, r *rig, _ store.Instance, _ *press) { r.exec(t, `DELETE FROM runs`) }, ErrRenewChanged},
		"a later run had a hiccup": {func(t *testing.T, r *rig, in store.Instance, _ *press) {
			r.lastRun(t, in, "words", store.NoLimit{Connection: "prod", Code: "Timeout"})
		}, ErrRenewChanged},
		"it was another connection": {func(t *testing.T, r *rig, in store.Instance, _ *press) {
			r.lastRun(t, in, "words", store.NoLimit{Connection: "other", Code: "AccessDenied", Lost: true})
		}, ErrRenewChanged},
		"another permission set": {func(_ *testing.T, r *rig, _ store.Instance, _ *press) {
			r.signsAs("AWSReservedSSO_Admin")
		}, ErrRenewChanged},
		"waits for a confirm": {func(t *testing.T, r *rig, in store.Instance, _ *press) {
			r.exec(t, `UPDATE instances SET paused = ? WHERE id = ?`, PausedNeedReconfirm, in.ID)
		}, ErrApproveReconfirm},
		"a budget pause": {func(t *testing.T, r *rig, in store.Instance, _ *press) {
			r.st.SetPaused(in.ID, PausedBudgetCeiling, "x")
		}, ErrPaused},
		"a run is going": {func(t *testing.T, r *rig, in store.Instance, _ *press) { r.startRun(t, in) }, ErrRunning},
		"no audit log":   {func(_ *testing.T, r *rig, _ store.Instance, _ *press) { r.au.failOn = "*" }, errAny},
	} {
		for _, state := range []permission.State{permission.Approved, permission.Trial} {
			t.Run(name+", "+string(state), func(t *testing.T) {
				r, in, q := ssoApp(t, state)
				id, s := r.offer(t, in)
				p := press{id, s}
				tc.change(t, r, in, &p)
				if l, ok := r.lostLimit(t, r.get(t, in.ID)); ok && l.Offered && p == (press{id, s}) && name != "no audit log" {
					t.Error("it is offered still")
				}
				err := r.svc.AcceptNotNarrowed("proj", "fixture", p.id, p.Shown, "web")
				if err == nil || tc.want != errAny && !errors.Is(err, tc.want) {
					t.Errorf("%v, want %v", err, tc.want)
				}
				if got := r.latest(t, in.ID); got.ID != q.ID || firstTarget(got).NarrowedBy != permission.PerTask {
					t.Errorf("record %+v", got)
				}
			})
		}
	}
	for name, at := range map[string]time.Time{"past the end, not noted yet": ninety(testNow), "the clock went back": testNow.Add(-time.Hour)} {
		t.Run(name, func(t *testing.T) {
			r, in, q := ssoApp(t, permission.Approved)
			id, s := r.offer(t, in)
			r.at(at)
			if l, ok := r.lostLimit(t, in); ok && l.Offered {
				t.Error("it is offered")
			}
			if err := r.svc.AcceptNotNarrowed("proj", "fixture", id, s, "web"); !errors.Is(err, permission.ErrNotApproved) {
				t.Errorf("%v, want ErrNotApproved", err)
			}
			if got := r.latest(t, in.ID); got.ID != q.ID {
				t.Errorf("record %+v", got)
			}
		})
	}
	// A card that was read after the permission set changed shows the new one: the
	// press gives up the limit, it does not also take that change in.
	t.Run("another permission set, shown", func(t *testing.T) {
		r, in, q := ssoApp(t, permission.Approved)
		r.lastRun(t, in, "words", lostProd)
		base := r.svc.cfg.Signer
		r.svc.cfg.Signer = signerFunc(func(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error) {
			tg, err := base.Target(project, connection, app, actions, prev)
			tg.Identity = "AWSReservedSSO_Admin"
			return tg, err
		})
		if l, ok := r.lostLimit(t, in); !ok || l.Offered {
			t.Errorf("LostLimit = %+v, %v; want it said and not offered", l, ok)
		}
		pw := q.Power
		pw.Targets = slices.Clone(pw.Targets)
		pw.Targets[0].Identity, pw.Targets[0].NarrowedBy = "AWSReservedSSO_Admin", permission.NotNarrowed
		if err := r.svc.AcceptNotNarrowed("proj", "fixture", q.ID, Shown{in.NeedsHash, pw.Digest()}, "web"); !errors.Is(err, ErrRenewChanged) {
			t.Errorf("%v, want ErrRenewChanged", err)
		}
		if got := r.latest(t, in.ID); got.ID != q.ID {
			t.Errorf("record %+v", got)
		}
	})
	// A connection whose role narrows by itself has no such choice.
	r := newRig(t, fixtureCatalog(t, nil))
	in, _ := r.into(t, permission.Approved)
	r.lastRun(t, in, "words", lostProd)
	if l, ok := r.lostLimit(t, in); ok && l.Offered {
		t.Error("a role that is assumed is offered without its limit")
	}
	q := r.latest(t, in.ID)
	if err := r.svc.AcceptNotNarrowed("proj", "fixture", q.ID, Shown{in.NeedsHash, without(q)}, "web"); !errors.Is(err, ErrRenewChanged) {
		t.Errorf("a role that is assumed: %v", err)
	}
}

// A run that starts while the press reads the project would lose its record.
func TestAcceptNotNarrowedWaitsForARunThatStarts(t *testing.T) {
	for _, state := range []permission.State{permission.Approved, permission.Trial} {
		r, in, q := ssoApp(t, state)
		id, s := r.offer(t, in)
		base, started := r.svc.cfg.Signer, false
		r.svc.cfg.Signer = signerFunc(func(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error) {
			if !started {
				started = true
				r.startRun(t, in)
			}
			return base.Target(project, connection, app, actions, prev)
		})
		if err := r.svc.AcceptNotNarrowed("proj", "fixture", id, s, "web"); !errors.Is(err, ErrRunning) || !started {
			t.Errorf("%s: %v, want ErrRunning", state, err)
		}
		if got := r.latest(t, in.ID); got.ID != q.ID || got.State != state {
			t.Errorf("record %+v", got)
		}
	}
}

// startRun claims a run that goes on, as the runner does.
func (r *rig) startRun(t *testing.T, in store.Instance) {
	t.Helper()
	run := store.Run{ID: newHex(t), InstanceID: in.ID, Trigger: "now", State: store.StateRunning, AppVersion: in.Version, NeedsHash: in.NeedsHash}
	if r.latest(t, in.ID).State == permission.Trial {
		run.Trigger = store.TriggerTrial
	}
	if err := r.st.InsertRun(run); err != nil {
		t.Fatal(err)
	}
}

// The words of a reason are read by nobody: an app can put any text in one, and
// must not be able to say that AWS does not limit it any more.
func TestReasonSaysNothingAboutTheLimit(t *testing.T) {
	r, in, q := ssoApp(t, permission.Approved)
	var ref *Refusal
	errors.As(Refused(&broker.NarrowingError{Connection: "prod", Code: "AccessDenied", Lost: true}, time.Time{}), &ref)
	for name, reason := range map[string]string{
		"an answer with a wrong name": "the answer did not match: additional properties '" + ref.Words + "' not allowed",
		"the end of its errors":       "the step exited with code 1: " + ref.Words,
		"the words alone":             ref.Words,
	} {
		r.lastRun(t, in, reason, store.NoLimit{})
		if l, ok := r.lostLimit(t, in); ok {
			t.Errorf("%s: LostLimit = %+v", name, l)
		}
		if err := r.svc.AcceptNotNarrowed("proj", "fixture", q.ID, Shown{in.NeedsHash, without(q)}, "web"); !errors.Is(err, ErrRenewChanged) {
			t.Errorf("%s: %v, want ErrRenewChanged", name, err)
		}
	}
	if got := r.latest(t, in.ID); got.ID != q.ID || firstTarget(got).NarrowedBy != permission.PerTask {
		t.Errorf("record %+v", got)
	}
}

// What the card says and offers, by why AWS did not limit the connection.
func TestLostLimitByCause(t *testing.T) {
	for _, tc := range []struct {
		code  string
		lost  bool
		words string // "": the next run may work, so nothing is said
	}{
		{"AccessDenied", true, "AWS no longer lets CuliBox limit"},
		{broker.CodeScopeTooLarge, false, "This app reads too much"},
		{broker.CodePackedTooLarge, false, "This app reads too much"},
		{broker.CodeSessionTooShort, false, ""},
		{broker.CodeScopeClock, false, ""},
		{"Timeout", false, ""},
	} {
		r, in, q := ssoApp(t, permission.Approved)
		r.lastRun(t, in, "words", store.NoLimit{Connection: "prod", Code: tc.code, Lost: tc.lost})
		l, ok := r.lostLimit(t, in)
		if ok != (tc.words != "") || l.Offered != ok || !strings.HasPrefix(l.Words, tc.words) {
			t.Errorf("%s: LostLimit = %+v, %v", tc.code, l, ok)
		}
		err := r.svc.AcceptNotNarrowed("proj", "fixture", q.ID, Shown{in.NeedsHash, without(q)}, "web")
		if (err == nil) != ok {
			t.Errorf("%s: the press: %v", tc.code, err)
		}
	}
	// The app's own role signs now, in a record that took the trials over: there is
	// no limit of AWS to lose.
	tr, tin, _ := ssoApp(t, permission.Trial)
	tr.lastRun(t, tin, "words", lostProd)
	tr.svc.cfg.Signer = tr.premade()
	if err := tr.svc.Resign("prod", "web", "test"); err != nil {
		t.Fatal(err)
	}
	if marks, err := tr.st.NoLimits(tr.latest(t, tin.ID).ID); err != nil || len(marks) != 1 {
		t.Fatalf("marks %+v, %v", marks, err)
	}
	if l, ok := tr.lostLimit(t, tin); ok {
		t.Errorf("with the app's own role: %+v", l)
	}
	// Said and not offered while a pause is in the way.
	r, in, _ := ssoApp(t, permission.Approved)
	r.lastRun(t, in, "words", lostProd)
	r.st.SetPaused(in.ID, PausedBudgetCeiling, "x")
	if l, ok := r.lostLimit(t, r.get(t, in.ID)); !ok || l.Offered || l.Words == "" {
		t.Errorf("paused: %+v, %v", l, ok)
	}
}

// A record that cannot be read does not say that its credentials were limited, so
// no new one is made from it before a person looked.
func TestDamagedRecordWaitsForAConfirm(t *testing.T) {
	for _, s := range []permission.State{permission.Trial, permission.Approved, permission.Ended} {
		for name, run := range map[string]func(*rig) error{
			"at the start": func(r *rig) error { return r.svc.Reconcile() },
			"by the tick":  func(r *rig) error { r.svc.Tick(r.clock()); return nil }, // it reports the damaged one too
		} {
			t.Run(string(s)+", "+name, func(t *testing.T) {
				r, in, _ := ssoApp(t, s)
				r.exec(t, `UPDATE permission_requests SET power = '{'`)
				n := len(allRecords(r, in.ID))
				if err := run(r); err != nil {
					t.Fatal(err)
				}
				rows := r.grantCount()
				if err := run(r); err != nil {
					t.Fatal(err)
				}
				got := r.get(t, in.ID)
				if got.Paused != PausedNeedReconfirm || got.PauseReason != ReasonRecordDamaged || got.ApprovedHash != "" {
					t.Fatalf("instance %+v", got)
				}
				if list := allRecords(r, in.ID); len(list) != n || isLive(&list[0]) {
					t.Fatalf("records %+v", list)
				}
				if r.grantCount() != rows {
					t.Error("the second time wrote rows")
				}
				if ok, _ := r.gate()(got); ok {
					t.Error("the gate is open")
				}
				// The person sees that it is not limited, and confirms it.
				if _, pw, err := r.svc.PreviewPower("proj", "fixture", nil, nil); err != nil || pw.Targets[0].NarrowedBy != permission.NotNarrowed {
					t.Fatalf("the list to confirm: %+v, %v", pw, err)
				}
				r.confirm(t)
				if q := r.latest(t, in.ID); q.State != permission.Trial || r.get(t, in.ID).Paused != "" {
					t.Errorf("after the confirm: %+v", q)
				}
			})
		}
	}
}

// Nothing but that press takes the limit back: not a renewal, not off and on.
func TestRenewKeepsPerTask(t *testing.T) {
	r, in, _ := ssoApp(t, permission.Approved)
	r.at(ninety(testNow).Add(-time.Hour))
	if err := r.svc.Renew("proj", "fixture", r.card(t, in.ID), permission.Term90Days, "web"); err != nil {
		t.Fatal(err)
	}
	kept := func(when string) {
		t.Helper()
		if tg := firstTarget(r.latest(t, in.ID)); tg.NarrowedBy != permission.PerTask {
			t.Errorf("%s: %+v", when, tg)
		}
	}
	kept("renewed")
	r.stop(t)
	r.turnOn(t, permission.Term90Days)
	kept("off and on")
	if err := r.svc.Resign("prod", "web", "test"); err != nil {
		t.Fatal(err)
	}
	r.tick(t)
	kept("re-signed")
}

func TestNarrowingWords(t *testing.T) {
	for _, c := range []struct {
		err  *broker.NarrowingError
		want string
	}{
		{&broker.NarrowingError{Connection: `a "b"`, Code: "AccessDenied", Lost: true},
			`AWS no longer lets CuliBox limit the connection "a \"b\"" to this app's reads, so it got no access: allow sts:GetScopedCredentials in its permission set again`},
		{&broker.NarrowingError{Connection: "prod", Code: broker.CodeSessionTooShort},
			`The AWS sign-in of the connection "prod" ends too soon to limit it to this app's reads: sign in again, then run the app again`},
		{&broker.NarrowingError{Connection: "prod", Code: broker.CodeScopeTooLarge},
			`This app reads too much for AWS to limit the connection "prod" to it, so it got no access`},
		{&broker.NarrowingError{Connection: "prod", Code: broker.CodePackedTooLarge},
			`This app reads too much for AWS to limit the connection "prod" to it, so it got no access`},
		{&broker.NarrowingError{Connection: "prod", Code: broker.CodeScopeClock},
			`The time AWS gave for the limited access to the connection "prod" does not fit this computer's clock, so it got no access: check the date and time here, then run the app again`},
		{&broker.NarrowingError{Connection: "prod", Code: "Timeout"},
			`AWS could not limit the connection "prod" to this app's reads just now (Timeout), so it got no access: run the app again`},
	} {
		var ref *Refusal
		if err := Refused(c.err, time.Time{}); !errors.As(err, &ref) || ref.Words != c.want || !errors.Is(err, c.err) {
			t.Errorf("%+v:\n%v\nwant %q", c.err, err, c.want)
			continue
		}
	}
}

// What the dialog says about the approval is what the press does: turning on
// again and confirming both decide by the same rule as KeepsApproval.
func TestKeepsApprovalIsWhatThePressDoes(t *testing.T) {
	pause := func(t *testing.T, r *rig) {
		t.Helper()
		in, _ := r.st.FindInstance("proj", "fixture")
		if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, ReasonProjectChanged); err != nil {
			t.Fatal(err)
		}
	}
	account := needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "111122223333", Region: "us-east-1"}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, r *rig)
		want  bool
	}{
		{"never on", func(*testing.T, *rig) {}, false},
		{"off, never approved", func(t *testing.T, r *rig) { r.into(t, permission.Trial); r.stop(t) }, false},
		{"off, approved", func(t *testing.T, r *rig) { r.into(t, permission.Approved); r.stop(t) }, true},
		{"off, its approval had ended", func(t *testing.T, r *rig) { r.into(t, permission.Ended); r.stop(t) }, true},
		{"off, another role, the same needs", func(t *testing.T, r *rig) {
			r.into(t, permission.Approved)
			r.stop(t)
			r.signsAs(otherRole)
		}, false},
		{"off, another account", func(t *testing.T, r *rig) {
			r.into(t, permission.Approved)
			r.stop(t)
			r.setConns(account)
		}, false},
		{"off, the app asks for more", func(t *testing.T, r *rig) {
			r.into(t, permission.Approved)
			r.stop(t)
			r.svc.SetCatalog(growing(t))
		}, false},
		{"to confirm, the same power", func(t *testing.T, r *rig) {
			r.into(t, permission.Approved)
			pause(t, r)
			r.svc.SetCatalog(retold(t))
		}, true},
		{"to confirm, another role, the same needs", func(t *testing.T, r *rig) {
			r.into(t, permission.Approved)
			pause(t, r)
			r.signsAs(otherRole)
		}, false},
		{"to confirm, the approval ended", func(t *testing.T, r *rig) { r.into(t, permission.Ended); pause(t, r) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, fixtureCatalog(t, nil))
			tc.setup(t, r)
			rows := r.grantCount()
			got, err := r.svc.KeepsApproval("proj", "fixture", nil, nil)
			if err != nil || got != tc.want || r.grantCount() != rows {
				t.Fatalf("KeepsApproval = %v, %v (%d new rows); want %v", got, err, r.grantCount()-rows, tc.want)
			}
			if in, err := r.st.FindInstance("proj", "fixture"); err == nil && in.Enabled {
				r.confirm(t)
			} else {
				r.turnOn(t, permission.Term90Days)
			}
			in, _ := r.st.FindInstance("proj", "fixture")
			if s := r.latest(t, in.ID).State; (s == permission.Approved) != got {
				t.Fatalf("said %v, and the press left the record %q", got, s)
			}
		})
	}
}

// Renew is offered exactly when the press would be taken.
func TestRenewOfferedIsWhatRenewTakes(t *testing.T) {
	near := ninety(testNow).AddDate(0, 0, -permission.RenewDays)
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, r *rig)
		want  bool
	}{
		{"in trial", func(t *testing.T, r *rig) { r.into(t, permission.Trial) }, false},
		{"just approved", func(t *testing.T, r *rig) { r.into(t, permission.Approved) }, false},
		{"near its end", func(t *testing.T, r *rig) { r.into(t, permission.Approved); r.at(near) }, true},
		{"ended", func(t *testing.T, r *rig) { r.into(t, permission.Ended) }, true},
		{"stopped while on", func(t *testing.T, r *rig) { r.into(t, permission.Stopped) }, true},
		{"void", func(t *testing.T, r *rig) { r.into(t, permission.Void) }, false},
		{"ended and off", func(t *testing.T, r *rig) { r.into(t, permission.Ended); r.stop(t) }, false},
		{"ended and paused", func(t *testing.T, r *rig) {
			in, _ := r.into(t, permission.Ended)
			if err := r.st.SetPaused(in.ID, PausedBudgetCeiling, ""); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"ended, another role", func(t *testing.T, r *rig) { r.into(t, permission.Ended); r.signsAs(otherRole) }, false},
		{"ended, another account", func(t *testing.T, r *rig) {
			r.into(t, permission.Ended)
			r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "111122223333", Region: "us-east-1"})
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, fixtureCatalog(t, nil))
			tc.setup(t, r)
			in, err := r.st.FindInstance("proj", "fixture")
			if err != nil {
				t.Fatal(err)
			}
			if got := RenewOffered(in, r.svc.Live(in)); got != tc.want {
				t.Fatalf("RenewOffered = %v, want %v", got, tc.want)
			}
			if err := r.svc.Renew("proj", "fixture", r.card(t, in.ID), permission.Term90Days, "web"); (err == nil) != tc.want {
				t.Fatalf("Renew = %v, want taken %v", err, tc.want)
			}
		})
	}
	if RenewOffered(store.Instance{Enabled: true}, Live{}) {
		t.Error("offered with no record")
	}
}
