package box

import (
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// What a Mac does with a program folder, run on every system: the box VM is a
// fake, and case folding is asked for by its flag.

// macTool is a ToolMount as a Mac spawn makes it: the host records no identity.
func macTool() []Mount { return []Mount{ToolMount("/srv/tools", "/srv/tools", nil)} }

// The VM reads the folder's identity before the box exists, and what the box
// shows is compared with it (rows M6 and W33).
func TestMacToolMountIdentityComesFromTheVM(t *testing.T) {
	setup := func(t *testing.T, shows string) (*Manager, *fakeClient, *vmFake, *statFake) {
		t.Helper()
		v := &vmFake{ids: []FileID{{Dev: 44, Ino: 393}}}
		sf := &statFake{out: shows}
		m, f := vmManager(t, v, sf)
		return m, f, v, sf
	}
	replace := func(v *vmFake, sf *statFake) {
		v.mu.Lock()
		v.ids = []FileID{{Dev: 44, Ino: 777}}
		v.mu.Unlock()
		sf.mu.Lock()
		sf.out = "44:777:0"
		sf.mu.Unlock()
	}

	t.Run("asked and compared", func(t *testing.T) {
		m, _, v, sf := setup(t, "44:393:0")
		dir := ctxTmp(t)
		if _, err := wrapWith(m, dir, "s1", macTool()); err != nil {
			t.Fatal(err)
		}
		if got := v.order(); got != "vmids,run,stat" {
			t.Fatalf("order = %q, want vmids,run,stat", got)
		}
		if want := []string{dir, "/srv/tools"}; !slices.Equal(v.calls[0], want) {
			t.Fatalf("the VM was asked about %v, want %v", v.calls[0], want)
		}
		if sf.n() != 1 || !slices.Contains(sf.calls[0], "/srv/tools") {
			t.Fatalf("in-box stat = %v, want the folder in it", sf.calls)
		}
	})

	t.Run("another folder at the mount", func(t *testing.T) {
		m, f, _, _ := setup(t, "44:999:0")
		_, err := wrapWith(m, ctxTmp(t), "s1", macTool())
		wantToolRefusal(t, err, toolRefusal("/srv/tools"))
		if f.stops() != 1 {
			t.Fatalf("stops = %d, want the created box removed", f.stops())
		}
	})

	t.Run("replaced while a session runs", func(t *testing.T) {
		m, f, v, sf := setup(t, "44:393:0")
		dir := ctxTmp(t)
		if _, err := wrapWith(m, dir, "s1", macTool()); err != nil {
			t.Fatal(err)
		}
		replace(v, sf)
		_, err := wrapWith(m, dir, "s2", macTool())
		wantToolRefusal(t, err, toolRefusal("/srv/tools"))
		if !strings.Contains(err.Error(), "still runs 1 session(s)") || f.runs() != 1 || f.stops() != 0 {
			t.Fatalf("runs=%d stops=%d err=%v, want the live box kept", f.runs(), f.stops(), err)
		}
	})

	t.Run("replaced while the box idles", func(t *testing.T) {
		m, f, v, sf := setup(t, "44:393:0")
		dir := ctxTmp(t)
		name, err := wrapWith(m, dir, "s1", macTool())
		if err != nil {
			t.Fatal(err)
		}
		m.ReleaseBox(name)
		replace(v, sf)
		if _, err := wrapWith(m, dir, "s2", macTool()); err != nil {
			t.Fatalf("one spawn after the folder was replaced: %v", err)
		}
		if f.runs() != 2 || f.stops() != 1 {
			t.Fatalf("runs=%d stops=%d, want the stale box removed and one fresh box", f.runs(), f.stops())
		}
	})
}

// Row M5: ~/Work/Tools/sub is in ~/work/tools on a Mac and nowhere near it on
// Linux. The folder of the Library is protected under either spelling.
func TestMacToolsFolderOverlapIgnoresCase(t *testing.T) {
	base := ctxTmp(t)
	tools := filepath.Join(base, "work", "tools")
	mkdirs(t, tools)
	dirs := []ProtectedDir{ToolsDirProtected(tools)}
	for how, ws := range map[string]string{
		"it is ":        filepath.Join(base, "Work", "Tools"),
		"it is inside ": filepath.Join(base, "Work", "Tools", "sub"),
		"it contains ":  filepath.Join(base, "WORK"),
	} {
		if got := protectedOverlap(ws, dirs, true); !strings.HasPrefix(got, how+"a "+ToolFolderKind) {
			t.Errorf("fold, %s = %q, want %q", ws, got, how)
		}
		// What the spawn and the save ask: folded on a Mac only.
		if got := ProtectedOverlap(ws, dirs); (got != "") != (runtime.GOOS == "darwin") {
			t.Errorf("ProtectedOverlap(%s) on %s = %q", ws, runtime.GOOS, got)
		}
	}
	if got := protectedOverlap(filepath.Join(base, "Work", "Tools2"), dirs, true); got != "" {
		t.Errorf("a sibling is refused: %q", got)
	}
}

// The identity check of a Mac takes its refusal from the same kinds as Linux.
func TestMacToolMountUnreadIdentityRefuses(t *testing.T) {
	v := &vmFake{err: errors.New("the VM is stopped")}
	m, f := vmManager(t, v, &statFake{})
	_, err := wrapWith(m, ctxTmp(t), "s1", macTool())
	if !errors.Is(err, ErrContextMountChanged) || !errors.Is(err, ErrUnboxableWorkspace) {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if !strings.Contains(err.Error(), ToolFolderKind+" /srv/tools") || f.runs() != 0 {
		t.Fatalf("runs=%d err=%v, want no box and the folder named", f.runs(), err)
	}
}
