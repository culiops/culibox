package store

import (
	"database/sql"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/permission"
)

var writeKey = make([]byte, permission.PrintKeyBytes)

func writePrints(id, plan string) permission.Fingerprints {
	return permission.Fingerprints{
		Plan:    permission.Print(writeKey, id, permission.PrintPlan, []byte(plan)),
		Summary: permission.Print(writeKey, id, permission.PrintSummary, []byte("s")),
		Policy:  policyPrint(id, changePower()),
	}
}

func policyPrint(id string, p permission.Power) string {
	return permission.Print(writeKey, id, permission.PrintPolicy, permission.PolicyContent(p))
}

func changePower() permission.Power {
	p := testPower("example:Change")
	p.Format, p.Body = "example.write/1", []byte(`{"allow":["example:Change"]}`)
	return p
}

func writeReq(id string, in Instance) permission.Request {
	return permission.Request{ID: id, Project: in.Project, App: in.App, InstanceID: in.ID, Task: "change", Reason: "why",
		Mode: permission.SingleUse, State: permission.Waiting, NeedsHash: in.NeedsHash, Power: changePower(),
		Bound: &permission.Binding{Commit: "c1", Prints: writePrints(id, "plan")}}
}

func yes(id string, at time.Time) permission.Decision {
	return permission.Decision{RequestID: id, Approve: true, By: "you", At: at, Commit: "c1", Prints: writePrints(id, "plan")}
}

func recorded() error                       { return nil }
func recordedFor(permission.Request) error  { return nil }
func auditDown() error                      { return errAudit }
func auditDownFor(permission.Request) error { return errAudit }

var errAudit = errors.New("audit down")

// writeStore is a store with the instance i1, on, and a clock at reqT0.
func writeStore(t *testing.T) (*Store, Instance, *time.Time) {
	t.Helper()
	s, _ := openTemp(t)
	now := clockAt(s, reqT0)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	return s, in, now
}

func ask(t *testing.T, s *Store, r permission.Request) {
	t.Helper()
	if err := s.InsertWrite(writeKey, r, recorded); err != nil {
		t.Fatalf("InsertWrite(%s): %v", r.ID, err)
	}
}

func say(t *testing.T, s *Store, d permission.Decision) {
	t.Helper()
	if _, err := s.ApproveWrite(writeKey, d, "culibox", recordedFor); err != nil {
		t.Fatalf("ApproveWrite(%s): %v", d.RequestID, err)
	}
}

func TestWriteLife(t *testing.T) {
	s, in, now := writeStore(t)
	ask(t, s, writeReq("w1", in))
	r := wantState(t, s, "w1", permission.Waiting)
	if !r.CreatedAt.Equal(reqT0) || r.ApprovedBy != "" || !r.EndsAt.IsZero() || *r.Bound != *writeReq("w1", in).Bound {
		t.Fatalf("asked: %+v", r)
	}
	if _, err := s.WriteReady(writeKey, "w1"); !errors.Is(err, permission.ErrNotApproved) {
		t.Fatalf("ready while it waits: %v", err)
	}
	*now = reqT0.Add(time.Hour)
	say(t, s, yes("w1", reqT0.Add(time.Minute)))
	r = wantState(t, s, "w1", permission.Approved)
	at := reqT0.Add(time.Minute)
	if r.ApprovedBy != "you" || r.ApprovedWhere != "culibox" || r.Term != "" || !r.ApprovedAt.Equal(at) || !r.StartsAt.Equal(at) || !r.EndsAt.Equal(at.Add(24*time.Hour)) {
		t.Fatalf("approved: %+v", r)
	}
	if _, err := s.WriteReady(writeKey, "w1"); err != nil {
		t.Fatalf("ready: %v", err)
	}
	got, err := s.RedeemWrite(writeKey, "w1", writePrints("w1", "plan"), recordedFor)
	if err != nil || got.State != permission.Used || got.Power.Digest() != writeReq("w1", in).Power.Digest() {
		t.Fatalf("RedeemWrite = %+v, %v", got, err)
	}
	if r = wantState(t, s, "w1", permission.Used); !r.UsedAt.Equal(*now) {
		t.Fatalf("used at %v", r.UsedAt)
	}
	if _, err := s.RedeemWrite(writeKey, "w1", writePrints("w1", "plan"), recordedFor); !errors.Is(err, permission.ErrUsed) {
		t.Fatalf("a second time: %v", err)
	}
	if _, err := s.WriteReady(writeKey, "w1"); !errors.Is(err, permission.ErrUsed) {
		t.Fatalf("ready after it was used: %v", err)
	}
	// The app's own approval is another matter.
	wantState(t, s, "req-i1", permission.Trial)
}

func TestInsertWriteRefused(t *testing.T) {
	s, in, _ := writeStore(t)
	for what, edit := range map[string]func(*permission.Request){
		"no id":             func(r *permission.Request) { r.ID = "" },
		"reusable":          func(r *permission.Request) { r.Mode = permission.Reusable },
		"approved already":  func(r *permission.Request) { r.State = permission.Approved },
		"a term":            func(r *permission.Request) { r.Term = permission.TermUntilStopped },
		"an end":            func(r *permission.Request) { r.EndsAt = reqT0 },
		"a start":           func(r *permission.Request) { r.StartsAt = reqT0 },
		"an approver":       func(r *permission.Request) { r.ApprovedBy = "you" },
		"a place":           func(r *permission.Request) { r.ApprovedWhere = "culibox" },
		"another project":   func(r *permission.Request) { r.Project = "q" },
		"another app":       func(r *permission.Request) { r.App = "b" },
		"no format":         func(r *permission.Request) { r.Power.Format = "" },
		"an unknown target": func(r *permission.Request) { r.Power.Targets[0].Account = "" },
		"bound to nothing":  func(r *permission.Request) { r.Bound = nil },
		"no commit":         func(r *permission.Request) { r.Bound.Commit = "" },
		"no plan":           func(r *permission.Request) { r.Bound.Prints.Plan = "" },
		"a bad print":       func(r *permission.Request) { r.Bound.Prints.Policy = "xyz" },
		"text JSON changes": func(r *permission.Request) { r.Bound.Repo = "a\xff" },
		"no needs":          func(r *permission.Request) { r.NeedsHash = "" },
		"other needs":       func(r *permission.Request) { r.NeedsHash = "h0" },
		"unknown instance":  func(r *permission.Request) { r.InstanceID = "i9" },
	} {
		r := writeReq("w1", in)
		edit(&r)
		if r.Bound != nil && r.Bound.Prints.Policy != "xyz" {
			r.Bound.Prints.Policy = policyPrint(r.ID, r.Power) // so that only the edit is wrong
		}
		if err := s.InsertWrite(writeKey, r, recorded); err == nil {
			t.Errorf("%s: stored", what)
		}
	}
	confirmed(t, s, in, "")
	unknown := writeReq("w1", in)
	unknown.NeedsHash = ""
	if err := s.InsertWrite(writeKey, unknown, recorded); !errors.Is(err, ErrOtherNeeds) {
		t.Errorf("needs that are not known on either side: %v", err)
	}
	confirmed(t, s, in, "h1")
	wide := writeReq("w1", in)
	wide.Power.Body = []byte(`{"allow":["*"]}`)
	if err := s.InsertWrite(writeKey, wide, recorded); !errors.Is(err, permission.ErrOtherPlan) {
		t.Errorf("a power its print is not of: %v", err)
	}
	if err := s.InsertWrite(writeKey, writeReq("w1", in), auditDown); !errors.Is(err, errAudit) {
		t.Errorf("no audit row: %v", err)
	}
	if err := s.SetPaused("i1", "budget_ceiling", "x"); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertWrite(writeKey, writeReq("w1", in), recorded); !errors.Is(err, ErrNotRunnable) {
		t.Errorf("paused: %v", err)
	}
	if err := errors.Join(s.SetPaused("i1", "", ""), s.SetEnabled("i1", false)); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertWrite(writeKey, writeReq("w1", in), recorded); !errors.Is(err, ErrNotRunnable) {
		t.Errorf("off: %v", err)
	}
	if _, err := s.GetRequest("w1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a refused request left a record: %v", err)
	}
}

func TestApproveWriteRefused(t *testing.T) {
	s, in, now := writeStore(t)
	ask(t, s, writeReq("w1", in))
	*now = reqT0.Add(time.Hour)
	good := yes("w1", *now)
	otherPlan, otherRequest, otherCommit := good, good, good
	otherPlan.Prints = writePrints("w1", "other")
	otherRequest.Prints = writePrints("w2", "plan")
	otherCommit.Commit = "c2"
	early, late := good, good
	early.At, late.At = reqT0.Add(-time.Second), now.Add(time.Second)
	for what, d := range map[string]permission.Decision{"another plan": otherPlan, "the prints of another request": otherRequest,
		"another commit": otherCommit, "before the request": early, "in the future": late} {
		if _, err := s.ApproveWrite(writeKey, d, "culibox", recordedFor); err == nil {
			t.Errorf("%s: accepted", what)
		}
	}
	if _, err := s.ApproveWrite(writeKey, good, "", recordedFor); err == nil {
		t.Error("made nowhere: accepted")
	}
	if _, err := s.ApproveWrite(writeKey, good, "culibox", auditDownFor); !errors.Is(err, errAudit) {
		t.Errorf("no audit row: %v", err)
	}
	own := good
	own.RequestID = "req-i1"
	if _, err := s.ApproveWrite(writeKey, own, "culibox", recordedFor); !errors.Is(err, ErrNotFound) {
		t.Errorf("the app's own approval: %v", err)
	}
	// As an earlier CuliBox changes the app: this one would void the request.
	older := func(set string) {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE instances SET ` + set + ` WHERE id = 'i1'`); err != nil {
			t.Fatal(err)
		}
	}
	older("enabled = 0")
	if _, err := s.ApproveWrite(writeKey, good, "culibox", recordedFor); !errors.Is(err, ErrNotRunnable) {
		t.Errorf("off: %v", err)
	}
	older("enabled = 1")
	wantState(t, s, "w1", permission.Waiting)

	// A yes that is older than a day gives nothing any more.
	*now = reqT0.Add(26 * time.Hour)
	if _, err := s.ApproveWrite(writeKey, yes("w1", reqT0.Add(time.Hour)), "culibox", recordedFor); !errors.Is(err, permission.ErrEnded) {
		t.Errorf("a yes from yesterday: %v", err)
	}
	wantState(t, s, "w1", permission.Waiting)

	no := yes("w1", *now)
	no.Approve = false
	if _, err := s.ApproveWrite(writeKey, no, "culibox", recordedFor); !errors.Is(err, permission.ErrBadDecision) {
		t.Errorf("a no: %v", err)
	}
	// What was edited or confirmed since is not what the person is shown.
	older("needs_hash = 'h2'")
	if _, err := s.ApproveWrite(writeKey, yes("w1", *now), "culibox", recordedFor); !errors.Is(err, ErrOtherNeeds) {
		t.Errorf("the app was confirmed for other needs: %v", err)
	}
	older("needs_hash = 'h1'")
	widen(t, s, "w1")
	if _, err := s.ApproveWrite(writeKey, yes("w1", *now), "culibox", recordedFor); !errors.Is(err, permission.ErrOtherPlan) {
		t.Errorf("another power: %v", err)
	}
	wantState(t, s, "w1", permission.Waiting)
}

// confirmed has the person confirm the app for the needs with this hash.
func confirmed(t *testing.T, s *Store, in Instance, hash string) {
	t.Helper()
	if err := s.SetConfirmed(in.ID, Confirmed{Version: in.Version, ConfirmedNeeds: "{}", NeedsHash: hash}); err != nil {
		t.Fatal(err)
	}
}

// widen edits the power of a stored record.
func widen(t *testing.T, s *Store, id string) {
	t.Helper()
	res, err := s.db.Exec(`UPDATE permission_requests SET power = replace(power, '"allow":["example:Change"]', '"allow":["*"]') WHERE id = ?`, id)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := s.GetRequest(id); err != nil || r.Power.Digest() == changePower().Digest() {
		t.Fatal("the power was not edited", err, res)
	}
}

// A no needs nothing to be right but the id: it closes what waits, voids what
// is approved, and leaves what is closed.
func TestRefuseWrite(t *testing.T) {
	s, in, _ := writeStore(t)
	for _, id := range []string{"w1", "w2", "w3"} {
		ask(t, s, writeReq(id, in))
	}
	say(t, s, yes("w2", reqT0))
	say(t, s, yes("w3", reqT0))
	if _, err := s.RedeemWrite(writeKey, "w3", writePrints("w3", "plan"), recordedFor); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE permission_requests SET power = '{', bound_to = '{' WHERE id = 'w2'`); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]permission.State{"w1": permission.Refused, "w2": permission.Void} {
		if ok, err := s.RefuseWrite(id, "you", "a no"); err != nil || !ok {
			t.Errorf("RefuseWrite(%s) = %v, %v", id, ok, err)
		}
		if ok, err := s.RefuseWrite(id, "you", "a no"); err != nil || ok {
			t.Errorf("RefuseWrite(%s) again = %v, %v", id, ok, err)
		}
		wantDue(t, s, id, want, "you", "a no")
	}
	if _, err := s.ApproveWrite(writeKey, yes("w1", reqT0), "culibox", recordedFor); !errors.Is(err, ErrRequestChanged) {
		t.Errorf("a yes after the no: %v", err)
	}
	if ok, err := s.RefuseWrite("w3", "you", "a no"); !errors.Is(err, permission.ErrUsed) || ok {
		t.Errorf("a used one: %v, %v", ok, err)
	}
	if _, err := s.RefuseWrite("req-i1", "you", "a no"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the app's own approval: %v", err)
	}
	wantState(t, s, "req-i1", permission.Trial)
}

func TestRedeemWriteOnce(t *testing.T) {
	s, in, _ := writeStore(t)
	ask(t, s, writeReq("w1", in))
	say(t, s, yes("w1", reqT0))
	var wg sync.WaitGroup
	var mu sync.Mutex
	given, rows := 0, 0
	for range 20 {
		wg.Go(func() {
			_, err := s.RedeemWrite(writeKey, "w1", writePrints("w1", "plan"), func(permission.Request) error {
				mu.Lock()
				defer mu.Unlock()
				rows++
				return nil
			})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				given++
			} else if !errors.Is(err, permission.ErrUsed) {
				t.Errorf("RedeemWrite: %v", err)
			}
		})
	}
	wg.Wait()
	if given != 1 || rows != 1 {
		t.Fatalf("%d grants, %d audit rows", given, rows)
	}
	// Until it is noted that the row is there, it is asked for again.
	wantDue(t, s, "w1", permission.Used, "", "")
}

func TestRedeemWriteRefused(t *testing.T) {
	good := writePrints("w1", "plan")
	other, missing := good, good
	other.Plan = writePrints("w1", "other").Plan
	missing.Policy = ""
	for _, c := range []struct {
		name   string
		live   permission.Fingerprints
		before func(*Store, *time.Time) error
		want   error
		state  permission.State // what it is then
	}{
		{"another plan", other, nil, permission.ErrOtherPlan, permission.Void},
		{"no print", missing, nil, permission.ErrBadBinding, permission.Approved},
		{"off", good, func(s *Store, _ *time.Time) error {
			_, err := s.db.Exec(`UPDATE instances SET enabled = 0`)
			return err
		}, ErrNotRunnable, permission.Void},
		{"paused", good, func(s *Store, _ *time.Time) error {
			_, err := s.db.Exec(`UPDATE instances SET paused = 'budget_ceiling'`)
			return err
		}, ErrNotRunnable, permission.Void},
		{"after a day", good, func(_ *Store, now *time.Time) error { *now = reqT0.Add(24 * time.Hour); return nil }, permission.ErrEnded, permission.Ended},
		{"confirmed for other needs", good, func(s *Store, _ *time.Time) error {
			_, err := s.db.Exec(`UPDATE instances SET needs_hash = 'h2'`)
			return err
		}, ErrOtherNeeds, permission.Void},
		{"another power", good, func(s *Store, _ *time.Time) error { widen(t, s, "w1"); return nil }, permission.ErrOtherPlan, permission.Void},
		{"no commit", good, func(s *Store, _ *time.Time) error {
			_, err := s.db.Exec(`UPDATE permission_requests SET bound_to = replace(bound_to, '"commit":"c1"', '"commit":""') WHERE id = 'w1'`)
			return err
		}, permission.ErrBadBinding, permission.Approved},
		{"clock set back", good, func(_ *Store, now *time.Time) error { *now = reqT0.Add(-time.Minute); return nil }, permission.ErrNotYet, permission.Approved},
		{"voided", good, func(s *Store, _ *time.Time) error { _, err := s.VoidWrite("w1", "", ""); return err }, permission.ErrNotApproved, permission.Void},
		{"app deleted", good, func(s *Store, _ *time.Time) error { return s.DeleteInstance("i1", "2026-12") }, ErrNotFound, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, in, now := writeStore(t)
			ask(t, s, writeReq("w1", in))
			say(t, s, yes("w1", reqT0))
			if c.before != nil {
				if err := c.before(s, now); err != nil {
					t.Fatal(err)
				}
			}
			r, err := s.RedeemWrite(writeKey, "w1", c.live, func(permission.Request) error { t.Error("recorded as used"); return nil })
			if !errors.Is(err, c.want) || r.Power.Format != "" {
				t.Fatalf("RedeemWrite = %+v, %v; want %v and no power", r, err, c.want)
			}
			if c.state == "" {
				return
			}
			wantState(t, s, "w1", c.state)
			if closed := c.state == permission.Void && c.name != "voided" || c.state == permission.Ended; closed != (r.State == c.state) {
				t.Errorf("RedeemWrite gives back %+v, the record is %s", r, c.state)
			} else if closed {
				why := err.Error()
				if c.want == ErrNotRunnable {
					why = "the app was off or paused"
				}
				wantDue(t, s, "w1", c.state, "", why)
			}
		})
	}
	t.Run("audit down", func(t *testing.T) {
		s, in, _ := writeStore(t)
		ask(t, s, writeReq("w1", in))
		say(t, s, yes("w1", reqT0))
		if r, err := s.RedeemWrite(writeKey, "w1", good, auditDownFor); !errors.Is(err, errAudit) || r.Power.Format != "" {
			t.Fatalf("RedeemWrite = %+v, %v", r, err)
		}
		wantState(t, s, "w1", permission.Approved)
	})
	t.Run("the app's own approval", func(t *testing.T) {
		s, in, _ := writeStore(t)
		approve(t, s, in)
		if _, err := s.RedeemWrite(writeKey, "req-i1", good, recordedFor); !errors.Is(err, ErrNotFound) {
			t.Fatalf("RedeemWrite: %v", err)
		}
		if _, err := s.VoidWrite("req-i1", "", ""); !errors.Is(err, ErrNotFound) {
			t.Fatalf("VoidWrite: %v", err)
		}
		wantState(t, s, "req-i1", permission.Approved)
	})
}

func TestVoidWrite(t *testing.T) {
	s, in, _ := writeStore(t)
	for _, id := range []string{"w1", "w2", "w3"} {
		ask(t, s, writeReq(id, in))
	}
	say(t, s, yes("w2", reqT0))
	say(t, s, yes("w3", reqT0))
	if _, err := s.RedeemWrite(writeKey, "w3", writePrints("w3", "plan"), recordedFor); err != nil {
		t.Fatal(err)
	}
	// One that cannot be read is voided like any other.
	if _, err := s.db.Exec(`UPDATE permission_requests SET power = '{' WHERE id = 'w1'`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"w1", "w2"} {
		if ok, err := s.VoidWrite(id, "you", "bad \xff"); err != nil || !ok {
			t.Errorf("VoidWrite(%s) = %v, %v", id, ok, err)
		}
		wantDue(t, s, id, permission.Void, "you", "bad ?")
	}
	wantState(t, s, "w2", permission.Void)
	if ok, err := s.VoidWrite("w3", "", ""); ok || !errors.Is(err, permission.ErrUsed) {
		t.Errorf("a used one: %v", err)
	}
	if ok, err := s.VoidWrite("w2", "", ""); ok || err != nil {
		t.Errorf("a void one: %v", err)
	}
	if _, err := s.VoidWrite("nope", "", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown one: %v", err)
	}
}

// wantDue checks that the audit row of a request is asked for, then notes it as
// written.
func wantDue(t *testing.T, s *Store, id string, st permission.State, by, why string) {
	t.Helper()
	due := func() []UnrecordedWrite {
		list, err := s.UnrecordedWrites()
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(list, func(v UnrecordedWrite) bool { return v.ID != id })
	}
	if v := due(); len(v) != 1 || v[0].State != st || v[0].Actor != by || v[0].Why != why || v[0].Project != "p" || v[0].App != "a" {
		t.Errorf("the row of %s: %+v; want %s by %q, %q", id, v, st, by, why)
	}
	if err := s.WriteRecorded(id); err != nil {
		t.Fatal(err)
	}
	if v := due(); len(v) != 0 {
		t.Errorf("written, and still asked for: %+v", v)
	}
}

func TestEndWrite(t *testing.T) {
	s, in, _ := writeStore(t)
	ask(t, s, writeReq("w1", in))
	say(t, s, yes("w1", reqT0))
	if ok, err := s.EndWrite("w1", "too late"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	wantState(t, s, "w1", permission.Ended)
	wantDue(t, s, "w1", permission.Ended, "", "too late")
	if ok, err := s.EndWrite("w1", "too late"); ok || err != nil {
		t.Errorf("again: %v, %v", ok, err)
	}
}

// Whatever is in extra, it does not keep the other rows from being written.
func TestDamagedMarks(t *testing.T) {
	s, in, _ := writeStore(t)
	for i, extra := range []string{`x`, ``, `[]`, `7`, `{"row_due":"x"}`, `{"row_due":7}`, `{"row_due":[]}`, `{"row_due":{"actor":{},"why":[1]}}`} {
		id := string(rune('a' + i))
		ask(t, s, writeReq(id, in))
		if _, err := s.db.Exec(`UPDATE permission_requests SET state = 'void', extra = ? WHERE id = ?`, extra, id); err != nil {
			t.Fatal(err)
		}
	}
	ask(t, s, writeReq("w1", in))
	if _, err := s.VoidWrite("w1", "you", "x"); err != nil {
		t.Fatal(err)
	}
	wantDue(t, s, "w1", permission.Void, "you", "x")
}

// drive is one call of a store function that changes an instance, and what the
// open write requests of that instance become.
type drive struct {
	name  string
	do    func(*Store, Instance) error
	voids string // the reason, "" when they stay as they are
}

const (
	off, paused  = "the app was turned off", "the app was paused"
	other, clear = "the app was confirmed for something else", "the approval of the app was cleared"
)

// instanceWrites is every exported function of the store that can change the
// row of an instance. TestInstanceWritesAreListed fails when one is missing.
func instanceWrites() map[string][]drive {
	yes, no := true, false
	conf := func(hash string, edit func(*Confirmed)) func(*Store, Instance) error {
		return func(s *Store, in Instance) error {
			c := Confirmed{Version: in.Version, ConfirmedNeeds: "{}", NeedsHash: hash, CarryApproval: true}
			if edit != nil {
				edit(&c)
			}
			return s.SetConfirmed(in.ID, c)
		}
	}
	update := func(edit func(*Instance)) func(*Store, Instance) error {
		return func(s *Store, in Instance) error { edit(&in); return s.UpdateInstance(in) }
	}
	// older is what a CuliBox does that knows no write requests.
	older := func(set string, then func(*Store, Instance) error) func(*Store, Instance) error {
		return func(s *Store, in Instance) error {
			if _, err := s.db.Exec(`UPDATE instances SET `+set+` WHERE id = ?`, in.ID); err != nil {
				return err
			}
			return then(s, in)
		}
	}
	on := func(s *Store, in Instance) error { return s.SetEnabled(in.ID, true) }
	did := func(ok bool, err error) error {
		if err == nil && !ok {
			return errors.New("it did nothing")
		}
		return err
	}
	move := func(to permission.State) func(*Store, Instance) error {
		return func(s *Store, in Instance) error {
			return did(s.MoveRequest("req-"+in.ID, permission.Approved, to, reqT0))
		}
	}
	return map[string][]drive{
		"SetEnabled": {{"off", func(s *Store, in Instance) error { return s.SetEnabled(in.ID, false) }, off}, {"on", on, ""},
			{"on, after an older CuliBox turned it off", older("enabled = 0", on), off}},
		"SetPaused": {{"a pause", func(s *Store, in Instance) error { return s.SetPaused(in.ID, "budget_ceiling", "r") }, paused},
			{"no pause", func(s *Store, in Instance) error { return s.SetPaused(in.ID, "", "") }, ""}},
		"SetPausedIfClear": {{"", func(s *Store, in Instance) error { return did(s.SetPausedIfClear(in.ID, "budget_ceiling", "r")) }, paused}},
		"ClearPaused": {{"not paused", func(s *Store, in Instance) error { _, err := s.ClearPaused(in.ID, "budget_ceiling"); return err }, ""},
			{"an older CuliBox paused it", older("paused = 'budget_ceiling'", func(s *Store, in Instance) error {
				return did(s.ClearPaused(in.ID, "budget_ceiling"))
			}), paused}},
		"ClearApproval":             {{"", func(s *Store, in Instance) error { return s.ClearApproval(in.ID) }, clear}},
		"SetPausedClearingApproval": {{"", func(s *Store, in Instance) error { return s.SetPausedClearingApproval(in.ID, "need_reconfirm", "r") }, clear}},
		"SetPausedIfClearClearingApproval": {{"", func(s *Store, in Instance) error {
			return did(s.SetPausedIfClearClearingApproval(in.ID, "need_reconfirm", "r"))
		}, clear}},
		"SetConfirmed": {{"the same needs", conf("h1", nil), ""}, {"other needs", conf("h2", nil), other},
			{"off", conf("h1", func(c *Confirmed) { c.Enabled = &no }), off},
			{"on", conf("h1", func(c *Confirmed) { c.Enabled = &yes }), ""},
			{"on, after an older CuliBox turned it off", older("enabled = 0", conf("h1", func(c *Confirmed) { c.Enabled = &yes })), off},
			{"back to trial", conf("h1", func(c *Confirmed) { c.OldRequest = permission.Void }), clear}},
		"UpdateInstance": {{"nothing new", update(func(in *Instance) { in.Params = `{"a":1}` }), ""},
			{"off", update(func(in *Instance) { in.Enabled = false }), off},
			{"paused", update(func(in *Instance) { in.Paused = "need_reconfirm" }), paused},
			{"other needs", update(func(in *Instance) { in.NeedsHash = "h2" }), other}},
		"MarkOrphansCrashedReport": {{"a pause", orphan(func(s *Store) error { _, err := s.MarkOrphansCrashedReport(reqT0); return err }), paused},
			{"nothing to end", func(s *Store, _ Instance) error { _, err := s.MarkOrphansCrashedReport(reqT0); return err }, ""}},
		"MarkOrphansCrashed": {{"a pause", orphan(func(s *Store) error { _, err := s.MarkOrphansCrashed(reqT0); return err }), paused}},
		"MoveRequest":        {{"void", move(permission.Void), clear}, {"ended", move(permission.Ended), ""}, {"stopped", move(permission.Stopped), ""}},
		"ReplaceRequest": {{"a renewal", func(s *Store, in Instance) error {
			return s.ReplaceRequest(in.ID, "req-"+in.ID, permission.Ended, approvedReq("new", in, "trial-"+in.ID, reqT0))
		}, ""}, {"a new trial", func(s *Store, in Instance) error {
			return s.ReplaceRequest(in.ID, "req-"+in.ID, permission.Void, trialReq("new", in))
		}, clear}},
		"ReplaceRequests": {{"another way to sign in", func(s *Store, in Instance) error {
			return s.ReplaceRequests([]Replacement{{InstanceID: in.ID, LatestID: "req-" + in.ID, Old: permission.Void,
				Request: approvedReq("new", in, "trial-"+in.ID, reqT0)}})
		}, ""}},
		// These cannot turn off, pause, clear or confirm anything.
		"SetApproval": {{"", func(s *Store, in Instance) error { return did(s.SetApproval(in.ID, in.Version, in.NeedsHash, "t2")) }, ""}},
		"ApproveTrial": {{"", func(s *Store, in Instance) error {
			if err := s.ReplaceRequest(in.ID, "req-"+in.ID, permission.Void, trialReq("new", in)); err != nil {
				return err
			}
			for _, id := range []string{"w1", "w2"} { // that took the open ones; put them back
				if _, err := s.db.Exec(`UPDATE permission_requests SET state = ?, extra = '{}' WHERE id = ?`,
					map[string]string{"w1": "waiting", "w2": "approved"}[id], id); err != nil {
					return err
				}
			}
			return did(s.ApproveTrial(in.ID, in.Version, in.NeedsHash, "t2", "you", "culibox", reqT0))
		}, ""}},
		"SetScheduleHHMM":    {{"", func(s *Store, in Instance) error { return s.SetScheduleHHMM(in.ID, "07:00") }, ""}},
		"SetStateVersion":    {{"", func(s *Store, in Instance) error { return s.SetStateVersion(in.ID, "2") }, ""}},
		"SetCeilingOverride": {{"", func(s *Store, in Instance) error { return s.SetCeilingOverride(in.ID, "2026-12", 5) }, ""}},
		"NoteQuietSlot":      {{"", func(s *Store, in Instance) error { return s.NoteQuietSlot(in.ID, reqT0) }, ""}},
		// A new instance has no requests; the others stay as they are.
		"InsertInstance": {{"", func(s *Store, _ Instance) error { return s.InsertInstance(inst("i9", "p", "z")) }, ""}},
		"InsertInstanceRequest": {{"", func(s *Store, _ Instance) error {
			return s.InsertInstanceRequest(inst("i9", "p", "z"), trialReq("new", inst("i9", "p", "z")))
		}, ""}},
		// It removes the records with the app: TestDeleteTakesTheWrites.
		"DeleteInstance": nil,
	}
}

// orphan leaves a run cut off with paid limits that cannot be read, for which
// the sweep at the start pauses the app.
func orphan(sweep func(*Store) error) func(*Store, Instance) error {
	return func(s *Store, in Instance) error {
		if err := s.InsertRun(Run{ID: "r1", InstanceID: in.ID, Trigger: "now", State: StateRunning, NeedsHash: in.NeedsHash}); err != nil {
			return err
		}
		if err := s.InsertStep(Step{RunID: "r1", Step: "collect", Attempt: 1, State: StateRunning, StartedAt: reqT0}); err != nil {
			return err
		}
		if _, err := s.db.Exec(`UPDATE steps SET paid_caps = '['`); err != nil {
			return err
		}
		return sweep(s)
	}
}

// Whatever turns an app off, pauses it, clears its approval or gives it other
// needs voids its open write requests in the same write, and notes that their
// audit rows are to be written.
func TestInstanceWritesVoidTheOpenWrites(t *testing.T) {
	for fn, drives := range instanceWrites() {
		for _, d := range drives {
			t.Run(fn+"/"+d.name, func(t *testing.T) {
				s, in, _ := writeStore(t)
				approve(t, s, in)
				in, _ = s.GetInstance(in.ID)
				bystander := inst("i2", "p", "b")
				insertApproved(t, s, bystander)
				for _, id := range []string{"w1", "w2", "w3"} {
					ask(t, s, writeReq(id, in))
				}
				ask(t, s, writeReq("x1", bystander))
				for _, id := range []string{"w2", "w3", "x1"} {
					say(t, s, yes(id, reqT0))
				}
				if _, err := s.RedeemWrite(writeKey, "w3", writePrints("w3", "plan"), recordedFor); err != nil {
					t.Fatal(err)
				}
				if err := s.WriteRecorded("w3"); err != nil {
					t.Fatal(err)
				}
				// Damage does not keep a request alive.
				if _, err := s.db.Exec(`UPDATE permission_requests SET power = '{', extra = 'x' WHERE id = 'w1'`); err != nil {
					t.Fatal(err)
				}
				if err := d.do(s, in); err != nil {
					t.Fatal(err)
				}
				var got []permission.State
				for _, id := range []string{"w1", "w2", "w3", "x1"} {
					var st permission.State
					if err := s.db.QueryRow(`SELECT state FROM permission_requests WHERE id = ?`, id).Scan(&st); err != nil {
						t.Fatal(err)
					}
					got = append(got, st)
				}
				want := []permission.State{permission.Waiting, permission.Approved, permission.Used, permission.Approved}
				if d.voids != "" {
					want[0], want[1] = permission.Void, permission.Void
				}
				if !slices.Equal(got, want) {
					t.Fatalf("states %v, want %v", got, want)
				}
				list, err := s.UnrecordedWrites()
				if err != nil {
					t.Fatal(err)
				}
				for i, v := range list {
					if v.ID != []string{"w1", "w2"}[i] || v.Why != d.voids || v.Project != "p" || v.App != "a" || v.State != permission.Void {
						t.Errorf("to record: %+v", v)
					}
				}
				if (len(list) == 2) != (d.voids != "") || len(list)%2 != 0 {
					t.Errorf("%d rows to write", len(list))
				}
			})
		}
	}
}

func TestVoidedWritesAreToldOnce(t *testing.T) {
	s, in, _ := writeStore(t)
	ask(t, s, writeReq("w1", in))
	if _, err := s.db.Exec(`UPDATE permission_requests SET extra = '{"later":7}' WHERE id = 'w1'`); err != nil {
		t.Fatal(err)
	}
	// Nothing of this store wrote since an older CuliBox turned the app off.
	if _, err := s.db.Exec(`UPDATE instances SET enabled = 0`); err != nil {
		t.Fatal(err)
	}
	if list, err := s.UnrecordedWrites(); err != nil || len(list) != 1 || list[0].Why != off {
		t.Fatalf("UnrecordedWrites = %+v, %v", list, err)
	}
	if err := s.WriteRecorded("w1"); err != nil {
		t.Fatal(err)
	}
	if list, err := s.UnrecordedWrites(); err != nil || len(list) != 0 {
		t.Fatalf("after its row: %+v, %v", list, err)
	}
	var extra string
	if err := s.db.QueryRow(`SELECT extra FROM permission_requests WHERE id = 'w1'`).Scan(&extra); err != nil || extra != `{"later":7}` {
		t.Fatalf("extra = %s, %v", extra, err)
	}
}

func TestDeleteTakesTheWrites(t *testing.T) {
	s, in, _ := writeStore(t)
	ask(t, s, writeReq("w1", in))
	if err := s.DeleteInstance(in.ID, "2026-12"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetRequest("w1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetRequest: %v", err)
	}
}

// A request whose audit row is not written yet keeps its app, whatever else is
// in its record; one of another app does not.
func TestDeleteWaitsForTheRows(t *testing.T) {
	s, in, _ := writeStore(t)
	other := inst("i2", "p", "b")
	insertApproved(t, s, other)
	for id, in := range map[string]Instance{"w1": in, "x1": other} {
		ask(t, s, writeReq(id, in))
		if ok, err := s.RefuseWrite(id, "you", "a no"); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	if err := s.DeleteInstance(in.ID, "2026-12"); !errors.Is(err, ErrRowDue) {
		t.Fatalf("DeleteInstance: %v", err)
	}
	if _, err := s.GetInstance(in.ID); err != nil {
		t.Fatal(err)
	}
	wantDue(t, s, "w1", permission.Refused, "you", "a no")
	if _, err := s.db.Exec(`UPDATE permission_requests SET extra = 'x' WHERE id = 'w1'`); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteInstance(in.ID, "2026-12"); err != nil {
		t.Fatalf("with its row written: %v", err)
	}
	if list, err := s.UnrecordedWrites(); err != nil || len(list) != 1 || list[0].ID != "x1" {
		t.Errorf("the other app: %+v, %v", list, err)
	}
}

// Guards of the source: every function that changes the row of an instance is
// driven above, and none goes around the transaction that voids the writes.
func TestInstanceWritesAreListed(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	changes := regexp.MustCompile(`(?i)(UPDATE|INTO|DELETE FROM)\s+instances\b`)
	touches, calls, exported := map[string]bool{}, map[string][]string{}, map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			me := fn.Name.Name
			exported[me] = fn.Name.IsExported() && fn.Recv != nil
			ast.Inspect(fn, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BasicLit:
					touches[me] = touches[me] || changes.MatchString(n.Value)
				case *ast.Ident:
					calls[me] = append(calls[me], n.Name)
				case *ast.SelectorExpr:
					if x := src(n.X); (x == "db" || strings.HasSuffix(x, ".db")) && !strings.HasPrefix(n.Sel.Name, "Query") && n.Sel.Name != "Close" &&
						!slices.Contains([]string{"Open", "migrate", "openNewer", "plainTx", "durableTx"}, me) {
						t.Errorf("%s calls %s.%s: a write of this store goes through s.tx", me, x, n.Sel.Name)
					}
				}
				return true
			})
		}
	}
	for grew := true; grew; {
		grew = false
		for me, names := range calls {
			if !touches[me] && slices.ContainsFunc(names, func(n string) bool { return touches[n] }) {
				touches[me], grew = true, true
			}
		}
	}
	listed := instanceWrites()
	for me := range touches {
		if _, ok := listed[me]; touches[me] && exported[me] && !ok {
			t.Errorf("%s changes instances: say in instanceWrites what becomes of the open write requests", me)
		}
	}
	for me := range listed {
		if !touches[me] || !exported[me] {
			t.Errorf("%s is listed and changes no instance", me)
		}
	}
}

// src is the text of a chain of names, "" for anything else.
func src(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return src(e.X) + "." + e.Sel.Name
	}
	return ""
}

// Only a write that voids something waits for the disk. It starts like any
// other, is taken back when it voids, and then runs once more; what was asked
// for in between is found by the second one.
func TestVoidingWaitsForTheDisk(t *testing.T) {
	s, in, _ := writeStore(t)
	var levels []int
	run := func(set string) func(*sql.Tx) error {
		return func(tx *sql.Tx) error {
			var n int
			if err := tx.QueryRow(`PRAGMA synchronous`).Scan(&n); err != nil {
				return err
			}
			levels = append(levels, n)
			_, err := tx.Exec(`UPDATE instances SET ` + set + ` WHERE id = 'i1'`)
			return err
		}
	}
	write := func(what, set string, want ...int) {
		t.Helper()
		levels = nil
		if err := s.tx(run(set)); err != nil || !slices.Equal(levels, want) {
			t.Errorf("%s: synchronous %v, %v; want %v", what, levels, err, want)
		}
	}
	write("off without a write request", "enabled = 0", 1)
	write("on again", "enabled = 1", 1)
	ask(t, s, writeReq("w1", in))
	write("nothing to void", "schedule_hhmm = '07:00'", 1)
	write("off", "enabled = 0", 1, 2)
	wantState(t, s, "w1", permission.Void)
	write("on again", "enabled = 1", 1)

	ask(t, s, writeReq("w2", in))
	fn := run("enabled = 0")
	if err := s.plainTx(func(tx *sql.Tx) error { return keepWrites(tx, false, fn) }); !errors.Is(err, errWaitForDisk) {
		t.Fatalf("the first time: %v", err)
	}
	if got, _ := s.GetInstance("i1"); !got.Enabled {
		t.Fatal("the first time was not taken back")
	}
	ask(t, s, writeReq("w3", in))
	if err := s.durableTx(func(tx *sql.Tx) error { return keepWrites(tx, true, fn) }); err != nil {
		t.Fatal(err)
	}
	wantState(t, s, "w2", permission.Void)
	wantState(t, s, "w3", permission.Void)
}

// An end that was seen stays, also when the clock is set back after it, and
// asking whether a write is ready sees it as Redeem does.
func TestAnEndThatWasSeenStays(t *testing.T) {
	for name, see := range map[string]func(*Store) (permission.Request, error){
		"RedeemWrite": func(s *Store) (permission.Request, error) {
			return s.RedeemWrite(writeKey, "w1", writePrints("w1", "plan"), recordedFor)
		},
		"WriteReady": func(s *Store) (permission.Request, error) { return s.WriteReady(writeKey, "w1") },
	} {
		s, in, now := writeStore(t)
		ask(t, s, writeReq("w1", in))
		say(t, s, yes("w1", reqT0))
		*now = reqT0.Add(24 * time.Hour)
		if r, err := see(s); !errors.Is(err, permission.ErrEnded) || r.State != permission.Ended {
			t.Errorf("%s at the end: %+v, %v", name, r, err)
		}
		*now = reqT0.Add(time.Hour)
		if r, err := see(s); !errors.Is(err, permission.ErrEnded) || r.State != "" {
			t.Errorf("%s with the clock set back: %+v, %v", name, r, err)
		}
		wantState(t, s, "w1", permission.Ended)
	}
}

// What was used must still be used after a power cut, so these writes wait for
// the disk; the other writes of the store do not.
func TestWritesWaitForTheDisk(t *testing.T) {
	s, _ := openTemp(t)
	s.db.SetMaxOpenConns(1)
	read := func(q querier) (got [2]int) {
		t.Helper()
		for i, name := range []string{"synchronous", "fullfsync"} {
			if err := q.QueryRow(`PRAGMA ` + name).Scan(&got[i]); err != nil {
				t.Fatal(err)
			}
		}
		return got
	}
	var in [2]int
	if err := s.durableTx(func(tx *sql.Tx) error { in = read(tx); return nil }); err != nil {
		t.Fatal(err)
	}
	if after := read(s.db); in != [2]int{2, 1} || after != [2]int{1, 0} {
		t.Errorf("synchronous, fullfsync = %v in the write and %v after it", in, after)
	}
}
