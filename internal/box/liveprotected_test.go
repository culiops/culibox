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
	dirs := []ProtectedDir{ToolsDirProtected(tools)}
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
		for what, got := range map[string]string{
			"ProtectedOverlap": ProtectedOverlap(ws, dirs),
			"the spawn's rule": protectedOverlapResolved(ws, dirs),
		} {
			if c.how == "" && got != "" {
				t.Errorf("%s: %s refuses: %s", c.name, what, got)
			}
			if c.how != "" && !strings.HasPrefix(got, c.how+"a "+ToolFolderKind+" in the library ("+tools+"), which ") {
				t.Errorf("%s: %s = %q, want %q", c.name, what, got, c.how)
			}
		}
		// Only a folder of the Library is compared so.
		if got := ProtectedOverlap(ws, []ProtectedDir{DataDirProtected(tools)}); got != "" {
			t.Errorf("%s: the data directory is compared through mounts: %s", c.name, got)
		}
	}
}

// A mount table that cannot be read says nothing of a second path: refused while
// there is a program folder, and not looked at when there is none.
func TestWorkspaceMountTableUnreadable(t *testing.T) {
	base := ctxTmp(t)
	tools, ws := filepath.Join(base, "tools"), filepath.Join(base, "ws")
	mkdirs(t, tools, ws)
	withMountInfo(t, "", errors.New("denied"), nil)
	reads, read := 0, hostMountInfo
	hostMountInfo = func() ([]byte, error) { reads++; return read() }
	if got := ProtectedOverlap(ws, []ProtectedDir{DataDirProtected(tools)}); got != "" || reads != 0 {
		t.Errorf("without a program folder: %q, %d reads", got, reads)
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
