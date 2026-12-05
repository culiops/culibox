package session

import (
	"os"
	"path/filepath"
	"testing"
)

// The identity checks decide by file identity; the lexical comparison, case-folded
// on macOS, is only for paths that do not exist yet. fold is a parameter so Linux
// pins the darwin behaviour, like the box overlap tests.

func mkdirs(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIsDeskFolderFoldFallback(t *testing.T) {
	root := realDir(t) // nothing below it exists: no identity to read
	dp := filepath.Join(root, "culibox")
	for _, c := range []struct {
		cwd  string
		fold bool
		want bool
	}{
		{dp, false, true},
		{dp + "/", false, true},
		{filepath.Join(root, "Culibox"), false, false},
		{filepath.Join(root, "Culibox"), true, true},
		{filepath.Join(root, "CULIBOX", "x"), true, false},
		{filepath.Join(root, "culibox-2"), true, false},
	} {
		if got := isDeskFolder(dp, c.cwd, c.fold); got != c.want {
			t.Errorf("isDeskFolder(%q, fold=%v) = %v, want %v", c.cwd, c.fold, got, c.want)
		}
	}
}

func TestInGuidesFolderFoldFallback(t *testing.T) {
	root := realDir(t)
	dp := filepath.Join(root, "culibox") // no guides folder yet: the lexical answer decides
	for _, c := range []struct {
		cwd  string
		fold bool
		want bool
	}{
		{filepath.Join(dp, "guides"), false, true},
		{filepath.Join(dp, "guides", "docs"), false, true},
		{filepath.Join(dp, "Guides", "docs"), false, false},
		{filepath.Join(dp, "Guides", "docs"), true, true},
		{filepath.Join(root, "Culibox", "GUIDES"), true, true},
		{filepath.Join(dp, "guides-notes"), true, false},
		{dp, true, false},
	} {
		if got := inGuidesFolder(dp, c.cwd, c.fold); got != c.want {
			t.Errorf("inGuidesFolder(%q, fold=%v) = %v, want %v", c.cwd, c.fold, got, c.want)
		}
	}
}

func TestHoldsDeskFoldFallback(t *testing.T) {
	root := realDir(t)
	dp := filepath.Join(root, "work", "desk")
	for _, c := range []struct {
		ws   string
		fold bool
		want bool
	}{
		{filepath.Join(root, "work"), false, true},
		{filepath.Join(root, "Work"), false, false},
		{filepath.Join(root, "Work"), true, true},
		{dp, true, false}, // Desk itself is the gate's
		{filepath.Join(root, "work", "desk", "sub"), true, false},
		{filepath.Join(root, "other"), true, false},
	} {
		if got := holdsDesk(dp, c.ws, c.fold); got != c.want {
			t.Errorf("holdsDesk(%q, fold=%v) = %v, want %v", c.ws, c.fold, got, c.want)
		}
	}
}

// When both folders exist the answer is by identity, whatever the spelling says:
// two folders whose names differ only by case are two folders even with fold set
// (a case-sensitive volume), and a path that reaches the folder through a symlink
// is that folder though no component matches.
func TestIdentityDecidesWhenFoldersExist(t *testing.T) {
	root := realDir(t)
	dp := filepath.Join(root, "culibox")
	other := filepath.Join(root, "Culibox")
	mkdirs(t, filepath.Join(dp, "guides", "docs"), filepath.Join(other, "guides", "docs"))
	if _, err := os.Stat(filepath.Join(root, "CULIBOX")); err == nil {
		t.Skip("case-insensitive filesystem: the two names are one folder")
	}
	if isDeskFolder(dp, other, true) {
		t.Error("a different folder whose name differs by case is Desk (fold=true)")
	}
	if inGuidesFolder(dp, filepath.Join(other, "guides"), true) {
		t.Error("another folder's guides is Desk's guides (fold=true)")
	}

	outside := realDir(t)
	alias := filepath.Join(outside, "a")
	if err := os.Symlink(dp, alias); err != nil {
		t.Fatal(err)
	}
	if !isDeskFolder(dp, alias, false) {
		t.Error("a symlink to Desk is not Desk")
	}
	if !inGuidesFolder(dp, filepath.Join(alias, "guides", "docs"), false) {
		t.Error("guides below a symlink to Desk is not guides")
	}
	// Below a symlink to guides, with a tail that does not exist yet.
	g := filepath.Join(outside, "g")
	if err := os.Symlink(filepath.Join(dp, "guides"), g); err != nil {
		t.Fatal(err)
	}
	if !inGuidesFolder(dp, filepath.Join(g, "new", "deeper"), false) {
		t.Error("a new folder below a symlink to guides is not inside guides")
	}
	// A folder that holds Desk, reached through a symlink.
	ws := filepath.Join(root, "work")
	mkdirs(t, filepath.Join(ws, "desk"))
	wl := filepath.Join(outside, "w")
	if err := os.Symlink(ws, wl); err != nil {
		t.Fatal(err)
	}
	if !holdsDesk(filepath.Join(ws, "desk"), wl, false) {
		t.Error("a symlink to the workspace that holds Desk does not hold it")
	}
	if holdsDesk(filepath.Join(ws, "desk"), filepath.Join(ws, "desk"), false) {
		t.Error("Desk holds itself")
	}
}

// Contains decides the Host/box overlap of a box inside Desk: lexical (folded on
// macOS) only when the box's folder cannot be read.
func TestDeskConflictFoldFallback(t *testing.T) {
	root := realDir(t)
	dp := filepath.Join(root, "culibox")
	boxSub := deskUse{role: deskRoleBox, path: filepath.Join(dp, "Sub")}
	hostSub := deskUse{role: deskRoleHost, path: filepath.Join(dp, "sub", "deeper")}
	if deskConflictFold(boxSub, hostSub, false) {
		t.Error("a case variant conflicts with fold=false")
	}
	if !deskConflictFold(boxSub, hostSub, true) {
		t.Error("a case variant does not conflict with fold=true")
	}
	if !deskConflictFold(hostSub, boxSub, true) {
		t.Error("the conflict is not symmetric in its arguments")
	}
}
