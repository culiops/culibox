package box

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// flipTree is the tree the flip tests race on:
//
//	root/shared/team/proj   the workspace (ws)
//	root/st/proj            what the workspace path leads to once team is a link (state)
//	root/shared/swap        a link to root/st (the issue's exchange partner)
//
// A manager whose StateRoot is state sees ws become its own data directory
// after the flip, which is the folder a workspace must never be.
func flipTree(t *testing.T) (root, ws, state string) {
	t.Helper()
	root = ctxTmp(t)
	ws, state = filepath.Join(root, "shared", "team", "proj"), filepath.Join(root, "st", "proj")
	mkdirs(t, ws, state)
	if err := os.Symlink(filepath.Join(root, "st"), filepath.Join(root, "shared", "swap")); err != nil {
		t.Fatal(err)
	}
	return root, ws, state
}

// flipTeam makes the workspace path of flipTree lead to the other tree: team is
// moved aside and a link to root/st takes its name. It is what a path component
// swapped between the checks and `docker run` looks like.
func flipTeam(t *testing.T, root string) {
	t.Helper()
	team := filepath.Join(root, "shared", "team")
	if err := os.Rename(team, team+".real"); err != nil {
		t.Error(err)
		return
	}
	if err := os.Symlink(filepath.Join(root, "st"), team); err != nil {
		t.Error(err)
	}
}

// onFirstRun runs fn on the first `docker run` the fake sees, before it records
// the mounts as docker would resolve them, and leaves the run itself to the
// fake. It chains to a runHook already installed.
func onFirstRun(f *fakeClient, fn func()) {
	inner := f.runHook
	done := false
	f.runHook = func(args []string) (string, bool, error) {
		if len(args) > 0 && args[0] == "run" && !done {
			done = true
			fn()
		}
		if inner != nil {
			return inner(args)
		}
		return "", false, nil
	}
}

func inBoxStatArgv(name string, paths ...string) []string {
	return append([]string{"exec", name, "/usr/bin/stat", "-c", inBoxStatFormat, "--"}, paths...)
}

// The workspace is read in the VM in the one batch, before the box exists, and
// then compared in the box by the existing in-box stat.
func TestWorkspaceIdentityIsReadInTheVMBeforeTheBoxIsCreated(t *testing.T) {
	v := &vmFake{}
	sf := &statFake{}
	m, _ := vmManager(t, v, sf)
	ws := ctxTmp(t)
	name, err := wrapWith(m, ws, "s1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if v.n() != 1 || !slices.Equal(v.calls[0], []string{ws}) {
		t.Fatalf("VM identity calls = %v, want one for the workspace %s", v.calls, ws)
	}
	if got := v.order(); got != "vmids,run,stat" {
		t.Fatalf("order = %q, want vmids,run,stat", got)
	}
	if want := inBoxStatArgv(name, ws); sf.n() != 1 || !slices.Equal(sf.calls[0], want) {
		t.Fatalf("in-box stat calls = %v, want one: %v", sf.calls, want)
	}
}

// An unreadable VM identity refuses the spawn before any box is made, and says
// it was the workspace, not a context path.
func TestWorkspaceVMReadErrorRefusesBeforeAnyBoxIsCreated(t *testing.T) {
	v := &vmFake{err: errors.New("path 1: a parent directory is a symlink, or the path is not clean")}
	m, f := vmManager(t, v, &statFake{})
	_, err := wrapWith(m, ctxTmp(t), "s1", nil)
	if !errors.Is(err, ErrWorkspaceMountChanged) || !errors.Is(err, ErrBoxUnavailable) {
		t.Fatalf("err = %v, want ErrWorkspaceMountChanged and ErrBoxUnavailable", err)
	}
	if errors.Is(err, ErrContextMountChanged) {
		t.Fatalf("err = %v, no context path is in this batch", err)
	}
	for _, want := range []string{"could not confirm workspace", "path 1"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want %q", err, want)
		}
	}
	if f.runs() != 0 {
		t.Fatalf("docker run called %d times", f.runs())
	}
}

// A path component swapped after the VM read the identity and before docker
// mounted the folder: the box shows another folder, so it is removed.
func TestWorkspaceFlippedAfterTheVMReadIsRefused(t *testing.T) {
	root, ws, _ := flipTree(t)
	v := &vmFake{}
	sf := &statFake{}
	m, f := vmManager(t, v, sf)
	onFirstRun(f, func() { flipTeam(t, root) })
	_, err := wrapWith(m, ws, "s1", nil)
	if !errors.Is(err, ErrWorkspaceMountChanged) || !errors.Is(err, ErrBoxUnavailable) {
		t.Fatalf("err = %v, want ErrWorkspaceMountChanged and ErrBoxUnavailable", err)
	}
	if !strings.Contains(err.Error(), "is not the one that was checked") {
		t.Fatalf("err = %v", err)
	}
	if f.runs() != 1 || f.stops() != 1 {
		t.Fatalf("runs=%d stops=%d, want the created box removed", f.runs(), f.stops())
	}
	for n, live := range m.active {
		if live != 0 {
			t.Fatalf("active[%s] = %d after a refused spawn", n, live)
		}
	}
}

// The workspace goes first, ahead of every context path, in the one VM read.
func TestVMBatchPutsTheWorkspaceFirst(t *testing.T) {
	v := &vmFake{ids: []FileID{{Dev: 44, Ino: 393}, {Dev: 44, Ino: 394}}}
	sf := &statFake{out: "44:393:0\n44:394:0"}
	m, f := vmManager(t, v, sf)
	ws := ctxTmp(t)
	name, err := wrapWith(m, ws, "s1", checkMounts(2))
	if err != nil {
		t.Fatal(err)
	}
	// The checked workspace is not one of the read-only extras: docker is still
	// given it once, writable, as before.
	var wsMounts []string
	for i, a := range f.runArgs[0] {
		if a == "--mount" && strings.Contains(f.runArgs[0][i+1], ",dst="+ws) {
			wsMounts = append(wsMounts, f.runArgs[0][i+1])
		}
	}
	if want := []string{bindMount(ws, ws, false)}; !slices.Equal(wsMounts, want) {
		t.Fatalf("workspace mounts in docker run = %v, want exactly %v", wsMounts, want)
	}
	if want := []string{ws, "/srv/ctx0", "/srv/ctx1"}; v.n() != 1 || !slices.Equal(v.calls[0], want) {
		t.Fatalf("VM identity calls = %v, want one: %v", v.calls, want)
	}
	if want := inBoxStatArgv(name, ws, "/srv/ctx0", "/srv/ctx1"); sf.n() != 1 || !slices.Equal(sf.calls[0], want) {
		t.Fatalf("in-box stat calls = %v, want one: %v", sf.calls, want)
	}
}

// A VM identity batch that fails with a context path in it is still the context
// refusal too, so a caller that tells those apart keeps doing so.
func TestVMReadErrorNamesTheWorkspaceAndTheContextPaths(t *testing.T) {
	v := &vmFake{err: errors.New("the VM is stopped")}
	m, _ := vmManager(t, v, &statFake{})
	ws := ctxTmp(t)
	_, err := wrapWith(m, ws, "s1", checkMounts(2))
	for _, target := range []error{ErrWorkspaceMountChanged, ErrBoxUnavailable, ErrContextMountChanged, ErrUnboxableWorkspace} {
		if !errors.Is(err, target) {
			t.Fatalf("err = %v, want it to be %v", err, target)
		}
	}
	want := "the box VM could not confirm workspace " + ws + " and context_paths /srv/ctx0, /srv/ctx1 (the VM is stopped); refusing"
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %q, want it to contain %q", err, want)
	}
}

// With the VM hook the guards' identities are the VM's too (the host's inode is
// not the one the box shows), read in the same batch as the workspace and only
// when the spawn creates the box. The box records them (LabelFileIDs), and a
// reused box has its guards compared with that record (#400), with no VM read
// for them, from its mount table read in the VM and no stat in it (#442).
func TestGuardIdentitiesAreReadInTheVMOnCreationOnly(t *testing.T) {
	v := &vmFake{}
	sf := &statFake{}
	m, _ := vmManager(t, v, sf)
	m.opts.GuardInPlace = true
	ws := ctxTmp(t)
	if err := os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte("# rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	claude, claudeMD := filepath.Join(ws, ".claude"), filepath.Join(ws, "CLAUDE.md")

	name, err := wrapWith(m, ws, "s1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{ws, claude, claudeMD}; v.n() != 1 || !slices.Equal(v.calls[0], want) {
		t.Fatalf("the creating spawn's VM read = %v, want one: %v", v.calls, want)
	}
	if want := inBoxStatArgv(name, ws, claude, claudeMD); sf.n() != 1 || !slices.Equal(sf.calls[0], want) {
		t.Fatalf("the creating spawn's stat = %v, want one: %v", sf.calls, want)
	}

	if _, err := wrapWith(m, ws, "s2", nil); err != nil {
		t.Fatal(err)
	}
	if want := []string{ws}; v.n() != 2 || !slices.Equal(v.calls[1], want) {
		t.Fatalf("the reused spawn's VM read = %v, want only the workspace: %v", v.calls, want)
	}
	if sf.n() != 1 {
		t.Fatalf("stat calls = %v, want the creating spawn's alone: a reused box is never exec'd into", sf.calls)
	}
	if got := v.order(); got != "vmids,run,stat,vmids,tables" {
		t.Fatalf("order = %q, want vmids,run,stat then vmids,tables for the reuse", got)
	}
}

// The same creation-time compare with the VM hook (macOS): a guard the box no
// longer shows as the file its VM identity was recorded for refuses the next
// spawn into the live box, which is kept, and no VM read is spent on the guards.
func TestAReplacedGuardIsComparedWithItsVMRecordOnReuse(t *testing.T) {
	v := &vmFake{}
	m, f := vmManager(t, v, nil)
	m.opts.GuardInPlace = true
	ws := ctxTmp(t)
	claudeMD := filepath.Join(ws, "CLAUDE.md")
	if err := os.WriteFile(claudeMD, []byte("# rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wrapWith(m, ws, "s1", nil); err != nil {
		t.Fatal(err)
	}
	tmp := claudeMD + ".tmp"
	if err := os.WriteFile(tmp, []byte("# rules, edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, claudeMD); err != nil {
		t.Fatal(err)
	}
	_, err := wrapWith(m, ws, "s2", nil)
	want := "guard " + claudeMD + ": it was replaced on the host since the box started, so the box no longer holds it read-only; refusing"
	if !errors.Is(err, ErrWorkspaceMountChanged) || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if !strings.Contains(err.Error(), "is kept") || f.runs() != 1 || f.stops() != 0 {
		t.Fatalf("err = %v, runs=%d stops=%d, want the live box kept", err, f.runs(), f.stops())
	}
	if want := []string{ws}; v.n() != 2 || !slices.Equal(v.calls[1], want) {
		t.Fatalf("the reused spawn's VM read = %v, want only the workspace: %v", v.calls, want)
	}
}

// #442, as on Linux (TestAReplacedGuardRefusesTheNextSpawnIntoALiveBox and
// TestAReplacedGuardRecreatesAnIdleBox): with the VM hook, a reused box whose
// guard has no entry in its mount table, read in the VM, is refused as dropped.
// A box with a session is kept and the spawn refused with the remedy; an idle
// one is removed and the same spawn gets a fresh box, checked in it. Nothing is
// exec'd into the reused box either way.
func TestAGuardGoneFromTheVMTableRefusesTheReusedBox(t *testing.T) {
	for _, idle := range []bool{false, true} {
		t.Run(map[bool]string{false: "live", true: "idle"}[idle], func(t *testing.T) {
			v := &vmFake{}
			m, f := vmManager(t, v, nil)
			m.opts.GuardInPlace = true
			ws := ctxTmp(t)
			claudeMD := filepath.Join(ws, "CLAUDE.md")
			if err := os.WriteFile(claudeMD, []byte("# rules\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			name, err := wrapWith(m, ws, "s1", nil)
			if err != nil {
				t.Fatal(err)
			}
			if idle {
				m.ReleaseBox(name)
			}
			f.showAt(name, claudeMD, "")
			execs := f.execCount()
			_, err = wrapWith(m, ws, "s2", nil)
			if f.reads() != 1 {
				t.Fatalf("table reads = %d, want the reused box's one, in the VM", f.reads())
			}
			if idle {
				if err != nil {
					t.Fatalf("the spawn after the idle box was removed: %v", err)
				}
				if f.runs() != 2 || f.stops() != 1 {
					t.Fatalf("runs=%d stops=%d, want the idle box removed and a fresh one made", f.runs(), f.stops())
				}
				if got := v.order(); !strings.HasSuffix(got, ",vmids,tables,vmids,run") {
					t.Fatalf("order = %q, want the reused box's VM identity and table read, then a fresh box", got)
				}
				return
			}
			want := "guard " + claudeMD + ": it was replaced on the host since the box started, so the box no longer holds it read-only; refusing"
			if !errors.Is(err, ErrWorkspaceMountChanged) || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want %q", err, want)
			}
			if !strings.Contains(err.Error(), "still runs 1 session(s) and is kept; end them") || f.runs() != 1 || f.stops() != 0 {
				t.Fatalf("err = %v, runs=%d stops=%d, want the live box kept", err, f.runs(), f.stops())
			}
			if f.execCount() != execs {
				t.Fatalf("execs since = %d, want none into the reused box", f.execCount()-execs)
			}
		})
	}
}
