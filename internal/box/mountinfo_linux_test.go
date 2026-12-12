//go:build linux

package box

import (
	"errors"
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
