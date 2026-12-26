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

// noTable is a machine without a mount table (macOS): devices are compared.
var noTable = HostMounts{read: true}

func TestScanToolFolderCounts(t *testing.T) {
	d := toolTree(t, "a", "b", "lib/c", "lib/deep/d", "empty/")
	got, err := ScanToolFolder(d, noTable)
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
	got, err := ScanToolFolder(d, noTable)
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
	if got, err := ScanToolFolder(d, noTable); err != nil || got.IPC != fifo {
		t.Fatalf("fifo: scan = %+v, %v; want IPC %s", got, err, fifo)
	}
	d = toolTree(t, "a", "lib/")
	sock := filepath.Join(d, "lib", "s")
	listenUnix(t, sock)
	if got, err := ScanToolFolder(d, noTable); err != nil || got.IPC != sock {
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
	got, err := ScanToolFolder(d, noTable)
	if want := (ToolScan{Entries: 4, Direct: 3}); err != nil || got != want {
		t.Fatalf("scan = %+v, %v; want %+v", got, err, want)
	}
	if _, err := ScanToolFolder(filepath.Join(d, "folder"), noTable); err == nil {
		t.Fatal("a link given as the folder was walked")
	}
}

// Without a mount table a folder on another device is a mount. Making one needs
// root, so this uses the ones a Linux machine has inside /dev.
func TestScanToolFolderOtherDevice(t *testing.T) {
	const dir, inside = "/dev", "/dev/pts"
	top, err := os.Stat(dir)
	if err != nil {
		t.Skip(err)
	}
	sub, err := os.Stat(inside)
	if err != nil || sub.Sys().(*syscall.Stat_t).Dev == top.Sys().(*syscall.Stat_t).Dev {
		t.Skipf("nothing is mounted at %s here", inside)
	}
	got, err := ScanToolFolder(dir, noTable)
	if err != nil {
		t.Skipf("%s cannot be walked here: %v", dir, err)
	}
	if fi, err := os.Stat(got.MountPoint); err != nil || !fi.IsDir() || !strings.HasPrefix(got.MountPoint, dir+"/") {
		t.Fatalf("scan = %+v, want a folder mounted in %s", got, dir)
	}
}

func readMounts(t *testing.T) HostMounts {
	t.Helper()
	hm, err := ReadHostMounts()
	if err != nil {
		t.Fatal(err)
	}
	return hm
}

// A mount inside the folder is found in the mount table, so one from the same
// disk, and one over a single file, is found too.
func TestScanToolFolderMountTable(t *testing.T) {
	d := toolTree(t, "a", "my lib/deep/x")
	base := mountLine(1, 0, "8:1", "/", "/")
	for _, c := range []struct{ name, point, want string }{
		{"a folder", d + "/my lib/deep", d + "/my lib/deep"},
		{"a file", d + "/a", d + "/a"},
		{"the folder itself", d, ""},
		{"beside it", d + "2", ""},
		{"above it", filepath.Dir(d), ""},
	} {
		withMountInfo(t, base+mountLine(2, 1, "8:1", "/ws/x", c.point), nil, nil)
		got, err := ScanToolFolder(d, readMounts(t))
		if err != nil || got.MountPoint != c.want {
			t.Errorf("%s: scan = %+v, %v; want mount point %q", c.name, got, err, c.want)
		}
	}
	if got, err := ScanToolFolder(d, HostMounts{}); err == nil {
		t.Errorf("a table that was never read: scan = %+v, no error", got)
	}
}

// The real table of this machine, on the first mount that has a parent folder.
func TestScanToolFolderRealMountTable(t *testing.T) {
	if hostMountInfo == nil {
		t.Skip("no mount table on this OS")
	}
	hm := readMounts(t)
	for _, m := range hm.ms {
		dir := filepath.Dir(m.point)
		if dir == "/" {
			continue
		}
		if got, err := ScanToolFolder(dir, hm); err != nil || !strings.HasPrefix(got.MountPoint, dir+"/") {
			t.Fatalf("scan of %s = %+v, %v; %s is mounted in it", dir, got, err, m.point)
		}
		return
	}
	t.Skip("nothing is mounted below a folder here")
}

func TestReadHostMounts(t *testing.T) {
	line := mountLine(1, 0, "8:1", "/", "/")
	for name, table := range map[string]string{"cut short": strings.TrimSuffix(line, "\n"), "not a table": "x\n"} {
		withMountInfo(t, table, nil, nil)
		if _, err := ReadHostMounts(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// The options of a file system can hold spaces (a Windows path of WSL): no box
	// would start on that machine if they were no table.
	withMountInfo(t, line+"2 1 0:70 / /mnt/c rw - 9p C:\\134 rw,aname=drvfs;path=C:\\Program Files\\x;uid=1000\n", nil, nil)
	if !readMounts(t).MountedAt("/mnt/c") {
		t.Error("a mount with spaces in its options is left out")
	}
	withMountInfo(t, "", errors.New("denied"), nil)
	if _, err := ReadHostMounts(); err == nil {
		t.Error("an unreadable table: no error")
	}
	withMountInfo(t, "", nil, nil) // an OS without one
	if in, err := readMounts(t).Alias("/a", "/b"); in || err != nil {
		t.Errorf("no table: Alias = %v, %v", in, err)
	}
	if _, err := (HostMounts{}).Alias("/a", "/b"); err == nil {
		t.Error("a table that was never read: no error")
	}
}

// TestHostMountsAlias: /<d>/alias is a bind mount of <d>/ws/tools.
func TestHostMountsAlias(t *testing.T) {
	d := toolTree(t, "ws/tools/bin/", "ws/other/", "alias/bin/", "plain/")
	if err := os.Symlink(d+"/alias", d+"/link"); err != nil {
		t.Fatal(err)
	}
	table := mountLine(1, 0, "8:1", "/", "/") + mountLine(2, 1, "8:1", d+"/ws/tools", d+"/alias")
	same := func(a, b string) bool {
		on := func(p string) string { return strings.Replace(p, d+"/alias", d+"/ws/tools", 1) }
		return on(a) == on(b)
	}
	withMountInfo(t, table, nil, same)
	hm := readMounts(t)
	for _, c := range []struct {
		p, dir string
		want   bool
	}{
		{"alias", "ws", true},
		{"alias/bin", "ws", true},
		{"alias", "ws/tools", true},
		{"alias/bin", "ws/tools", true},
		{"link/bin", "ws", true},
		{"alias/new/later", "ws", true}, // not made yet
		{"ws/tools/bin", "alias", true},
		{"ws", "alias", false},
		{"alias", "ws/other", false},
		{"plain", "ws", false},
		{"ws/other", "alias", false},
	} {
		if got, err := hm.Alias(filepath.Join(d, c.p), filepath.Join(d, c.dir)); err != nil || got != c.want {
			t.Errorf("Alias(%s, %s) = %v, %v; want %v", c.p, c.dir, got, err, c.want)
		}
	}
	// The table says one folder and the disk says two: not guessed at.
	withMountInfo(t, table, nil, nil)
	sameHostDir = func(string, string) bool { return false }
	if _, err := readMounts(t).Alias(d+"/alias", d+"/ws"); err == nil {
		t.Error("an alias the disk does not confirm: no error")
	}
	// A table without / cannot be followed.
	withMountInfo(t, mountLine(2, 1, "8:1", "/x", d+"/other"), nil, nil)
	if _, err := readMounts(t).Alias(d+"/alias", d+"/ws"); err == nil {
		t.Error("a table that cannot be followed: no error")
	}
}

// A part of one folder can be mounted in the other, or a part of both can come
// from a third place. The table alone says so.
func TestHostMountsPartMountedIn(t *testing.T) {
	d := toolTree(t, "tools/lib/deep/", "ws/x/", "ws/deep/", "far/", "link-to/")
	if err := os.Symlink(d+"/ws", d+"/link"); err != nil {
		t.Fatal(err)
	}
	root := mountLine(1, 0, "8:1", "/", "/")
	bind := func(id int, dev, src, point string) string { return mountLine(id, 1, dev, src, d+"/"+point) }
	for _, c := range []struct {
		name, table   string
		inWS, inTools bool // a part of tools in ws, a part of ws in tools
	}{
		{"no mount", root, false, false},
		{"a part of tools", root + bind(2, "8:1", d+"/tools/lib", "ws/x"), true, false},
		{"tools itself", root + bind(2, "8:1", d+"/tools", "ws/x"), true, false},
		{"what holds tools", root + bind(2, "8:1", d, "ws/x"), true, false},
		{"a part of ws", root + bind(2, "8:1", d+"/ws/deep", "tools/lib"), false, true},
		{"from a third place, below ws's", root + bind(2, "8:1", "/third/a", "tools/lib") + bind(3, "8:1", "/third", "ws/x"), true, true},
		{"from a third place, above ws's", root + bind(2, "8:1", "/third", "tools/lib") + bind(3, "8:1", "/third/a", "ws/x"), true, true},
		{"third places apart", root + bind(2, "8:1", "/third/a", "tools/lib") + bind(3, "8:1", "/third/ab", "ws/x"), false, false},
		{"another disk", root + bind(2, "8:2", d+"/tools/lib", "ws/x"), false, false},
		{"tools is a mount itself", root + bind(2, "8:1", "/src", "tools") + bind(3, "8:1", "/src/lib", "ws/x"), true, false},
		{"what tools covers", root + bind(2, "8:1", "/src", "tools") + bind(3, "8:1", d+"/tools/lib", "ws/x"), false, false},
		{"a mount that is covered", root + bind(2, "8:1", d+"/tools/lib", "ws/x/y") + bind(3, "8:3", "/", "ws/x"), false, false},
		{"beside ws", root + bind(2, "8:1", d+"/tools/lib", "ws2"), false, false},
	} {
		withMountInfo(t, c.table, nil, nil)
		hm := readMounts(t)
		for _, ws := range []string{d + "/ws", d + "/link"} {
			if got, err := hm.PartMountedIn(d+"/tools", ws); err != nil || got != c.inWS {
				t.Errorf("%s: tools in %s = %v, %v; want %v", c.name, ws, got, err, c.inWS)
			}
			if got, err := hm.PartMountedIn(ws, d+"/tools"); err != nil || got != c.inTools {
				t.Errorf("%s: %s in tools = %v, %v; want %v", c.name, ws, got, err, c.inTools)
			}
		}
	}
	if got, err := noTable.PartMountedIn(d+"/tools", d+"/ws"); got || err != nil {
		t.Errorf("no table: %v, %v", got, err)
	}
	if _, err := (HostMounts{}).PartMountedIn(d+"/tools", d+"/ws"); err == nil {
		t.Error("a table that was never read: no error")
	}
	withMountInfo(t, mountLine(2, 1, "8:1", "/x", d+"/ws/x"), nil, nil)
	if _, err := readMounts(t).PartMountedIn(d+"/tools", d+"/ws"); err == nil {
		t.Error("a table that cannot be followed: no error")
	}
}

func TestScanToolFolderErrors(t *testing.T) {
	old := socketScanMaxEntries
	socketScanMaxEntries = 5
	t.Cleanup(func() { socketScanMaxEntries = old })
	// The folder and four entries: at the limit.
	if _, err := ScanToolFolder(toolTree(t, "a", "b", "c", "d"), noTable); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
	got, err := ScanToolFolder(toolTree(t, "a", "b", "c", "lib/d"), noTable)
	if !errors.Is(err, ErrToolFolderTooLarge) || got != (ToolScan{}) {
		t.Fatalf("over the limit: scan = %+v, err = %v", got, err)
	}
	if _, err := ScanToolFolder(filepath.Join(toolTree(t), "none"), noTable); err == nil {
		t.Fatal("a missing folder passed")
	}
	if _, err := ScanToolFolder(filepath.Join(toolTree(t, "a"), "a"), noTable); err == nil {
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
	if _, err := ScanToolFolder(d, noTable); !errors.Is(err, ErrToolFolderUnreadable) {
		t.Fatalf("an unreadable folder inside: err = %v", err)
	}
}

func TestContextPathRefusal(t *testing.T) {
	base := toolTree(t, "file", "home/.ssh/tools/", "home/ok/", "data/sub/", "real/tools/", "sock/a/", "big/a", "big/b", "big/c", "big/d", "a,b/")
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
		if got := ContextPathRefusal(err); got != c.want {
			t.Errorf("%s: refusal = %q, want %q (%v)", p, got, c.want, err)
		}
	}
	if os.Geteuid() != 0 { // root reads any folder
		locked := filepath.Join(base, "real", "tools")
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
		for _, p := range []string{filepath.Join(base, "real"), filepath.Join(locked, "x")} {
			if got := ContextPathRefusal(CheckContextPath(p, home, nil, nil)); got != PathUnreadable {
				t.Errorf("%s: refusal = %q, want %q", p, got, PathUnreadable)
			}
		}
	}
	for _, err := range []error{nil, errors.New("does not exist"), fmt.Errorf("x: %w", ErrUnboxableWorkspace)} {
		if got := ContextPathRefusal(err); got != "" {
			t.Errorf("ContextPathRefusal(%v) = %q, want none", err, got)
		}
	}
}
