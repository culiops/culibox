package apps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/store"
)

// retentionRun adds one run row for the instance, ended `age` before testNow
// (state "succeeded" unless the caller changes it), and writes its folder with
// a report in it. It returns the run folder.
func retentionRun(t *testing.T, r *rig, instID, runID, state string, age time.Duration, kept bool) string {
	t.Helper()
	ended := testNow.Add(-age)
	row := store.Run{
		ID: runID, InstanceID: instID, Trigger: "schedule", State: state,
		AppVersion: "1.0.0", CreatedAt: ended.Add(-time.Minute), StartedAt: ended.Add(-time.Minute),
		Kept: kept,
	}
	if state != store.StateRunning {
		row.EndedAt = ended
	} else {
		// A running row is a claim; the instance is in trial (E5).
		in, err := r.st.GetInstance(instID)
		if err != nil {
			t.Fatal(err)
		}
		row.Trigger, row.NeedsHash = store.TriggerTrial, in.NeedsHash
	}
	if err := r.st.InsertRun(row); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(r.instanceDir(instID), "runs", runID)
	if err := os.MkdirAll(filepath.Join(dir, "report"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "report", "report.md"), []byte("report"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func sweepCfg(r *rig, days int) RetentionConfig {
	return RetentionConfig{
		Store: r.st, DataDir: r.data, Days: days,
		Now:   func() time.Time { return testNow },
		Pause: func(context.Context) error { return nil },
	}
}

const day = 24 * time.Hour

// Old run folders go, their rows stay; a young run, a kept run and a run that
// is still running keep their folder. 0 days keeps everything.
func TestRetentionDeletesOldRunFolders(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")

	old := retentionRun(t, r, in.ID, "aaaaaaaaaaaaaaa1", store.StateSucceeded, 91*day, false)
	oldFailed := retentionRun(t, r, in.ID, "aaaaaaaaaaaaaaa2", store.StateFailed, 200*day, false)
	young := retentionRun(t, r, in.ID, "aaaaaaaaaaaaaaa3", store.StateSucceeded, 89*day, false)
	kept := retentionRun(t, r, in.ID, "aaaaaaaaaaaaaaa4", store.StateSucceeded, 400*day, true)
	running := retentionRun(t, r, in.ID, "aaaaaaaaaaaaaaa5", store.StateRunning, 300*day, false)

	// 0 = keep forever: nothing is touched.
	res, err := SweepRetention(context.Background(), sweepCfg(r, 0))
	if err != nil || res.Folders != 0 {
		t.Fatalf("days 0: %+v, %v; want nothing removed", res, err)
	}
	for _, p := range []string{old, oldFailed, young, kept, running} {
		if !exists(p) {
			t.Fatalf("days 0 removed %s", p)
		}
	}

	res, err = SweepRetention(context.Background(), sweepCfg(r, 90))
	if err != nil {
		t.Fatal(err)
	}
	if res.Folders != 2 {
		t.Errorf("Folders = %d, want 2", res.Folders)
	}
	for _, p := range []string{old, oldFailed} {
		if exists(p) {
			t.Errorf("%s should be gone", p)
		}
	}
	for name, p := range map[string]string{"young": young, "kept": kept, "running": running} {
		if !exists(filepath.Join(p, "report", "report.md")) {
			t.Errorf("%s run lost its folder", name)
		}
	}

	// Every row stays, in its state.
	rows, err := r.st.ListRuns(in.ID, 0)
	if err != nil || len(rows) != 5 {
		t.Fatalf("rows = %d, %v; want all 5 to stay", len(rows), err)
	}
	got, err := r.st.GetRun("aaaaaaaaaaaaaaa5")
	if err != nil || got.State != store.StateRunning {
		t.Errorf("running row = %+v, %v", got, err)
	}

	// A second sweep has nothing left to do.
	res, err = SweepRetention(context.Background(), sweepCfg(r, 90))
	if err != nil || res.Folders != 0 {
		t.Errorf("second sweep = %+v, %v; want 0 removed", res, err)
	}
}

// A damaged row never becomes a path, a link in place of a run folder is
// removed and never followed, and the instance's own files stay.
func TestRetentionRefusesBadIDsAndNeverFollowsLinks(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	instDir := r.instanceDir(in.ID)

	outside := filepath.Join(r.data, "precious")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	stateDB := filepath.Join(instDir, "state.db")
	if err := os.MkdirAll(instDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stateDB, []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Rows whose ids are not 16 lower hex.
	for _, id := range []string{"../../precious", "AAAAAAAAAAAAAAA1", "short"} {
		row := store.Run{ID: id, InstanceID: in.ID, Trigger: "schedule", State: store.StateSucceeded,
			AppVersion: "1.0.0", CreatedAt: testNow.Add(-500 * day), EndedAt: testNow.Add(-500 * day)}
		if err := r.st.InsertRun(row); err != nil {
			t.Fatal(err)
		}
	}
	// A link where a run folder belongs.
	if err := os.MkdirAll(filepath.Join(instDir, "runs"), 0o700); err != nil {
		t.Fatal(err)
	}
	row := store.Run{ID: "bbbbbbbbbbbbbbb1", InstanceID: in.ID, Trigger: "schedule", State: store.StateSucceeded,
		AppVersion: "1.0.0", CreatedAt: testNow.Add(-500 * day), EndedAt: testNow.Add(-500 * day)}
	if err := r.st.InsertRun(row); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(instDir, "runs", "bbbbbbbbbbbbbbb1")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	res, err := SweepRetention(context.Background(), sweepCfg(r, 30))
	if err != nil {
		t.Fatal(err)
	}
	if res.Refused != 3 {
		t.Errorf("Refused = %d, want 3", res.Refused)
	}
	if exists(link) {
		t.Error("the link should be removed")
	}
	if !exists(filepath.Join(outside, "keep.txt")) {
		t.Fatal("the sweep followed a link out of the run folder")
	}
	if !exists(stateDB) {
		t.Error("the sweep removed the instance's state file")
	}
}

// Folders go in batches with a pause between them, and a cancel stops the sweep
// at a batch edge with what was done so far.
func TestRetentionBatched(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	var dirs []string
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("c%015x", i)
		dirs = append(dirs, retentionRun(t, r, in.ID, id, store.StateSucceeded, time.Duration(100+i)*day, false))
	}

	pauses := 0
	cfg := sweepCfg(r, 90)
	cfg.Batch = 10
	cfg.Pause = func(context.Context) error { pauses++; return nil }
	res, err := SweepRetention(context.Background(), cfg)
	if err != nil || res.Folders != 25 {
		t.Fatalf("= %+v, %v; want 25 removed", res, err)
	}
	if pauses != 2 {
		t.Errorf("pauses = %d, want 2 (25 folders in batches of 10)", pauses)
	}
	for _, d := range dirs {
		if exists(d) {
			t.Fatalf("%s should be gone", d)
		}
	}

	// A cancel during the first pause stops after one batch.
	r2 := newRig(t, fixtureCatalog(t, nil))
	in2 := r2.enable(t, "proj")
	var dirs2 []string
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("d%015x", i)
		dirs2 = append(dirs2, retentionRun(t, r2, in2.ID, id, store.StateSucceeded, time.Duration(100+i)*day, false))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cfg2 := sweepCfg(r2, 90)
	cfg2.Batch = 10
	cfg2.Pause = func(c context.Context) error { cancel(); return c.Err() }
	res, err = SweepRetention(ctx, cfg2)
	if !errors.Is(err, context.Canceled) || res.Folders != 10 {
		t.Fatalf("cancelled = %+v, %v; want 10 removed and context.Canceled", res, err)
	}
	left := 0
	for _, d := range dirs2 {
		if exists(d) {
			left++
		}
	}
	if left != 15 {
		t.Errorf("%d folders left, want 15", left)
	}
}

// One instance whose folder cannot be reached does not stop the others.
func TestRetentionOneBrokenInstanceDoesNotStopTheRest(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	in2 := r.enable(t, "other")
	old := retentionRun(t, r, in2.ID, "eeeeeeeeeeeeeee1", store.StateSucceeded, 100*day, false)
	// The first instance's "runs" is a plain file: its folders cannot be read.
	retentionRun(t, r, in.ID, "eeeeeeeeeeeeeee2", store.StateSucceeded, 100*day, false)
	runs := filepath.Join(r.instanceDir(in.ID), "runs")
	if err := os.RemoveAll(runs); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runs, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := SweepRetention(context.Background(), sweepCfg(r, 90))
	if err == nil {
		t.Error("want the broken instance reported")
	}
	if res.Folders != 1 || exists(old) {
		t.Errorf("= %+v; the healthy instance's old folder should be gone", res)
	}
}
