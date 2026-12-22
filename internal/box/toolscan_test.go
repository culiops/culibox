package box

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// toolTree makes the files (a name ending in "/" is a folder) under a new short
// folder and returns it.
func toolTree(t *testing.T, names ...string) string {
	t.Helper()
	d := shortTmp(t)
	for _, n := range names {
		p := filepath.Join(d, n)
		if strings.HasSuffix(n, "/") {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestScanToolFolderCounts(t *testing.T) {
	d := toolTree(t, "a", "b", "lib/c", "lib/deep/d", "empty/")
	got, err := ScanToolFolder(d)
	if err != nil {
		t.Fatal(err)
	}
	// The folder, a, b, lib, lib/c, lib/deep, lib/deep/d, empty.
	if want := (ToolScan{Entries: 8, Direct: 4}); got != want {
		t.Fatalf("scan = %+v, want %+v", got, want)
	}
}

func TestScanToolFolderHardLink(t *testing.T) {
	d := toolTree(t, "a", "lib/deep/prog")
	other := toolTree(t)
	link := filepath.Join(d, "lib", "deep", "prog")
	if err := os.Link(link, filepath.Join(other, "same")); err != nil {
		t.Fatal(err)
	}
	got, err := ScanToolFolder(d)
	if err != nil {
		t.Fatal(err)
	}
	if got.HardLink != link || got.MountPoint != "" || got.IPC != "" {
		t.Fatalf("scan = %+v, want only the hard link %s", got, link)
	}
}

func TestScanToolFolderIPC(t *testing.T) {
	d := toolTree(t, "a", "lib/deep/")
	fifo := filepath.Join(d, "lib", "deep", "p")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	if got, err := ScanToolFolder(d); err != nil || got.IPC != fifo {
		t.Fatalf("fifo: scan = %+v, %v; want IPC %s", got, err, fifo)
	}
	d = toolTree(t, "a", "lib/")
	sock := filepath.Join(d, "lib", "s")
	listenUnix(t, sock)
	if got, err := ScanToolFolder(d); err != nil || got.IPC != sock {
		t.Fatalf("socket: scan = %+v, %v; want IPC %s", got, err, sock)
	}
}

// A link is an entry like any other: what it leads to is neither counted nor
// looked at.
func TestScanToolFolderFollowsNoLink(t *testing.T) {
	other := toolTree(t, "x", "y", "z")
	if err := os.Link(filepath.Join(other, "x"), filepath.Join(other, "x2")); err != nil {
		t.Fatal(err)
	}
	d := toolTree(t, "a")
	if err := os.Symlink(other, filepath.Join(d, "folder")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "x"), filepath.Join(d, "file")); err != nil {
		t.Fatal(err)
	}
	got, err := ScanToolFolder(d)
	if want := (ToolScan{Entries: 4, Direct: 3}); err != nil || got != want {
		t.Fatalf("scan = %+v, %v; want %+v", got, err, want)
	}
	if _, err := ScanToolFolder(filepath.Join(d, "folder")); err == nil {
		t.Fatal("a link given as the folder was walked")
	}
}

// Making a mount needs root, so this uses the ones a Linux machine has inside
// /dev (/dev/pts, /dev/shm).
func TestScanToolFolderMountPoint(t *testing.T) {
	const dir, inside = "/dev", "/dev/pts"
	top, err := os.Stat(dir)
	if err != nil {
		t.Skip(err)
	}
	sub, err := os.Stat(inside)
	if err != nil || sub.Sys().(*syscall.Stat_t).Dev == top.Sys().(*syscall.Stat_t).Dev {
		t.Skipf("nothing is mounted at %s here", inside)
	}
	got, err := ScanToolFolder(dir)
	if err != nil {
		t.Skipf("%s cannot be walked here: %v", dir, err)
	}
	if fi, err := os.Stat(got.MountPoint); err != nil || !fi.IsDir() || !strings.HasPrefix(got.MountPoint, dir+"/") {
		t.Fatalf("scan = %+v, want a folder mounted in %s", got, dir)
	}
}

func TestScanToolFolderErrors(t *testing.T) {
	old := socketScanMaxEntries
	socketScanMaxEntries = 5
	t.Cleanup(func() { socketScanMaxEntries = old })
	// The folder and four entries: at the limit.
	if _, err := ScanToolFolder(toolTree(t, "a", "b", "c", "d")); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
	got, err := ScanToolFolder(toolTree(t, "a", "b", "c", "lib/d"))
	if !errors.Is(err, ErrToolFolderTooLarge) || got != (ToolScan{}) {
		t.Fatalf("over the limit: scan = %+v, err = %v", got, err)
	}
	if _, err := ScanToolFolder(filepath.Join(toolTree(t), "none")); err == nil {
		t.Fatal("a missing folder passed")
	}
	if _, err := ScanToolFolder(filepath.Join(toolTree(t, "a"), "a")); err == nil {
		t.Fatal("a file passed as a folder")
	}
	if os.Geteuid() == 0 {
		return // root reads any folder
	}
	d := toolTree(t, "locked/")
	locked := filepath.Join(d, "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	if _, err := ScanToolFolder(d); err == nil || !strings.Contains(err.Error(), ToolFolderKind) {
		t.Fatalf("an unreadable folder inside: err = %v", err)
	}
}

// TestContextPathRefusal runs the real check, so a change of one of its texts
// shows here and not as a missing reason on the screen.
func TestContextPathRefusal(t *testing.T) {
	base := toolTree(t, "file", "home/.ssh/tools/", "home/ok/", "data/sub/", "real/tools/", "sock/a/", "big/a", "big/b", "big/c", "big/d", "a,b/",
		"odd: does not exist/", "odd is a symlink; list the real path/a/")
	home, data := filepath.Join(base, "home"), filepath.Join(base, "data")
	if err := os.Symlink(filepath.Join(base, "real"), filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	listenUnix(t, filepath.Join(base, "sock", "a", "s"))
	listenUnix(t, filepath.Join(base, "file.sock"))
	old := socketScanMaxEntries
	socketScanMaxEntries = 4
	t.Cleanup(func() { socketScanMaxEntries = old })

	for _, c := range []struct {
		p    string
		want PathRefusal
	}{
		{"none", PathGone},
		{"none: does not exist", PathGone},
		{"link/tools", PathLink},
		{"link", PathLink},
		{"home", PathHome},
		{"", PathHoldsHome},
		{"home/.ssh", PathHostSecrets},
		{"home/.ssh/tools", PathHostSecrets},
		{"data", PathProtected},
		{"data/sub", PathProtected},
		{"sock", PathIPC},
		{"big", PathTooLarge},
		{"a,b", PathBadChar},
		{"file.sock", PathNotFolder},
	} {
		p := filepath.Join(base, c.p)
		err := CheckContextPath(p, home, []ProtectedDir{DataDirProtected(data)}, nil)
		if err == nil {
			t.Errorf("%s: not refused", p)
			continue
		}
		if got := ContextPathRefusal(p, err); got != c.want {
			t.Errorf("%s: refusal = %q, want %q (%v)", p, got, c.want, err)
		}
	}
	for _, name := range []string{"home/ok", "odd: does not exist", "odd is a symlink; list the real path"} {
		p := filepath.Join(base, name)
		if err := CheckContextPath(p, home, nil, nil); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	p := filepath.Join(base, "real")
	for _, err := range []error{nil, errors.New("does not exist"), fmt.Errorf("x: %w", ErrUnboxableWorkspace),
		ctxPathRefuse(p, "cannot be read (does not exist)"), ctxPathRefuse("/other", "does not exist")} {
		if got := ContextPathRefusal(p, err); got != "" {
			t.Errorf("ContextPathRefusal(%v) = %q, want none", err, got)
		}
	}
}
