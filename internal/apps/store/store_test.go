package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/datacompat"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "apps", "apps.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func inst(id, project, app string) Instance {
	return Instance{
		ID: id, Project: project, App: app, Version: "1.0.0", Enabled: true,
		ConfirmedNeeds: "{}", NeedsHash: "h1", ScheduleHHMM: "06:30",
		CreatedAt: time.Unix(1_700_000_000, 0),
	}
}

// insertApproved adds the instance approved for its needs hash (E5), so a run
// that is not a trial may claim it under that hash.
func insertApproved(t *testing.T, s *Store, in Instance) {
	t.Helper()
	if err := s.InsertInstance(in); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.SetApproval(in.ID, in.Version, in.NeedsHash, "trial-"+in.ID); !ok || err != nil {
		t.Fatalf("SetApproval(%s) = %v %v", in.ID, ok, err)
	}
}

func tableNames(t *testing.T, db *sql.DB) map[string]bool {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]bool{}
	for rows.Next() {
		var n string
		rows.Scan(&n)
		got[n] = true
	}
	return got
}

func TestOpenCreatesSchemaV1(t *testing.T) {
	s, path := openTemp(t)
	// Touch the database so -wal and -shm exist.
	if err := s.InsertInstance(inst("i1", "p", "a")); err != nil {
		t.Fatal(err)
	}
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != 1 {
		t.Fatalf("user_version = %d, %v; want 1", v, err)
	}
	tables := tableNames(t, s.db)
	for _, n := range []string{"instances", "runs", "steps", "ledger"} {
		if !tables[n] {
			t.Errorf("table %s missing", n)
		}
	}
	for _, n := range []string{"problems", "run_now_log"} {
		if tables[n] {
			t.Errorf("table %s must not exist (R12)", n)
		}
	}
	var narrowed int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('steps') WHERE name='narrowed' AND "notnull"=1 AND dflt_value='1'`).Scan(&narrowed); err != nil || narrowed != 1 {
		t.Errorf("steps.narrowed NOT NULL DEFAULT 1 missing")
	}
	for _, f := range []string{path, path + "-wal", path + "-shm"} {
		fi, err := os.Stat(f)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %o, want 600", f, fi.Mode().Perm())
		}
	}
	if fi, err := os.Stat(filepath.Dir(path)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("data dir mode: %v %v", fi, err)
	}
}

func TestOpenTightensLooseModes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "apps.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.InsertInstance(inst("i1", "p", "a"))
	os.Chmod(path, 0o644)
	os.Chmod(path+"-wal", 0o644)
	s.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	for _, f := range []string{path, path + "-wal", path + "-shm"} {
		if fi, err := os.Stat(f); err == nil && fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %o after reopen", f, fi.Mode().Perm())
		}
	}
}

func TestReopenKeepsRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "apps.db")
	s, _ := Open(path)
	s.InsertInstance(inst("i1", "p", "a"))
	s.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.GetInstance("i1")
	if err != nil || got.Project != "p" {
		t.Fatalf("GetInstance after reopen: %+v %v", got, err)
	}
}

func TestNewerSchemaRefusesWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "apps.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InsertInstance(inst("i1", "p", "a")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err = Open(path)
	if !errors.Is(err, datacompat.ErrNewer) {
		t.Fatalf("Open err = %v, want datacompat.ErrNewer", err)
	}
	if s == nil {
		t.Fatal("Open returned no store; reads must still work")
	}
	defer s.Close()
	if !s.ReadOnly() {
		t.Error("ReadOnly() = false")
	}
	if got, err := s.GetInstance("i1"); err != nil || got.ID != "i1" {
		t.Errorf("read on newer schema: %+v %v", got, err)
	}
	if err := s.InsertInstance(inst("i2", "p", "b")); !errors.Is(err, datacompat.ErrNewer) {
		t.Errorf("write err = %v, want ErrNewer", err)
	}
	if err := s.InsertRun(Run{ID: "r", InstanceID: "i1", Trigger: "now", State: StateRunning, AppVersion: "1"}); !errors.Is(err, datacompat.ErrNewer) {
		t.Errorf("InsertRun err = %v, want ErrNewer", err)
	}
	if err := s.AddLedger("i1", "2026-12", "ce", 1, 0.01); !errors.Is(err, datacompat.ErrNewer) {
		t.Errorf("AddLedger err = %v, want ErrNewer", err)
	}
	if _, err := s.MarkOrphansCrashed(time.Now()); !errors.Is(err, datacompat.ErrNewer) {
		t.Errorf("MarkOrphansCrashed err = %v, want ErrNewer", err)
	}
	s.Close()
	// Nothing was written: the version is still 99 and there is no second row.
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v, n int
	db.QueryRow(`PRAGMA user_version`).Scan(&v)
	db.QueryRow(`SELECT COUNT(*) FROM instances`).Scan(&n)
	if v != 99 || n != 1 {
		t.Errorf("version %d rows %d, want 99 and 1", v, n)
	}
}

func TestInstanceKeyUnique(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.InsertInstance(inst("i1", "proj", "app")); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertInstance(inst("i2", "proj", "app")); !errors.Is(err, ErrExists) {
		t.Errorf("second (project, app) err = %v, want ErrExists", err)
	}
	if err := s.InsertInstance(inst("i1", "other", "app")); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate id err = %v, want ErrExists", err)
	}
	if err := s.InsertInstance(inst("i3", "proj", "app2")); err != nil {
		t.Errorf("different app in the same project: %v", err)
	}
	if err := s.InsertInstance(inst("i4", "proj2", "app")); err != nil {
		t.Errorf("same app in another project: %v", err)
	}
}

func TestInstanceCRUD(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "proj", "app")
	in.Params = `{"a":1}`
	in.Picks = `{"aws":"main"}`
	in.SourcesOn = `["aws"]`
	in.Acks = `{"sso":"d1"}`
	in.CeilingOverride = `{"month":"2026-12"}`
	if err := s.InsertInstance(in); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetInstance("i1")
	if err != nil {
		t.Fatal(err)
	}
	if got != in {
		t.Errorf("round trip:\n got %+v\nwant %+v", got, in)
	}
	byKey, err := s.FindInstance("proj", "app")
	if err != nil || byKey.ID != "i1" {
		t.Errorf("FindInstance = %+v %v", byKey, err)
	}
	if _, err := s.FindInstance("proj", "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("FindInstance missing err = %v", err)
	}
	if _, err := s.GetInstance("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetInstance missing err = %v", err)
	}

	// Defaults for the JSON columns.
	bare := inst("i2", "proj", "app2")
	s.InsertInstance(bare)
	g2, _ := s.GetInstance("i2")
	if g2.Params != "{}" || g2.Picks != "{}" || g2.SourcesOn != "[]" || g2.CeilingOverride != "{}" || g2.Acks != "{}" {
		t.Errorf("defaults: %+v", g2)
	}

	got.Enabled = false
	got.Paused = "need_reconfirm"
	got.PauseReason = "needs changed"
	got.Version = "1.1.0"
	got.StateVersion = "2"
	got.ScheduleHHMM = "07:00"
	got.Params = `{"a":2}`
	if err := s.UpdateInstance(got); err != nil {
		t.Fatal(err)
	}
	again, _ := s.GetInstance("i1")
	if again != got {
		t.Errorf("after update:\n got %+v\nwant %+v", again, got)
	}
	if err := s.UpdateInstance(inst("zzz", "x", "y")); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateInstance missing err = %v", err)
	}
	// Moving onto another instance's (project, app) is the unique key again.
	clash := again
	clash.Project, clash.App = "proj", "app2"
	if err := s.UpdateInstance(clash); !errors.Is(err, ErrExists) {
		t.Errorf("update onto taken key err = %v", err)
	}

	list, err := s.ListInstances()
	if err != nil || len(list) != 2 {
		t.Fatalf("ListInstances = %d %v", len(list), err)
	}
}

func TestDeleteInstanceRemovesItsRows(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "p", "a"))
	s.InsertInstance(inst("i2", "p", "b"))
	s.InsertRun(Run{ID: "r1", InstanceID: "i1", Trigger: "now", State: StateSucceeded, AppVersion: "1"})
	s.InsertStep(Step{RunID: "r1", Step: "s", Attempt: 1, State: StateSucceeded})
	s.AddLedger("i1", "2026-12", "ce", 1, 0.01)
	s.AddLedger("i1", "2026-11", "ce", 1, 0.01) // an older month goes with it; this month's is kept (ledgercarry_test.go)
	s.InsertRun(Run{ID: "r2", InstanceID: "i2", Trigger: "now", State: StateSucceeded, AppVersion: "1"})
	if err := s.DeleteInstance("i1", "2026-12"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetInstance("i1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("i1 still there: %v", err)
	}
	for table, want := range map[string]int{"runs": 1, "steps": 0, "ledger": 1} {
		var n int
		s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n)
		if n != want {
			t.Errorf("%s rows = %d, want %d", table, n, want)
		}
	}
	if err := s.DeleteInstance("i1", "2026-12"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete err = %v", err)
	}
}

func TestDeleteInstanceRefusedWhileRunning(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	s.InsertRun(Run{ID: "r1", InstanceID: "i1", Trigger: "now", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
	if err := s.DeleteInstance("i1", "2026-12"); !errors.Is(err, ErrBusy) {
		t.Errorf("delete while running err = %v, want ErrBusy", err)
	}
	if _, err := s.GetInstance("i1"); err != nil {
		t.Errorf("instance vanished: %v", err)
	}
}

func TestInsertRunIsTheClaim(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	insertApproved(t, s, inst("i2", "p", "b"))
	run := func(id, inst string) Run {
		return Run{ID: id, InstanceID: inst, Trigger: "schedule", State: StateRunning, AppVersion: "1", NeedsHash: "h1"}
	}
	if err := s.InsertRun(run("r1", "i1")); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertRun(run("r2", "i1")); !errors.Is(err, ErrBusy) {
		t.Errorf("second running run for the same instance err = %v, want ErrBusy", err)
	}
	if err := s.InsertRun(run("r1", "i2")); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate run id err = %v, want ErrExists", err)
	}
	if err := s.InsertRun(run("r3", "i2")); err != nil {
		t.Errorf("another instance may run at once: %v", err)
	}
	// A skipped row never claims, so it may sit beside a running run.
	skipped := Run{ID: "r4", InstanceID: "i1", Trigger: "schedule", Slot: time.Unix(1_700_000_100, 0),
		State: StateSkipped, Class: ClassSkippedOverlap, Reason: "the previous run was still going", AppVersion: "1"}
	if err := s.InsertRun(skipped); err != nil {
		t.Errorf("skipped row beside a running run: %v", err)
	}
	// After the run ends, the instance can be claimed again.
	r1, _ := s.GetRun("r1")
	r1.State, r1.EndedAt = StateSucceeded, time.Unix(1_700_000_200, 0)
	if err := s.UpdateRun(r1); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertRun(run("r5", "i1")); err != nil {
		t.Errorf("claim after the first run ended: %v", err)
	}
	// Re-opening a finished run to running while another runs is the same refusal.
	r1.State = StateRunning
	if err := s.UpdateRun(r1); !errors.Is(err, ErrBusy) {
		t.Errorf("UpdateRun to running beside a running run err = %v, want ErrBusy", err)
	}
}

func TestInsertRunClaimIsAtomicUnderRace(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	var wg sync.WaitGroup
	var mu sync.Mutex
	won, busy := 0, 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := s.InsertRun(Run{ID: "r" + string(rune('a'+i)), InstanceID: "i1", Trigger: "now", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				won++
			case errors.Is(err, ErrBusy):
				busy++
			default:
				t.Errorf("unexpected err: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if won != 1 || busy != 7 {
		t.Errorf("won %d busy %d, want 1 and 7", won, busy)
	}
}

func TestRunRoundTripAndUpdate(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	r := Run{
		ID: "r1", InstanceID: "i1", Trigger: "catch_up", Slot: time.Unix(1_700_000_000, 0),
		State: StateRunning, AppVersion: "1.0.0", NeedsHash: "h1", CreatedAt: time.Unix(1_700_000_010, 0),
		StartedAt: time.Unix(1_700_000_011, 0),
	}
	if err := s.InsertRun(r); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRun("r1")
	if err != nil {
		t.Fatal(err)
	}
	r.PromptVersions, r.Tunnels, r.PaidRequests = "{}", "{}", "{}"
	if got != r {
		t.Errorf("round trip:\n got %+v\nwant %+v", got, r)
	}
	if got.EndedAt != (time.Time{}) {
		t.Errorf("EndedAt should be zero, got %v", got.EndedAt)
	}
	got.State, got.Class, got.Reason = StateFailed, "check_failed", "no"
	got.PromptVersions = `{"verify":"abc"}`
	got.Model, got.AgentRetries, got.CheckResult, got.CostUSD = "m", 1, "fail", 0.42
	got.PaidRequests, got.Tunnels = `{"ce":3}`, `{"x":"y"}`
	got.EndedAt, got.Kept = time.Unix(1_700_000_099, 0), true
	if err := s.UpdateRun(got); err != nil {
		t.Fatal(err)
	}
	again, _ := s.GetRun("r1")
	if again != got {
		t.Errorf("after update:\n got %+v\nwant %+v", again, got)
	}
	if err := s.UpdateRun(Run{ID: "none", InstanceID: "i1"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateRun missing err = %v", err)
	}
	if _, err := s.GetRun("none"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetRun missing err = %v", err)
	}
	// Slot is optional.
	s.InsertRun(Run{ID: "r2", InstanceID: "i1", Trigger: "now", State: StateSucceeded, AppVersion: "1", NeedsHash: "h1"})
	g2, _ := s.GetRun("r2")
	if !g2.Slot.IsZero() {
		t.Errorf("Slot = %v, want zero", g2.Slot)
	}
}

func TestListRunsNewestFirst(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "p", "a"))
	s.InsertInstance(inst("i2", "p", "b"))
	for i, id := range []string{"r1", "r2", "r3"} {
		s.InsertRun(Run{ID: id, InstanceID: "i1", Trigger: "now", State: StateSucceeded, AppVersion: "1",
			CreatedAt: time.Unix(1_700_000_000+int64(i), 0)})
	}
	s.InsertRun(Run{ID: "x", InstanceID: "i2", Trigger: "now", State: StateSucceeded, AppVersion: "1"})
	got, err := s.ListRuns("i1", 2)
	if err != nil || len(got) != 2 || got[0].ID != "r3" || got[1].ID != "r2" {
		t.Errorf("ListRuns = %+v %v", got, err)
	}
	all, _ := s.ListRuns("i1", 0)
	if len(all) != 3 {
		t.Errorf("limit 0 should mean all, got %d", len(all))
	}
}

func TestStepsRoundTrip(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	s.InsertRun(Run{ID: "r1", InstanceID: "i1", Trigger: "now", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
	a := Step{RunID: "r1", Step: "fetch", Attempt: 1, State: StateRunning, StartedAt: time.Unix(1_700_000_001, 0)}
	b := Step{RunID: "r1", Step: "fetch", Attempt: 2, State: StateRunning, NotNarrowed: true}
	if err := s.InsertStep(a); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertStep(b); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertStep(a); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate step key err = %v", err)
	}
	a.State, a.Class, a.Reason, a.AgentSessionID = StateFailed, "quota", "limit", "sess"
	a.CostUSD, a.PaidRequests, a.EndedAt = 0.5, 2, time.Unix(1_700_000_050, 0)
	if err := s.UpdateStep(a); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateStep(Step{RunID: "r1", Step: "nope", Attempt: 1}); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateStep missing err = %v", err)
	}
	got, err := s.ListSteps("r1")
	if err != nil || len(got) != 2 {
		t.Fatalf("ListSteps = %+v %v", got, err)
	}
	if got[0] != a {
		t.Errorf("step 1:\n got %+v\nwant %+v", got[0], a)
	}
	if !got[1].NotNarrowed || got[1].Attempt != 2 {
		t.Errorf("step 2: %+v (NotNarrowed must round-trip as true)", got[1])
	}
	var n1, n2 int
	s.db.QueryRow(`SELECT narrowed FROM steps WHERE step='fetch' AND attempt=1`).Scan(&n1)
	s.db.QueryRow(`SELECT narrowed FROM steps WHERE step='fetch' AND attempt=2`).Scan(&n2)
	if n1 != 1 {
		t.Errorf("a zero-value step stored narrowed=%d, want 1", n1)
	}
	if n2 != 0 {
		t.Errorf("NotNarrowed:true stored narrowed=%d, want 0", n2)
	}
	if got[0].NotNarrowed {
		t.Errorf("zero-value step reads back NotNarrowed")
	}
}

func TestLedgerUpsertAndMonthUSD(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "p", "a"))
	if usd, err := s.MonthUSD("i1", "2026-12"); err != nil || usd != 0 {
		t.Errorf("empty month = %v %v", usd, err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.AddLedger("i1", "2026-12", "ce", 3, 0.03))
	must(s.AddLedger("i1", "2026-12", "ce", 2, 0.02))
	must(s.AddLedger("i1", "2026-12", "other", 1, 0.5))
	must(s.AddLedger("i1", "2027-01", "ce", 9, 0.09))
	must(s.AddLedger("i2", "2026-12", "ce", 9, 9))
	var req int
	var usd float64
	s.db.QueryRow(`SELECT requests, usd FROM ledger WHERE instance_id='i1' AND month='2026-12' AND source='ce'`).Scan(&req, &usd)
	if req != 5 || usd < 0.0499 || usd > 0.0501 {
		t.Errorf("upsert added up to %d, %v; want 5, 0.05", req, usd)
	}
	got, err := s.MonthUSD("i1", "2026-12")
	if err != nil || got < 0.5499 || got > 0.5501 {
		t.Errorf("MonthUSD = %v %v, want 0.55", got, err)
	}
	if got, _ := s.MonthUSD("i1", "2027-01"); got < 0.0899 || got > 0.0901 {
		t.Errorf("MonthUSD next month = %v", got)
	}
}

func TestAddLedgerConcurrentAddsUp(t *testing.T) {
	s, _ := openTemp(t)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.AddLedger("i1", "2026-12", "ce", 1, 0.01); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var req int
	s.db.QueryRow(`SELECT requests FROM ledger`).Scan(&req)
	if req != 20 {
		t.Errorf("requests = %d, want 20", req)
	}
}

func TestRunsToday(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "p", "a"))
	s.InsertInstance(inst("i2", "p", "b"))
	loc := time.FixedZone("UTC+7", 7*3600)
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, loc)
	s.now = func() time.Time { return now }
	add := func(id, inst, trigger, state string, at time.Time) {
		t.Helper()
		if err := s.InsertRun(Run{ID: id, InstanceID: inst, Trigger: trigger, State: state, AppVersion: "1", CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	midnight := time.Date(2026, 12, 17, 0, 0, 0, 0, loc)
	add("a", "i1", "now", StateSucceeded, midnight)                     // first second of today: counts
	add("b", "i1", "now", StateFailed, midnight.Add(5*time.Hour))       // counts
	add("c", "i1", "now", StateSucceeded, midnight.Add(-time.Second))   // yesterday local
	add("d", "i1", "schedule", StateSucceeded, midnight.Add(time.Hour)) // other trigger
	add("e", "i2", "now", StateSucceeded, midnight.Add(time.Hour))      // other instance
	add("f", "i1", "now", StateSkipped, midnight.Add(2*time.Hour))      // skipped never counts
	add("g", "i1", "now", StateSucceeded, midnight.Add(24*time.Hour))   // tomorrow local
	n, err := s.RunsToday("i1", "now", loc)
	if err != nil || n != 2 {
		t.Errorf("RunsToday(now, UTC+7) = %d %v, want 2", n, err)
	}
	// The same instant read in UTC: today is 00:00Z-24:00Z on the 17th, which is
	// 07:00 +07 to 07:00 +07 next day. Only g (00:00 +07 on the 18th = 17:00Z) is in it.
	n, err = s.RunsToday("i1", "now", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("RunsToday(now, UTC) = %d, want 1", n)
	}
	if n, _ := s.RunsToday("i1", "schedule", loc); n != 1 {
		t.Errorf("schedule today = %d", n)
	}
}

func TestMarkOrphansCrashed(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	insertApproved(t, s, inst("i2", "p", "b"))
	s.InsertRun(Run{ID: "orphan", InstanceID: "i1", Trigger: "schedule", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
	s.InsertStep(Step{RunID: "orphan", Step: "one", Attempt: 1, State: StateSucceeded})
	s.InsertStep(Step{RunID: "orphan", Step: "two", Attempt: 1, State: StateRunning})
	s.InsertRun(Run{ID: "done", InstanceID: "i2", Trigger: "now", State: StateSucceeded, AppVersion: "1", NeedsHash: "h1"})
	now := time.Unix(1_700_001_000, 0)
	n, err := s.MarkOrphansCrashed(now)
	if err != nil || n != 1 {
		t.Fatalf("MarkOrphansCrashed = %d %v, want 1", n, err)
	}
	r, _ := s.GetRun("orphan")
	if r.State != StateFailed || r.Class != ClassCrash || r.Reason != "CuliBox stopped during the run" || !r.EndedAt.Equal(now) {
		t.Errorf("orphan = %+v", r)
	}
	d, _ := s.GetRun("done")
	if d.State != StateSucceeded || d.Class != "" {
		t.Errorf("finished run touched: %+v", d)
	}
	steps, _ := s.ListSteps("orphan")
	if steps[0].State != StateSucceeded || steps[1].State != StateFailed || steps[1].Class != ClassCrash || !steps[1].EndedAt.Equal(now) {
		t.Errorf("steps = %+v", steps)
	}
	// The instance can be claimed again, and a second sweep finds nothing.
	if err := s.InsertRun(Run{ID: "next", InstanceID: "i1", Trigger: "now", State: StateRunning, AppVersion: "1", NeedsHash: "h1"}); err != nil {
		t.Errorf("claim after sweep: %v", err)
	}
	s.UpdateRun(Run{ID: "next", InstanceID: "i1", State: StateSucceeded})
	if n, _ := s.MarkOrphansCrashed(now); n != 0 {
		t.Errorf("second sweep = %d", n)
	}
}

// HasLedger says whether a paid source of an instance was ever charged (any
// month): R14's "first run" is per source, until its first ledger row.
func TestHasLedgerPerSource(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "proj", "a"))
	if ok, err := s.HasLedger("i1", "demo"); err != nil || ok {
		t.Fatalf("empty: %v, %v", ok, err)
	}
	s.AddLedger("i1", "2026-11", "demo", 0, 0)
	s.AddLedger("i2", "2026-12", "other", 4, 0.04)
	if ok, _ := s.HasLedger("i1", "demo"); !ok {
		t.Fatal("a row of an earlier month (even of 0 requests) counts")
	}
	if ok, _ := s.HasLedger("i1", "other"); ok {
		t.Fatal("another instance's row counted")
	}
}

// ListRunsBefore pages the history in ListRuns' order: the runs after the
// cursor run (older, or as old and inserted earlier), never the cursor itself,
// and only for a cursor run of the same instance (task F4).
func TestListRunsBefore(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "p", "a"))
	s.InsertInstance(inst("i2", "p", "b"))
	// r2 and r3 share a created_at: rowid breaks the tie, as in ListRuns.
	at := []int64{0, 1, 1, 2, 3}
	for i, id := range []string{"r1", "r2", "r3", "r4", "r5"} {
		s.InsertRun(Run{ID: id, InstanceID: "i1", Trigger: "now", State: StateSucceeded, AppVersion: "1",
			CreatedAt: time.Unix(1_700_000_000+at[i], 0)})
	}
	s.InsertRun(Run{ID: "x", InstanceID: "i2", Trigger: "now", State: StateSucceeded, AppVersion: "1",
		CreatedAt: time.Unix(1_700_000_001, 0)})
	all, _ := s.ListRuns("i1", 0)
	var want []string
	for _, r := range all {
		want = append(want, r.ID)
	}
	// Every page size, so a page ends inside the tie too (size 1 and 3 cut between r3 and r2).
	for size := 1; size <= 3; size++ {
		var got []string
		cursor := ""
		for range 10 {
			var page []Run
			var err error
			if cursor == "" {
				page, err = s.ListRuns("i1", size)
			} else {
				page, err = s.ListRunsBefore("i1", cursor, size)
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(page) == 0 {
				break
			}
			for _, r := range page {
				got = append(got, r.ID)
			}
			cursor = page[len(page)-1].ID
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("pages of %d: %v; ListRuns %v", size, got, want)
		}
	}
	if _, err := s.ListRunsBefore("i1", "x", 2); !errors.Is(err, ErrNotFound) {
		t.Errorf("another instance's run as the cursor: %v", err)
	}
	if _, err := s.ListRunsBefore("i1", "none", 2); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such cursor run: %v", err)
	}
}
