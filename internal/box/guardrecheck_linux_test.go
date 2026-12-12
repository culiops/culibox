//go:build linux

package box

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// flipGuardOnFirstRun makes the guard .claude of ws a link to the state root
// between the guards being derived and docker mounting them, as the flip tests
// do, and returns a func that puts the real folder back.
func flipGuardOnFirstRun(t *testing.T, m *Manager, f *fakeClient, ws string) (restore func()) {
	t.Helper()
	claude := filepath.Join(ws, ".claude")
	onFirstRun(f, func() {
		if err := os.Rename(claude, claude+".real"); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(m.opts.StateRoot, claude); err != nil {
			t.Error(err)
		}
	})
	return func() {
		_ = os.Remove(claude)
		if err := os.Rename(claude+".real", claude); err != nil {
			t.Error(err)
		}
	}
}

// A box this spawn created that fails the guard check, and could not be removed
// (docker rm failed), is still running. The next spawn must not take it for a
// reused box, whose guards are not compared: it is removed first, and the spawn
// gets a box whose guards were checked.
func TestAGuardRefusedBoxThatCouldNotBeRemovedIsNotReusedUnchecked(t *testing.T) {
	m, f, ws := guardFlipWorkspace(t)
	restore := flipGuardOnFirstRun(t, m, f, ws)
	f.stopFails = 1
	name := mustBoxName(t, m, ws)
	_, _, _, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil)
	if !errors.Is(err, ErrWorkspaceMountChanged) || !strings.Contains(err.Error(), "could not be removed") {
		t.Fatalf("err = %v, want the guard refusal with the failed removal named", err)
	}
	if st, _ := f.Inspect(context.Background(), name); st != StateRunning {
		t.Fatalf("test setup: the box is %v, want it still running after the failed removal", st)
	}
	restore()
	_, _, _, err = m.Wrap(context.Background(), ws, "s2", BoxKey{}, []string{"claude"}, nil, nil)
	if err != nil {
		t.Fatalf("the next spawn, once the box can be removed: %v", err)
	}
	if f.runs() != 2 || f.stops() != 2 {
		t.Fatalf("runs=%d stops=%d, want the refused box removed again and a new one created, not reused", f.runs(), f.stops())
	}
}

// While the box still cannot be removed, the spawn is refused: it never runs in
// a box whose guard did not match.
func TestAGuardRefusedBoxThatStillCannotBeRemovedRefusesTheSpawn(t *testing.T) {
	m, f, ws := guardFlipWorkspace(t)
	restore := flipGuardOnFirstRun(t, m, f, ws)
	f.stopFails = 2
	if _, _, _, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil); err == nil {
		t.Fatal("the flipped guard was accepted")
	}
	restore()
	_, _, _, err := m.Wrap(context.Background(), ws, "s2", BoxKey{}, []string{"claude"}, nil, nil)
	if !errors.Is(err, ErrBoxUnavailable) || !strings.Contains(err.Error(), "could not be removed") {
		t.Fatalf("err = %v, want the spawn refused because the box could not be removed", err)
	}
	wantNext(t, err, NextRetry, "")
	if f.runs() != 1 {
		t.Fatalf("runs = %d, want the refused box not reused and no new one created over it", f.runs())
	}
}

// olden makes box name look like one an older CuliBox made: no LabelIdentity
// (from before the workspace identity check) and no LabelFileIDs (from before
// #400), so it holds no record of what its checked binds were made on.
func olden(f *fakeClient, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.labels[name], LabelIdentity)
	delete(f.labels[name], LabelFileIDs)
}

// An idle box an older CuliBox made is removed on reuse and the same spawn gets
// a fresh box, which carries the record: it is recreated once, even with nothing
// changed, because without a record a guard whose bind dropped cannot be told
// from one that holds (#400).
func TestAnIdleOldBoxIsRecreatedOnceOnReuse(t *testing.T) {
	m, f, ws := guardFlipWorkspace(t)
	claude := filepath.Join(ws, "CLAUDE.md")
	writeFile(t, claude, "# rules\n")
	_, _, name, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.ReleaseBox(name)
	olden(f, name)
	if _, _, _, err = m.Wrap(context.Background(), ws, "s2", BoxKey{}, []string{"claude"}, nil, nil); err != nil {
		t.Fatalf("err = %v, want the old box replaced by a fresh one in the same spawn", err)
	}
	if f.stops() != 1 || f.runs() != 2 {
		t.Fatalf("stops=%d runs=%d, want the idle old box removed and one fresh box", f.stops(), f.runs())
	}
	ids := recordedIDs(t, f, name)
	if i := slices.IndexFunc(ids, func(b bornID) bool { return b.Box == claude }); i < 0 || !ids[i].ID.Same(lstatID(t, claude)) {
		t.Fatalf("the fresh box records %+v, want %s at %+v", ids, claude, lstatID(t, claude))
	}
	// Once: the fresh box has the record and is reused.
	m.ReleaseBox(name)
	if _, _, _, err = m.Wrap(context.Background(), ws, "s3", BoxKey{}, []string{"claude"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if f.stops() != 1 || f.runs() != 2 {
		t.Fatalf("stops=%d runs=%d, want the fresh box reused", f.stops(), f.runs())
	}
}

// A live box an older CuliBox made is reused as before #400: its guards are
// compared once, with the host, and never again, so a later save by rename does
// not refuse the next session. Without a record that is also a known limit: a
// guard whose bind the kernel drops after that one comparison is not seen; the
// box keeps it until its sessions end (docs/SECURITY.md). (Since #442 the one
// comparison reads the box's mount table, so a bind already dropped by then is
// refused: TestALiveOldBoxComparesItsGuardsOnItsFirstReuse.)
func TestALiveOldBoxIsReusedWithItsGuardsComparedOnce(t *testing.T) {
	m, f, ws := guardFlipWorkspace(t)
	sf := &statFake{}
	sf.install(f)
	claude := filepath.Join(ws, "CLAUDE.md")
	writeFile(t, claude, "# rules\n")
	_, _, name, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	olden(f, name)
	if _, _, _, err := m.Wrap(context.Background(), ws, "s2", BoxKey{}, []string{"claude"}, nil, nil); err != nil {
		t.Fatalf("a live old box whose guards match: %v", err)
	}
	// Both reuses are read from the box's mount table, never by stat in it (#442).
	if sf.n() != 1 || f.reads() != 1 {
		t.Fatalf("stats=%d table reads=%d, want the stat on the created box only and one table read", sf.n(), f.reads())
	}
	// The save by rename detaches the guard's bind (no entry in the box's mount
	// table any more). Compared now, that would refuse the spawn, so the third
	// session passing is the guards not compared again: the workspace alone.
	replaceByRename(t, claude, "# edited\n")
	if _, _, _, err := m.Wrap(context.Background(), ws, "s3", BoxKey{}, []string{"claude"}, nil, nil); err != nil {
		t.Fatalf("the third session after a save by rename: %v", err)
	}
	if sf.n() != 1 || f.reads() != 2 {
		t.Fatalf("stats=%d table reads=%d, want the second reuse read from the table too", sf.n(), f.reads())
	}
	if f.runs() != 1 || f.stops() != 0 {
		t.Fatalf("runs=%d stops=%d, want the one live box reused", f.runs(), f.stops())
	}
}

// The first reuse of a live box an older CuliBox made compares its guards: one
// whose bind is gone from the box's mount table is refused, and the box kept.
// Without a record (no born) that is the entry at the guard's path, which must
// be the bind of the host's file there (#442); before, a bind the kernel dropped
// read as the host's current file and passed (TestALiveOldBoxIsReusedWithItsGuardsComparedOnce).
func TestALiveOldBoxComparesItsGuardsOnItsFirstReuse(t *testing.T) {
	m, f, ws := guardFlipWorkspace(t)
	claude := filepath.Join(ws, "CLAUDE.md")
	writeFile(t, claude, "# rules\n")
	_, _, name, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	olden(f, name)
	f.showAt(name, claude, "")
	_, _, _, err = m.Wrap(context.Background(), ws, "s2", BoxKey{}, []string{"claude"}, nil, nil)
	if !errors.Is(err, ErrWorkspaceMountChanged) {
		t.Fatalf("err = %v, want ErrWorkspaceMountChanged", err)
	}
	if want := "guard " + claude + ": the mounted file or folder is not the one that was checked (it was replaced since the box started); refusing"; !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
	wantKept(t, f, err)
}

// A box this build created carries the label, so its guards are compared on
// reuse only with the identity it recorded when it was created (see
// TestGuardsAreComparedWithTheirCreationIdentityOnReuse).
func TestANewBoxCarriesTheIdentityLabel(t *testing.T) {
	m, f, ws := guardFlipWorkspace(t)
	_, _, name, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if f.labels[name][LabelIdentity] != "1" {
		t.Fatalf("labels = %v, want %s=1", f.labels[name], LabelIdentity)
	}
}

// The identity label says a box was made by a checking build, not that it passed.
// A box left running by a failed removal at boot (Reconcile), whose guard check
// may never have finished (a crash between `docker run` and the check), is not
// reused as it is: the next spawn removes it first and creates one that is checked.
func TestAnOrphanReconcileCouldNotRemoveIsNotReusedUnchecked(t *testing.T) {
	m, f, ws := guardFlipWorkspace(t)
	writeFile(t, filepath.Join(ws, "CLAUDE.md"), "# rules\n")
	_, _, name, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.ReleaseBox(name) // idle, as after a daemon restart
	f.existing = append(f.existing, name)
	f.stopFails = 1
	if err := m.Reconcile(context.Background()); err == nil {
		t.Fatal("test setup: the removal was meant to fail")
	}
	if f.labels[name][LabelIdentity] != "1" {
		t.Fatal("test setup: the orphan must carry the identity label")
	}
	// The guard file was replaced meanwhile: a reused box would still show the old one.
	tmp := filepath.Join(ws, "CLAUDE.md.tmp")
	writeFile(t, tmp, "# other\n")
	if err := os.Rename(tmp, filepath.Join(ws, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Wrap(context.Background(), ws, "s2", BoxKey{}, []string{"claude"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if f.runs() != 2 || f.stops() != 2 {
		t.Fatalf("runs=%d stops=%d, want the orphan removed again and a checked box created, not reused", f.runs(), f.stops())
	}
}
