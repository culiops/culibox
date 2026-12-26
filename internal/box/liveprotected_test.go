package box

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A program folder is asked for at every spawn: no workspace at it, in it or
// over it gets a box, from the moment it is listed until it is not.
func TestWrapRefusesWorkspaceOverToolsFolder(t *testing.T) {
	m, f := newTestManagerWithFake(t)
	base := ctxTmp(t)
	tools := filepath.Join(base, "over", "tools")
	inside, beside := filepath.Join(tools, "lib"), filepath.Join(base, "over-there")
	mkdirs(t, inside, beside)
	link := filepath.Join(base, "link")
	if err := os.Symlink(tools, link); err != nil {
		t.Fatal(err)
	}
	var live []ProtectedDir
	m.opts.LiveProtected = func() []ProtectedDir { return live }
	wrap := func(ws string) error {
		_, _, _, err := m.Wrap(context.Background(), ws, "s-1", BoxKey{}, []string{"claude"}, nil, nil)
		return err
	}
	over := map[string]string{
		"it is ":        tools,
		"it is inside ": inside,
		"it contains ":  filepath.Join(base, "over"),
	}

	live = []ProtectedDir{ToolsDirProtected(tools)}
	for how, ws := range over {
		err := wrap(ws)
		if !errors.Is(err, ErrUnboxableWorkspace) || !strings.Contains(err.Error(), how+"a "+ToolFolderKind+" in the library ("+tools+")") {
			t.Errorf("Wrap(%s) = %v, want a refusal that says %q", ws, err, how)
		}
		if _, bad := m.Unboxable(ws); !bad {
			t.Errorf("Unboxable(%s) passes", ws)
		}
		if _, bad := m.UnboxableIgnoringShares(ws); !bad {
			t.Errorf("UnboxableIgnoringShares(%s) passes", ws)
		}
	}
	if err := wrap(link); !errors.Is(err, ErrUnboxableWorkspace) {
		t.Errorf("Wrap through a link = %v, want a refusal", err)
	}
	if f.runCount != 0 {
		t.Fatalf("%d boxes were made over a %s", f.runCount, ToolFolderKind)
	}
	if err := wrap(beside); err != nil {
		t.Errorf("Wrap beside the folder = %v", err)
	}

	live = nil
	if err := wrap(tools); err != nil {
		t.Errorf("Wrap once the folder is not listed = %v", err)
	}
}

// The refusal says what to do about it, not only what the folder is.
func TestToolsFolderRefusalSaysTheStep(t *testing.T) {
	tools := ctxTmp(t)
	reason := ProtectedOverlap(tools, []ProtectedDir{ToolsDirProtected(tools)})
	if want := "it is a " + ToolFolderKind + " in the library (" + tools + "), which holds programs your boxes run, " +
		"so no box may write there; to work in it, remove it from the Library first"; reason != want {
		t.Errorf("reason = %q, want %q", reason, want)
	}
}

// A workspace that shows a program folder, or a part of it, at a second path (a
// bind mount) is that folder to a box, whatever the two paths say.
func TestWorkspaceShowsToolsFolderThroughBindMount(t *testing.T) {
	base := ctxTmp(t)
	tools, ws := filepath.Join(base, "over", "tools"), filepath.Join(base, "ws")
	mkdirs(t, filepath.Join(tools, "lib"), filepath.Join(ws, "in"))
	root := mountLine(1, 0, "8:1", "/", "/")
	shown := map[string]string{ // a path in the workspace, where it is on the disk
		ws: tools, filepath.Join(ws, "in"): filepath.Join(tools, "lib"), filepath.Join(ws, "tools"): tools}
	same := func(a, b string) bool { return shown[a] == b || shown[b] == a }
	for _, c := range []struct{ name, table, how string }{
		{"no mount", root, ""},
		{"the folder", root + mountLine(2, 1, "8:1", tools, ws), "it is, through a bind mount, "},
		{"a part of it", root + mountLine(2, 1, "8:1", filepath.Join(tools, "lib"), ws), "it is inside, through a bind mount, "},
		{"what holds it", root + mountLine(2, 1, "8:1", filepath.Join(base, "over"), ws), "it contains, through a bind mount, "},
		{"the folder mounted in the workspace", root + mountLine(2, 1, "8:1", tools, filepath.Join(ws, "in")), "it contains, through a bind mount, "},
		{"a part of it mounted in the workspace", root + mountLine(2, 1, "8:1", filepath.Join(tools, "lib"), filepath.Join(ws, "in")), "it contains, through a bind mount, "},
		{"a part of the workspace mounted in the folder", root + mountLine(2, 1, "8:1", filepath.Join(ws, "in"), filepath.Join(tools, "lib")), "it is inside, through a bind mount, "},
		{"one folder mounted in both", root + mountLine(2, 1, "8:1", "/third/a", filepath.Join(tools, "lib")) + mountLine(3, 1, "8:1", "/third", filepath.Join(ws, "in")), "it contains, through a bind mount, "},
		{"another disk", root + mountLine(2, 1, "8:2", tools, ws), ""},
		{"another folder", root + mountLine(2, 1, "8:1", filepath.Join(base, "far"), ws), ""},
		{"a mount beside the workspace", root + mountLine(2, 1, "8:1", tools, filepath.Join(base, "ws2")), ""},
	} {
		pairs := same
		switch c.name {
		case "a part of it":
			pairs = func(a, b string) bool {
				return a == ws && b == filepath.Join(tools, "lib") || b == ws && a == filepath.Join(tools, "lib")
			}
		case "the folder mounted in the workspace":
			pairs = func(a, b string) bool {
				return a == tools && b == filepath.Join(ws, "in") || b == tools && a == filepath.Join(ws, "in")
			}
		}
		withMountInfo(t, c.table, nil, pairs)
		// CuliBox's own folders are compared so too (#474).
		for _, d := range []ProtectedDir{ToolsDirProtected(tools), DataDirProtected(tools), PersonalConfigDirProtected(tools)} {
			how := c.how
			if !d.Strict && c.name == "one folder mounted in both" {
				how = "" // the disk has to confirm it, and here it does not: see TestOwnFolderSharesAMountWithTheWorkspace
			}
			for what, got := range map[string]string{
				"ProtectedOverlap": ProtectedOverlap(ws, []ProtectedDir{d}),
				"the spawn's rule": protectedOverlapResolved(ws, []ProtectedDir{d}),
			} {
				if how == "" && got != "" {
					t.Errorf("%s: %s refuses: %s", c.name, what, got)
				}
				if how != "" && !strings.HasPrefix(got, how+d.What+" ("+tools+"), which ") {
					t.Errorf("%s: %s = %q, want %q", c.name, what, got, how)
				}
			}
		}
	}
}

// A mount table that cannot be read says nothing of a second path: refused while
// there is a folder to compare with, and not looked at when there is none.
func TestWorkspaceMountTableUnreadable(t *testing.T) {
	base := ctxTmp(t)
	tools, ws := filepath.Join(base, "tools"), filepath.Join(base, "ws")
	mkdirs(t, tools, ws)
	withMountInfo(t, "", errors.New("denied"), nil)
	reads, read := 0, hostMountInfo
	hostMountInfo = func() ([]byte, error) { reads++; return read() }
	if got := ProtectedOverlap(ws, []ProtectedDir{{}}); got != "" || reads != 0 {
		t.Errorf("without a folder: %q, %d reads", got, reads)
	}
	if got := ProtectedOverlap(ws, []ProtectedDir{DataDirProtected(tools)}); !strings.Contains(got, "denied") || !strings.Contains(got, "CuliBox's data directory ("+tools+")") {
		t.Errorf("beside CuliBox's own folder = %q, want one that names it and the cause", got)
	}
	two := []ProtectedDir{ToolsDirProtected(tools), ToolsDirProtected(filepath.Join(base, "tools2"))}
	if got := ProtectedOverlap(ws, two); !strings.Contains(got, "denied") || !strings.Contains(got, ToolFolderKind) {
		t.Errorf("reason = %q, want one that names the %s and the cause", got, ToolFolderKind)
	}
	if got := ProtectedOverlap(ws, two); strings.Contains(got, unreadableToolsStep) {
		t.Errorf("reason = %q: the folder is not what cannot be read", got)
	}
	withMountInfo(t, mountLine(1, 0, "8:1", "/", "/"), nil, nil)
	read = hostMountInfo
	hostMountInfo = func() ([]byte, error) { reads++; return read() }
	reads = 0
	if got := ProtectedOverlap(ws, two); got != "" || reads != 1 {
		t.Errorf("two folders: %q, %d reads of the table, want a pass and 1", got, reads)
	}
	// A folder whose path is a loop now leads nowhere: it stops no other workspace.
	if err := os.Symlink("loop", filepath.Join(base, "loop")); err != nil {
		t.Fatal(err)
	}
	if got := ProtectedOverlap(ws, []ProtectedDir{ToolsDirProtected(filepath.Join(base, "loop"))}); got != "" {
		t.Errorf("a looped folder refuses another workspace: %s", got)
	}
}

// One program folder that cannot be read refuses every workspace, so the refusal
// says what to do with it.
func TestUnreadableToolsFolderSaysTheStep(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any folder")
	}
	withMountInfo(t, mountLine(1, 0, "8:1", "/", "/"), nil, nil)
	base := ctxTmp(t)
	locked, ws := filepath.Join(base, "locked"), filepath.Join(base, "ws")
	tools := filepath.Join(locked, "tools")
	mkdirs(t, tools, ws)
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	got := ProtectedOverlap(ws, []ProtectedDir{ToolsDirProtected(tools)})
	if !strings.Contains(got, "a "+ToolFolderKind+" in the library ("+tools+")") || !strings.Contains(got, "permission denied") ||
		!strings.HasSuffix(got, "; make that folder readable or remove it from the Library") {
		t.Errorf("reason = %q, want the folder, the cause and the step", got)
	}
}

// A workspace that cannot be read shows nobody knows what: refused, for that
// reason, and no folder is blamed.
func TestUnreadableWorkspaceIsRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any folder")
	}
	withMountInfo(t, mountLine(1, 0, "8:1", "/", "/"), nil, nil)
	base := ctxTmp(t)
	locked, tools := filepath.Join(base, "locked"), filepath.Join(base, "tools")
	ws := filepath.Join(locked, "ws")
	mkdirs(t, tools, ws)
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	if got := protectedOverlapResolved(ws, []ProtectedDir{ToolsDirProtected(tools)}); !strings.Contains(got, ws+": permission denied") || strings.Contains(got, unreadableToolsStep) {
		t.Errorf("reason = %q, want the workspace as the cause", got)
	}
}

// A box that can only read the folder changes none of its programs, so a
// project may still name it, or a part of it, as a readable folder.
func TestToolsFolderAllowsReadableOverlap(t *testing.T) {
	base := ctxTmp(t)
	tools := filepath.Join(base, "tools")
	inside := filepath.Join(tools, "lib")
	mkdirs(t, inside)
	for _, p := range []string{tools, inside, base} {
		if _, err := CheckContextPathID(p, "/h", []ProtectedDir{ToolsDirProtected(tools)}, nil); err != nil {
			t.Errorf("CheckContextPathID(%s) = %v", p, err)
		}
	}
}

// oneFolderTwoNames makes every look at a path in other a look at the same path in
// real, as macOS does for the two Unicode forms of a name.
func oneFolderTwoNames(t *testing.T, real, other string) {
	t.Helper()
	at := func(p string) string {
		if rel, ok := relUnder(p, other); ok {
			return filepath.Join(real, rel)
		}
		return p
	}
	lstat, stat, eval := diskLstat, diskStat, diskEvalSymlinks
	t.Cleanup(func() { diskLstat, diskStat, diskEvalSymlinks = lstat, stat, eval })
	diskLstat = func(p string) (os.FileInfo, error) { return lstat(at(p)) }
	diskStat = func(p string) (os.FileInfo, error) { return stat(at(p)) }
	diskEvalSymlinks = func(p string) (string, error) { // keeps the spelling, as macOS does
		if _, err := eval(at(p)); err != nil {
			return "", err
		}
		return p, nil
	}
}

// A disk can take two names for one folder, and no path or mount table says so:
// a workspace spelled the other way is still the program folder, in it, or holds
// it. With a mount table (Linux) and without (macOS).
func TestWorkspaceIsToolsFolderUnderAnotherName(t *testing.T) {
	base := ctxTmp(t)
	nfc, nfd := filepath.Join(base, "caf\u00e9"), filepath.Join(base, "cafe\u0301")
	mkdirs(t, filepath.Join(nfc, "tools", "lib"), filepath.Join(nfc, "other"), filepath.Join(base, "far"))
	oneFolderTwoNames(t, nfc, nfd)
	dirs := []ProtectedDir{ToolsDirProtected(filepath.Join(base, "far")), ToolsDirProtected(filepath.Join(nfc, "tools"))}
	for _, table := range []string{mountLine(1, 0, "8:1", "/", "/"), ""} {
		withMountInfo(t, table, nil, nil)
		if table == "" {
			hostMountInfo = nil
		}
		for ws, how := range map[string]string{
			filepath.Join(nfd, "tools"):                "it is, under another name, ",
			filepath.Join(nfd, "tools", "lib"):         "it is inside, under another name, ",
			filepath.Join(nfd, "tools", "gone", "sub"): "it is inside, under another name, ",
			nfd:                               "it contains, under another name, ",
			filepath.Join(nfd, "other"):       "",
			filepath.Join(nfd, "gone"):        "",
			filepath.Join(nfc, "other"):       "",
			filepath.Join(base, "ws"):         "",
			filepath.Join(nfd, "tools2"):      "",
			filepath.Join(base, "far2", "ws"): "",
		} {
			for what, got := range map[string]string{
				"ProtectedOverlap": ProtectedOverlap(ws, dirs),
				"the spawn's rule": protectedOverlapResolved(ws, dirs),
			} {
				want := ""
				if how != "" {
					want = how + "a " + ToolFolderKind + " in the library (" + dirs[1].Path + "), which " + dirs[1].Why
				}
				if got != want {
					t.Errorf("table %v, %s: %s = %q, want %q", table != "", ws, what, got, want)
				}
			}
		}
		// A folder of the Library that is not there now, in one that is.
		gone := []ProtectedDir{ToolsDirProtected(filepath.Join(nfc, "later", "tools"))}
		if got := protectedOverlapResolved(nfd, gone); !strings.HasPrefix(got, "it contains, under another name, ") {
			t.Errorf("table %v: a workspace that would hold it = %q", table != "", got)
		}
		if got := protectedOverlapResolved(filepath.Join(nfd, "other"), gone); got != "" {
			t.Errorf("table %v: a workspace beside it = %q", table != "", got)
		}
	}
}

// Two paths of one folder that the mount table explains are a bind mount, which
// the table decides: another disk mounted below one of them is not below the
// other. A second name inside the bind is still found.
func TestBindMountIsNoOtherName(t *testing.T) {
	base := ctxTmp(t)
	srv, bind := filepath.Join(base, "srv"), filepath.Join(base, "bind")
	mkdirs(t, filepath.Join(srv, "nas", "tools"), filepath.Join(srv, "Tools"))
	oneFolderTwoNames(t, srv, bind)
	withMountInfo(t, mountLine(1, 0, "8:1", "/", "/")+mountLine(2, 1, "8:1", srv, bind)+mountLine(3, 1, "8:2", "/", filepath.Join(srv, "nas")), nil,
		func(a, b string) bool { return a == srv && b == bind || a == bind && b == srv })
	if got := protectedOverlapResolved(bind, []ProtectedDir{ToolsDirProtected(filepath.Join(srv, "nas", "tools"))}); got != "" {
		t.Errorf("a folder on a disk the bind does not show: %s", got)
	}
	lstat := diskLstat
	diskLstat = func(p string) (os.FileInfo, error) { return lstat(strings.Replace(p, "/tools", "/Tools", 1)) }
	defer func() { diskLstat = lstat }()
	if got := protectedOverlapResolved(filepath.Join(bind, "tools"), []ProtectedDir{ToolsDirProtected(filepath.Join(srv, "Tools"))}); !strings.HasPrefix(got, "it is, under another name, ") {
		t.Errorf("another name in the bind = %q", got)
	}
}

// Without a mount table the workspace is still read in time.
func TestHungWorkspaceWithoutMountTable(t *testing.T) {
	withMountInfo(t, "", nil, nil)
	base := ctxTmp(t)
	ws, tools := filepath.Join(base, "net", "ws"), filepath.Join(base, "tools")
	mkdirs(t, ws, tools)
	hangDisk(t, filepath.Join(base, "net"))
	soon(t, "the check", func() {
		if got := protectedOverlapResolved(ws, []ProtectedDir{ToolsDirProtected(tools)}); !strings.HasPrefix(got, "the disk "+ws+" is on") {
			t.Errorf("reason = %q", got)
		}
	})
}

// CuliBox's own folders are found under another name too, each by its own rule,
// with the words it has. One that is not there yet is found as by its path: in a
// workspace that would hold it.
func TestWorkspaceIsOwnFolderUnderAnotherName(t *testing.T) {
	base := ctxTmp(t)
	nfc, nfd := filepath.Join(base, "caf\u00e9"), filepath.Join(base, "cafe\u0301")
	mkdirs(t, filepath.Join(nfc, "own", "lib"), filepath.Join(nfc, "other"), filepath.Join(base, "real", "claude"), filepath.Join(nfc, "home"))
	// A folder reached by a link: a box that can write the folder the link is in
	// can swap it.
	if err := os.Symlink(filepath.Join(base, "real", "claude"), filepath.Join(nfc, "home", ".claude")); err != nil {
		t.Fatal(err)
	}
	oneFolderTwoNames(t, nfc, nfd)
	withMountInfo(t, mountLine(1, 0, "8:1", "/", "/"), nil, nil)
	const is, holds, inside = "it is, under another name, ", "it contains, under another name, ", "it is inside, under another name, "
	own, link, later := filepath.Join(nfc, "own"), filepath.Join(nfc, "home", ".claude"), filepath.Join(nfc, "later", "cfg")
	for _, c := range []struct {
		ws  string
		d   ProtectedDir
		how string
	}{
		{"own", DataDirProtected(own), is},
		{"own/lib", DataDirProtected(own), inside},
		{"own/gone/x", DataDirProtected(own), inside},
		{"", DataDirProtected(own), holds},
		{"other", DataDirProtected(own), ""},
		{"gone", DataDirProtected(own), ""},
		{"own", ConfigDirProtected(own), is},
		{"", ConfigDirProtected(own), holds},
		{"own/lib", ConfigDirProtected(own), ""}, // Inside is not set
		{"own", ProfilesDirProtected(own), is},
		{"own", ProgramDirProtected(own), is},
		{"", ProgramDirProtected(own), holds},
		{"own/lib", ProgramDirProtected(own), ""},
		{"home", PersonalConfigDirProtected(link), holds},
		{"other", PersonalConfigDirProtected(link), ""},
		{"", ConfigDirProtected(later), holds},
		{"other", ConfigDirProtected(later), ""},
		{"later2", ConfigDirProtected(later), ""},
	} {
		ws, want := filepath.Join(nfd, c.ws), ""
		if c.how != "" {
			want = c.how + c.d.What + " (" + c.d.Path + "), which " + c.d.Why
		}
		// Beside a second one that is far away, in both orders.
		far := DataDirProtected(filepath.Join(base, "far"))
		for _, dirs := range [][]ProtectedDir{{c.d}, {far, c.d}, {c.d, far}} {
			if got := protectedOverlapResolved(ws, dirs); got != want {
				t.Errorf("%s over %s: %q, want %q", ws, c.d.Path, got, want)
			}
			if got := ProtectedOverlap(ws, dirs); got != want {
				t.Errorf("ProtectedOverlap, %s over %s: %q, want %q", ws, c.d.Path, got, want)
			}
		}
	}
}

// What cannot be read of CuliBox's own folders, or of the workspace beside them,
// is no refusal, as before they were compared so.
func TestUnreadableOwnFolderRefusesNoWorkspace(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any folder")
	}
	base := ctxTmp(t)
	locked, ws := filepath.Join(base, "locked"), filepath.Join(base, "ws")
	mkdirs(t, filepath.Join(locked, "own"), ws)
	if err := os.Symlink("loop", filepath.Join(base, "loop")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	for _, d := range []string{filepath.Join(locked, "own"), filepath.Join(base, "loop"), filepath.Join(base, "gone"), ""} {
		if got := protectedOverlapResolved(ws, []ProtectedDir{DataDirProtected(d)}); got != "" {
			t.Errorf("own folder %q: %s", d, got)
		}
	}
	if got := protectedOverlapResolved(filepath.Join(locked, "ws"), []ProtectedDir{DataDirProtected(filepath.Join(base, "own"))}); got != "" {
		t.Errorf("a workspace that cannot be read: %s", got)
	}
	// The path says it without a read.
	if got := protectedOverlapResolved(filepath.Join(locked, "own"), []ProtectedDir{DataDirProtected(filepath.Join(locked, "own"))}); !strings.HasPrefix(got, "it is CuliBox's data directory") {
		t.Errorf("the folder itself = %q", got)
	}
}

// The comparison reads the workspace, so that read has its limit here too.
func TestHungWorkspaceBesideOwnFolders(t *testing.T) {
	base := ctxTmp(t)
	ws, own := filepath.Join(base, "net", "ws"), filepath.Join(base, "own")
	mkdirs(t, ws, own)
	h := hangDisk(t, filepath.Join(base, "net"))
	soon(t, "the check", func() {
		got := protectedOverlapResolved(ws, []ProtectedDir{{}, DataDirProtected(own)})
		if !strings.HasPrefix(got, "the disk "+ws+" is on does not answer") || !strings.Contains(got, own) || !strings.HasSuffix(got, tryAgainOnce) {
			t.Errorf("reason = %q", got)
		}
		if got := protectedOverlapResolved(ws, []ProtectedDir{{}}); got != "" {
			t.Errorf("with no folder to compare: %q", got)
		}
	})
	h.settle(t, 1)
}
