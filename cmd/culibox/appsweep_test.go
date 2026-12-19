package main

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
)

func mkdirAll(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func present(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// Boot: the step folders (<state>/boxstate/.appsteps/<run>) of runs that are
// not running are removed (a crash leaves them); a running run's folder and
// anything that is not a run folder stay.
func TestSweepAppStepsKeepsRunningRuns(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	eng := startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	in := approveFixture(t, eng.Store, enableFixture(t, eng.Svc))
	now := time.Now()
	for _, r := range []store.Run{
		{ID: "00000000000000a1", InstanceID: in.ID, Trigger: "now", State: store.StateRunning, AppVersion: "1.0.0", NeedsHash: in.NeedsHash, CreatedAt: now, StartedAt: now},
		{ID: "00000000000000a2", InstanceID: in.ID, Trigger: "now", State: store.StateFailed, Class: store.ClassCrash, AppVersion: "1.0.0", CreatedAt: now, StartedAt: now, EndedAt: now},
	} {
		if err := eng.Store.InsertRun(r); err != nil {
			t.Fatal(err)
		}
	}
	state := t.TempDir()
	steps := filepath.Join(state, "boxstate", ".appsteps")
	running, ended, noRow, other := filepath.Join(steps, "00000000000000a1"), filepath.Join(steps, "00000000000000a2"), filepath.Join(steps, "00000000000000a3"), filepath.Join(steps, "keep-me")
	mkdirAll(t, filepath.Join(running, "collect", "out"), filepath.Join(ended, "collect", "out"), filepath.Join(noRow, "x"), other)
	// A step can leave a folder it made unreadable; the removal still goes.
	if err := os.Chmod(filepath.Join(ended, "collect", "out"), 0); err != nil {
		t.Fatal(err)
	}
	sb, err := stepbox.New(stepbox.Options{DockerBin: "/bin/false", DataDir: state, Image: "img:test", Instance: "TEST"})
	if err != nil {
		t.Fatal(err)
	}
	sweepAppSteps(eng.Store, sb, t.Logf)
	if !present(running) || !present(other) {
		t.Fatalf("removed a running run's folder (%v) or a non-run name (%v)", present(running), present(other))
	}
	if present(ended) || present(noRow) {
		t.Fatalf("left an ended run's folder (%v) or one with no row (%v)", present(ended), present(noRow))
	}
}

// Boot: a crash leaves the per-box broker socket dirs of app steps
// (<state>/broker/b/<16 hex>, a session box's is 12 hex). Only those, real
// folders, are removed, through an os.Root on the state root: the stale
// socket "s" and then the folder, never RemoveAll. A dir a running step box
// still mounts stays; a listing that fails keeps them all; no candidate, no
// docker call.
func TestSweepStepSockets(t *testing.T) {
	root := t.TempDir()
	b := filepath.Join(root, "broker", "b")
	stale, held, session, extra, linked, other := filepath.Join(b, "0123456789abcdef"), filepath.Join(b, "00000000000000aa"),
		filepath.Join(b, "0123456789ab"), filepath.Join(b, "fedcba9876543210"), filepath.Join(b, "1111111111111111"), filepath.Join(b, "not-hex")
	outside := t.TempDir()
	mkdirAll(t, stale, held, session, extra, other)
	for _, d := range []string{stale, held, session, extra, other, outside} {
		writeFile(t, filepath.Join(d, "s"), "")
	}
	writeFile(t, filepath.Join(extra, "x"), "not ours")
	if err := os.Symlink(outside, linked); err != nil {
		t.Fatal(err)
	}
	listed := 0
	list := func(context.Context) ([]box.BoxInfo, error) {
		listed++
		return []box.BoxInfo{{Name: "ab-step-00000000000000aa", State: "running"}, {Name: "ab-box-0123456789ab", State: "running"}}, nil
	}

	// A listing that fails: nothing goes.
	sweepStepSockets(root, func(context.Context) ([]box.BoxInfo, error) { return nil, errors.New("docker down") }, t.Logf)
	if !present(filepath.Join(stale, "s")) {
		t.Fatal("a failed listing removed a socket dir")
	}

	sweepStepSockets(root, list, t.Logf)
	if present(stale) {
		t.Error("a stale step socket dir is left")
	}
	if !present(filepath.Join(held, "s")) {
		t.Error("removed the socket dir a step box still mounts")
	}
	if !present(filepath.Join(session, "s")) || !present(filepath.Join(other, "s")) {
		t.Error("removed a session box's dir or another name")
	}
	if present(filepath.Join(extra, "s")) || !present(filepath.Join(extra, "x")) {
		t.Error("a dir with more than the socket: the socket goes, the rest stays")
	}
	if !present(linked) || !present(filepath.Join(outside, "s")) {
		t.Error("followed or removed a link")
	}
	if listed != 1 {
		t.Fatalf("listed %d times", listed)
	}

	// Nothing to remove (only a session box's dir): docker is not asked.
	listed = 0
	r1 := t.TempDir()
	mkdirAll(t, filepath.Join(r1, "broker", "b", "0123456789ab"))
	sweepStepSockets(r1, list, t.Logf)
	if listed != 0 {
		t.Fatal("listed with no candidate")
	}
	// broker/b that is a link, even to a folder inside the state root: refused.
	r2 := t.TempDir()
	elsewhere := filepath.Join(r2, "elsewhere", "0123456789abcdef")
	mkdirAll(t, filepath.Join(r2, "broker"), elsewhere)
	if err := os.Symlink(filepath.Join("..", "elsewhere"), filepath.Join(r2, "broker", "b")); err != nil {
		t.Fatal(err)
	}
	sweepStepSockets(r2, list, t.Logf)
	if !present(elsewhere) || listed != 0 {
		t.Fatal("swept through a linked broker/b")
	}
}

// Boot: an instance folder <data>/apps/<16 hex> with no instance row (a
// delete that stopped after the row went) is removed; the store's own files,
// an instance that has a row, other names and links stay.
func TestSweepAppFolders(t *testing.T) {
	d, pj, _ := appsTestDeps(t)
	pj.projects["other"] = config.AgentConfig{Name: "other", AWSConnections: []string{"main"}}
	eng := startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	in := enableFixture(t, eng.Svc)
	// A real orphan: an instance made under this store whose delete stopped
	// after its row went (its folder has this store's marker).
	gone := enableFixtureIn(t, eng.Svc, "other")
	if err := eng.Store.DeleteInstance(gone.ID, "2026-12"); err != nil {
		t.Fatal(err)
	}
	appsDir := filepath.Join(d.dataDir, "apps")
	live, orphan, other, linked := filepath.Join(appsDir, in.ID), filepath.Join(appsDir, gone.ID), filepath.Join(appsDir, "notes"), filepath.Join(appsDir, "00000000000000e2")
	// Folders with no row that this store did not make: no marker, another
	// store's marker, a marker that is a link to this store's.
	unmarked, foreign, linkMark := filepath.Join(appsDir, "00000000000000e3"), filepath.Join(appsDir, "00000000000000e4"), filepath.Join(appsDir, "00000000000000e5")
	outside := t.TempDir()
	mkdirAll(t, filepath.Join(live, "runs"), filepath.Join(orphan, "runs", "00000000000000a1"), other, unmarked, foreign, linkMark)
	writeFile(t, filepath.Join(orphan, "state.db"), "x")
	writeFile(t, filepath.Join(outside, "keep"), "x")
	writeFile(t, filepath.Join(foreign, apps.InstanceMarker), "0123456789abcdef0123456789abcdef")
	if err := os.Symlink(filepath.Join("..", in.ID, apps.InstanceMarker), filepath.Join(linkMark, apps.InstanceMarker)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, linked); err != nil {
		t.Fatal(err)
	}
	logs := &logRec{}
	sweepAppFolders(d.dataDir, eng.Store, logs.logf)
	if present(orphan) {
		t.Error("an instance folder with no row, made under this store, is left")
	}
	// The kept line says what was found.
	for _, c := range []struct{ name, why string }{
		{"00000000000000e3", "no marker for this apps.db"},
		{"00000000000000e4", "made by another apps.db"},
		{"00000000000000e5", "no marker for this apps.db"},
	} {
		if !logs.has(c.name + " kept: " + c.why + "; delete it by hand if you no longer need it") {
			t.Errorf("%s: no %q line in\n%s", c.name, c.why, strings.Join(logs.lines, "\n"))
		}
	}
	for _, p := range []string{live, other, linked, unmarked, foreign, linkMark, filepath.Join(outside, "keep"), filepath.Join(appsDir, "apps.db")} {
		if !present(p) {
			t.Errorf("removed %s", p)
		}
	}
}

// A store whose id cannot be read sweeps nothing: an unmarked folder with no
// row is never taken for one this store made.
func TestSweepAppFoldersWithoutAStoreID(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	eng := startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	unmarked := filepath.Join(d.dataDir, "apps", "00000000000000e3")
	mkdirAll(t, unmarked)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(d.dataDir, "apps", "apps.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM meta`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	sweepAppFolders(d.dataDir, eng.Store, t.Logf)
	if !present(unmarked) {
		t.Fatal("swept with no store id")
	}
}

// The boot sweeps run in startApps before the scheduler starts, and step boxes
// are swept by label (this instance's) at start and then periodically, on the
// box layer's docker.
func TestStartAppsBootSweeps(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	l, fc, fd := darwinLayer(t, false)
	fc.running = true
	d.layer = l
	d.dataDir = l.dataDir
	steps := filepath.Join(l.stateRoot, "boxstate", ".appsteps", "00000000000000a9")
	sock := filepath.Join(l.stateRoot, "broker", "b", "00000000000000a9")
	orphan := filepath.Join(d.dataDir, "apps", "00000000000000e9")
	mkdirAll(t, steps, sock, orphan)
	// The store is there already, and the orphan folder was made under it.
	st, err := store.Open(filepath.Join(d.dataDir, "apps", "apps.db"))
	if err != nil {
		t.Fatal(err)
	}
	sid, err := st.StoreID()
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	writeFile(t, filepath.Join(orphan, apps.InstanceMarker), sid)
	eng := startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	for _, p := range []string{steps, sock, orphan} {
		if present(p) {
			t.Errorf("startApps returned with %s still there", p)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(fd.log(), "label="+stepbox.LabelOwner+"="+d.cfg.BoxInstance()) {
		if time.Now().After(deadline) {
			t.Fatalf("no step box sweep by label; docker calls:\n%s", fd.log())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A VM stop, a recreate or a folder apply ends the app step boxes running in
// the VM too: the guards count them (any CuliBox instance's, since a VM
// restart ends them all), as they count session boxes. A step listing that
// fails is a refusal, never "no boxes"; an exited step box does not count.
func TestVMGuardsCountRunningStepBoxes(t *testing.T) {
	const step = "ab-step-0123456789abcdef\trunning\t\t2026-12-17 10:00:00 +0000 UTC\t\t\t\t.\n"
	const exited = "ab-step-00000000000000aa\texited\t\t2026-12-17 10:00:00 +0000 UTC\t\t\t\t.\n"
	ctx := context.Background()

	l, fc, d := darwinLayer(t, false)
	fc.running = true
	d.set(t, "psstep", step+exited)
	var out strings.Builder
	if running, ok := noLiveBoxes(ctx, l, &out); ok || !running || !strings.Contains(out.String(), "ab-step-0123456789abcdef") || strings.Contains(out.String(), "00000000000000aa") {
		t.Fatalf("noLiveBoxes = running %v ok %v:\n%s", running, ok, out.String())
	}
	if folders, err := liveBoxFolders(ctx, l); err != nil || len(folders) != 1 || folders[0] != "ab-step-0123456789abcdef" {
		t.Fatalf("liveBoxFolders = %v, %v", folders, err)
	}
	found := false
	for _, s := range cliBoxSessions(ctx, l)() {
		if s.Name == "ab-step-0123456789abcdef" && s.Runtime == "box" {
			found = true
		}
		if s.Name == "ab-step-00000000000000aa" {
			t.Error("an exited step box counts as a live session")
		}
	}
	if !found {
		t.Fatal("cliBoxSessions does not name the running step box")
	}
	if !strings.Contains(d.log(), "label="+stepbox.LabelStep) {
		t.Fatalf("no step box listing:\n%s", d.log())
	}

	// Only exited ones: nothing refused.
	d.set(t, "psstep", exited)
	if _, ok := noLiveBoxes(ctx, l, io.Discard); !ok {
		t.Fatal("refused on an exited step box")
	}

	// The step listing fails: refused.
	d.set(t, "psstepfail", "1")
	out.Reset()
	if _, ok := noLiveBoxes(ctx, l, &out); ok || !strings.Contains(out.String(), "refusing") {
		t.Fatalf("a failed step listing passed: %s", out.String())
	}
}

// count is how many log lines hold sub.
func (l *logRec) count(sub string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			n++
		}
	}
	return n
}

// Slice E review m3 and re-review N1: an instance folder made under another
// store is never swept. When apps.db is missing, empty (0 bytes) or a link to
// nothing, Open makes a new store with a new id, so every folder there is
// older than it: each is kept and logged at every start, never removed at the
// next one.
func TestStartAppsNeverSweepsFoldersOlderThanTheStore(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, db string)
	}{
		{"missing", func(*testing.T, string) {}},
		{"zero bytes", func(t *testing.T, db string) { writeFile(t, db, "") }},
		{"dangling link", func(t *testing.T, db string) {
			if err := os.Symlink(filepath.Join(t.TempDir(), "gone.db"), db); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, _, _ := appsTestDeps(t)
			logs := &logRec{}
			d.logf = logs.logf
			kept := filepath.Join(d.dataDir, "apps", "00000000000000e1")
			mkdirAll(t, filepath.Join(kept, "runs"))
			writeFile(t, filepath.Join(kept, "state.db"), "x")
			c.setup(t, filepath.Join(d.dataDir, "apps", "apps.db"))
			for boot := 1; boot <= 2; boot++ {
				eng := startApps(d)
				eng.Begin()
				eng.Wait(5 * time.Second)
				if !present(filepath.Join(kept, "state.db")) {
					t.Fatalf("boot %d removed an instance folder older than the store", boot)
				}
				if n := logs.count("00000000000000e1 kept: no marker for this apps.db; delete it by hand if you no longer need it"); n != boot {
					t.Fatalf("boot %d: the kept folder is logged %d times, want once per boot:\n%s", boot, n, strings.Join(logs.lines, "\n"))
				}
			}
		})
	}
}

// Slice E round 3, M2: a delete that stopped halfway keeps the folder's
// marker, so the next start finishes it (here once the folder that could not
// be emptied is unlocked).
func TestStartAppsFinishesAHalfDoneDelete(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the folder mode")
	}
	d, _, _ := appsTestDeps(t)
	eng := startApps(d)
	in := enableFixture(t, eng.Svc)
	dir := filepath.Join(d.dataDir, "apps", in.ID)
	locked := filepath.Join(dir, "runs", "0000000000000001")
	mkdirAll(t, locked)
	writeFile(t, filepath.Join(locked, "report.md"), "x")
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	_, token, err := eng.Svc.DeleteFacts("proj", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Svc.Delete("proj", "fixture", token, "web"); err == nil {
		t.Fatal("Delete of a folder that cannot be emptied = nil")
	}
	eng.Begin()
	eng.Wait(5 * time.Second)
	if err := os.Chmod(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	eng = startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	if present(dir) {
		t.Fatal("the next start did not finish the half-done delete")
	}
}
