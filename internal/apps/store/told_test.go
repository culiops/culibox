package store

import (
	"database/sql"
	"slices"
	"testing"
	"time"
)

// toldRun claims a run of instance i1, notes ids for it and ends it.
func toldRun(t *testing.T, s *Store, id, trigger, state string, now time.Time, ids ...string) int {
	t.Helper()
	// A row in another state claims nothing, so it needs no approval; UpdateRun
	// then ends it as the runner does.
	r := Run{ID: id, InstanceID: "i1", Trigger: trigger, State: StateSkipped, AppVersion: "1.0.0", CreatedAt: now}
	if err := s.InsertRun(r); err != nil {
		t.Fatal(err)
	}
	r.State = StateRunning
	if err := s.UpdateRun(r); err != nil {
		t.Fatal(err)
	}
	if err := s.NoteNeedsYou("i1", id, ids, now); err != nil {
		t.Fatal(err)
	}
	r.State = state
	if err := s.UpdateRun(r); err != nil {
		t.Fatal(err)
	}
	n, err := s.NewNeedsYou(id)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func toldIDs(t *testing.T, s *Store, instanceID string) []string {
	t.Helper()
	rows, err := s.db.Query(`SELECT finding_id FROM told_findings WHERE instance_id = ? ORDER BY finding_id`, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestNoteNeedsYou(t *testing.T) {
	s, _ := openTemp(t)
	for _, in := range []Instance{inst("i1", "proj", "app"), inst("i2", "proj", "other")} {
		if err := s.InsertInstance(in); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Unix(1_700_000_000, 0)
	day := 24 * time.Hour
	want := func(step string, got, n int) {
		t.Helper()
		if got != n {
			t.Fatalf("%s: %d new, want %d", step, got, n)
		}
	}
	want("first", toldRun(t, s, "r1", "now", StateSucceeded, now, "a", "b"), 2)
	want("the same again", toldRun(t, s, "r2", "schedule", StateSucceeded, now, "a", "b"), 0)
	want("one leaves, one comes", toldRun(t, s, "r3", "schedule", StateSucceeded, now, "a", "c"), 1)
	want("one comes back", toldRun(t, s, "r4", "schedule", StateSucceeded, now, "a", "b", "c"), 0)
	if n, err := s.NewNeedsYou("r1"); err != nil || n != 2 {
		t.Fatalf("a known id stays with the run that noted it: %d %v", n, err)
	}

	// A run that was cut off after it noted hides nothing: the next takes over.
	want("cut off", toldRun(t, s, "r5", "schedule", StateRunning, now, "a", "d"), 1)
	if _, err := s.MarkOrphansCrashed(now); err != nil {
		t.Fatal(err)
	}
	want("after the sweep", toldRun(t, s, "r6", "schedule", StateSucceeded, now, "a", "d"), 1)
	want("then known", toldRun(t, s, "r7", "schedule", StateSucceeded, now, "d"), 0)
	want("a failed run", toldRun(t, s, "r8", "schedule", StateFailed, now, "e"), 1)
	want("after it", toldRun(t, s, "r9", "schedule", StateSucceeded, now, "e"), 1)
	// A trial is watched by the person, whatever its end.
	want("a trial", toldRun(t, s, "r10", TriggerTrial, StateFailed, now, "f"), 1)
	want("after the trial", toldRun(t, s, "r11", "schedule", StateSucceeded, now, "f"), 0)

	// Seen keeps it known; 90 days unseen forgets it.
	want("89 days on", toldRun(t, s, "r12", "schedule", StateSucceeded, now.Add(89*day), "a"), 0)
	want("seen 89 days ago", toldRun(t, s, "r13", "schedule", StateSucceeded, now.Add(178*day), "a"), 0)
	if got := toldIDs(t, s, "i1"); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("kept %v, want only the one seen within 90 days", got)
	}
	want("90 days unseen", toldRun(t, s, "r14", "schedule", StateSucceeded, now.Add(268*day), "a"), 1)

	// No id at all still forgets the old ones.
	want("an empty list", toldRun(t, s, "r15", "schedule", StateSucceeded, now.Add(400*day)), 0)
	if got := toldIDs(t, s, "i1"); len(got) != 0 {
		t.Fatalf("kept %v", got)
	}

	// Each instance has its own, and a delete takes them.
	want("noted", toldRun(t, s, "r16", "schedule", StateSucceeded, now, "a"), 1)
	if err := s.NoteNeedsYou("i2", "x1", []string{"a"}, now); err != nil {
		t.Fatal(err)
	}
	if n, err := s.NewNeedsYou("x1"); err != nil || n != 1 {
		t.Fatalf("the same id of another instance: %d %v", n, err)
	}
	if err := s.DeleteInstance("i1", ""); err != nil {
		t.Fatal(err)
	}
	if got := toldIDs(t, s, "i1"); len(got) != 0 {
		t.Fatalf("after delete: %v", got)
	}
	if got := toldIDs(t, s, "i2"); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("another instance: %v", got)
	}
}

// A file an earlier CuliBox made gains the table and keeps its version, and the
// check that one makes of the columns it reads still passes.
func TestOldStoreGainsTheTable(t *testing.T) {
	s, path := openTemp(t)
	if _, err := s.db.Exec(`DROP TABLE told_findings`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open of a store without the table: %v", err)
	}
	defer s.Close()
	if err := s.NoteNeedsYou("i1", "r1", []string{"a"}, time.Unix(1_700_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != 1 {
		t.Fatalf("user_version = %d %v, want 1", v, err)
	}

	old, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	old.SetMaxOpenConns(1)
	if _, err := old.Exec(schemaV1 + schemaFeedback + schemaRequests); err != nil {
		t.Fatal(err)
	}
	read, err := columnsOf(old)
	if err != nil {
		t.Fatal(err)
	}
	have, err := columnsOf(s.db)
	if err != nil {
		t.Fatal(err)
	}
	for table, cols := range read {
		for _, col := range cols {
			if !slices.Contains(have[table], col) {
				t.Errorf("an earlier CuliBox misses %s.%s", table, col)
			}
		}
	}
	var indexes int
	if err := s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'told_findings' AND sql LIKE '%(run_id)%'`).
		Scan(&indexes); err != nil || indexes != 1 {
		t.Fatalf("indexes on run_id = %d %v", indexes, err)
	}
}
