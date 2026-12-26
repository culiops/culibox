package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/datacompat"
)

func fb(finding, answer string, at int64) Feedback {
	return Feedback{InstanceID: "i1", RunID: "r1", FindingID: finding, Group: "waste", Answer: answer, Actor: "person", At: time.Unix(at, 0)}
}

func TestSetFeedbackKeepsOneAnswerPerFinding(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.SetFeedback(fb("f1", "planned", 100)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetFeedback(fb("f1", "real", 200)); err != nil {
		t.Fatal(err)
	}
	got, err := s.FeedbackFor("i1", 10)
	if err != nil || len(got) != 1 || got[0].Answer != "real" || !got[0].At.Equal(time.Unix(200, 0)) ||
		got[0].Group != "waste" || got[0].Actor != "person" || got[0].RunID != "r1" {
		t.Fatalf("FeedbackFor = %+v, %v; want one row answered real", got, err)
	}
}

func TestFeedbackForNewestFirstAndLimit(t *testing.T) {
	s, _ := openTemp(t)
	for _, f := range []Feedback{fb("f2", "a", 200), fb("f1", "a", 100), fb("f3", "a", 300)} {
		if err := s.SetFeedback(f); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.FeedbackFor("i1", 2)
	if err != nil || len(got) != 2 || got[0].FindingID != "f3" || got[1].FindingID != "f2" {
		t.Fatalf("FeedbackFor limit 2 = %+v, %v; want f3, f2", got, err)
	}
	if other, err := s.FeedbackFor("i2", 10); err != nil || len(other) != 0 {
		t.Fatalf("FeedbackFor of another instance = %+v, %v", other, err)
	}
}

func TestUnansweredCountsOnlyTheIdsAskedFor(t *testing.T) {
	s, _ := openTemp(t)
	of2 := fb("f3", "real", 100)
	of2.InstanceID = "i2"
	for _, f := range []Feedback{fb("f1", "real", 100), fb("f2", "skip", 200), of2} {
		if err := s.SetFeedback(f); err != nil {
			t.Fatal(err)
		}
	}
	for want, ids := range [][]string{nil, {"f1", "f3"}, {"f3", "' OR 1=1 --"}} {
		if n, err := s.Unanswered("i1", ids); err != nil || n != want {
			t.Errorf("Unanswered(%q) = %d, %v; want %d", ids, n, err, want)
		}
	}
	many := []string{"f1"}
	for i := range 500 {
		many = append(many, fmt.Sprintf("n%d", i))
	}
	if n, err := s.Unanswered("i1", many); err != nil || n != 500 {
		t.Errorf("of 501: %d, %v", n, err)
	}
}

func TestKeepRunCapsKeptRuns(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.InsertInstance(inst("i1", "proj", "app")); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"r1", "r2", "r3"} {
		r := Run{ID: id, InstanceID: "i1", Trigger: "now", State: StateSucceeded, AppVersion: "1", CreatedAt: time.Unix(1000+int64(i), 0)}
		if err := s.InsertRun(r); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"r1", "r2", "r3"} {
		if err := s.KeepRun("i1", id, 2); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]bool{"r1": false, "r2": true, "r3": true} {
		if r, err := s.GetRun(id); err != nil || r.Kept != want {
			t.Errorf("run %s kept = %v (%v), want %v", id, r.Kept, err, want)
		}
	}
	if err := s.KeepRun("i1", "nope", 2); !errors.Is(err, ErrNotFound) {
		t.Errorf("KeepRun of an unknown run = %v, want ErrNotFound", err)
	}
	if MaxKeptRuns != 52 {
		t.Errorf("MaxKeptRuns = %d, want 52", MaxKeptRuns)
	}
}

func TestDeleteInstanceDropsFeedback(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.InsertInstance(inst("i1", "proj", "app")); err != nil {
		t.Fatal(err)
	}
	if err := s.SetFeedback(fb("f1", "real", 100)); err != nil {
		t.Fatal(err)
	}
	other := fb("f1", "real", 100)
	other.InstanceID = "i2"
	if err := s.SetFeedback(other); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteInstance("i1", ""); err != nil {
		t.Fatal(err)
	}
	if got, err := s.FeedbackFor("i1", 10); err != nil || len(got) != 0 {
		t.Fatalf("after delete FeedbackFor = %+v, %v; want none", got, err)
	}
	if got, err := s.FeedbackFor("i2", 10); err != nil || len(got) != 1 {
		t.Fatalf("another instance's feedback = %+v, %v; want kept", got, err)
	}
}

// schemaPhase1 is schemaV1 as origin/main had it in phase 1, before the
// feedback table (copied from git show origin/main:internal/apps/store/schema.go).
const schemaPhase1 = `
CREATE TABLE instances (
  id TEXT PRIMARY KEY,
  project TEXT NOT NULL,
  app TEXT NOT NULL,
  version TEXT NOT NULL,
  state_version TEXT NOT NULL DEFAULT '',
  enabled INTEGER NOT NULL,
  paused TEXT NOT NULL DEFAULT '',            -- '' | need_reconfirm | migration_failed | budget_ceiling
  pause_reason TEXT NOT NULL DEFAULT '',
  confirmed_needs TEXT NOT NULL,
  needs_hash TEXT NOT NULL,
  params TEXT NOT NULL DEFAULT '{}',
  picks TEXT NOT NULL DEFAULT '{}',           -- source -> connection name
  sources_on TEXT NOT NULL DEFAULT '[]',
  acks TEXT NOT NULL DEFAULT '{}',            -- connection -> accepted full-access acknowledgement digest
  schedule_hhmm TEXT NOT NULL,
  ceiling_override TEXT NOT NULL DEFAULT '{}',
  quiet_slot INTEGER NOT NULL DEFAULT 0,      -- latest schedule slot that passed with no row (turned off, not approved)
  approved_hash TEXT NOT NULL DEFAULT '',     -- the needs hash the person approved a trial under; '' = in trial (E5)
  approved_trial_run TEXT,                    -- the trial run that approval was given on; NULL = none
  created_at INTEGER NOT NULL,
  UNIQUE(project, app)
);
CREATE TABLE runs (
  id TEXT PRIMARY KEY,
  instance_id TEXT NOT NULL,
  trigger TEXT NOT NULL,                      -- schedule | now | catch_up | trial
  slot INTEGER,
  state TEXT NOT NULL,                        -- running | succeeded | failed | skipped | ...
  class TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  app_version TEXT NOT NULL,
  prompt_versions TEXT NOT NULL DEFAULT '{}',
  model TEXT NOT NULL DEFAULT '',
  agent_retries INTEGER NOT NULL DEFAULT 0,
  check_result TEXT NOT NULL DEFAULT '',
  cost_usd REAL NOT NULL DEFAULT 0,
  paid_requests TEXT NOT NULL DEFAULT '{}',
  tunnels TEXT NOT NULL DEFAULT '{}',
  needs_hash TEXT NOT NULL DEFAULT '',        -- the instance's confirmed needs hash the run started under
  created_at INTEGER NOT NULL,
  started_at INTEGER,
  ended_at INTEGER,
  kept INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE steps (
  run_id TEXT NOT NULL,
  step TEXT NOT NULL,
  attempt INTEGER NOT NULL,
  state TEXT NOT NULL,
  class TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  agent_session_id TEXT NOT NULL DEFAULT '',
  cost_usd REAL NOT NULL DEFAULT 0,
  paid_requests INTEGER NOT NULL DEFAULT 0,
  narrowed INTEGER NOT NULL DEFAULT 1,        -- 1: AWS credentials narrowed by an Allow-list policy; 0: sso_direct, not narrowable
  paid_caps TEXT NOT NULL DEFAULT '',         -- JSON PaidCaps the step started with; '' = no paid source, or settled (R14)
  principal TEXT NOT NULL DEFAULT '',         -- step-<hex>: its box's egress and broker principal, set before the box runs; '' = none
  started_at INTEGER,
  ended_at INTEGER,
  PRIMARY KEY(run_id, step, attempt)
);
CREATE TABLE ledger (
  instance_id TEXT NOT NULL,
  month TEXT NOT NULL,                        -- 2006-01
  source TEXT NOT NULL,
  requests INTEGER NOT NULL,
  usd REAL NOT NULL,
  trial INTEGER NOT NULL DEFAULT 0,           -- 1: charged by a trial run, which never uses up the backfill (E5)
  PRIMARY KEY(instance_id, month, source, trial)
);
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL); -- store_id: random, made with the schema (Store.StoreID)
CREATE INDEX runs_by_instance ON runs(instance_id, created_at);
CREATE UNIQUE INDEX runs_one_running ON runs(instance_id) WHERE state = 'running';
`

// An apps.db a phase 1 CuliBox made has user_version 1 and no feedback table.
// It must open, not be refused as a missing-column store, and gain the table.
func TestOpenPhase1StoreAddsFeedbackTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "apps", "apps.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaPhase1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 1`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open of a phase 1 store: %v", err)
	}
	defer s.Close()
	if err := s.SetFeedback(fb("f1", "real", 100)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.FeedbackFor("i1", 10); err != nil || len(got) != 1 {
		t.Fatalf("FeedbackFor = %+v, %v", got, err)
	}
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != 1 {
		t.Fatalf("user_version = %d (%v), want 1: a downgrade must still open it read-write", v, err)
	}
}

// The column check covers the feedback table: a store with a feedback table
// from some other build that lacks a column is refused, not read with "no such column".
func TestOpenRefusesAFeedbackTableMissingAColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "apps", "apps.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaPhase1 + `CREATE TABLE feedback (instance_id TEXT NOT NULL, finding_id TEXT NOT NULL, PRIMARY KEY(instance_id, finding_id));`); err != nil {
		t.Fatal(err)
	}
	db.Exec(`PRAGMA user_version = 1`)
	db.Close()
	if s, err := Open(path); !errors.Is(err, ErrMissingColumns) {
		if s != nil {
			s.Close()
		}
		t.Fatalf("Open = %v, want ErrMissingColumns", err)
	}
}

// A store a newer CuliBox made stays read-only and gets no table written.
func TestOpenNewerStoreIsNotGivenAFeedbackTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "apps", "apps.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaPhase1 + `PRAGMA user_version = 2;`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(path)
	if !errors.Is(err, datacompat.ErrNewer) || s == nil {
		t.Fatalf("Open = %v, %v; want a read-only store with ErrNewer", s, err)
	}
	defer s.Close()
	if err := s.SetFeedback(fb("f1", "real", 100)); !errors.Is(err, datacompat.ErrNewer) {
		t.Fatalf("SetFeedback on a newer store = %v, want ErrNewer", err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'feedback'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("feedback tables in a newer store = %d (%v), want 0", n, err)
	}
}
