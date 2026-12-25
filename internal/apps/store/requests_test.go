package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/permission"
)

var reqT0 = time.Unix(1_800_000_000, 0)

// clockAt sets the store's clock to a time the test can move.
func clockAt(s *Store, at time.Time) *time.Time {
	now := at
	s.SetClock(func() time.Time { return now })
	return &now
}

func testPower(actions ...string) permission.Power {
	return permission.Power{Format: permission.ReadFormat, Hosts: []string{"api.example.com"}, Targets: []permission.Target{{
		Provider: "example", Connection: "main", Account: "123456789012", Identity: "reader",
		NarrowedBy: permission.PerTask, Actions: actions}}}
}

// trialReq is a new record of in, in trial.
func trialReq(id string, in Instance) permission.Request {
	return permission.Request{ID: id, Project: in.Project, App: in.App, InstanceID: in.ID, Mode: permission.Reusable,
		State: permission.Trial, Term: permission.Term90Days, NeedsHash: in.NeedsHash, Power: testPower("ce:Get", "ec2:List"), CreatedAt: reqT0}
}

// approvedReq is a record of in, approved at start on the trial run.
func approvedReq(id string, in Instance, trialRun string, start time.Time) permission.Request {
	r := trialReq(id, in)
	r.State, r.TrialRun, r.ApprovedBy, r.ApprovedWhere = permission.Approved, trialRun, "you", "culibox"
	r.ApprovedAt, r.StartsAt, r.EndsAt = start, start, r.Term.End(start)
	return r
}

// insertTrial adds the instance in trial, with its record "req-<id>".
func insertTrial(t *testing.T, s *Store, in Instance) {
	t.Helper()
	if err := s.InsertInstanceRequest(in, trialReq("req-"+in.ID, in)); err != nil {
		t.Fatalf("InsertInstanceRequest(%s): %v", in.ID, err)
	}
}

// approve approves the trial of in at the store's own time.
func approve(t *testing.T, s *Store, in Instance) {
	t.Helper()
	if ok, err := s.ApproveTrial(in.ID, in.Version, in.NeedsHash, "trial-"+in.ID, "you", "culibox", s.now()); !ok || err != nil {
		t.Fatalf("ApproveTrial(%s) = %v %v", in.ID, ok, err)
	}
}

func wantState(t *testing.T, s *Store, id string, want permission.State) permission.Request {
	t.Helper()
	r, err := s.GetRequest(id)
	if err != nil || r.State != want {
		t.Fatalf("request %s: state %q, %v; want %q", id, r.State, err, want)
	}
	return r
}

func wantApproval(t *testing.T, s *Store, instance, hash, trialRun string) {
	t.Helper()
	in, err := s.GetInstance(instance)
	if err != nil || in.ApprovedHash != hash || in.ApprovedTrialRun != trialRun {
		t.Fatalf("approval of %s: %q %q, %v; want %q %q", instance, in.ApprovedHash, in.ApprovedTrialRun, err, hash, trialRun)
	}
}

func liveRows(t *testing.T, s *Store, instance string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM permission_requests WHERE instance_id = ? AND mode = 'reusable' AND state IN ('trial','approved')`,
		instance).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// writeSchema makes an apps.db at version 1 with this schema text.
func writeSchema(t *testing.T, schema string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "apps", "apps.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(schema + `PRAGMA user_version = 1;`); err != nil {
		t.Fatal(err)
	}
	return path
}

// A store an earlier CuliBox made opens, keeps its rows and gains the table;
// the version stays 1, so that CuliBox still opens it read-write.
func TestRequestsTableIsAdditive(t *testing.T) {
	path := writeSchema(t, schemaV1+schemaFeedback+`
INSERT INTO instances (id, project, app, version, enabled, confirmed_needs, needs_hash, schedule_hhmm, created_at)
  VALUES ('i1', 'p', 'a', '1.0.0', 1, '{}', 'h1', '06:30', 1700000000);`)
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != 1 {
		t.Fatalf("user_version = %d, %v; want 1", v, err)
	}
	in, err := s.GetInstance("i1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.LatestRequest("i1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("LatestRequest without a record: %v", err)
	}
	if err := s.ReplaceRequest("i1", "", "", trialReq("q1", in)); err != nil {
		t.Fatalf("a first record for an instance that had none: %v", err)
	}
	wantState(t, s, "q1", permission.Trial)
	// The added columns came too, once.
	if err := s.addColumns(); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertRun(Run{ID: "r1", InstanceID: "i1", Trigger: TriggerTrial, State: StateRunning, AppVersion: "1", NeedsHash: "h1"}); err != nil {
		t.Fatal(err)
	}
	if r, err := s.GetRun("r1"); err != nil || r.RequestID != "q1" {
		t.Errorf("run %+v, %v; want it under q1", r, err)
	}
	if err := s.InsertStep(Step{RunID: "r1", Step: "a", Attempt: 1, State: StateFailed, NoLimit: NoLimit{Connection: "c", Code: "x"}}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.NoLimits("q1"); err != nil || len(got) != 1 {
		t.Errorf("NoLimits = %+v, %v", got, err)
	}
}

// Only the newest run of a record says that a credential could not be limited,
// whatever the clock said, and a slot that was skipped is no run of it.
func TestNoLimitsOfTheNewestRun(t *testing.T) {
	s, _ := openTemp(t)
	clockAt(s, reqT0)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	lost := NoLimit{Connection: "main", Code: "AccessDenied", Lost: true}
	at := reqT0
	run := func(id string, steps ...NoLimit) {
		t.Helper()
		at = at.Add(-time.Hour) // the clock goes back all the time
		r := Run{ID: id, InstanceID: "i1", Trigger: TriggerTrial, State: StateRunning, AppVersion: "1", NeedsHash: "h1", CreatedAt: at}
		if err := s.InsertRun(r); err != nil {
			t.Fatal(err)
		}
		for i, n := range steps {
			st := Step{RunID: id, Step: string(rune('a' + i)), Attempt: 1, State: StateRunning, NotNarrowed: true}
			if err := s.InsertStep(st); err != nil {
				t.Fatal(err)
			}
			st.State, st.NotNarrowed, st.NoLimit = StateFailed, false, n
			if err := s.UpdateStep(st); err != nil {
				t.Fatal(err)
			}
			if got, err := s.ListSteps(id); err != nil || got[i] != st {
				t.Fatalf("step %+v, %v; want %+v", got, err, st)
			}
		}
		r.State = StateFailed
		if err := s.UpdateRun(r); err != nil {
			t.Fatal(err)
		}
	}
	want := func(record string, w ...NoLimit) {
		t.Helper()
		if got, err := s.NoLimits(record); err != nil || !slices.Equal(got, w) {
			t.Fatalf("NoLimits(%s) = %+v, %v; want %+v", record, got, err, w)
		}
	}
	want("req-i1")
	want("")
	run("r1", NoLimit{}, lost)
	want("req-i1", lost)
	if err := s.InsertRun(Run{ID: "skip", InstanceID: "i1", Trigger: "schedule", State: StateSkipped, AppVersion: "1", CreatedAt: reqT0}); err != nil {
		t.Fatal(err)
	}
	want("req-i1", lost)
	if _, err := s.db.Exec(`UPDATE steps SET no_limit = '{'`); err != nil {
		t.Fatal(err)
	}
	want("req-i1") // what cannot be read says nothing
	run("r2", lost)
	// A run of an earlier CuliBox names no record.
	if _, err := s.db.Exec(`INSERT INTO runs (id, instance_id, trigger, state, app_version, needs_hash, created_at) VALUES ('older', 'i1', 'now', 'succeeded', '1', 'h1', 0)`); err != nil {
		t.Fatal(err)
	}
	want("req-i1")
	run("r3", lost)
	want("req-i1", lost)
	insertTrial(t, s, inst("i2", "p", "b"))
	if err := s.InsertRun(Run{ID: "other", InstanceID: "i2", Trigger: TriggerTrial, State: StateRunning, AppVersion: "1", NeedsHash: "h1"}); err != nil {
		t.Fatal(err)
	}
	want("req-i1", lost) // another app's run
	run("r4", NoLimit{})
	want("req-i1")
	if err := s.ReplaceRequest("i1", "req-i1", permission.Void, trialReq("q2", in)); err != nil {
		t.Fatal(err)
	}
	want("q2")
}

// The trials of a record go over to its successor only when both are in trial
// for the same needs, and a replacement that waits for idle sees a run that
// started after the caller looked.
func TestReplaceTakesTrialsAndWaitsForIdle(t *testing.T) {
	s, _ := openTemp(t)
	clockAt(s, reqT0)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	run := func(id, trigger string) {
		t.Helper()
		if err := s.InsertRun(Run{ID: id, InstanceID: "i1", Trigger: trigger, State: StateRunning, AppVersion: "1", NeedsHash: "h1"}); err != nil {
			t.Fatal(err)
		}
	}
	under := func(id, want string) {
		t.Helper()
		if r, err := s.GetRun(id); err != nil || r.RequestID != want {
			t.Errorf("run %s under %q, %v; want %q", id, r.RequestID, err, want)
		}
	}
	run("t1", TriggerTrial)
	idle := Replacement{InstanceID: "i1", LatestID: "req-i1", Old: permission.Void, Request: trialReq("q2", in), Idle: true}
	if err := s.ReplaceRequests([]Replacement{idle}); !errors.Is(err, ErrBusy) {
		t.Fatalf("with a run going: %v; want ErrBusy", err)
	}
	wantState(t, s, "req-i1", permission.Trial)
	take := Replacement{InstanceID: "i1", LatestID: "req-i1", Old: permission.Void, Request: trialReq("q2", in), TakeTrials: true}
	if err := s.ReplaceRequests([]Replacement{take}); err != nil {
		t.Fatal(err)
	}
	under("t1", "q2")
	if err := s.ReplaceRequest("i1", "q2", permission.Void, trialReq("q3", in)); err != nil {
		t.Fatal(err)
	}
	under("t1", "q2")
	// q3 is void: nothing carries its trials on.
	if ok, err := s.MoveRequest("q3", permission.Trial, permission.Void, reqT0); !ok || err != nil {
		t.Fatal(ok, err)
	}
	take.LatestID, take.Request = "q3", trialReq("q4", in)
	if err := s.ReplaceRequests([]Replacement{take}); !errors.Is(err, ErrRequestChanged) {
		t.Errorf("trials of a void record: %v; want ErrRequestChanged", err)
	}
}

// A CuliBox that does not know the table, nor the added columns, finds every
// column it reads in a file this one made, and can still add a run.
func TestOldBinaryStillReadsTheStore(t *testing.T) {
	s, _ := openTemp(t)
	old, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	old.SetMaxOpenConns(1)
	if _, err := old.Exec(schemaV1 + schemaFeedback); err != nil {
		t.Fatal(err)
	}
	want, err := columnsOf(old)
	if err != nil {
		t.Fatal(err)
	}
	have, err := columnsOf(s.db)
	if err != nil {
		t.Fatal(err)
	}
	for table, cols := range want {
		got := have[table]
		if added := map[string]string{"runs": "request_id", "steps": "no_limit"}[table]; added != "" {
			got = slices.DeleteFunc(slices.Clone(got), func(c string) bool { return c == added })
		}
		if !reflect.DeepEqual(got, cols) {
			t.Errorf("table %s has %v, an older CuliBox wants %v", table, have[table], cols)
		}
	}
	insertTrial(t, s, inst("i1", "p", "a"))
	if _, err := s.db.Exec(`INSERT INTO runs (id, instance_id, trigger, state, app_version, needs_hash, created_at)
  VALUES ('old', 'i1', 'trial', 'succeeded', '1', 'h1', 1700000000)`); err != nil {
		t.Errorf("an older CuliBox cannot add a run: %v", err)
	}
	if r, err := s.GetRun("old"); err != nil || r.RequestID != "" {
		t.Errorf("run %+v, %v; want one without a record", r, err)
	}
	if _, err := s.db.Exec(`INSERT INTO steps (run_id, step, attempt, state) VALUES ('old', 'a', 1, 'failed')`); err != nil {
		t.Errorf("an older CuliBox cannot add a step: %v", err)
	}
	if st, err := s.ListSteps("old"); err != nil || len(st) != 1 || st[0].NoLimit != (NoLimit{}) {
		t.Errorf("steps %+v, %v", st, err)
	}
	if !slices.Contains(have["permission_requests"], "extra") {
		t.Errorf("permission_requests has no extra column: %v", have["permission_requests"])
	}
}

func TestRequestRoundTrip(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	r := trialReq("w1", in)
	r.Mode, r.State, r.NeedsHash, r.Term = permission.SingleUse, permission.Waiting, "", ""
	r.Task, r.Reason = "resize", "it is too small"
	r.Power.PaidAPIs = []permission.PaidAPI{{Name: "ce", USDPerRequest: 0.01, PerMonthUSD: 2, PerRunRequests: 20}}
	r.Power.Body = []byte(`{"a":1}`)
	r.Bound = &permission.Binding{Repo: "example/infra", Commit: "c1", Prints: permission.Fingerprints{Plan: "x"}}
	r.EndsAt, r.UsedAt = reqT0.Add(time.Hour), reqT0.Add(time.Minute)
	if err := s.tx(func(tx *sql.Tx) error { return insertRequest(tx, r) }); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRequest("w1")
	if err != nil || !reflect.DeepEqual(got, r) {
		t.Fatalf("round trip:\n got %+v, %v\nwant %+v", got, err, r)
	}
	if _, err := s.GetRequest("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	list, err := s.ListRequests("i1", 0)
	if err != nil || len(list) != 2 || list[0].ID != "w1" || list[1].ID != "req-i1" {
		t.Fatalf("ListRequests = %+v, %v; want newest first", list, err)
	}
	if list, _ := s.ListRequests("i1", 1); len(list) != 1 || list[0].ID != "w1" {
		t.Fatalf("ListRequests limit 1 = %+v", list)
	}
}

// What is stored is what was approved: a power that JSON would change is refused.
func TestAPowerThatWouldChangeIsRefused(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "p", "a")
	r := trialReq("q1", in)
	r.Power.Hosts = []string{"api\xff.example.com"}
	if err := s.InsertInstanceRequest(in, r); err == nil {
		t.Fatal("stored")
	}
}

func TestOneLiveRequest(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	if err := s.tx(func(tx *sql.Tx) error { return insertRequest(tx, trialReq("q2", in)) }); !errors.Is(mapWrite(err), ErrRequestChanged) {
		t.Fatalf("a second live record: %v; want ErrRequestChanged", err)
	}
	if err := s.ReplaceRequest("i1", "req-i1", permission.Void, trialReq("q2", in)); err != nil {
		t.Fatal(err)
	}
	wantState(t, s, "req-i1", permission.Void)
	if n := liveRows(t, s, "i1"); n != 1 {
		t.Fatalf("live records = %d, want 1", n)
	}
	// An older answer: the latest is q2 now.
	if err := s.ReplaceRequest("i1", "req-i1", permission.Void, trialReq("q3", in)); !errors.Is(err, ErrRequestChanged) {
		t.Fatalf("replace of an older record: %v", err)
	}
	if err := s.ReplaceRequest("i1", "", permission.Void, trialReq("q3", in)); !errors.Is(err, ErrRequestChanged) {
		t.Fatalf("replace that saw no record: %v", err)
	}
	// A live record needs a state to end in.
	if err := s.ReplaceRequest("i1", "q2", permission.Approved, trialReq("q3", in)); err == nil {
		t.Fatal("the replaced record stayed live")
	}

	var wg sync.WaitGroup
	errs := make([]error, 20)
	for i := range errs {
		wg.Go(func() { errs[i] = s.ReplaceRequest("i1", "q2", permission.Void, trialReq("n"+string(rune('a'+i)), in)) })
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		if err == nil {
			won++
		} else if !errors.Is(err, ErrRequestChanged) {
			t.Errorf("a loser got %v, want ErrRequestChanged", err)
		}
	}
	if won != 1 || liveRows(t, s, "i1") != 1 {
		t.Fatalf("%d of 20 won, %d live; want 1 and 1", won, liveRows(t, s, "i1"))
	}
}

// An ended record stays as it is when a new one follows, and the new one is
// the latest even when the clock was ahead when the old one was made.
func TestReplaceAfterTheEnd(t *testing.T) {
	s, _ := openTemp(t)
	now := clockAt(s, reqT0)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	approve(t, s, in)
	if ok, err := s.MoveRequest("req-i1", permission.Approved, permission.Ended, reqT0); !ok || err != nil {
		t.Fatal(ok, err)
	}
	*now = reqT0.AddDate(0, 0, -10)
	r := approvedReq("q2", in, "trial-i1", *now)
	r.CreatedAt = *now
	if err := s.ReplaceRequest("i1", "req-i1", permission.Void, r); err != nil {
		t.Fatal(err)
	}
	wantState(t, s, "req-i1", permission.Ended)
	wantApproval(t, s, "i1", "h1", "trial-i1")
	if got, err := s.LatestRequest("i1"); err != nil || got.ID != "q2" {
		t.Fatalf("latest = %+v, %v; want q2", got, err)
	}
	if id, err := s.ClaimRun(claim("r1", "i1", StateRunning)); err != nil || id != "q2" {
		t.Fatalf("claim = %q, %v", id, err)
	}
}

// An approved record is written only for an instance that is approved for the
// same needs on the same trial run.
func TestAnApprovedRecordNeedsTheApproval(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	good := approvedReq("q2", in, "trial-i1", reqT0)
	if err := s.ReplaceRequest("i1", "req-i1", permission.Void, good); !errors.Is(err, ErrRequestChanged) {
		t.Fatalf("not approved: %v", err)
	}
	wantState(t, s, "req-i1", permission.Trial)
	approve(t, s, in)
	for name, change := range map[string]func(*permission.Request){
		"another trial run":  func(r *permission.Request) { r.TrialRun = "other" },
		"another needs hash": func(r *permission.Request) { r.NeedsHash = "h2" },
		"no needs hash":      func(r *permission.Request) { r.NeedsHash = "" },
		"no id":              func(r *permission.Request) { r.ID = "" },
		"no end":             func(r *permission.Request) { r.EndsAt = time.Time{} },
		"no known term":      func(r *permission.Request) { r.Term = "forever" },
		"single use":         func(r *permission.Request) { r.Mode = permission.SingleUse },
		"not live":           func(r *permission.Request) { r.State = permission.Ended },
		"another instance":   func(r *permission.Request) { r.InstanceID = "i2" },
		"another app":        func(r *permission.Request) { r.App = "b" },
	} {
		r := good
		change(&r)
		if err := s.ReplaceRequest("i1", "req-i1", permission.Void, r); err == nil {
			t.Errorf("%s: written", name)
		}
	}
	wantState(t, s, "req-i1", permission.Approved)
	wantApproval(t, s, "i1", "h1", "trial-i1")
	if err := s.InsertInstanceRequest(inst("i2", "p", "b"), approvedReq("q9", inst("i2", "p", "b"), "x", reqT0)); err == nil {
		t.Error("a new instance started approved")
	}
	if _, err := s.GetInstance("i2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the instance was added without its record: %v", err)
	}
}

func TestReplaceRequestsIsOneWrite(t *testing.T) {
	s, _ := openTemp(t)
	clockAt(s, reqT0)
	a, b := inst("i1", "p", "a"), inst("i2", "p", "b")
	insertTrial(t, s, a)
	insertTrial(t, s, b)
	approve(t, s, a)
	rs := []Replacement{
		{InstanceID: "i1", LatestID: "req-i1", Old: permission.Void, Request: approvedReq("n1", a, "trial-i1", reqT0)},
		{InstanceID: "i2", LatestID: "stale", Old: permission.Void, Request: trialReq("n2", b)},
	}
	if err := s.ReplaceRequests(rs); !errors.Is(err, ErrRequestChanged) {
		t.Fatalf("one stale: %v", err)
	}
	wantState(t, s, "req-i1", permission.Approved)
	rs[1].LatestID = "req-i2"
	if err := s.ReplaceRequests(rs); err != nil {
		t.Fatal(err)
	}
	wantState(t, s, "n1", permission.Approved)
	wantState(t, s, "n2", permission.Trial)
	wantApproval(t, s, "i1", "h1", "trial-i1") // another way of signing keeps what the person approved
	wantApproval(t, s, "i2", "", "")
}

func TestMoveRequest(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	if _, err := s.MoveRequest("req-i1", permission.Trial, permission.Approved, reqT0); err == nil {
		t.Error("a move approved a trial")
	}
	if ok, err := s.MoveRequest("req-i1", permission.Approved, permission.Ended, reqT0); ok || err != nil {
		t.Errorf("from another state: %v %v; want false", ok, err)
	}
	if ok, err := s.MoveRequest("nope", permission.Approved, permission.Ended, reqT0); ok || err != nil {
		t.Errorf("unknown id: %v %v; want false", ok, err)
	}
	if ok, err := s.MoveRequest("req-i1", permission.Trial, permission.Stopped, reqT0); !ok || err != nil {
		t.Errorf("stop: %v %v", ok, err)
	}
	for _, to := range []permission.State{permission.Trial, permission.Approved, permission.Void} {
		if _, err := s.MoveRequest("req-i1", permission.Stopped, to, reqT0); err == nil {
			t.Errorf("a stopped record moved to %s", to)
		}
	}
	wantState(t, s, "req-i1", permission.Stopped)
}

// A request for one change is closed and used only by the functions that mark it
// for its audit row.
func TestMoveRequestLeavesWrites(t *testing.T) {
	s, in, _ := writeStore(t)
	for _, id := range []string{"w1", "w2"} {
		ask(t, s, writeReq(id, in))
	}
	say(t, s, yes("w2", reqT0))
	for id, from := range map[string]permission.State{"w1": permission.Waiting, "w2": permission.Approved} {
		for _, to := range []permission.State{permission.Approved, permission.Used, permission.Void, permission.Ended, permission.Stopped, permission.Refused} {
			if ok, err := s.MoveRequest(id, from, to, reqT0); ok || err == nil {
				t.Errorf("from %s to %s: %v, %v", from, to, ok, err)
			}
		}
		wantState(t, s, id, from)
	}
}

func TestDueRequests(t *testing.T) {
	s, _ := openTemp(t)
	clockAt(s, reqT0)
	for _, id := range []string{"i1", "i2", "i3"} {
		insertTrial(t, s, inst(id, "p", id))
	}
	approve(t, s, inst("i1", "p", "i1"))
	forever := approvedReq("q2", inst("i2", "p", "i2"), "trial-i2", reqT0)
	forever.Term, forever.EndsAt = permission.TermUntilStopped, time.Time{}
	approve(t, s, inst("i2", "p", "i2"))
	if err := s.ReplaceRequest("i2", "req-i2", permission.Ended, forever); err != nil {
		t.Fatal(err)
	}
	end := permission.Term90Days.End(reqT0)
	if due, err := s.DueRequests(end.Add(-time.Second)); err != nil || len(due) != 0 {
		t.Fatalf("before the end: %+v %v", due, err)
	}
	due, err := s.DueRequests(end)
	if err != nil || len(due) != 1 || due[0].ID != "req-i1" {
		t.Fatalf("at the end: %+v %v; want req-i1", due, err)
	}
}

func TestClaimNeedsAUsableRequest(t *testing.T) {
	s, _ := openTemp(t)
	now := clockAt(s, reqT0)
	// Both ways to start a run obey one rule.
	try := func(name, instance, trigger, hash, wantID string, want error) {
		t.Helper()
		for i, start := range []func(Run) (string, error){s.ClaimRun, func(r Run) (string, error) { return wantID, s.InsertRun(r) }} {
			r := Run{ID: "run-" + string(rune('a'+i)), InstanceID: instance, Trigger: trigger, State: StateRunning, AppVersion: "1", NeedsHash: hash}
			// Asked ahead, the answer is the same.
			if in, err := s.GetInstance(instance); err != nil || in.Enabled && in.Paused == "" && !errors.Is(s.ClaimRefusal(in, r), want) {
				t.Errorf("%s: ClaimRefusal = %v, %v; want %v", name, s.ClaimRefusal(in, r), err, want)
			}
			id, err := start(r)
			if !errors.Is(err, want) || (want == nil && id != wantID) || (want != nil && i == 0 && id != "") {
				t.Errorf("%s (%d): %q, %v; want %q, %v", name, i, id, err, wantID, want)
			}
			if _, gerr := s.GetRun(r.ID); (gerr == nil) != (want == nil) {
				t.Errorf("%s (%d): run row: %v", name, i, gerr)
			}
			if _, err := s.db.Exec(`DELETE FROM runs`); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Approved the way an older CuliBox does it: there is no record.
	old := inst("i0", "p", "old")
	s.InsertInstance(old)
	s.SetApproval("i0", old.Version, "h1", "t0")
	try("no record", "i0", "schedule", "h1", "", ErrNoRequest)
	try("no record, trial", "i0", TriggerTrial, "h1", "", ErrNoRequest)

	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	for _, trigger := range []string{"schedule", "now", "catch_up"} {
		try("in trial, "+trigger, "i1", trigger, "h1", "", permission.ErrTrialOnly)
	}
	try("in trial, trial", "i1", TriggerTrial, "h1", "req-i1", nil)
	try("in trial, trial of other needs", "i1", TriggerTrial, "h2", "", ErrNotApproved)
	approve(t, s, in)
	try("good", "i1", "schedule", "h1", "req-i1", nil)
	try("other needs", "i1", "schedule", "h2", "", ErrNotApproved)
	try("trial of what is approved", "i1", TriggerTrial, "h1", "", ErrAlreadyApproved)

	*now = reqT0.AddDate(0, 0, -1)
	try("starts tomorrow", "i1", "schedule", "h1", "", permission.ErrNotYet)
	*now = permission.Term90Days.End(reqT0)
	try("ended by date", "i1", "schedule", "h1", "", permission.ErrEnded)
	try("ended by date, trial", "i1", TriggerTrial, "h1", "", permission.ErrEnded)
	*now = reqT0
	s.MoveRequest("req-i1", permission.Approved, permission.Ended, reqT0)
	try("ended by state", "i1", "schedule", "h1", "", permission.ErrEnded)

	// The record has the run's needs, the instance has others.
	other := inst("i2", "p", "b")
	insertTrial(t, s, other)
	approve(t, s, other)
	if _, err := s.db.Exec(`UPDATE instances SET approved_hash = '' WHERE id = 'i2'`); err != nil {
		t.Fatal(err)
	}
	try("a record without the approval", "i2", "schedule", "h1", "", ErrNotApproved)
	if _, err := s.db.Exec(`UPDATE instances SET approved_hash = 'h1', approved_trial_run = 'later' WHERE id = 'i2'`); err != nil {
		t.Fatal(err)
	}
	try("approved again on another trial run", "i2", "schedule", "h1", "", ErrNotApproved)

	if _, err := s.ClaimRun(claim("r9", "i1", StateSkipped)); err == nil {
		t.Error("ClaimRun took a row that is not running")
	}
}

// The project changed since the approval: the trial is claimed under the live
// needs, and its first step pauses the app.
func TestClaimTrialOnDriftedApproval(t *testing.T) {
	s, _ := openTemp(t)
	now := clockAt(s, reqT0)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	approve(t, s, in)
	r := Run{ID: "r1", InstanceID: "i1", Trigger: TriggerTrial, State: StateRunning, AppVersion: "1", NeedsHash: "live-other"}
	if id, err := s.ClaimRun(r); err != nil || id != "req-i1" {
		t.Fatalf("claim = %q, %v", id, err)
	}
	r.State = StateFailed
	s.UpdateRun(r)
	*now = permission.Term90Days.End(reqT0)
	r.ID, r.State = "r2", StateRunning
	if _, err := s.ClaimRun(r); !errors.Is(err, permission.ErrEnded) {
		t.Fatalf("after the end: %v", err)
	}
}

// What was approved for one write is never an app's own approval.
func TestAWriteNeverOpensTheGate(t *testing.T) {
	s, _ := openTemp(t)
	clockAt(s, reqT0)
	in := inst("i1", "p", "a")
	s.InsertInstance(in)
	s.SetApproval("i1", in.Version, "h1", "t1")
	w := approvedReq("w1", in, "t1", reqT0)
	w.Mode = permission.SingleUse
	if err := s.tx(func(tx *sql.Tx) error { return insertRequest(tx, w) }); err != nil {
		t.Fatal(err)
	}
	if r, err := s.LiveRequest("i1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("LiveRequest = %+v, %v", r, err)
	}
	if r, err := s.LatestRequest("i1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("LatestRequest = %+v, %v", r, err)
	}
	for _, trigger := range []string{"schedule", TriggerTrial} {
		if id, err := s.ClaimRun(Run{ID: "r1", InstanceID: "i1", Trigger: trigger, State: StateRunning, NeedsHash: "h1"}); !errors.Is(err, ErrNoRequest) {
			t.Errorf("%s claim = %q, %v; want ErrNoRequest", trigger, id, err)
		}
	}
}

func TestApproveTrialIsOneWrite(t *testing.T) {
	for _, table := range []string{"instances", "permission_requests"} {
		s, _ := openTemp(t)
		in := inst("i1", "p", "a")
		insertTrial(t, s, in)
		if _, err := s.db.Exec(`CREATE TRIGGER fail BEFORE UPDATE ON ` + table + ` BEGIN SELECT RAISE(ABORT, 'no'); END`); err != nil {
			t.Fatal(err)
		}
		if ok, err := s.ApproveTrial("i1", in.Version, "h1", "t1", "you", "culibox", reqT0); ok || err == nil {
			t.Fatalf("%s fails: %v %v", table, ok, err)
		}
		wantState(t, s, "req-i1", permission.Trial)
		wantApproval(t, s, "i1", "", "")
	}
}

func TestApproveTrialStartsTheDaysNow(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	at := reqT0.AddDate(0, 0, 20)
	if ok, err := s.ApproveTrial("i1", in.Version, "h1", "t1", "you", "culibox", at); !ok || err != nil {
		t.Fatal(ok, err)
	}
	r := wantState(t, s, "req-i1", permission.Approved)
	if !r.StartsAt.Equal(at) || !r.ApprovedAt.Equal(at) || !r.EndsAt.Equal(at.AddDate(0, 0, 90)) || !r.CreatedAt.Equal(reqT0) {
		t.Errorf("dates %+v", r)
	}
	if r.TrialRun != "t1" || r.ApprovedBy != "you" || r.ApprovedWhere != "culibox" {
		t.Errorf("approval %+v", r)
	}
	wantApproval(t, s, "i1", "h1", "t1")
}

// ApproveTrial approves only the trial of what is confirmed now.
func TestApproveTrialRefused(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	try := func(name, version, hash, run string) {
		t.Helper()
		if ok, err := s.ApproveTrial("i1", version, hash, run, "you", "culibox", reqT0); ok || err != nil {
			t.Errorf("%s: %v %v; want false", name, ok, err)
		}
		wantApproval(t, s, "i1", "", "")
	}
	try("another version", "2.0.0", "h1", "t1")
	try("another hash", "1.0.0", "h2", "t1")
	try("no hash", "1.0.0", "", "t1")
	try("no trial run", "1.0.0", "h1", "")
	s.SetPaused("i1", "need_reconfirm", "x")
	try("waits for a confirm", "1.0.0", "h1", "t1")
	wantState(t, s, "req-i1", permission.Trial)
	s.SetPaused("i1", "", "")
	// The confirm moved on, the record did not.
	s.SetConfirmed("i1", Confirmed{Version: "1.0.0", ConfirmedNeeds: "{}", NeedsHash: "h2"})
	try("the record is for other needs", "1.0.0", "h2", "t1")
	s.SetEnabled("i1", false)
	try("nothing in trial", "1.0.0", "h2", "t1")
}

func TestVoidClearsTheApproval(t *testing.T) {
	trialConfirm := func(in Instance) Confirmed {
		r := trialReq("new", in)
		return Confirmed{Version: in.Version, ConfirmedNeeds: "{}", NeedsHash: in.NeedsHash, Request: &r, OldRequest: permission.Void}
	}
	for name, write := range map[string]func(*Store, Instance) error{
		"MoveRequest": func(s *Store, in Instance) error {
			_, err := s.MoveRequest("req-i1", permission.Approved, permission.Void, reqT0)
			return err
		},
		"ClearApproval": func(s *Store, in Instance) error { return s.ClearApproval("i1") },
		"SetPausedClearingApproval": func(s *Store, in Instance) error {
			return s.SetPausedClearingApproval("i1", "need_reconfirm", "x")
		},
		"SetPausedIfClearClearingApproval": func(s *Store, in Instance) error {
			_, err := s.SetPausedIfClearClearingApproval("i1", "need_reconfirm", "x")
			return err
		},
		"ReplaceRequest": func(s *Store, in Instance) error {
			return s.ReplaceRequest("i1", "req-i1", permission.Void, trialReq("new", in))
		},
		"SetConfirmed": func(s *Store, in Instance) error { return s.SetConfirmed("i1", trialConfirm(in)) },
		"SetConfirmed with a carry": func(s *Store, in Instance) error {
			c := trialConfirm(in)
			c.CarryApproval = true
			return s.SetConfirmed("i1", c)
		},
		"SetConfirmed with no new record": func(s *Store, in Instance) error {
			c := trialConfirm(in)
			c.Request = nil
			return s.SetConfirmed("i1", c)
		},
	} {
		s, _ := openTemp(t)
		in := inst("i1", "p", "a")
		insertTrial(t, s, in)
		approve(t, s, in)
		if err := write(s, in); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t.Log(name)
		wantState(t, s, "req-i1", permission.Void)
		wantApproval(t, s, "i1", "", "")
	}
}

// Something else paused the app first: that pause stays, and what was approved
// is void all the same.
func TestSetPausedIfClearClearingApprovalKeepsAnEarlierPause(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	approve(t, s, in)
	s.SetPaused("i1", "budget_ceiling", "limit")
	if done, err := s.SetPausedIfClearClearingApproval("i1", "need_reconfirm", "x"); done || err != nil {
		t.Fatalf("%v %v; want no new pause", done, err)
	}
	if got, _ := s.GetInstance("i1"); got.Paused != "budget_ceiling" || got.PauseReason != "limit" {
		t.Fatalf("pause %+v", got)
	}
	wantState(t, s, "req-i1", permission.Void)
	wantApproval(t, s, "i1", "", "")
	if done, err := s.SetPausedIfClearClearingApproval("nope", "need_reconfirm", "x"); done || err != nil {
		t.Fatalf("unknown id: %v %v", done, err)
	}
}

// A pause for something else than a change of what is asked leaves the record.
func TestAPlainPauseKeepsTheRecord(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	approve(t, s, in)
	s.SetPausedIfClear("i1", "budget_ceiling", "x")
	s.SetPaused("i1", "need_reconfirm", "x")
	wantState(t, s, "req-i1", permission.Approved)
	wantApproval(t, s, "i1", "h1", "trial-i1")
}

func TestTurnOffStopsTheRecord(t *testing.T) {
	off, on := false, true
	for name, turnOff := range map[string]func(*Store, Instance) error{
		"SetEnabled": func(s *Store, in Instance) error { return s.SetEnabled("i1", false) },
		"SetConfirmed": func(s *Store, in Instance) error {
			return s.SetConfirmed("i1", Confirmed{Version: in.Version, ConfirmedNeeds: "{}", NeedsHash: "h1", Enabled: &off})
		},
		"UpdateInstance": func(s *Store, in Instance) error { in.Enabled = false; return s.UpdateInstance(in) },
	} {
		t.Log(name)
		s, _ := openTemp(t)
		clockAt(s, reqT0)
		in := inst("i1", "p", "a")
		insertTrial(t, s, in)
		approve(t, s, in)
		if err := turnOff(s, in); err != nil {
			t.Fatal(err)
		}
		wantState(t, s, "req-i1", permission.Stopped)
		wantApproval(t, s, "i1", "h1", "trial-i1")
		// On again by itself brings nothing back.
		s.SetEnabled("i1", true)
		if _, err := s.ClaimRun(claim("r1", "i1", StateRunning)); !errors.Is(err, ErrNotApproved) {
			t.Fatalf("on again: %v", err)
		}
		// With a new record it runs again, on the approval it kept.
		r := approvedReq("q2", in, "trial-i1", reqT0)
		if err := s.SetConfirmed("i1", Confirmed{Version: in.Version, ConfirmedNeeds: "{}", NeedsHash: "h1", Enabled: &on, Request: &r}); err != nil {
			t.Fatal(err)
		}
		wantState(t, s, "req-i1", permission.Stopped)
		if id, err := s.ClaimRun(claim("r1", "i1", StateRunning)); err != nil || id != "q2" {
			t.Fatalf("turned on again: %q %v", id, err)
		}
	}
}

func TestDeleteInstanceRemovesRecords(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	insertTrial(t, s, inst("i2", "p", "b"))
	if err := s.DeleteInstance("i1", "2026-12"); err != nil {
		t.Fatal(err)
	}
	if list, err := s.ListRequests("i1", 0); err != nil || len(list) != 0 {
		t.Fatalf("records left: %+v %v", list, err)
	}
	wantState(t, s, "req-i2", permission.Trial)
}

// A confirm that asks for the same or less: the old record is void, the new
// one is approved with the same dates, and the approval moves with it.
func TestConfirmCarriesTheRecord(t *testing.T) {
	s, _ := openTemp(t)
	clockAt(s, reqT0)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	next := in
	next.NeedsHash = "h2"
	r := approvedReq("q2", next, "trial-i1", reqT0)
	c := Confirmed{Version: "1.1.0", ConfirmedNeeds: "{}", NeedsHash: "h2", CarryApproval: true, Request: &r, OldRequest: permission.Void}
	// Still in trial: there is no approval to carry.
	if err := s.SetConfirmed("i1", c); !errors.Is(err, ErrRequestChanged) {
		t.Fatalf("carried a trial: %v", err)
	}
	if got, _ := s.GetInstance("i1"); got.NeedsHash != "h1" || got.Version != "1.0.0" {
		t.Fatalf("a refused confirm was stored: %+v", got)
	}
	approve(t, s, in)
	bad := c
	bad.OldRequest = ""
	if err := s.SetConfirmed("i1", bad); err == nil {
		t.Fatal("a new record beside a live one")
	}
	if err := s.SetConfirmed("i1", c); err != nil {
		t.Fatal(err)
	}
	wantState(t, s, "req-i1", permission.Void)
	if got := wantState(t, s, "q2", permission.Approved); !got.EndsAt.Equal(r.EndsAt) {
		t.Fatalf("end %v, want %v", got.EndsAt, r.EndsAt)
	}
	wantApproval(t, s, "i1", "h2", "trial-i1")
	// A record for other needs than the confirm.
	r.ID = "q3"
	c.NeedsHash = "h3"
	if err := s.SetConfirmed("i1", c); err == nil {
		t.Fatal("a record for other needs than the confirmed ones")
	}
}

// An app update keeps the record and moves what it reads, never whose
// credentials it uses.
func TestMoveReads(t *testing.T) {
	s, _ := openTemp(t)
	now := clockAt(s, reqT0)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	less := testPower("ce:Get")
	c := Confirmed{Version: "1.1.0", ConfirmedNeeds: "{}", NeedsHash: "h2", CarryApproval: true, MoveReads: &less}
	if err := s.SetConfirmed("i1", c); !errors.Is(err, ErrRequestChanged) {
		t.Fatalf("in trial: %v", err)
	}
	approve(t, s, in)
	before := wantState(t, s, "req-i1", permission.Approved)

	more, role, account, narrowed := testPower("ce:Get", "s3:Get"), testPower("ce:Get"), testPower("ce:Get"), testPower("ce:Get")
	role.Targets[0].Identity = "other"
	account.Targets[0].Account = "111122223333"
	narrowed.Targets[0].NarrowedBy = permission.NotNarrowed
	for name, p := range map[string]permission.Power{"an action more": more, "another identity": role, "another account": account, "another narrowing": narrowed} {
		bad := c
		bad.MoveReads = &p
		if err := s.SetConfirmed("i1", bad); !errors.Is(err, permission.ErrOtherPower) {
			t.Errorf("%s: %v; want ErrOtherPower", name, err)
		}
	}
	bad := c
	bad.CarryApproval = false
	if err := s.SetConfirmed("i1", bad); err == nil {
		t.Error("moved the record without the approval")
	}
	*now = before.EndsAt
	if err := s.SetConfirmed("i1", c); !errors.Is(err, ErrRequestChanged) {
		t.Errorf("after the end: %v", err)
	}
	*now = reqT0
	wantApproval(t, s, "i1", "h1", "trial-i1")

	if err := s.SetConfirmed("i1", c); err != nil {
		t.Fatal(err)
	}
	want := before
	want.NeedsHash, want.Power = "h2", less
	if got := wantState(t, s, "req-i1", permission.Approved); !reflect.DeepEqual(got, want) {
		t.Fatalf("record:\n got %+v\nwant %+v", got, want)
	}
	wantApproval(t, s, "i1", "h2", "trial-i1")
	r := claim("r1", "i1", StateRunning)
	r.NeedsHash = "h2"
	if id, err := s.ClaimRun(r); err != nil || id != "req-i1" {
		t.Fatalf("claim = %q %v", id, err)
	}
}

// What takes power away works on a record that cannot be read; what would use
// it is refused.
func TestAnUnreadableRecordCanStillBeStopped(t *testing.T) {
	s, _ := openTemp(t)
	clockAt(s, reqT0)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	approve(t, s, in)
	if _, err := s.db.Exec(`UPDATE permission_requests SET power = '{', extra = 'x'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimRun(claim("r1", "i1", StateRunning)); err == nil {
		t.Fatal("claimed under a record that cannot be read")
	}
	if err := s.SetEnabled("i1", false); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := s.db.QueryRow(`SELECT state FROM permission_requests`).Scan(&state); err != nil || state != "stopped" {
		t.Fatalf("state %q %v", state, err)
	}
}

// An older CuliBox cleared the approval and stored another confirm; it does not
// know the record, which still says approved. The app does not hold it any more.
func TestATrialNeedsTheApprovalItDriftedFrom(t *testing.T) {
	for name, change := range map[string]string{
		"approval cleared, other needs confirmed": `UPDATE instances SET approved_hash = '', approved_trial_run = NULL, needs_hash = 'h2'`,
		"approval cleared":                        `UPDATE instances SET approved_hash = '', approved_trial_run = NULL`,
		"other needs confirmed":                   `UPDATE instances SET needs_hash = 'h2'`,
		"approval and needs moved":                `UPDATE instances SET approved_hash = 'h3', needs_hash = 'h3'`,
		"approved again on another trial":         `UPDATE instances SET approved_trial_run = 'later'`,
	} {
		s, _ := openTemp(t)
		clockAt(s, reqT0)
		in := inst("i1", "p", "a")
		insertTrial(t, s, in)
		approve(t, s, in)
		if _, err := s.db.Exec(change); err != nil {
			t.Fatal(err)
		}
		r := Run{ID: "r1", InstanceID: "i1", Trigger: TriggerTrial, State: StateRunning, AppVersion: "1", NeedsHash: "h2"}
		if id, err := s.ClaimRun(r); id != "" || !errors.Is(err, ErrNotApproved) {
			t.Errorf("%s: claim = %q, %v; want ErrNotApproved", name, id, err)
		}
	}
}

// A damaged record hides no other one, and can be ended like the rest.
func TestADamagedRecordHidesNoOther(t *testing.T) {
	for name, damage := range map[string]string{
		"power":    `UPDATE permission_requests SET power = '{' WHERE id = 'req-i1'`,
		"bound_to": `UPDATE permission_requests SET bound_to = '{' WHERE id = 'req-i1'`,
		"a time":   `UPDATE permission_requests SET created_at = 'x' WHERE id = 'req-i1'`,
	} {
		s, _ := openTemp(t)
		clockAt(s, reqT0)
		for _, id := range []string{"i1", "i2"} {
			insertTrial(t, s, inst(id, "p", id))
			approve(t, s, inst(id, "p", id))
		}
		if _, err := s.db.Exec(damage); err != nil {
			t.Fatal(err)
		}
		due, err := s.DueRequests(permission.Term90Days.End(reqT0))
		if err == nil || len(due) != 2 {
			t.Fatalf("%s: DueRequests = %+v, %v; want both and an error", name, due, err)
		}
		want := permission.Request{ID: "req-i1", InstanceID: "i1", Mode: permission.Reusable, State: permission.Approved}
		if !reflect.DeepEqual(due[0], want) {
			t.Errorf("%s: damaged record = %+v, want %+v", name, due[0], want)
		}
		if due[1].ID != "req-i2" || due[1].Power.Format == "" {
			t.Errorf("%s: good record = %+v", name, due[1])
		}
		for _, r := range due {
			if ok, err := s.MoveRequest(r.ID, permission.Approved, permission.Ended, reqT0); !ok || err != nil {
				t.Errorf("%s: ending %s: %v %v", name, r.ID, ok, err)
			}
		}
		if list, err := s.ListRequests("i1", 0); err == nil || len(list) != 1 || list[0].State != permission.Ended {
			t.Errorf("%s: ListRequests = %+v, %v; want the damaged one and an error", name, list, err)
		}
		if r, err := s.LatestRequest("i1"); err == nil || r.ID != "" {
			t.Errorf("%s: LatestRequest = %+v, %v; want only an error", name, r, err)
		}
	}
}

// An older CuliBox updated the app: it moved both hashes of the instance and
// left the record. The record follows if it covers what the app reads now.
func TestMoveReadsAfterAnOlderCuliBoxMovedTheApproval(t *testing.T) {
	s, _ := openTemp(t)
	clockAt(s, reqT0)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	approve(t, s, in)
	if _, err := s.db.Exec(`UPDATE instances SET version = '1.1.0', needs_hash = 'h2',
  approved_hash = CASE WHEN approved_hash <> '' AND approved_hash = needs_hash THEN 'h2' ELSE approved_hash END`); err != nil {
		t.Fatal(err)
	}
	r := claim("r1", "i1", StateRunning)
	r.NeedsHash = "h2"
	if _, err := s.ClaimRun(r); !errors.Is(err, ErrNotApproved) {
		t.Fatalf("before the record moved: %v", err)
	}
	less, more := testPower("ce:Get"), testPower("s3:Get")
	c := Confirmed{Version: "1.1.0", ConfirmedNeeds: "{}", NeedsHash: "h2", CarryApproval: true, MoveReads: &more}
	if err := s.SetConfirmed("i1", c); !errors.Is(err, permission.ErrOtherPower) {
		t.Fatalf("more than approved: %v", err)
	}
	c.MoveReads = &less
	if err := s.SetConfirmed("i1", c); err != nil {
		t.Fatal(err)
	}
	wantApproval(t, s, "i1", "h2", "trial-i1")
	if id, err := s.ClaimRun(r); err != nil || id != "req-i1" {
		t.Fatalf("claim = %q, %v", id, err)
	}
}

// Without the approval the record rests on, an update moves nothing.
func TestMoveReadsNeedsTheApprovalOfTheRecord(t *testing.T) {
	for name, change := range map[string]string{
		"approved again on another trial": `UPDATE instances SET approved_trial_run = 'later'`,
		"approval cleared":                `UPDATE instances SET approved_hash = ''`,
		"other needs confirmed":           `UPDATE instances SET needs_hash = 'h3'`,
	} {
		s, _ := openTemp(t)
		clockAt(s, reqT0)
		in := inst("i1", "p", "a")
		insertTrial(t, s, in)
		approve(t, s, in)
		if _, err := s.db.Exec(change); err != nil {
			t.Fatal(err)
		}
		p := testPower("ce:Get")
		if err := s.SetConfirmed("i1", Confirmed{Version: "1.1.0", ConfirmedNeeds: "{}", NeedsHash: "h2", CarryApproval: true, MoveReads: &p}); !errors.Is(err, ErrRequestChanged) {
			t.Errorf("%s: %v; want ErrRequestChanged", name, err)
		}
	}
}

func TestNarrowRequest(t *testing.T) {
	s, _ := openTemp(t)
	clockAt(s, reqT0)
	in := inst("i1", "p", "a")
	r := permission.Request{ID: "req-i1", InstanceID: in.ID, Project: in.Project, App: in.App, Mode: permission.Reusable, State: permission.Trial,
		Term: permission.Term90Days, NeedsHash: in.NeedsHash, Power: testPower("ce:Get")}
	r.Power.Targets[0].NarrowedBy = permission.NotNarrowed
	conn := r.Power.Targets[0].Connection
	if err := s.InsertInstanceRequest(in, r); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][2]string{{"none", conn}, {"req-i1", "other"}} {
		if ok, err := s.NarrowRequest(bad[0], bad[1]); ok || err != nil {
			t.Errorf("%v: %v %v", bad, ok, err)
		}
	}
	if ok, err := s.NarrowRequest("req-i1", conn); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	r.Power.Targets[0].NarrowedBy = permission.PerTask
	if got, err := s.GetRequest("req-i1"); err != nil || !reflect.DeepEqual(got.Power, r.Power) || got.State != permission.Trial {
		t.Errorf("record %+v, %v", got, err)
	}
	if ok, err := s.NarrowRequest("req-i1", conn); ok || err != nil {
		t.Errorf("again: %v %v", ok, err)
	}
}

// A time no record can have is damage, not a date.
func TestATimeOutOfRangeIsDamage(t *testing.T) {
	s, _ := openTemp(t)
	clockAt(s, reqT0)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	approve(t, s, in)
	for _, set := range []string{"starts_at = -1", "ends_at = -1", "ends_at = 253402300800", "ends_at = 9223372036854775807", "created_at = -5"} {
		if _, err := s.db.Exec(`UPDATE permission_requests SET created_at = 1, starts_at = 1800000000, ends_at = 0, term = 'until_stopped'`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GetRequest("req-i1"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE permission_requests SET ` + set); err != nil {
			t.Fatal(err)
		}
		if r, err := s.GetRequest("req-i1"); err == nil {
			t.Errorf("%s: read as %+v", set, r)
		}
		if _, err := s.ClaimRun(claim("r1", "i1", StateRunning)); err == nil {
			t.Fatalf("%s: claimed", set)
		}
	}
}

// A record that names no format says nothing about what it allows.
func TestAPowerWithoutAFormat(t *testing.T) {
	s, _ := openTemp(t)
	clockAt(s, reqT0)
	in := inst("i1", "p", "a")
	r := trialReq("q1", in)
	r.Power = permission.Power{}
	if err := s.InsertInstanceRequest(in, r); err == nil {
		t.Fatal("stored")
	}
	insertTrial(t, s, in)
	if _, err := s.db.Exec(`UPDATE permission_requests SET power = '{}'`); err != nil {
		t.Fatal(err)
	}
	trial := claim("r1", "i1", StateRunning)
	trial.Trigger = TriggerTrial
	if _, err := s.ClaimRun(trial); !errors.Is(err, ErrNotApproved) {
		t.Errorf("trial: %v; want ErrNotApproved", err)
	}
	approve(t, s, in)
	if _, err := s.ClaimRun(claim("r1", "i1", StateRunning)); !errors.Is(err, ErrNotApproved) {
		t.Errorf("run: %v; want ErrNotApproved", err)
	}
}

// A record in trial is for the needs the instance is confirmed with, however it
// is written.
func TestATrialRecordIsForTheConfirmedNeeds(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "p", "a")
	other := trialReq("q2", in)
	other.NeedsHash = "h2"
	if err := s.InsertInstanceRequest(in, other); err == nil {
		t.Fatal("InsertInstanceRequest wrote a record for other needs")
	}
	if _, err := s.GetInstance("i1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the instance was added without its record: %v", err)
	}
	insertTrial(t, s, in)
	if err := s.ReplaceRequest("i1", "req-i1", permission.Void, other); !errors.Is(err, ErrRequestChanged) {
		t.Errorf("ReplaceRequest: %v; want ErrRequestChanged", err)
	}
	if err := s.SetConfirmed("i1", Confirmed{Version: "1.0.0", ConfirmedNeeds: "{}", NeedsHash: "h1", Request: &other, OldRequest: permission.Void}); err == nil {
		t.Error("SetConfirmed wrote a record for other needs")
	}
	wantState(t, s, "req-i1", permission.Trial)
}

func TestSettleApprovalNeedsTheWholeApproval(t *testing.T) {
	for name, change := range map[string]string{
		"nothing changed":          ``,
		"turned off":               `UPDATE instances SET enabled = 0`,
		"other needs confirmed":    `UPDATE instances SET needs_hash = 'h2'`,
		"another approval":         `UPDATE instances SET approved_hash = 'h2', needs_hash = 'h2'`,
		"approved on another run":  `UPDATE instances SET approved_trial_run = 'later'`,
		"approved on no trial run": `UPDATE instances SET approved_trial_run = NULL`,
	} {
		s, _ := openTemp(t)
		in := inst("i1", "p", "a")
		insertTrial(t, s, in)
		approve(t, s, in)
		if _, err := s.db.Exec(change); err != nil {
			t.Fatal(err)
		}
		r := approvedReq("q2", in, "trial-i1", reqT0)
		err := s.tx(func(tx *sql.Tx) error { return settleApproval(tx, "i1", permission.Void, &r) })
		if change == "" && err != nil || change != "" && !errors.Is(err, ErrRequestChanged) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// extra belongs to a later CuliBox: no write of this one changes it.
func TestExtraSurvivesEveryWrite(t *testing.T) {
	const extra = `{"later": {"a": 1}}`
	less := testPower("ce:Get")
	next := inst("i1", "p", "a")
	next.NeedsHash = "h2"
	for name, write := range map[string]func(*Store) error{
		"ReplaceRequest": func(s *Store) error {
			return s.ReplaceRequest("i1", "req-i1", permission.Void, trialReq("q2", inst("i1", "p", "a")))
		},
		"MoveRequest": func(s *Store) error {
			_, err := s.MoveRequest("req-i1", permission.Approved, permission.Ended, reqT0)
			return err
		},
		"MoveReads": func(s *Store) error {
			return s.SetConfirmed("i1", Confirmed{Version: "1", ConfirmedNeeds: "{}", NeedsHash: "h2", CarryApproval: true, MoveReads: &less})
		},
		"SetConfirmed": func(s *Store) error {
			r := trialReq("q2", next)
			return s.SetConfirmed("i1", Confirmed{Version: "1", ConfirmedNeeds: "{}", NeedsHash: "h2", Request: &r, OldRequest: permission.Void})
		},
		"SetEnabled":                func(s *Store) error { return s.SetEnabled("i1", false) },
		"UpdateInstance":            func(s *Store) error { in := next; in.Enabled = false; return s.UpdateInstance(in) },
		"ClearApproval":             func(s *Store) error { return s.ClearApproval("i1") },
		"SetPausedClearingApproval": func(s *Store) error { return s.SetPausedClearingApproval("i1", "need_reconfirm", "x") },
		"SetPausedIfClearClearingApproval": func(s *Store) error {
			_, err := s.SetPausedIfClearClearingApproval("i1", "need_reconfirm", "x")
			return err
		},
	} {
		s, _ := openTemp(t)
		clockAt(s, reqT0)
		in := inst("i1", "p", "a")
		insertTrial(t, s, in)
		if _, err := s.db.Exec(`UPDATE permission_requests SET extra = ?`, extra); err != nil {
			t.Fatal(err)
		}
		approve(t, s, in) // ApproveTrial is a write too
		before := wantState(t, s, "req-i1", permission.Approved)
		if err := write(s); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if after, err := s.GetRequest("req-i1"); err != nil || reflect.DeepEqual(after, before) {
			t.Errorf("%s: the write did not change the record: %v", name, err)
		}
		var got string
		if err := s.db.QueryRow(`SELECT extra FROM permission_requests WHERE id = 'req-i1'`).Scan(&got); err != nil || got != extra {
			t.Errorf("%s: extra = %q, %v", name, got, err)
		}
	}
}

// Two live records of one app, written by something else while the index was
// gone: which one the person gave is not known, so the store does not open.
func TestOpenRefusesTwoLiveRecords(t *testing.T) {
	s, path := openTemp(t)
	in := inst("i1", "p", "a")
	insertTrial(t, s, in)
	if _, err := s.db.Exec(`DROP INDEX permission_requests_one_live`); err != nil {
		t.Fatal(err)
	}
	if err := s.tx(func(tx *sql.Tx) error { return insertRequest(tx, trialReq("q2", in)) }); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s2, err := Open(path)
	if err == nil {
		s2.Close()
		t.Fatal("opened")
	}
	for _, part := range []string{path, "more than one live approval", "move it aside", "the app folders it had are kept"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("Open = %v; want %q in it", err, part)
		}
	}
	if s2 != nil {
		t.Error("Open returned a store with its error")
	}
}
