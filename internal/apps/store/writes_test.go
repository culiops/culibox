package store

import (
	"database/sql"
	"errors"
	"slices"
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
		Policy:  permission.Print(writeKey, id, permission.PrintPolicy, []byte("p")),
	}
}

func writeReq(id string, in Instance) permission.Request {
	p := testPower("example:Change")
	p.Format = "example.write/1"
	return permission.Request{ID: id, Project: in.Project, App: in.App, InstanceID: in.ID, Task: "change", Reason: "why",
		Mode: permission.SingleUse, State: permission.Waiting, NeedsHash: in.NeedsHash, Power: p,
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
	if err := s.InsertWrite(r, recorded); err != nil {
		t.Fatalf("InsertWrite(%s): %v", r.ID, err)
	}
}

func say(t *testing.T, s *Store, d permission.Decision) {
	t.Helper()
	if _, err := s.DecideWrite(d, "culibox", recordedFor); err != nil {
		t.Fatalf("DecideWrite(%s): %v", d.RequestID, err)
	}
}

func TestWriteLife(t *testing.T) {
	s, in, now := writeStore(t)
	ask(t, s, writeReq("w1", in))
	r := wantState(t, s, "w1", permission.Waiting)
	if !r.CreatedAt.Equal(reqT0) || r.ApprovedBy != "" || !r.EndsAt.IsZero() || *r.Bound != *writeReq("w1", in).Bound {
		t.Fatalf("asked: %+v", r)
	}
	if _, err := s.WriteReady("w1"); !errors.Is(err, permission.ErrNotApproved) {
		t.Fatalf("ready while it waits: %v", err)
	}
	*now = reqT0.Add(time.Hour)
	say(t, s, yes("w1", reqT0.Add(time.Minute)))
	r = wantState(t, s, "w1", permission.Approved)
	at := reqT0.Add(time.Minute)
	if r.ApprovedBy != "you" || r.ApprovedWhere != "culibox" || r.Term != "" || !r.ApprovedAt.Equal(at) || !r.StartsAt.Equal(at) || !r.EndsAt.Equal(at.Add(24*time.Hour)) {
		t.Fatalf("approved: %+v", r)
	}
	if _, err := s.WriteReady("w1"); err != nil {
		t.Fatalf("ready: %v", err)
	}
	got, err := s.RedeemWrite("w1", writePrints("w1", "plan"), recordedFor)
	if err != nil || got.State != permission.Used || got.Power.Digest() != writeReq("w1", in).Power.Digest() {
		t.Fatalf("RedeemWrite = %+v, %v", got, err)
	}
	if r = wantState(t, s, "w1", permission.Used); !r.UsedAt.Equal(*now) {
		t.Fatalf("used at %v", r.UsedAt)
	}
	if _, err := s.RedeemWrite("w1", writePrints("w1", "plan"), recordedFor); !errors.Is(err, permission.ErrUsed) {
		t.Fatalf("a second time: %v", err)
	}
	if _, err := s.WriteReady("w1"); !errors.Is(err, permission.ErrUsed) {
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
		"unknown instance":  func(r *permission.Request) { r.InstanceID = "i9" },
	} {
		r := writeReq("w1", in)
		edit(&r)
		if err := s.InsertWrite(r, recorded); err == nil {
			t.Errorf("%s: stored", what)
		}
	}
	if err := s.InsertWrite(writeReq("w1", in), auditDown); !errors.Is(err, errAudit) {
		t.Errorf("no audit row: %v", err)
	}
	if err := s.SetPaused("i1", "budget_ceiling", "x"); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertWrite(writeReq("w1", in), recorded); !errors.Is(err, ErrNotRunnable) {
		t.Errorf("paused: %v", err)
	}
	if err := errors.Join(s.SetPaused("i1", "", ""), s.SetEnabled("i1", false)); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertWrite(writeReq("w1", in), recorded); !errors.Is(err, ErrNotRunnable) {
		t.Errorf("off: %v", err)
	}
	if _, err := s.GetRequest("w1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a refused request left a record: %v", err)
	}
}

func TestDecideWriteRefused(t *testing.T) {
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
		if _, err := s.DecideWrite(d, "culibox", recordedFor); err == nil {
			t.Errorf("%s: accepted", what)
		}
	}
	if _, err := s.DecideWrite(good, "", recordedFor); err == nil {
		t.Error("made nowhere: accepted")
	}
	if _, err := s.DecideWrite(good, "culibox", auditDownFor); !errors.Is(err, errAudit) {
		t.Errorf("no audit row: %v", err)
	}
	own := good
	own.RequestID = "req-i1"
	if _, err := s.DecideWrite(own, "culibox", recordedFor); !errors.Is(err, ErrNotFound) {
		t.Errorf("the app's own approval: %v", err)
	}
	if err := s.SetEnabled("i1", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DecideWrite(good, "culibox", recordedFor); !errors.Is(err, ErrNotRunnable) {
		t.Errorf("off: %v", err)
	}
	if err := s.SetEnabled("i1", true); err != nil {
		t.Fatal(err)
	}
	wantState(t, s, "w1", permission.Waiting)

	// A yes that is older than a day gives nothing any more.
	*now = reqT0.Add(26 * time.Hour)
	if _, err := s.DecideWrite(yes("w1", reqT0.Add(time.Hour)), "culibox", recordedFor); !errors.Is(err, permission.ErrEnded) {
		t.Errorf("a yes from yesterday: %v", err)
	}
	wantState(t, s, "w1", permission.Waiting)

	no := yes("w1", *now)
	no.Approve = false
	if r, err := s.DecideWrite(no, "culibox", nil); err != nil || r.State != permission.Refused {
		t.Fatalf("a no: %v %v", r.State, err)
	}
	if _, err := s.DecideWrite(yes("w1", *now), "culibox", recordedFor); !errors.Is(err, ErrRequestChanged) {
		t.Errorf("a yes after the no: %v", err)
	}
	wantState(t, s, "w1", permission.Refused)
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
			_, err := s.RedeemWrite("w1", writePrints("w1", "plan"), func(permission.Request) error {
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
		state  permission.State
	}{
		{"another plan", other, nil, permission.ErrOtherPlan, permission.Void},
		{"no print", missing, nil, permission.ErrBadBinding, permission.Approved},
		{"off", good, func(s *Store, _ *time.Time) error { return s.SetEnabled("i1", false) }, ErrNotRunnable, permission.Void},
		{"paused", good, func(s *Store, _ *time.Time) error { return s.SetPaused("i1", "need_reconfirm", "x") }, ErrNotRunnable, permission.Void},
		{"after a day", good, func(_ *Store, now *time.Time) error { *now = reqT0.Add(24 * time.Hour); return nil }, permission.ErrEnded, permission.Approved},
		{"clock set back", good, func(_ *Store, now *time.Time) error { *now = reqT0.Add(-time.Minute); return nil }, permission.ErrNotYet, permission.Approved},
		{"voided", good, func(s *Store, _ *time.Time) error { _, err := s.VoidWrite("w1"); return err }, permission.ErrNotApproved, permission.Void},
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
			r, err := s.RedeemWrite("w1", c.live, func(permission.Request) error { t.Error("recorded as used"); return nil })
			if !errors.Is(err, c.want) || r.Power.Format != "" {
				t.Fatalf("RedeemWrite = %+v, %v; want %v and no power", r, err, c.want)
			}
			if c.state != "" {
				wantState(t, s, "w1", c.state)
			}
		})
	}
	t.Run("audit down", func(t *testing.T) {
		s, in, _ := writeStore(t)
		ask(t, s, writeReq("w1", in))
		say(t, s, yes("w1", reqT0))
		if r, err := s.RedeemWrite("w1", good, auditDownFor); !errors.Is(err, errAudit) || r.Power.Format != "" {
			t.Fatalf("RedeemWrite = %+v, %v", r, err)
		}
		wantState(t, s, "w1", permission.Approved)
	})
	t.Run("the app's own approval", func(t *testing.T) {
		s, in, _ := writeStore(t)
		approve(t, s, in)
		if _, err := s.RedeemWrite("req-i1", good, recordedFor); !errors.Is(err, ErrNotFound) {
			t.Fatalf("RedeemWrite: %v", err)
		}
		if _, err := s.VoidWrite("req-i1"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("VoidWrite: %v", err)
		}
		wantState(t, s, "req-i1", permission.Approved)
	})
}

func TestVoidWrites(t *testing.T) {
	s, in, _ := writeStore(t)
	other := inst("i2", "p", "b")
	insertTrial(t, s, other)
	for _, id := range []string{"w1", "w2", "w3"} {
		ask(t, s, writeReq(id, in))
	}
	ask(t, s, writeReq("x1", other))
	say(t, s, yes("w2", reqT0))
	say(t, s, yes("w3", reqT0))
	if _, err := s.RedeemWrite("w3", writePrints("w3", "plan"), recordedFor); err != nil {
		t.Fatal(err)
	}
	// One that cannot be read is voided like any other.
	if _, err := s.db.Exec(`UPDATE permission_requests SET power = '{' WHERE id = 'w1'`); err != nil {
		t.Fatal(err)
	}
	voided, err := s.VoidWrites("i1")
	var ids []string
	for _, r := range voided {
		ids = append(ids, r.ID)
		if r.Project != "p" || r.App != "a" || r.State != permission.Void {
			t.Errorf("voided: %+v", r)
		}
	}
	slices.Sort(ids)
	if err != nil || !slices.Equal(ids, []string{"w1", "w2"}) {
		t.Fatalf("VoidWrites = %v, %v", ids, err)
	}
	wantState(t, s, "w2", permission.Void)
	wantState(t, s, "w3", permission.Used)
	wantState(t, s, "x1", permission.Waiting)
	wantState(t, s, "req-i1", permission.Trial)
	if v, err := s.VoidWrite("w3"); len(v) > 0 || !errors.Is(err, permission.ErrUsed) {
		t.Errorf("a used one: %v", err)
	}
	if v, err := s.VoidWrite("w2"); len(v) > 0 || err != nil {
		t.Errorf("a void one: %v", err)
	}
	if _, err := s.VoidWrite("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown one: %v", err)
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
