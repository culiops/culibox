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

// Every guard carries the identity of the file or directory it was derived from,
// and is marked for the in-box check: the box that docker creates must show these
// very files at these paths.
func TestInPlaceMountsAtRecordsEachGuardsIdentity(t *testing.T) {
	ws := realTemp(t)
	gitRepo(t, ws, "[core]\n\thooksPath = .husky/_\n")
	mkdirs(t, filepath.Join(ws, ".husky", "_"))
	writeFile(t, filepath.Join(ws, "CLAUDE.md"), "# rules\n")
	writeFile(t, filepath.Join(ws, ".mcp.json"), "{}\n")
	got, err := inPlaceMountsAt(workspace{Given: ws, Path: ws})
	if err != nil {
		t.Fatal(err)
	}
	wantMounts(t, ws, got, ".git", ".claude", "CLAUDE.md", ".mcp.json", ".husky")
	for _, mt := range got {
		if !mt.CheckID || mt.kind != mountGuard {
			t.Errorf("guard %s: CheckID=%v kind=%v, want it checked as a guard", mt.Host, mt.CheckID, mt.kind)
		}
		if want := lstatID(t, mt.Host); mt.ID == nil || mt.ID.Dev != want.Dev || mt.ID.Ino != want.Ino || mt.ID.Birth != want.Birth {
			t.Errorf("guard %s: ID = %+v, want the %+v the host has for it", mt.Host, mt.ID, lstatID(t, mt.Host))
		}
	}
}

// guardFlipWorkspace is a repository workspace with a manager whose state root
// is the folder a flipped guard will lead to.
func guardFlipWorkspace(t *testing.T) (m *Manager, f *fakeClient, ws string) {
	t.Helper()
	m, f = guardMgr(t, true)
	ws = realTemp(t)
	gitRepo(t, ws, "")
	mkdirs(t, filepath.Join(ws, ".claude"))
	return m, f, ws
}

// A guard path flipped to a link after the guards were derived and before docker
// mounts it: docker follows the link and the read-only guard would show the
// state root. The box that comes up is refused and removed.
func TestWrapRefusesAGuardFlippedBeforeDockerRun(t *testing.T) {
	m, f, ws := guardFlipWorkspace(t)
	claude := filepath.Join(ws, ".claude")
	onFirstRun(f, func() {
		if err := os.Rename(claude, claude+".real"); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(m.opts.StateRoot, claude); err != nil {
			t.Error(err)
		}
	})
	_, _, _, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil)
	if !errors.Is(err, ErrWorkspaceMountChanged) || !errors.Is(err, ErrBoxUnavailable) {
		t.Fatalf("err = %v, want ErrWorkspaceMountChanged and ErrBoxUnavailable", err)
	}
	// A guard is a file or folder of the workspace, not the workspace: named as
	// a guard, with the box created by this spawn, and without the docker
	// requirement (one guard says nothing about every folder).
	want := "guard " + claude + ": the mounted file or folder is not the one that was checked (it changed while the box started); refusing"
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if strings.Contains(err.Error(), "workspace "+claude) || strings.Contains(err.Error(), "INSTALL.md") {
		t.Fatalf("err = %v, a guard must not be called the workspace or cite the docker requirement", err)
	}
	if f.runs() != 1 || f.stops() != 1 {
		t.Fatalf("runs=%d stops=%d, want the created box removed", f.runs(), f.stops())
	}
}

// On reuse a guard is compared with the identity its bind was made on, which
// the box recorded when it was created (#400), not with what the host path shows
// now: while the bind still holds that file (nothing replaced it in the box),
// a host path that shows another file does not refuse the session. The
// creating spawn's one in-box stat has the guards after the workspace; the
// reused spawn reads the box's mount table instead, and execs nothing in it
// (#442).
func TestGuardsAreComparedWithTheirCreationIdentityOnReuse(t *testing.T) {
	m, f, ws := guardFlipWorkspace(t)
	sf := &statFake{}
	sf.install(f)
	claude := filepath.Join(ws, "CLAUDE.md")
	writeFile(t, claude, "# rules\n")
	_, _, name, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	first := sf.calls[0]
	if len(first) < 8 || first[6] != ws || !slices.Contains(first[7:], claude) {
		t.Fatalf("the creating spawn's stat = %v, want the workspace first and the guards after it", first)
	}
	// The host path now shows another file, while the box's bind still holds
	// the one it was made on (kept reachable by a second name, which the fake's
	// bind then reads, as a bind that was not detached would).
	held := filepath.Join(ws, "held")
	if err := os.Link(claude, held); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.sources[name][claude] = held
	f.mu.Unlock()
	tmp := claude + ".tmp"
	writeFile(t, tmp, "# rules, edited\n")
	if err := os.Rename(tmp, claude); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.Wrap(context.Background(), ws, "s2", BoxKey{}, []string{"claude"}, nil, nil); err != nil {
		t.Fatalf("the second session in the live box: %v", err)
	}
	if sf.n() != 1 || f.execCount() != 1 || f.reads() != 1 {
		t.Fatalf("stat calls = %v, execs %d, table reads %d; want the creating spawn's stat and one table read on reuse",
			sf.calls, f.execCount(), f.reads())
	}
	if f.runs() != 1 || f.stops() != 0 {
		t.Fatalf("runs=%d stops=%d, want the live box reused", f.runs(), f.stops())
	}
}
