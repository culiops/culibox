//go:build linux

package box

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// lockFolder makes folder dir unsearchable (mode 0000) until the test ends, and
// skips the test where this user can still search it (root, or a process with
// CAP_DAC_READ_SEARCH); probe is a path below dir.
func lockFolder(t *testing.T, dir, probe string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root searches a 0000 folder")
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if _, err := os.Lstat(probe); !errors.Is(err, unix.EACCES) {
		t.Skipf("this user can still search a 0000 folder (lstat: %v)", err)
	}
}

// #442 round 2: the host lookup made before a reused box's table is read
// reaches the leaf, or finds the path gone: a component not there, or one that
// is not a directory (a file where a folder was). Either way the mount table
// decides. A symlink leaf is looked up as itself, as lstat does, and a path the
// kernel could not look up as given (not absolute, a NUL byte) is left out, as
// in the box VM.
func TestLookUpNoFollowReachesTheLeafOrFindsThePathGone(t *testing.T) {
	root := ctxTmp(t)
	dir, file := filepath.Join(root, "dir"), filepath.Join(root, "file")
	mkdirs(t, filepath.Join(dir, "sub"))
	writeFile(t, file, "x")
	writeFile(t, filepath.Join(dir, "sub", "CLAUDE.md"), "x")
	if err := os.Symlink("missing", filepath.Join(dir, "leaflink")); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{
		"a folder":                     dir,
		"a file":                       filepath.Join(dir, "sub", "CLAUDE.md"),
		"a symlink leaf":               filepath.Join(dir, "leaflink"),
		"a missing leaf":               filepath.Join(dir, "missing"),
		"below a missing folder":       filepath.Join(dir, "missing", "below"),
		"below a regular file":         filepath.Join(file, "below"),
		"two levels below a file":      filepath.Join(file, "a", "b"),
		"the root":                     "/",
		"a relative path":              "dir/sub",
		"a path with a NUL byte":       "/a\x00b",
		"a doubled and trailing slash": dir + "//sub/",
	} {
		if err := lookUpNoFollow(p); err != nil {
			t.Errorf("%s (%q): %v, want the lookup made and no error", name, p, err)
		}
	}
}

// A symlink above the leaf is a check that could not run: every checked host
// path was resolved, and walked with no symlink in it, when its mount was made
// (the workspace by resolvePath and workspaceID, a guard below it, a context
// path by CheckContextPathID, Desk's by its own check), so a link there now is
// a change, and following it would look up another path than the bind's
// source.
func TestLookUpNoFollowRefusesASymlinkAboveTheLeaf(t *testing.T) {
	root := ctxTmp(t)
	dir := filepath.Join(root, "dir")
	mkdirs(t, filepath.Join(dir, "sub"))
	writeFile(t, filepath.Join(dir, "sub", "CLAUDE.md"), "x")
	link := filepath.Join(root, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(root, "dangling")
	if err := os.Symlink(filepath.Join(root, "nowhere"), dangling); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(link, "sub", "CLAUDE.md"),
		filepath.Join(link, "sub"),
		filepath.Join(dangling, "x"),
	} {
		err := lookUpNoFollow(p)
		if err == nil || !strings.Contains(err.Error(), "it is a symlink") {
			t.Errorf("%s: %v, want a refusal for the symlink above the leaf", p, err)
		}
	}
}

// M1: an ancestor made unsearchable (the agent owns the workspace, and could
// chmod 000 it or a guard's parent) stops the walk before the leaf, so a bind
// about to be dropped would stay in the table: that is a check that could not
// run, never a path that is gone, even for a leaf that does not exist. The
// folder itself, under a searchable parent, is still looked up.
func TestLookUpNoFollowFailsClosedOnAnUnsearchableFolder(t *testing.T) {
	root := ctxTmp(t)
	locked := filepath.Join(root, "locked")
	mkdirs(t, filepath.Join(locked, "ws", ".claude"))
	writeFile(t, filepath.Join(locked, "ws", "CLAUDE.md"), "x")
	lockFolder(t, locked, filepath.Join(locked, "ws"))
	for _, p := range []string{
		filepath.Join(locked, "ws"),
		filepath.Join(locked, "ws", "CLAUDE.md"),
		filepath.Join(locked, "ws", ".claude"),
		filepath.Join(locked, "missing"),
	} {
		if err := lookUpNoFollow(p); !errors.Is(err, unix.EACCES) {
			t.Errorf("%s: %v, want permission denied", p, err)
		}
	}
	if err := lookUpNoFollow(locked); err != nil {
		t.Errorf("%s itself: %v, want it looked up", locked, err)
	}
}

// End to end on this host (readProcMountTables, the real lookups, the fake
// box's tables): a reused box whose workspace's parent was made unsearchable
// is refused as a check that could not run, with no table read. The same box,
// unlocked, passes, so the refusal is the lookup's.
func TestReusedBoxWithAPathThatCannotBeLookedUpIsRefused(t *testing.T) {
	x := newReusedFixture(t)
	reads := 0
	oldProc, oldRead := procMountTables, readMountTable
	t.Cleanup(func() { procMountTables, readMountTable = oldProc, oldRead })
	procMountTables = readProcMountTables
	readMountTable = func(p string) ([]byte, error) {
		reads++
		pid, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(p, "/proc/"), "/mountinfo"))
		if p == "/proc/self/mountinfo" {
			x.f.mu.Lock()
			pid = x.f.pids[x.name]
			x.f.mu.Unlock()
		} else if err != nil {
			return nil, err
		}
		host, box, err := x.f.mountTables(x.name, pid, nil)
		if p == "/proc/self/mountinfo" {
			return host, err
		}
		return box, err
	}
	if err := x.check(); err != nil || reads != 2 {
		t.Fatalf("unlocked: %v, %d table reads; want a pass from both tables", err, reads)
	}
	reads = 0
	lockFolder(t, filepath.Dir(x.ws), x.ws)
	err := x.check()
	want := "workspace " + x.ws + ": the in-box check could not run (reading the box's mount table: looking up " +
		x.ws + " on the host: " + x.ws + ": permission denied); refusing"
	if err == nil || err.Error() != want || !errors.Is(err, ErrWorkspaceMountChanged) || reads != 0 {
		t.Fatalf("locked: %v, %d table reads; want %q and no table read", err, reads, want)
	}
}

// A spawn into a running box looks its mounts up while it holds the lock of box
// starts. A disk that dies then, after the spawn's last check: the spawn is
// refused with the folder and the step, the box is kept as it is, and the next
// start of another project is not held up. So for a program folder and for a
// project's readable folder, with sessions in the box and without.
func TestHungMountOfARunningBoxDoesNotHoldTheLock(t *testing.T) {
	base := ctxTmp(t)
	src, ws, other := filepath.Join(base, "net", "src"), filepath.Join(base, "ws"), filepath.Join(base, "other")
	mkdirs(t, src, ws, other)
	for _, c := range []struct {
		name, step string
		mt         Mount
	}{
		{ToolFolderKind + " " + src, tryAgainFirst + unreadableToolsStep, ToolMount(src, src, hostIDPtr(t, src))},
		{"folder " + src, tryAgainOnce, Mount{Host: src, Box: src, ID: hostIDPtr(t, src), CheckID: true}},
	} {
		for _, live := range []bool{true, false} {
			t.Run(fmt.Sprintf("%.6s live %v", c.name, live), func(t *testing.T) {
				m, f := newTestManagerWithFake(t)
				serveFakeTables(t, f)
				h := hangDisk(t, filepath.Join(base, "net"))
				h.setWell(true)
				start := func(ws, id string, ro ...Mount) (string, error) {
					_, _, name, err := m.Wrap(context.Background(), ws, id, BoxKey{}, []string{"claude"}, nil, ro)
					return name, err
				}
				name, err := start(ws, "s-1", c.mt)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := start(ws, "s-2", c.mt); err != nil {
					t.Fatalf("a second session while the disk answers: %v", err)
				}
				m.ReleaseBox(name)
				if !live {
					m.ReleaseBox(name)
				}
				runs := f.runs()
				f.inspectHook = func(string) { h.setWell(false) }
				soon(t, "a start into the running box", func() {
					_, err := start(ws, "s-3", c.mt)
					want := c.name + ": " + folderNoAnswer + "; " + c.step
					if !errors.Is(err, ErrBoxUnavailable) || !errors.Is(err, ErrFolderNoAnswer) || !strings.HasSuffix(err.Error(), want) {
						t.Errorf("%v, want %q", err, want)
					}
				})
				if f.stops() != 0 || f.runs() != runs {
					t.Errorf("%d boxes removed, %d made; want the box kept", f.stops(), f.runs()-runs)
				}
				soon(t, "a start of another project", func() {
					if _, err := start(other, "s-4"); err != nil {
						t.Errorf("another project = %v", err)
					}
				})
				h.back()
				ToolReads.idle(t)
				f.inspectHook = nil
				if _, err := start(ws, "s-5", c.mt); err != nil {
					t.Errorf("once the disk is back = %v", err)
				}
			})
		}
	}
}

// serveFakeTables runs the real readProcMountTables, look-ups included, on the
// tables of f's boxes.
func serveFakeTables(t *testing.T, f *fakeClient) {
	t.Helper()
	oldProc, oldRead := procMountTables, readMountTable
	t.Cleanup(func() { procMountTables, readMountTable = oldProc, oldRead })
	procMountTables = readProcMountTables
	readMountTable = func(p string) ([]byte, error) {
		if p == "/proc/self/mountinfo" {
			return []byte(fakeHostTable), nil
		}
		pid, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(p, "/proc/"), "/mountinfo"))
		if err != nil {
			return nil, err
		}
		fakePidsMu.Lock()
		name := fakePids[pid].name
		fakePidsMu.Unlock()
		_, box, err := f.mountTables(name, pid, nil)
		return box, err
	}
}
