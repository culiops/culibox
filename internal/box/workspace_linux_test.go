//go:build linux

package box

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// flipManager is a manager whose state root is the folder the workspace path
// leads to once it is flipped, over a fresh fake.
func flipManager(t *testing.T, state string) (*Manager, *fakeClient) {
	t.Helper()
	f := newFake()
	m, err := New(Options{DockerBin: "/usr/bin/docker", Image: "img", Instance: "TEST", IdleTTL: time.Hour,
		StateRoot: state, Client: f})
	if err != nil {
		t.Fatal(err)
	}
	return m, f
}

// The deterministic gate. The path is flipped after every check and before the
// box is created: docker mounts the folder the link now leads to, and the box
// that runs shows it. The spawn is refused and the box removed before any agent
// starts in it.
func TestWrapRefusesAWorkspaceFlippedBeforeDockerRun(t *testing.T) {
	root, ws, state := flipTree(t)
	m, f := flipManager(t, state)
	name := mustBoxName(t, m, ws)
	onFirstRun(f, func() { flipTeam(t, root) })

	argv, _, _, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil)
	if !errors.Is(err, ErrWorkspaceMountChanged) || !errors.Is(err, ErrBoxUnavailable) {
		t.Fatalf("err = %v, want ErrWorkspaceMountChanged and ErrBoxUnavailable", err)
	}
	// The box was created by this spawn, so the text says it changed while the
	// box started, and points to the requirement that docker must see host files
	// as they are: a repeat for every folder means it does not.
	want := "workspace " + ws + ": the mounted folder is not the one that was checked (it changed while the box started); refusing. " +
		"If this repeats for every folder, CuliBox's docker does not see host files as they are " +
		"(for example Docker Desktop for Linux or a remote docker host); run `culibox doctor` to check, and see Requirements at https://github.com/culiops/culibox/blob/main/docs/INSTALL.md#requirements."
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if f.runs() != 1 || f.stops() != 1 {
		t.Fatalf("runs=%d stops=%d, want the created box removed", f.runs(), f.stops())
	}
	if argv != nil {
		t.Fatalf("argv = %v, want none for a refused spawn", argv)
	}
	m.mu.Lock()
	live := m.active[name]
	m.mu.Unlock()
	if live != 0 {
		t.Fatalf("active[%s] = %d after a refused spawn", name, live)
	}
}

// The issue's race: the workspace's parent exchanged with a link, over and over,
// while boxes are started. Docker resolves the link when it runs, so a box may
// come up on the wrong folder; none may be allowed to start.
func TestWrapNeverStartsABoxOnAWorkspaceExchangedWithALink(t *testing.T) {
	root, ws, state := flipTree(t)
	team, swap := filepath.Join(root, "shared", "team"), filepath.Join(root, "shared", "swap")
	realID, stateID := lstatID(t, ws), lstatID(t, state)
	if realID.Same(stateID) {
		t.Fatal("the two folders share an identity; the test cannot tell them apart")
	}
	flip := func() error {
		return unix.Renameat2(unix.AT_FDCWD, team, unix.AT_FDCWD, swap, unix.RENAME_EXCHANGE)
	}
	if err := flip(); err != nil { // also proves the filesystem can exchange a directory and a link
		t.Skipf("RENAME_EXCHANGE unavailable here: %v", err)
	}
	if err := flip(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// team must be the directory again for the temp dir's removal.
		if fi, err := os.Lstat(team); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			_ = flip()
		}
	})
	stop, flips := make(chan struct{}), make(chan int)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		n := 0
		for {
			select {
			case <-stop:
				flips <- n
				return
			default:
			}
			if flip() != nil {
				flips <- n
				return
			}
			n++
		}
	}()

	const runs = 200
	var accepted, refused, leaked int
	for i := 0; i < runs; i++ {
		m, f := flipManager(t, state)
		_, _, name, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil)
		if err != nil {
			refused++
			// A refusal leaves no box behind: whatever the flip let docker
			// create is removed, never kept for the next spawn to reuse.
			if left := f.runningBoxes(); len(left) != 0 {
				t.Errorf("run %d: refused with %v, but boxes are left running: %v", i, err, left)
			}
			continue
		}
		f.mu.Lock()
		got, ok := f.mountIDs[name][ws]
		f.mu.Unlock()
		switch {
		case !ok:
			t.Errorf("run %d: the box %s has no mount of %s on record", i, name, ws)
		case got.Same(stateID):
			leaked++
		case got.Same(realID):
			accepted++
		default:
			t.Errorf("run %d: the box shows %+v, which is neither folder", i, got)
		}
	}
	close(stop)
	n := <-flips
	wg.Wait()
	t.Logf("%d runs while %d flips: %d started on the real folder, %d refused, %d started on the folder the link leads to", runs, n, accepted, refused, leaked)
	if n == 0 {
		t.Fatal("nothing was flipped; the test proved nothing")
	}
	if leaked != 0 {
		t.Fatalf("%d of %d boxes started on the folder the flip swapped in", leaked, runs)
	}
}

// A box left idle whose workspace folder was moved aside and made again (a
// private copy started over, Mac run 2026-11-30 UXE8) shows the old folder.
// One spawn removes it and starts a fresh box, which is checked like any other
// before the agent runs: the session starts on the folder that was checked.
func TestWrapRecreatesAnIdleBoxWhoseWorkspaceWasReplaced(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	ws := filepath.Join(ctxTmp(t), "ws")
	mkdirs(t, ws)
	_, _, name, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.ReleaseBox(name)
	replaceDir(t, ws)
	var mu sync.Mutex
	checks := 0 // in-box identity checks from here on
	f.stdoutHook = func(args []string) (string, bool, error) {
		if len(args) > 2 && args[0] == "exec" && args[2] == "/usr/bin/stat" {
			mu.Lock()
			checks++
			mu.Unlock()
		}
		return "", false, nil // the fake answers as the box would
	}
	reads := f.reads()

	if _, _, _, err = m.Wrap(context.Background(), ws, "s2", BoxKey{}, []string{"claude"}, nil, nil); err != nil {
		t.Fatalf("one spawn after the folder was replaced: %v", err)
	}
	if f.runs() != 2 || f.stops() != 1 {
		t.Fatalf("runs=%d stops=%d, want the stale box removed and one fresh box", f.runs(), f.stops())
	}
	f.mu.Lock()
	got, ok := f.mountIDs[name][ws]
	f.mu.Unlock()
	if want := *hostIDPtr(t, ws); !ok || !got.Same(want) {
		t.Fatalf("the fresh box shows %+v (recorded %v), want the new folder %+v", got, ok, want)
	}
	mu.Lock()
	n := checks
	mu.Unlock()
	// The stale box is checked from its mount table (#442), the fresh one in it.
	if r := f.reads() - reads; n != 1 || r != 1 {
		t.Fatalf("in-box checks = %d, table reads = %d, want 1 and 1: the stale box from its table, then the fresh box", n, r)
	}
	m.mu.Lock()
	live := m.active[name]
	m.mu.Unlock()
	if live != 1 {
		t.Fatalf("active = %d, want the session counted once", live)
	}
}

// The fresh box is checked too, and its refusal is final: one retry, never a
// loop, and a box that is not the checked folder never runs the agent.
func TestWrapRefusesWhenTheFreshBoxIsNotTheCheckedFolderEither(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	ws := filepath.Join(ctxTmp(t), "ws")
	mkdirs(t, ws)
	_, _, name, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.ReleaseBox(name)
	replaceDir(t, ws)
	// Every box from here on shows something that is not the checked folder.
	f.stdoutHook = func(args []string) (string, bool, error) {
		if len(args) > 2 && args[0] == "exec" && args[2] == "/usr/bin/stat" {
			return "1:1:0", true, nil
		}
		return "", false, nil
	}

	_, _, _, err = m.Wrap(context.Background(), ws, "s2", BoxKey{}, []string{"claude"}, nil, nil)
	if !errors.Is(err, ErrWorkspaceMountChanged) {
		t.Fatalf("err = %v, want ErrWorkspaceMountChanged", err)
	}
	// The refusal is the fresh box's: it changed while that box started.
	if want := "workspace " + ws + ": the mounted folder is not the one that was checked (it changed while the box started); refusing"; !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if f.runs() != 2 || f.stops() != 2 {
		t.Fatalf("runs=%d stops=%d, want the stale and the fresh box both removed, no third", f.runs(), f.stops())
	}
	if left := f.runningBoxes(); len(left) != 0 {
		t.Fatalf("boxes left running after the refusal: %v", left)
	}
	for n, live := range m.active {
		if live != 0 {
			t.Fatalf("active[%s] = %d after a refused spawn", n, live)
		}
	}
}

// The same with a session still running in the box: it is kept, and the refusal
// says how to get a good box.
func TestWrapKeepsALiveBoxWhoseWorkspaceWasReplaced(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	ws := filepath.Join(ctxTmp(t), "ws")
	mkdirs(t, ws)
	if _, _, _, err := m.Wrap(context.Background(), ws, "s1", BoxKey{}, []string{"claude"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	replaceDir(t, ws)

	_, _, _, err := m.Wrap(context.Background(), ws, "s2", BoxKey{}, []string{"claude"}, nil, nil)
	if !errors.Is(err, ErrWorkspaceMountChanged) || !strings.Contains(err.Error(), "still runs 1 session(s) and is kept") {
		t.Fatalf("err = %v, want ErrWorkspaceMountChanged and the live box kept", err)
	}
	if !strings.Contains(err.Error(), "(it was replaced since the box started)") {
		t.Fatalf("err = %v, want the reused-box text", err)
	}
	if f.runs() != 1 || f.stops() != 0 {
		t.Fatalf("runs=%d stops=%d, want the live box kept", f.runs(), f.stops())
	}
}
