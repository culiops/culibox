package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/desk"
	"github.com/culiops/culibox/internal/launcher"
)

// fakeDesk is a DeskPrep that records its Prepare calls.
type fakeDesk struct {
	path     string
	name     string // the built-in Desk profile's name
	recorded bool   // desk.json records the path
	prep     desk.Prepared
	err      error
	calls    int
	mu       sync.Mutex // Prepare may run from concurrent spawns
}

func (f *fakeDesk) Path() string        { return f.path }
func (f *fakeDesk) ProfileName() string { return f.name }
func (f *fakeDesk) Recorded() bool      { return f.recorded }
func (f *fakeDesk) Prepare() (desk.Prepared, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.prep, f.err
}

func deskMounts(path string) []box.Mount {
	var out []box.Mount
	for _, n := range []string{"guides", desk.MarkerName} {
		p := filepath.Join(path, n)
		out = append(out, box.Mount{Host: p, Box: p, CheckID: true, ReplacedMsg: desk.ReplacedMsg})
	}
	return out
}

// realDir is a new folder whose path has no symlink in it.
func realDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func deskSpawnManager(t *testing.T, tier string, dk DeskPrep) (*Manager, *fakeBoxes) {
	t.Helper()
	l := tieredLauncher{argv: []string{"sh", "-c", "sleep 30"}, runtime: tier}
	m := NewManager(l, nil, 1<<16, time.Minute)
	boxes := &fakeBoxes{}
	m.SetBoxes(boxes)
	m.SetDesk(dk)
	return m, boxes
}

func spawnOK(t *testing.T, m *Manager, spec launcher.SpawnSpec) *Session {
	t.Helper()
	s, err := m.Spawn(spec)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	return s
}

// The Desk profile in Desk's folder, while Desk is not Ours (here: a folder that
// CuliBox did not make), is refused with desk.ErrNotReady, before the box layer
// is touched, and the folder is left as it was.
func TestSpawnDeskNotReady(t *testing.T) {
	home := realDir(t)
	d := desk.New(desk.Options{Home: home, DataDir: filepath.Join(home, "data"), DefaultInstance: true})
	d.SetProfileName("desk")
	m, boxes := deskSpawnManager(t, config.RuntimeBox, d)
	if err := os.MkdirAll(d.Path(), 0o755); err != nil { // the folder exists, but it is not CuliBox's
		t.Fatal(err)
	}
	_, err := m.Spawn(launcher.SpawnSpec{Agent: "desk", Cwd: d.Path()})
	if !errors.Is(err, desk.ErrNotReady) {
		t.Fatalf("err = %v, want desk.ErrNotReady", err)
	}
	if w, _, _ := boxes.counts(); w != 0 || boxes.prepares != 0 {
		t.Fatalf("the box layer was used for a refused spawn: wraps=%d prepares=%d", w, boxes.prepares)
	}
	if n := len(m.List()); n != 0 {
		t.Fatalf("%d sessions after a refused spawn", n)
	}
	if ents, _ := os.ReadDir(d.Path()); len(ents) != 0 {
		t.Fatalf("a refused spawn changed the user's folder: %v", ents)
	}
}

// A user's own ~/culibox (here: a folder with a repo's files in it) stays usable:
// before any Desk is recorded, a profile that is not the Desk profile spawns there
// like in any folder, with no Prepare, no mounts and nothing written into it.
func TestSpawnForeignDeskFolderOtherProfileIsOrdinary(t *testing.T) {
	home := realDir(t)
	d := desk.New(desk.Options{Home: home, DataDir: filepath.Join(home, "data"), DefaultInstance: true})
	d.SetProfileName("desk")
	m, boxes := deskSpawnManager(t, config.RuntimeBox, d)
	if err := os.MkdirAll(d.Path(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.Path(), "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spawnOK(t, m, launcher.SpawnSpec{Agent: "work", Cwd: d.Path()})
	if w, _, _ := boxes.counts(); w != 1 {
		t.Fatalf("wraps = %d, want the ordinary spawn", w)
	}
	for _, mt := range boxes.lastRO {
		if strings.HasPrefix(mt.Host, d.Path()) {
			t.Fatalf("an ordinary spawn got the Desk mount %+v", mt)
		}
	}
	if ents, _ := os.ReadDir(d.Path()); len(ents) != 1 {
		t.Fatalf("the user's folder was changed: %v", ents)
	}
	// The Desk profile in the same folder is refused.
	if _, err := m.Spawn(launcher.SpawnSpec{Agent: "desk", Cwd: d.Path()}); !errors.Is(err, desk.ErrNotReady) {
		t.Fatalf("Desk profile: err = %v, want desk.ErrNotReady", err)
	}
}

// Once desk.json records the folder it is Desk's whatever the profile: another
// profile in a Desk that is not CuliBox's any more is refused too.
func TestSpawnRecordedDeskFolderGatesEveryProfile(t *testing.T) {
	home := realDir(t)
	dp := filepath.Join(home, "culibox")
	if err := os.Mkdir(dp, 0o755); err != nil {
		t.Fatal(err)
	}
	fd := &fakeDesk{path: dp, name: "desk", recorded: true, err: fmt.Errorf("%w: test", desk.ErrNotReady)}
	m, boxes := deskSpawnManager(t, config.RuntimeBox, fd)
	_, err := m.Spawn(launcher.SpawnSpec{Agent: "work", Cwd: dp})
	if !errors.Is(err, desk.ErrNotReady) || fd.calls != 1 {
		t.Fatalf("err = %v, Prepare calls = %d", err, fd.calls)
	}
	if w, _, _ := boxes.counts(); w != 0 {
		t.Fatalf("Wrap ran for a refused spawn")
	}
}

// A folder that is not there yet is refused the same way for the Desk profile, and
// Desk is not made.
func TestSpawnDeskAbsentIsNotCreated(t *testing.T) {
	home := realDir(t)
	d := desk.New(desk.Options{Home: home, DataDir: filepath.Join(home, "data"), DefaultInstance: true})
	d.SetProfileName("desk")
	m, _ := deskSpawnManager(t, config.RuntimeBox, d)
	_, err := m.Spawn(launcher.SpawnSpec{Agent: "desk", Cwd: d.Path()})
	if !errors.Is(err, desk.ErrNotReady) {
		t.Fatalf("err = %v, want desk.ErrNotReady", err)
	}
	if _, err := os.Lstat(d.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused Desk spawn made the folder: %v", err)
	}
}

// Ours: the box gets both read-only Desk mounts; a spawn in another folder gets
// neither and never calls Prepare.
func TestSpawnDeskMountsOnlyForTheDeskFolder(t *testing.T) {
	home := realDir(t)
	dp := filepath.Join(home, "culibox")
	if err := os.Mkdir(dp, 0o755); err != nil {
		t.Fatal(err)
	}
	fd := &fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{Mounts: deskMounts(dp)}}
	m, boxes := deskSpawnManager(t, config.RuntimeBox, fd)

	spawnOK(t, m, launcher.SpawnSpec{Agent: "any", Cwd: dp})
	if fd.calls != 1 {
		t.Fatalf("Prepare ran %d times, want 1", fd.calls)
	}
	for _, want := range deskMounts(dp) {
		if !slices.Contains(boxes.lastRO, want) {
			t.Fatalf("Wrap extraRO = %+v, want it to hold %+v", boxes.lastRO, want)
		}
	}

	other := realDir(t)
	spawnOK(t, m, launcher.SpawnSpec{Agent: "any", Cwd: other})
	if fd.calls != 1 {
		t.Fatalf("Prepare ran for a spawn in another folder (%d calls)", fd.calls)
	}
	for _, mt := range boxes.lastRO {
		if strings.HasPrefix(mt.Host, dp) {
			t.Fatalf("a spawn in another folder got the Desk mount %+v", mt)
		}
	}
}

// The gate is the folder, not the profile: the Desk profile with another cwd is
// an ordinary boxed spawn; another profile in Desk's folder goes through Prepare.
// A cwd that is a symlink to Desk's folder is Desk's folder.
func TestSpawnDeskGateIsByFolder(t *testing.T) {
	home := realDir(t)
	dp := filepath.Join(home, "culibox")
	if err := os.Mkdir(dp, 0o755); err != nil {
		t.Fatal(err)
	}
	fd := &fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{Mounts: deskMounts(dp)}}
	m, boxes := deskSpawnManager(t, config.RuntimeBox, fd)

	s := spawnOK(t, m, launcher.SpawnSpec{Agent: "desk", Cwd: realDir(t)})
	if fd.calls != 0 || s.Runtime != config.RuntimeBox {
		t.Fatalf("Desk profile in another folder: Prepare calls=%d runtime=%q, want 0 and box", fd.calls, s.Runtime)
	}
	if w, _, _ := boxes.counts(); w != 1 {
		t.Fatalf("wraps = %d, want the ordinary boxed spawn", w)
	}

	link := filepath.Join(realDir(t), "mydesk")
	if err := os.Symlink(dp, link); err != nil {
		t.Fatal(err)
	}
	spawnOK(t, m, launcher.SpawnSpec{Agent: "other", Cwd: link})
	if fd.calls != 1 {
		t.Fatalf("a symlink to Desk's folder did not go through Prepare (%d calls)", fd.calls)
	}
	// Before any Desk is recorded another profile is not gated: it is the user's folder.
	fd.recorded = false
	spawnOK(t, m, launcher.SpawnSpec{Agent: "other", Cwd: dp})
	if fd.calls != 1 {
		t.Fatalf("an unrecorded Desk folder was prepared for another profile (%d calls)", fd.calls)
	}
	fd.recorded = true
	// The folder as spelled with a trailing slash or a dot segment is the same folder.
	spawnOK(t, m, launcher.SpawnSpec{Agent: "other", Cwd: dp + "/./"})
	if fd.calls != 2 {
		t.Fatalf("Prepare calls = %d, want 2", fd.calls)
	}
}

// A Host-tier spawn in Desk's folder is gated and prepared too (by folder), but
// takes no box mounts: it has no box.
func TestSpawnDeskFolderOnHostIsGated(t *testing.T) {
	home := realDir(t)
	dp := filepath.Join(home, "culibox")
	if err := os.Mkdir(dp, 0o755); err != nil {
		t.Fatal(err)
	}
	fd := &fakeDesk{path: dp, name: "desk", recorded: true, err: fmt.Errorf("%w: test", desk.ErrNotReady)}
	m, _ := deskSpawnManager(t, config.RuntimeHost, fd)
	_, err := m.Spawn(launcher.SpawnSpec{Agent: "any", Cwd: dp})
	if !errors.Is(err, desk.ErrNotReady) {
		t.Fatalf("err = %v, want desk.ErrNotReady", err)
	}
}

// The error of Prepare reaches the caller as it is (ErrGuides: the one failure of
// a ready Desk), and nothing is wrapped.
func TestSpawnDeskGuidesErrorStopsTheSpawn(t *testing.T) {
	home := realDir(t)
	dp := filepath.Join(home, "culibox")
	if err := os.Mkdir(dp, 0o755); err != nil {
		t.Fatal(err)
	}
	fd := &fakeDesk{path: dp, name: "desk", recorded: true, err: fmt.Errorf("%w: test", desk.ErrGuides)}
	m, boxes := deskSpawnManager(t, config.RuntimeBox, fd)
	_, err := m.Spawn(launcher.SpawnSpec{Agent: "any", Cwd: dp})
	if !errors.Is(err, desk.ErrGuides) {
		t.Fatalf("err = %v, want desk.ErrGuides", err)
	}
	if w, _, _ := boxes.counts(); w != 0 {
		t.Fatalf("Wrap ran %d times for a refused spawn", w)
	}
}

// Prepared.Notice reaches the session as Info.StartNotice (the field the page
// shows as a toast when the session starts).
func TestSpawnDeskNoticeReachesTheSession(t *testing.T) {
	home := realDir(t)
	dp := filepath.Join(home, "culibox")
	if err := os.Mkdir(dp, 0o755); err != nil {
		t.Fatal(err)
	}
	const note = "Guides could not be refreshed: disk full. This session sees the previous copy."
	fd := &fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{Mounts: deskMounts(dp), Notice: note}}
	m, _ := deskSpawnManager(t, config.RuntimeBox, fd)
	s := spawnOK(t, m, launcher.SpawnSpec{Agent: "any", Cwd: dp})
	if got := s.Info().StartNotice; got != note {
		t.Fatalf("Info.StartNotice = %q, want %q", got, note)
	}

	fd.prep.Notice = ""
	s2 := spawnOK(t, m, launcher.SpawnSpec{Agent: "any", Cwd: dp})
	if got := s2.Info().StartNotice; got != "" {
		t.Fatalf("Info.StartNotice = %q for a clean spawn", got)
	}
}

// The Desk profile asks for a box. With no box layer it is refused, never run on
// the host: the launcher builds nothing.
func TestSpawnDeskProfileWithoutBoxLayerIsRefused(t *testing.T) {
	home := realDir(t)
	dp := filepath.Join(home, "culibox")
	if err := os.Mkdir(dp, 0o755); err != nil {
		t.Fatal(err)
	}
	fd := &fakeDesk{path: dp, name: "desk", recorded: true}
	l := requestingLauncher{ctlLauncher: &ctlLauncher{argv: []string{"sleep", "30"}, bin: "/usr/bin/claude"}, requested: config.RuntimeBox}
	m := newRequestingManager(t, l)
	m.SetDesk(fd)
	for _, cwd := range []string{dp, realDir(t)} {
		s, err := m.Spawn(launcher.SpawnSpec{Agent: "desk", Cwd: cwd})
		if err == nil {
			_ = m.Kill(s.ID)
			t.Fatalf("a Desk-profile spawn in %s started with no box layer (runtime %q)", cwd, s.Runtime)
		}
		if !errors.Is(err, box.ErrBoxUnavailable) {
			t.Fatalf("err = %v, want box.ErrBoxUnavailable", err)
		}
	}
	if len(l.specs) != 0 || len(m.List()) != 0 {
		t.Fatalf("a host session was built: specs=%d sessions=%d", len(l.specs), len(m.List()))
	}
	if fd.calls != 0 {
		t.Fatalf("Prepare ran %d times for a refused spawn", fd.calls)
	}
}

// No workspace may be Desk's guides folder or inside it, for any tier: the sync
// replaces it. A symlink to it, and a Desk folder reached through a symlink, are
// caught too.
func TestSpawnRefusesDeskGuidesWorkspace(t *testing.T) {
	home := realDir(t)
	dp := filepath.Join(home, "culibox")
	guides := filepath.Join(dp, "guides")
	if err := os.MkdirAll(filepath.Join(guides, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := realDir(t)
	linkToGuides := filepath.Join(outside, "g")
	if err := os.Symlink(guides, linkToGuides); err != nil {
		t.Fatal(err)
	}
	linkToDocs := filepath.Join(outside, "gd")
	if err := os.Symlink(filepath.Join(guides, "docs"), linkToDocs); err != nil {
		t.Fatal(err)
	}
	// Desk's own path spelled through a symlink.
	deskLink := filepath.Join(outside, "dl")
	if err := os.Symlink(dp, deskLink); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"direct":             guides,
		"inside":             filepath.Join(guides, "docs"),
		"dot dot":            filepath.Join(dp, "x", "..", "guides"),
		"symlink to guides":  linkToGuides,
		"symlink to inside":  linkToDocs,
		"through desk link":  filepath.Join(deskLink, "guides"),
		"trailing separator": guides + "/",
	}
	for _, tier := range []string{config.RuntimeBox, config.RuntimeHost} {
		for name, cwd := range cases {
			t.Run(tier+"/"+name, func(t *testing.T) {
				fd := &fakeDesk{path: dp, prep: desk.Prepared{Mounts: deskMounts(dp)}}
				m, boxes := deskSpawnManager(t, tier, fd)
				s, err := m.Spawn(launcher.SpawnSpec{Agent: "any", Cwd: cwd})
				if err == nil {
					_ = m.Kill(s.ID)
					t.Fatal("a session started in Desk's guides folder")
				}
				if !errors.Is(err, desk.ErrGuidesWorkspace) {
					t.Fatalf("err = %v, want desk.ErrGuidesWorkspace", err)
				}
				if !strings.Contains(err.Error(), "is inside Desk's guides folder, which CuliBox replaces; choose another folder.") {
					t.Fatalf("err text = %q", err)
				}
				if w, _, _ := boxes.counts(); w != 0 || fd.calls != 0 || boxes.prepares != 0 {
					t.Fatalf("work was done for a refused spawn: wraps=%d prepare=%d box prepares=%d", w, fd.calls, boxes.prepares)
				}
			})
		}
	}
	// A sibling that merely starts with the name is not inside.
	sib := filepath.Join(dp, "guides-notes")
	if err := os.Mkdir(sib, 0o755); err != nil {
		t.Fatal(err)
	}
	fd := &fakeDesk{path: dp}
	m, _ := deskSpawnManager(t, config.RuntimeBox, fd)
	spawnOK(t, m, launcher.SpawnSpec{Agent: "any", Cwd: sib})
}

// With no Desk wired (an instance with no Claude agent, or a test manager) every
// path is spawnable as before.
func TestSpawnWithoutDeskIsUnchanged(t *testing.T) {
	l := tieredLauncher{argv: []string{"sh", "-c", "sleep 30"}, runtime: config.RuntimeBox}
	m := NewManager(l, nil, 1<<16, time.Minute)
	m.SetBoxes(&fakeBoxes{})
	spawnOK(t, m, launcher.SpawnSpec{Agent: "any", Cwd: t.TempDir()})
}

// A box whose in-place workspace holds Desk's folder (a Desk path the user picked
// inside it) gets guides/ and the marker read-only too. Not when Desk is not
// CuliBox's (nothing to protect, the spawn goes on), and a broken guides folder
// fails the spawn.
func TestSpawnWorkspaceHoldingDeskGetsTheMounts(t *testing.T) {
	home := realDir(t)
	ws := filepath.Join(home, "work")
	dp := filepath.Join(ws, "desk")
	if err := os.MkdirAll(dp, 0o755); err != nil {
		t.Fatal(err)
	}
	fd := &fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{Mounts: deskMounts(dp), Notice: "n"}}
	m, boxes := deskSpawnManager(t, config.RuntimeBox, fd)

	s := spawnOK(t, m, launcher.SpawnSpec{Agent: "work", Cwd: ws})
	if fd.calls != 1 {
		t.Fatalf("Prepare calls = %d, want 1", fd.calls)
	}
	for _, want := range deskMounts(dp) {
		if !slices.Contains(boxes.lastRO, want) {
			t.Fatalf("Wrap extraRO = %+v, want it to hold %+v", boxes.lastRO, want)
		}
	}
	if s.Info().StartNotice != "n" {
		t.Fatalf("notice = %q", s.Info().StartNotice)
	}

	// A sibling folder holds nothing of Desk's.
	spawnOK(t, m, launcher.SpawnSpec{Agent: "work", Cwd: realDir(t)})
	if fd.calls != 1 {
		t.Fatalf("Prepare ran for a folder that does not hold Desk (%d)", fd.calls)
	}

	// Desk is not CuliBox's: the spawn is ordinary.
	fd.err = fmt.Errorf("%w: test", desk.ErrNotReady)
	spawnOK(t, m, launcher.SpawnSpec{Agent: "work", Cwd: ws})
	for _, mt := range boxes.lastRO {
		if strings.HasPrefix(mt.Host, dp) {
			t.Fatalf("a Desk that is not Ours got mounts: %+v", mt)
		}
	}

	// A guides folder that cannot be made fails the spawn.
	fd.err = fmt.Errorf("%w: test", desk.ErrGuides)
	if _, err := m.Spawn(launcher.SpawnSpec{Agent: "work", Cwd: ws}); !errors.Is(err, desk.ErrGuides) {
		t.Fatalf("err = %v, want desk.ErrGuides", err)
	}

	// A Host spawn there has no box to mount into: not prepared.
	fh := &fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{Mounts: deskMounts(dp)}}
	mh, _ := deskSpawnManager(t, config.RuntimeHost, fh)
	spawnOK(t, mh, launcher.SpawnSpec{Agent: "work", Cwd: ws})
	if fh.calls != 0 {
		t.Fatalf("a Host spawn prepared Desk (%d)", fh.calls)
	}
}

// A clone or private-copy spawn's workspace is the copy, so a copy that holds
// Desk's folder is not an in-place workspace: no Prepare, no mounts.
func TestSpawnCloneHoldingDeskGetsNoMounts(t *testing.T) {
	home := realDir(t)
	cloneDir := filepath.Join(home, "work")
	dp := filepath.Join(cloneDir, "desk")
	if err := os.MkdirAll(dp, 0o755); err != nil {
		t.Fatal(err)
	}
	l, _ := testCloneLauncher(t, config.RuntimeBox)
	l.clone.Dir = cloneDir
	fd := &fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{Mounts: deskMounts(dp)}}
	m, boxes := cloneManager(t, l, &fakeCloneHooks{})
	m.SetDesk(fd)
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "clone", Runtime: config.RuntimeBox, Cwd: cloneDir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	if fd.calls != 0 {
		t.Fatalf("a clone spawn prepared Desk (%d)", fd.calls)
	}
	for _, mt := range boxes.lastRO {
		if strings.HasPrefix(mt.Host, dp) {
			t.Fatalf("a clone spawn got the Desk mount %+v", mt)
		}
	}
}

// Another spelling of Desk's folder (a symlink here; a case variant on macOS, a
// bind alias on Linux are the same case) spawns at Desk's own path: the box
// mounts the workspace where Desk names its read-only mounts, so they cover
// guides/ and the marker as the box shows them.
func TestSpawnDeskByAnotherSpellingRunsAtDesksPath(t *testing.T) {
	home := realDir(t)
	dp := filepath.Join(home, "culibox")
	if err := os.Mkdir(dp, 0o755); err != nil {
		t.Fatal(err)
	}
	fd := &fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{Mounts: deskMounts(dp)}}
	m, boxes := deskSpawnManager(t, config.RuntimeBox, fd)
	link := filepath.Join(realDir(t), "Culibox")
	if err := os.Symlink(dp, link); err != nil {
		t.Fatal(err)
	}
	s := spawnOK(t, m, launcher.SpawnSpec{Agent: "desk", Cwd: link})
	if boxes.lastCwd != dp || s.Info().Cwd != dp {
		t.Fatalf("Wrap cwd = %q, session cwd = %q, want Desk's path %q", boxes.lastCwd, s.Info().Cwd, dp)
	}
	for _, mt := range boxes.lastRO {
		if strings.HasPrefix(mt.Host, dp) && !box.Within(mt.Box, boxes.lastCwd, false) {
			t.Fatalf("Desk mount %+v is not under the workspace %s", mt, boxes.lastCwd)
		}
	}
	for _, want := range deskMounts(dp) {
		if !slices.Contains(boxes.lastRO, want) {
			t.Fatalf("Wrap extraRO = %+v, want it to hold %+v", boxes.lastRO, want)
		}
	}
}

// A workspace that holds Desk gets Desk's mounts at the workspace's own spelling
// (what the box mounts) joined with Desk's path below it, found by identity,
// whichever of the two is spelled through a link.
func TestSpawnWorkspaceHoldingDeskMountsUnderTheWorkspaceSpelling(t *testing.T) {
	home := realDir(t)
	ws := filepath.Join(home, "work")
	if err := os.MkdirAll(filepath.Join(ws, "desk"), 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(realDir(t), "alias")
	if err := os.Symlink(ws, alias); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, deskPath, cwd string }{
		{"Desk spelled through a link", filepath.Join(alias, "desk"), ws},
		{"workspace spelled through a link", filepath.Join(ws, "desk"), alias},
	} {
		t.Run(c.name, func(t *testing.T) {
			fd := &fakeDesk{path: c.deskPath, name: "desk", recorded: true, prep: desk.Prepared{Mounts: deskMounts(c.deskPath)}}
			m, boxes := deskSpawnManager(t, config.RuntimeBox, fd)
			spawnOK(t, m, launcher.SpawnSpec{Agent: "work", Cwd: c.cwd})
			if fd.calls != 1 {
				t.Fatalf("Prepare calls = %d, want 1", fd.calls)
			}
			want := map[string]bool{filepath.Join(ws, "desk", "guides"): false, filepath.Join(ws, "desk", desk.MarkerName): false}
			for _, mt := range boxes.lastRO {
				if mt.ReplacedMsg != desk.ReplacedMsg {
					continue
				}
				if _, ok := want[mt.Box]; !ok {
					t.Fatalf("Desk mount %+v: Box is not under the workspace %s as the box mounts it", mt, ws)
				}
				want[mt.Box] = true
			}
			for p, seen := range want {
				if !seen {
					t.Fatalf("no Desk mount at %s: %+v", p, boxes.lastRO)
				}
			}
		})
	}
}

// A private copy (the shell beside a clone session) is not gated by Desk even
// when Desk's recorded folder is the copy: its workspace is the copy, as for the
// rule for a workspace that holds Desk.
func TestSpawnPrivateCopyIsNotGatedByDesk(t *testing.T) {
	repo, _ := wsRepo(t, "copy")
	copyDir, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	l := cloneLauncher{tieredLauncher: tieredLauncher{argv: []string{"sh", "-c", "sleep 30"}, runtime: config.RuntimeBox}}
	m, boxes := cloneManager(t, l, &fakeCloneHooks{copyDir: copyDir})
	fd := &fakeDesk{path: copyDir, name: "desk", recorded: true, err: fmt.Errorf("%w: test", desk.ErrNotReady)}
	m.SetDesk(fd)
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "desk", Runtime: config.RuntimeBox, Cwd: repo, ParentID: "clone-1"})
	if err != nil {
		t.Fatalf("a private-copy spawn was gated by Desk: %v", err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	if fd.calls != 0 {
		t.Fatalf("a private-copy spawn prepared Desk (%d)", fd.calls)
	}
	if boxes.lastKey.CopyDir != copyDir {
		t.Fatalf("key = %+v, want CopyDir %s", boxes.lastKey, copyDir)
	}
}

// A .git in Desk's folder was not made by CuliBox (Desk never makes one); a
// boxed agent could have written it, so git on the host would run its config.
// A spawn in Desk's folder is refused on either tier, before any box or process;
// a box whose workspace only holds Desk goes on.
func TestSpawnDeskWithAGitIsRefused(t *testing.T) {
	for _, tier := range []string{config.RuntimeHost, config.RuntimeBox} {
		t.Run(tier, func(t *testing.T) {
			home := realDir(t)
			dp := filepath.Join(home, "culibox")
			if err := os.Mkdir(dp, 0o755); err != nil {
				t.Fatal(err)
			}
			fd := &fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{Git: ".git"}}
			m, boxes := deskSpawnManager(t, tier, fd)
			_, err := m.Spawn(launcher.SpawnSpec{Agent: "desk", Cwd: dp})
			if !errors.Is(err, desk.ErrGitInDesk) || !strings.Contains(err.Error(), dp) {
				t.Fatalf("err = %v, want desk.ErrGitInDesk naming %s", err, dp)
			}
			if w, _, _ := boxes.counts(); w != 0 {
				t.Fatalf("Wrap ran %d times for a refused spawn", w)
			}
			if n := len(m.List()); n != 0 {
				t.Fatalf("%d sessions after a refused spawn", n)
			}
		})
	}
}

// specCapLauncher is tieredLauncher that keeps the ExtraArgs of the last Build.
type specCapLauncher struct {
	tieredLauncher
	got *[]string
}

func (l specCapLauncher) Build(spec launcher.SpawnSpec) ([]string, []string, error) {
	*l.got = slices.Clone(spec.ExtraArgs)
	return l.tieredLauncher.Build(spec)
}

// A claude session in Desk's folder on the host is told it is not contained: an
// older Desk's CLAUDE.md says it runs inside a box. A boxed Desk session, and a
// host session elsewhere, get no such line.
func TestSpawnDeskOnHostIsToldItIsNotContained(t *testing.T) {
	home := realDir(t)
	dp := filepath.Join(home, "culibox")
	other := filepath.Join(home, "elsewhere")
	for _, d := range []string{dp, other} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run := func(tier, cwd string) []string {
		t.Helper()
		var got []string
		l := specCapLauncher{tieredLauncher{argv: []string{"sh", "-c", "sleep 30"}, runtime: tier}, &got}
		m := NewManager(l, nil, 1<<16, time.Minute)
		m.SetBoxes(&fakeBoxes{})
		m.SetDesk(&fakeDesk{path: dp, name: "desk", recorded: true})
		spawnOK(t, m, launcher.SpawnSpec{Agent: "desk", Cwd: cwd})
		return got
	}
	got := run(config.RuntimeHost, dp)
	if i := slices.Index(got, "--append-system-prompt"); i < 0 || i+1 >= len(got) || got[i+1] != deskHostGuidance {
		t.Fatalf("host Desk ExtraArgs = %q, want the host line", got)
	}
	if !strings.Contains(deskHostGuidance, "not in a CuliBox box") {
		t.Fatalf("the line does not say so: %q", deskHostGuidance)
	}
	// A boxed Desk spawn's note is the Library's line alone: no host line, and
	// nothing else is bound to add to it.
	got = run(config.RuntimeBox, dp)
	if i := slices.Index(got, "--append-system-prompt"); i < 0 || i+1 >= len(got) || got[i+1] != pageGuidance+" "+libraryAsk || slices.Contains(got, deskHostGuidance) {
		t.Fatalf("boxed Desk ExtraArgs = %q, want the note to be exactly %q", got, pageGuidance+" "+libraryAsk)
	}
	if got := run(config.RuntimeHost, other); slices.Contains(got, "--append-system-prompt") {
		t.Fatalf("host elsewhere ExtraArgs = %q", got)
	}
}

// holdSetup is a Manager whose Desk is CuliBox's (recorded, so every profile in
// its folder is gated), a folder outside Desk, and a workspace that holds Desk.
// The tier of each spawn is the spec's Runtime.
type holdSetup struct {
	m     *Manager
	fd    *fakeDesk
	boxes *fakeBoxes
	dp    string // Desk's folder
	ws    string // a workspace that holds Desk
	other string // a folder outside Desk and ws
}

func newHoldSetup(t *testing.T) *holdSetup {
	t.Helper()
	home := realDir(t)
	ws := filepath.Join(home, "work")
	dp := filepath.Join(ws, "desk")
	other := filepath.Join(home, "elsewhere")
	for _, d := range []string{dp, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fd := &fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{Mounts: deskMounts(dp)}}
	m, boxes := deskSpawnManager(t, config.RuntimeBox, fd)
	return &holdSetup{m: m, fd: fd, boxes: boxes, dp: dp, ws: ws, other: other}
}

func (h *holdSetup) host(t *testing.T, cwd string) (*Session, error) {
	t.Helper()
	return h.m.Spawn(launcher.SpawnSpec{Agent: "desk", Cwd: cwd, Runtime: config.RuntimeHost})
}

func (h *holdSetup) boxed(t *testing.T, cwd string) (*Session, error) {
	t.Helper()
	return h.m.Spawn(launcher.SpawnSpec{Agent: "desk", Cwd: cwd, Runtime: config.RuntimeBox})
}

func (h *holdSetup) live(t *testing.T, s *Session, err error) *Session {
	t.Helper()
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	t.Cleanup(func() { _ = h.m.Kill(s.ID) })
	return s
}

func wantBusy(t *testing.T, err error, names ...string) {
	t.Helper()
	if !errors.Is(err, desk.ErrDeskBusy) {
		t.Fatalf("err = %v, want desk.ErrDeskBusy", err)
	}
	for _, n := range names {
		if !strings.Contains(err.Error(), n) {
			t.Fatalf("err = %q, want it to name %q", err, n)
		}
	}
}

func (h *holdSetup) noPending(t *testing.T) {
	t.Helper()
	h.m.mu.Lock()
	n := len(h.m.deskPending)
	h.m.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d Desk reservations leaked", n)
	}
}

// pend puts a reservation of u in flight, as a spawn that holds one and has not
// published yet; the returned func drops it.
func (h *holdSetup) pend(u deskUse) func() {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	e := &u
	h.m.deskPending = append(h.m.deskPending, e)
	return func() {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		h.m.deskPending = slices.DeleteFunc(h.m.deskPending, func(x *deskUse) bool { return x == e })
	}
}

func (h *holdSetup) pendingCount() int {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	return len(h.m.deskPending)
}

// A live boxed session in Desk's folder: a Host spawn in Desk is refused, and
// the sentence names the session and the step.
func TestDeskHoldRefusesHostWhileBoxInDesk(t *testing.T) {
	h := newHoldSetup(t)
	bs, err := h.boxed(t, h.dp)
	b := h.live(t, bs, err)
	_, err = h.host(t, h.dp)
	wantBusy(t, err, b.Info().Name, "runs boxed with write access to this folder or to a link in its path", "does not start a host session here while it runs. Stop it first.")
	if strings.Contains(err.Error(), "or start this session in a box") {
		t.Fatalf("a box is refused here too, it does not clear it: %q", err)
	}
	if n := len(h.m.List()); n != 1 {
		t.Fatalf("%d sessions after a refused spawn, want 1", n)
	}
	h.noPending(t)
}

// The boxed session's workspace holds Desk (a parent folder): it can write
// Desk's folder, so a Host spawn in Desk is refused.
func TestDeskHoldRefusesHostWhileBoxHoldsDesk(t *testing.T) {
	h := newHoldSetup(t)
	bs, err := h.boxed(t, h.ws)
	b := h.live(t, bs, err)
	_, err = h.host(t, h.dp)
	wantBusy(t, err, b.Info().Name)
	h.noPending(t)
}

// A live Host Desk session: a boxed spawn in Desk, and one in a workspace that
// holds Desk, are refused.
func TestDeskHoldRefusesBoxWhileHostInDesk(t *testing.T) {
	h := newHoldSetup(t)
	hs, err := h.host(t, h.dp)
	hh := h.live(t, hs, err)
	for _, cwd := range []string{h.dp, h.ws} {
		_, err = h.boxed(t, cwd)
		wantBusy(t, err, hh.Info().Name, "runs on the host in this folder, inside it, or through a link in it", "does not start one while it runs. Stop it first.")
	}
	if n := len(h.m.List()); n != 1 {
		t.Fatalf("%d sessions after refused spawns, want 1", n)
	}
	h.noPending(t)
}

// Once the other session exits, the spawn passes.
func TestDeskHoldAllowsAfterExit(t *testing.T) {
	h := newHoldSetup(t)
	bs, err := h.boxed(t, h.dp)
	b := h.live(t, bs, err)
	if _, err := h.host(t, h.dp); err == nil {
		t.Fatal("host spawn passed while a box ran in Desk")
	}
	if err := h.m.Kill(b.ID); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, b, statusExited, 5*time.Second)
	hs, err := h.host(t, h.dp)
	hh := h.live(t, hs, err)
	// And the other way round.
	if err := h.m.Kill(hh.ID); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, hh, statusExited, 5*time.Second)
	bs, err = h.boxed(t, h.ws)
	h.live(t, bs, err)
	h.noPending(t)
}

// Two Host Desk sessions, or two boxed ones, both start.
func TestDeskHoldSameTierAllowed(t *testing.T) {
	for _, tier := range []string{config.RuntimeHost, config.RuntimeBox} {
		t.Run(tier, func(t *testing.T) {
			h := newHoldSetup(t)
			for i := 0; i < 2; i++ {
				var s *Session
				var err error
				if tier == config.RuntimeHost {
					s, err = h.host(t, h.dp)
				} else {
					s, err = h.boxed(t, h.dp)
				}
				h.live(t, s, err)
			}
			h.noPending(t)
		})
	}
}

// Sessions that do not touch Desk's folder are no conflict: a box elsewhere, a
// Host session outside Desk, a clone-mode session whose copy happens to hold
// Desk's folder.
func TestDeskHoldIgnoresUnrelated(t *testing.T) {
	h := newHoldSetup(t)
	// A boxed session elsewhere does not stop a Host Desk session.
	bs, err := h.boxed(t, h.other)
	h.live(t, bs, err)
	hs, err := h.host(t, h.dp)
	hh := h.live(t, hs, err)
	// A Host session outside Desk does not stop a boxed one at Desk: kill the
	// Host Desk session first.
	if err := h.m.Kill(hh.ID); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, hh, statusExited, 5*time.Second)
	os1, err := h.host(t, h.other)
	h.live(t, os1, err)
	bd, err := h.boxed(t, h.dp)
	h.live(t, bd, err)
	h.noPending(t)

	// A clone-mode session in a copy outside Desk is not a use of Desk.
	h2 := newHoldSetup(t)
	cs, err := h2.boxed(t, h2.other)
	h2.live(t, cs, err)
	cs.mu.Lock()
	cs.CloneOf = "o/r"
	cs.mu.Unlock()
	hs, err = h2.host(t, h2.dp)
	h2.live(t, hs, err)
}

// A reservation held for one role makes the opposite spawn refuse; it is
// released when the spawn fails and when the session is published.
func TestDeskHoldReservationBlocksConcurrentOpposite(t *testing.T) {
	h := newHoldSetup(t)

	drop := h.pend(deskUse{role: deskRoleHost, path: h.dp})
	_, err := h.boxed(t, h.dp)
	wantBusy(t, err)
	if n := h.pendingCount(); n != 1 {
		t.Fatalf("a refused spawn left or dropped a reservation: %d in flight, want the one put there", n)
	}
	drop()

	drop = h.pend(deskUse{role: deskRoleBox, whole: true, path: h.dp})
	_, err = h.host(t, h.dp)
	wantBusy(t, err)
	drop()

	// Released on a spawn that fails after the hold (the box layer refuses).
	h.boxes.wrapErr = fmt.Errorf("%w: test", box.ErrBoxUnavailable)
	if _, err := h.boxed(t, h.dp); !errors.Is(err, box.ErrBoxUnavailable) {
		t.Fatalf("err = %v, want the Wrap failure", err)
	}
	h.noPending(t)
	h.boxes.wrapErr = nil

	// Released on publish.
	bs, err := h.boxed(t, h.dp)
	h.live(t, bs, err)
	h.noPending(t)
	hs, err := h.host(t, h.ws)
	h.live(t, hs, err) // outside Desk's own folder, no role
	h.noPending(t)
}

// Opposite spawns started together never both pass.
func TestDeskHoldConcurrentOppositesNeverBothRun(t *testing.T) {
	for i := 0; i < 20; i++ {
		h := newHoldSetup(t)
		var wg sync.WaitGroup
		res := make([]error, 2)
		sess := make([]*Session, 2)
		for k := 0; k < 2; k++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if k == 0 {
					sess[k], res[k] = h.host(t, h.dp)
				} else {
					sess[k], res[k] = h.boxed(t, h.dp)
				}
			}()
		}
		wg.Wait()
		for _, s := range sess {
			if s != nil {
				s := s
				t.Cleanup(func() { _ = h.m.Kill(s.ID) })
			}
		}
		if res[0] == nil && res[1] == nil {
			t.Fatalf("round %d: a host and a boxed session both started in Desk", i)
		}
		for _, err := range res {
			if err != nil {
				wantBusy(t, err)
			}
		}
		h.noPending(t)
	}
}

// The .git refusal still comes first: with a .git in Desk and an opposite live
// session, the answer is ErrGitInDesk.
func TestDeskGitRefusalStillFirst(t *testing.T) {
	h := newHoldSetup(t)
	bs, err := h.boxed(t, h.dp)
	h.live(t, bs, err)
	h.fd.prep.Git = ".git"
	_, err = h.host(t, h.dp)
	if !errors.Is(err, desk.ErrGitInDesk) || errors.Is(err, desk.ErrDeskBusy) {
		t.Fatalf("err = %v, want desk.ErrGitInDesk only", err)
	}
	h.noPending(t)
}

// Many sessions: three names, then "and N more".
func TestDeskHoldNamesAtMostThree(t *testing.T) {
	h := newHoldSetup(t)
	var names []string
	for i := 0; i < 5; i++ {
		bs, err := h.boxed(t, h.dp)
		names = append(names, h.live(t, bs, err).Info().Name)
	}
	_, err := h.host(t, h.dp)
	wantBusy(t, err, "and 2 more")
	shown := 0
	for _, n := range names {
		if strings.Contains(err.Error(), "\""+n+"\",") || strings.Contains(err.Error(), "\""+n+"\" and") {
			shown++
		}
	}
	if shown != 3 {
		t.Fatalf("%d of %d names shown in %q, want 3", shown, len(names), err)
	}
}

// A Host spawn in Desk first has CuliBox stop the idle boxes over Desk's folder
// (the box layer's ClaimCovering), while it holds its reservation, and goes on
// when none is left.
func TestDeskHoldStopsIdleBoxBeforeHost(t *testing.T) {
	h := newHoldSetup(t)
	var pendingAtClaim int
	h.boxes.claimFn = func(cwd, self string) (box.GrantBlock, error) {
		h.m.mu.Lock()
		pendingAtClaim = len(h.m.deskPending)
		h.m.mu.Unlock()
		return box.GrantBlock{}, nil
	}
	hs, err := h.host(t, h.dp)
	h.live(t, hs, err)
	if len(h.boxes.claims) != 1 || h.boxes.claims[0] != h.dp {
		t.Fatalf("claims = %v, want one for %s", h.boxes.claims, h.dp)
	}
	if pendingAtClaim != 1 {
		t.Fatalf("the Host reservation was not held while the box was stopped (pending %d)", pendingAtClaim)
	}
	h.noPending(t)
	// A boxed spawn never stops anything.
	bs, err := h.boxed(t, h.other)
	h.live(t, bs, err)
	if len(h.boxes.claims) != 1 {
		t.Fatalf("a boxed spawn asked the box layer to stop boxes: %v", h.boxes.claims)
	}
}

// What a refused Host start says depends on why: a box that could not be
// stopped (still stopping), a live box or another instance's (still running,
// no instance name), a check that did not finish (a fixed sentence, none of
// docker's own text). Docker not running, or not letting this user in, means no
// box can be running there, so the start goes on.
func TestDeskHoldRefusesHostWhileABoxOverDeskStaysUp(t *testing.T) {
	h := newHoldSetup(t)
	claim := func(gb box.GrantBlock, err error) {
		h.boxes.claimFn = func(string, string) (box.GrantBlock, error) { return gb, err }
	}
	refused := func(want string, not ...string) {
		t.Helper()
		_, err := h.host(t, h.dp)
		wantBusy(t, err, want)
		for _, n := range not {
			if strings.Contains(err.Error(), n) {
				t.Fatalf("err = %q, must not contain %q", err, n)
			}
		}
		h.noPending(t)
	}

	claim(box.GrantBlock{Why: "box ab-x uses /h/culibox; its sessions have ended but it could not be removed, try again", Stopping: true}, nil)
	refused("A box over this folder or over a link in its path is still stopping and CuliBox could not remove it yet, so it does not start a host session here. Try again in a moment.", "ab-x", "/h/culibox", "start this session in a box")

	// A live box of this instance: its sessions can be stopped.
	const running = "A box over this folder or over a link in its path is still running, so CuliBox does not start a host session here. Stop the sessions that use it first."
	claim(box.GrantBlock{Box: "ab-x", Why: "another box (instance 9f3a1c) uses /h/culibox; stop the session in it first"}, nil)
	refused(running, "9f3a1c", "still stopping", "/h/culibox", "ab-x")
	// No session of this CuliBox behind it (another instance's box, an unreadable
	// row, a box with no workspace label, an older CuliBox's box): the step is to
	// stop or remove that box, and the sentence names no box, instance or path.
	const foreign = "A box that may use this folder or a link in its path is running and no session of this CuliBox uses it, so CuliBox does not start a host session here. Stop or remove that box (the CuliBox log says which), then start again."
	claim(box.GrantBlock{Why: "another box (instance 9f3a1c) uses /h/culibox; stop the session in it first"}, nil)
	refused(foreign, "9f3a1c", "still stopping", "/h/culibox", "Stop the sessions that use it")
	claim(box.GrantBlock{Why: `container "ab-odd" carries CuliBox labels that cannot be read, so it may use /h/culibox; remove it first`}, nil)
	refused(foreign, "ab-odd", "/h/culibox")

	const unchecked = "CuliBox could not check whether a box over this folder is still running (Docker did not answer). Try again."
	for _, e := range []error{
		errors.New("box: listing boxes: docker ps: signal: killed unix:///var/run/docker.sock"),
		fmt.Errorf("box: listing boxes: %w", context.DeadlineExceeded),
	} {
		claim(box.GrantBlock{}, e)
		_, err := h.host(t, h.dp)
		if !errors.Is(err, desk.ErrDeskBusy) || err.Error() != unchecked {
			t.Fatalf("err = %q, want exactly %q", err, unchecked)
		}
		h.noPending(t)
	}
	if n := len(h.m.List()); n != 0 {
		t.Fatalf("%d sessions after refused spawns", n)
	}

	for _, base := range []error{box.ErrDockerNotRunning, box.ErrDockerDenied} {
		claim(box.GrantBlock{}, fmt.Errorf("box: listing boxes: %w", base))
		hs, err := h.host(t, h.dp)
		h.live(t, hs, err)
		h.noPending(t)
	}
}

// A claim that fails for a reason that is not Docker's, because a link on the
// Host folder became a loop after the spawn's first look, says the folder cannot
// be resolved (with its step), not "Docker did not answer"; the reservation is
// released. The claimer makes the loop itself, so there is no race.
func TestDeskClaimErrorOnAFolderThatDoesNotResolveSaysSo(t *testing.T) {
	h := newHoldSetup(t)
	loop := filepath.Join(h.dp, "loop")
	h.boxes.claimFn = func(string, string) (box.GrantBlock, error) {
		if err := os.Symlink(loop, loop); err != nil {
			t.Fatal(err)
		}
		return box.GrantBlock{}, errors.New("box: walking the folder: too many links")
	}
	_, err := h.host(t, loop)
	if !errors.Is(err, desk.ErrGitInDesk) || errors.Is(err, desk.ErrDeskBusy) ||
		!strings.Contains(err.Error(), "cannot resolve "+loop) ||
		!strings.Contains(err.Error(), "Start the session in another folder.") ||
		strings.Contains(err.Error(), "Docker") {
		t.Fatalf("err = %q, want the unresolved-folder refusal for %s", err, loop)
	}
	h.noPending(t)
	if n := len(h.m.List()); n != 0 {
		t.Fatalf("%d sessions after the refused spawn", n)
	}
}

// A process the idle box left behind can plant a .git while CuliBox stops the
// box, after the spawn's first look. The folder is read again once the box is
// gone, on both paths, and the reservation is released.
func TestDeskGitPlantedDuringClaimIsRefused(t *testing.T) {
	h := newHoldSetup(t)
	sub := filepath.Join(h.dp, "notes")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	git := filepath.Join(h.dp, ".git")
	h.boxes.claimFn = func(string, string) (box.GrantBlock, error) {
		return box.GrantBlock{}, os.Mkdir(git, 0o755)
	}
	for _, cwd := range []string{h.dp, sub} {
		_, err := h.host(t, cwd)
		if !errors.Is(err, desk.ErrGitInDesk) || errors.Is(err, desk.ErrDeskBusy) || !strings.Contains(err.Error(), h.dp) {
			t.Fatalf("Host in %s: err = %v, want desk.ErrGitInDesk naming %s", cwd, err, h.dp)
		}
		h.noPending(t)
		if err := os.RemoveAll(git); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(h.m.List()); n != 0 {
		t.Fatalf("%d sessions after refused spawns", n)
	}
	// A folder inside Desk gets the same re-read.
	nested := filepath.Join(sub, ".git")
	h.boxes.claimFn = func(string, string) (box.GrantBlock, error) {
		return box.GrantBlock{}, os.Mkdir(nested, 0o755)
	}
	_, err := h.host(t, sub)
	if !errors.Is(err, desk.ErrGitInDesk) || !strings.Contains(err.Error(), sub) {
		t.Fatalf("a .git planted in the session's own folder: err = %v, want desk.ErrGitInDesk naming %s", err, sub)
	}
	h.noPending(t)
}

// Git walks up from the session's folder and stops at the first .git, so a Host
// spawn inside Desk is refused for a .git in any folder from its own up to Desk
// (naming that folder), and not for one in a folder below it.
func TestDeskGitFoldersUpToDeskAreChecked(t *testing.T) {
	h := newHoldSetup(t)
	notes := filepath.Join(h.dp, "notes")
	deep := filepath.Join(notes, "a", "b")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	// notes/a/.git: below notes, so git run in notes never reaches it.
	if err := os.Mkdir(filepath.Join(notes, "a", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	hs, err := h.host(t, notes)
	h.live(t, hs, err)
	// notes/.git: a spawn in notes, and in any folder below it, is refused.
	if err := os.Mkdir(filepath.Join(notes, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(notes, "c"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, cwd := range []string{notes, filepath.Join(notes, "c")} {
		_, err = h.host(t, cwd)
		if !errors.Is(err, desk.ErrGitInDesk) || !strings.Contains(err.Error(), notes+" holds a .git") {
			t.Fatalf("Host in %s: err = %v, want desk.ErrGitInDesk naming %s", cwd, err, notes)
		}
		h.noPending(t)
	}
	// A sibling folder is not affected.
	other := filepath.Join(h.dp, "other")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	hs, err = h.host(t, other)
	h.live(t, hs, err)
}

// A folder inside Desk reached through a symlink is checked as git walks it:
// notes -> x/y with x/.git is refused and names x, the folder git would use.
func TestDeskGitThroughSymlinkedFolderIsRefused(t *testing.T) {
	h := newHoldSetup(t)
	x := filepath.Join(h.dp, "x")
	if err := os.MkdirAll(filepath.Join(x, "y"), 0o755); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(h.dp, "notes")
	if err := os.Symlink(filepath.Join("x", "y"), notes); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(x, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := h.host(t, notes)
	if !errors.Is(err, desk.ErrGitInDesk) || !strings.Contains(err.Error(), x+" holds a .git") {
		t.Fatalf("Host in %s: err = %v, want desk.ErrGitInDesk naming %s", notes, err, x)
	}
	h.noPending(t)
}

// A folder of Desk that is a link out of Desk is refused for a Host session:
// git there walks folders outside Desk (a box's own home, say), which CuliBox
// does not check. Here sub -> elsewhere/a/b with elsewhere/a/.git.
func TestDeskHostThroughLinkOutOfDeskIsRefused(t *testing.T) {
	h := newHoldSetup(t)
	if err := os.MkdirAll(filepath.Join(h.other, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(h.other, "a", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(h.dp, "sub")
	if err := os.Symlink(filepath.Join(h.other, "a", "b"), sub); err != nil {
		t.Fatal(err)
	}
	_, err := h.host(t, sub)
	if !errors.Is(err, desk.ErrGitInDesk) || !strings.Contains(err.Error(), sub+" leads to a folder outside Desk") {
		t.Fatalf("Host in %s: err = %v, want desk.ErrGitInDesk naming %s", sub, err, sub)
	}
	h.noPending(t)
}

// A Host session in a folder inside Desk has the Host role: git there walks up
// to Desk's .git. It is refused while a box can write Desk, refuses a boxed
// spawn in Desk, and is refused for a .git in Desk like a spawn in Desk itself.
// A boxed spawn inside Desk has no role: its mount cannot reach Desk's root.
func TestDeskHoldCoversHostInsideDesk(t *testing.T) {
	h := newHoldSetup(t)
	sub := filepath.Join(h.dp, "notes")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	bs, err := h.boxed(t, h.dp)
	b := h.live(t, bs, err)
	_, err = h.host(t, sub)
	wantBusy(t, err, b.Info().Name)
	if err := h.m.Kill(b.ID); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, b, statusExited, 5*time.Second)

	hs, err := h.host(t, sub)
	hh := h.live(t, hs, err)
	if hh.Cwd != sub {
		t.Fatalf("cwd = %s, want the subfolder %s (only Desk's own folder is rewritten)", hh.Cwd, sub)
	}
	if h.fd.calls != 1 {
		// Prepare ran for the first (boxed) spawn only: a Host spawn inside Desk does not prepare.
		t.Fatalf("Prepare calls = %d, want 1", h.fd.calls)
	}
	_, err = h.boxed(t, h.dp)
	wantBusy(t, err, hh.Info().Name)

	// A boxed spawn in the very folder the Host session uses is refused (#404):
	// the box can write the .git that git there follows.
	_, err = h.boxed(t, sub)
	wantBusy(t, err, hh.Info().Name)
	h.noPending(t)
}

// A boxed session inside Desk is not a boxed session in Desk: a Host spawn in
// Desk is not refused for it (git in Desk does not walk into its folder).
func TestDeskHoldBoxInsideDeskDoesNotBlockHostInDesk(t *testing.T) {
	h := newHoldSetup(t)
	sub := filepath.Join(h.dp, "notes")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	bs, err := h.boxed(t, sub)
	h.live(t, bs, err)
	hs, err := h.host(t, h.dp)
	h.live(t, hs, err)
}

// deskTree is Desk with sub, sub/deeper and other folders in it, for the cases
// of one box strictly inside Desk and a Host session in the same area (#404).
func deskTree(t *testing.T, h *holdSetup) (sub, deeper, other string) {
	t.Helper()
	sub = filepath.Join(h.dp, "sub")
	deeper = filepath.Join(sub, "deeper")
	other = filepath.Join(h.dp, "other")
	for _, d := range []string{deeper, other} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return sub, deeper, other
}

// The table of the rule: a box can write its folder and everything below it, and
// git run by a Host session reads its folder and each parent up. They conflict
// when the Host folder is the box's folder or below it. Both orders.
func TestDeskHoldBoxInsideDeskByPathOverlap(t *testing.T) {
	type pair struct {
		name    string
		box     func(d deskDirs) string
		host    func(d deskDirs) string
		refused bool
	}
	for _, c := range []pair{
		{"box in sub, Host in sub", func(d deskDirs) string { return d.sub }, func(d deskDirs) string { return d.sub }, true},
		{"box in sub, Host below sub", func(d deskDirs) string { return d.sub }, func(d deskDirs) string { return d.deeper }, true},
		{"box in sub, Host in Desk", func(d deskDirs) string { return d.sub }, func(d deskDirs) string { return d.dp }, false},
		{"box in sub, Host in another folder", func(d deskDirs) string { return d.sub }, func(d deskDirs) string { return d.other }, false},
		{"box below sub, Host in sub", func(d deskDirs) string { return d.deeper }, func(d deskDirs) string { return d.sub }, false},
	} {
		for _, hostFirst := range []bool{false, true} {
			name := c.name + " box first"
			if hostFirst {
				name = c.name + " Host first"
			}
			t.Run(name, func(t *testing.T) {
				h := newHoldSetup(t)
				sub, deeper, other := deskTree(t, h)
				d := deskDirs{h.dp, sub, deeper, other}
				var first, second *Session
				var err error
				if hostFirst {
					first, err = h.host(t, c.host(d))
					h.live(t, first, err)
					second, err = h.boxed(t, c.box(d))
				} else {
					first, err = h.boxed(t, c.box(d))
					h.live(t, first, err)
					second, err = h.host(t, c.host(d))
				}
				if c.refused {
					wantBusy(t, err, first.Info().Name)
				} else {
					h.live(t, second, err)
				}
				h.noPending(t)
			})
		}
	}
}

type deskDirs struct{ dp, sub, deeper, other string }

// The spellings of a folder are one folder: a link from outside Desk, `..`, a
// trailing slash, a link inside Desk. On either side of the pair.
func TestDeskHoldBoxInsideDeskBySpelling(t *testing.T) {
	t.Run("Host through a link from outside Desk", func(t *testing.T) {
		h := newHoldSetup(t)
		sub, _, _ := deskTree(t, h)
		link := filepath.Join(realDir(t), "l")
		if err := os.Symlink(sub, link); err != nil {
			t.Fatal(err)
		}
		bs, err := h.boxed(t, sub)
		b := h.live(t, bs, err)
		_, err = h.host(t, link)
		wantBusy(t, err, b.Info().Name)
	})
	t.Run("box through a link from outside Desk", func(t *testing.T) {
		h := newHoldSetup(t)
		sub, deeper, _ := deskTree(t, h)
		link := filepath.Join(realDir(t), "l")
		if err := os.Symlink(sub, link); err != nil {
			t.Fatal(err)
		}
		hs, err := h.host(t, deeper)
		hh := h.live(t, hs, err)
		_, err = h.boxed(t, link)
		wantBusy(t, err, hh.Info().Name)
	})
	t.Run("dot dot and a trailing slash", func(t *testing.T) {
		h := newHoldSetup(t)
		sub, deeper, other := deskTree(t, h)
		bs, err := h.boxed(t, sub+"/")
		b := h.live(t, bs, err)
		_, err = h.host(t, filepath.Join(other, "..", "sub", "deeper")+"/")
		wantBusy(t, err, b.Info().Name)
		_, err = h.host(t, deeper)
		wantBusy(t, err, b.Info().Name)
		hs, err := h.host(t, filepath.Join(sub, "..", "other"))
		h.live(t, hs, err) // lands in Desk/other: no overlap
	})
	t.Run("a link inside Desk", func(t *testing.T) {
		h := newHoldSetup(t)
		sub, deeper, _ := deskTree(t, h)
		hostLink := filepath.Join(h.dp, "hl")
		if err := os.Symlink(deeper, hostLink); err != nil {
			t.Fatal(err)
		}
		hs, err := h.host(t, hostLink)
		hh := h.live(t, hs, err)
		_, err = h.boxed(t, sub)
		wantBusy(t, err, hh.Info().Name)
	})
}

// Desk not recorded: a boxed session inside it takes no hold, as a Host one.
func TestDeskHoldBoxInsideUnrecordedDeskTakesNoHold(t *testing.T) {
	h := newHoldSetup(t)
	h.fd.recorded = false
	sub, _, _ := deskTree(t, h)
	hs, err := h.host(t, sub)
	h.live(t, hs, err)
	bs, err := h.boxed(t, sub)
	h.live(t, bs, err)
	h.noPending(t)
}

// A boxed spawn in Desk/sub that is in flight refuses a Host spawn in Desk/sub
// and not one in Desk, and the other way round. A dropped reservation frees it.
func TestDeskHoldPendingByPath(t *testing.T) {
	h := newHoldSetup(t)
	sub, deeper, _ := deskTree(t, h)

	drop := h.pend(deskUse{role: deskRoleBox, path: sub})
	_, err := h.host(t, sub)
	wantBusy(t, err)
	_, err = h.host(t, deeper)
	wantBusy(t, err)
	hs, err := h.host(t, h.dp)
	h.live(t, hs, err)
	drop()
	if err := h.m.Kill(hs.ID); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, hs, statusExited, 5*time.Second)

	drop = h.pend(deskUse{role: deskRoleHost, path: sub})
	_, err = h.boxed(t, sub)
	wantBusy(t, err)
	bs, err := h.boxed(t, deeper)
	h.live(t, bs, err) // a box below the Host folder: git in sub does not walk into deeper
	drop()
	if err := h.m.Kill(bs.ID); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, bs, statusExited, 5*time.Second)

	drop = h.pend(deskUse{role: deskRoleHost, path: h.dp})
	bs, err = h.boxed(t, sub)
	h.live(t, bs, err) // a Host session in Desk itself and a box in sub
	drop()
	h.noPending(t)
}

// Opposite spawns that overlap, started together, never both pass; ones that do
// not overlap both run.
func TestDeskHoldConcurrentOverlappingNeverBothRun(t *testing.T) {
	for i := 0; i < 20; i++ {
		h := newHoldSetup(t)
		sub, deeper, _ := deskTree(t, h)
		var wg sync.WaitGroup
		res := make([]error, 2)
		sess := make([]*Session, 2)
		for k := 0; k < 2; k++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if k == 0 {
					sess[k], res[k] = h.host(t, deeper)
				} else {
					sess[k], res[k] = h.boxed(t, sub)
				}
			}()
		}
		wg.Wait()
		for _, s := range sess {
			if s != nil {
				s := s
				t.Cleanup(func() { _ = h.m.Kill(s.ID) })
			}
		}
		if res[0] == nil && res[1] == nil {
			t.Fatalf("round %d: a host and a boxed session both started in Desk/sub", i)
		}
		for _, err := range res {
			if err != nil {
				wantBusy(t, err)
			}
		}
		h.noPending(t)
	}
	// Opposite uses that do not overlap both start.
	h := newHoldSetup(t)
	sub, _, _ := deskTree(t, h)
	hs, err := h.host(t, h.dp)
	h.live(t, hs, err)
	bs, err := h.boxed(t, sub)
	h.live(t, bs, err)
	h.noPending(t)
}

// The Host start in Desk/sub passes its own folder to the box layer, not Desk's:
// a box in Desk/other is not asked about, and the claim is for cwd.
func TestDeskHoldClaimsTheHostFolder(t *testing.T) {
	h := newHoldSetup(t)
	sub, deeper, other := deskTree(t, h)
	for _, cwd := range []string{h.dp, sub, deeper} {
		h.boxes.mu.Lock()
		h.boxes.claims = nil
		h.boxes.mu.Unlock()
		hs, err := h.host(t, cwd)
		h.live(t, hs, err)
		if len(h.boxes.claims) != 1 || h.boxes.claims[0] != cwd {
			t.Fatalf("Host in %s: claims = %v, want exactly that folder", cwd, h.boxes.claims)
		}
	}
	// A boxed spawn inside Desk claims nothing (no box is stopped for a boxed start).
	h.boxes.mu.Lock()
	h.boxes.claims = nil
	h.boxes.mu.Unlock()
	bs, err := h.boxed(t, other)
	h.live(t, bs, err)
	if len(h.boxes.claims) != 0 {
		t.Fatalf("a boxed spawn claimed %v", h.boxes.claims)
	}
}

// The Host spawn's box claim is on Desk's own spelling, the one box labels are
// written in: a spelling that reaches Desk, or a folder of it, through a link
// is claimed as the folder below Desk's path, not as the user typed it.
func TestDeskHoldClaimsOnDesksOwnSpelling(t *testing.T) {
	h := newHoldSetup(t)
	sub, deeper, _ := deskTree(t, h)
	out := realDir(t)
	toDesk, toSub := filepath.Join(out, "d"), filepath.Join(out, "s")
	if err := os.Symlink(h.dp, toDesk); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sub, toSub); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		cwd, want string
		missing   bool // the folder does not exist: the claim is asked whatever the spawn's outcome
	}{
		{toDesk, h.dp, false},
		{toSub, sub, false},
		{filepath.Join(toSub, "deeper"), deeper, false},
		{filepath.Join(sub, "new", "x"), filepath.Join(sub, "new", "x"), true}, // only a spelling inside Desk is read as inside Desk while it does not exist
		{filepath.Join(h.dp, "..", filepath.Base(h.dp), "sub"), sub, false},
	} {
		h.boxes.mu.Lock()
		h.boxes.claims = nil
		h.boxes.mu.Unlock()
		if c.missing {
			if _, err := os.Stat(c.want); err == nil {
				t.Fatalf("%s exists", c.want)
			}
			if hs, err := h.host(t, c.cwd); err == nil {
				t.Cleanup(func() { _ = h.m.Kill(hs.ID) })
			}
		} else {
			hs, err := h.host(t, c.cwd)
			h.live(t, hs, err)
		}
		if len(h.boxes.claims) != 1 || h.boxes.claims[0] != c.want {
			t.Fatalf("Host in %s: claims = %v, want %s", c.cwd, h.boxes.claims, c.want)
		}
	}
}

// A clone session, and a session in a private copy, whose box folder is inside a
// recorded Desk is a boxed use of that folder like any other: it and a Host
// session in that folder or below never run at once. Both orders.
// A clone whose box folder is outside Desk is held like a boxed session there
// (#404): a live Host Desk session at Desk/a -> out/l -> Desk/other refuses a
// clone over out, and a clone off that walk starts.
func TestDeskHoldCloneOutsideDeskOnAHostSessionsWalk(t *testing.T) {
	for _, c := range []struct {
		name    string
		onWalk  bool
		refused bool
	}{
		{"a clone over the link's folder", true, true},
		{"a clone off the walk", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := realDir(t)
			dp := filepath.Join(home, "desk")
			inner := filepath.Join(dp, "other")
			out := filepath.Join(home, "out")
			off := filepath.Join(home, "off")
			for _, d := range []string{inner, out, off} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(inner, filepath.Join(out, "l")); err != nil {
				t.Fatal(err)
			}
			a := filepath.Join(dp, "a")
			if err := os.Symlink(filepath.Join(out, "l"), a); err != nil {
				t.Fatal(err)
			}
			dir := off
			if c.onWalk {
				dir = out
			}
			l, _ := testCloneLauncher(t, config.RuntimeBox)
			l.clone.Dir = dir
			fd := &fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{Mounts: deskMounts(dp)}}
			m, _ := cloneManager(t, l, &fakeCloneHooks{})
			m.SetDesk(fd)
			hs, err := m.Spawn(launcher.SpawnSpec{Agent: "desk", Runtime: config.RuntimeHost, Cwd: a})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = m.Kill(hs.ID) })
			cs, err := m.Spawn(launcher.SpawnSpec{Agent: "clone", Runtime: config.RuntimeBox, Cwd: dir})
			if c.refused {
				wantBusy(t, err, hs.Info().Name)
				return
			}
			if err != nil {
				t.Fatalf("a clone off the Host session's walk: %v", err)
			}
			t.Cleanup(func() { _ = m.Kill(cs.ID) })
		})
	}
}

func TestDeskHoldCloneInsideDesk(t *testing.T) {
	setup := func(t *testing.T) (*Manager, string, string) {
		t.Helper()
		home := realDir(t)
		dp := filepath.Join(home, "desk")
		sub := filepath.Join(dp, "sub")
		if err := os.MkdirAll(filepath.Join(sub, "deeper"), 0o755); err != nil {
			t.Fatal(err)
		}
		l, _ := testCloneLauncher(t, config.RuntimeBox)
		l.clone.Dir = sub
		fd := &fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{Mounts: deskMounts(dp)}}
		m, _ := cloneManager(t, l, &fakeCloneHooks{})
		m.SetDesk(fd)
		return m, dp, sub
	}
	cloneSpawn := func(m *Manager, sub string) (*Session, error) {
		return m.Spawn(launcher.SpawnSpec{Agent: "clone", Runtime: config.RuntimeBox, Cwd: sub})
	}
	hostSpawn := func(m *Manager, cwd string) (*Session, error) {
		return m.Spawn(launcher.SpawnSpec{Agent: "desk", Runtime: config.RuntimeHost, Cwd: cwd})
	}
	t.Run("Host first, then a clone in the same folder", func(t *testing.T) {
		m, _, sub := setup(t)
		hs, err := hostSpawn(m, sub)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Kill(hs.ID) })
		_, err = cloneSpawn(m, sub)
		wantBusy(t, err, hs.Info().Name)
	})
	t.Run("a clone first, then Host in the folder and below it", func(t *testing.T) {
		m, _, sub := setup(t)
		cs, err := cloneSpawn(m, sub)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Kill(cs.ID) })
		for _, cwd := range []string{sub, filepath.Join(sub, "deeper")} {
			_, err = hostSpawn(m, cwd)
			wantBusy(t, err, cs.Info().Name)
		}
	})
	t.Run("a clone in Desk/sub and Host in Desk run together", func(t *testing.T) {
		m, dp, sub := setup(t)
		cs, err := cloneSpawn(m, sub)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Kill(cs.ID) })
		hs, err := hostSpawn(m, dp)
		if err != nil {
			t.Fatalf("Host in Desk with a clone in Desk/sub: %v", err)
		}
		t.Cleanup(func() { _ = m.Kill(hs.ID) })
	})
	t.Run("the clone's reservation is released once it is published", func(t *testing.T) {
		m, _, sub := setup(t)
		cs, err := cloneSpawn(m, sub)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Kill(cs.ID) })
		m.mu.Lock()
		left := len(m.deskPending)
		m.mu.Unlock()
		if left != 0 {
			t.Fatalf("%d reservations left after the clone session was published", left)
		}
	})
	t.Run("Host in Desk first, then a clone whose folder holds Desk", func(t *testing.T) {
		home := realDir(t)
		work := filepath.Join(home, "work")
		dp := filepath.Join(work, "desk")
		if err := os.MkdirAll(dp, 0o755); err != nil {
			t.Fatal(err)
		}
		l, _ := testCloneLauncher(t, config.RuntimeBox)
		l.clone.Dir = work
		fd := &fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{Mounts: deskMounts(dp)}}
		m, _ := cloneManager(t, l, &fakeCloneHooks{})
		m.SetDesk(fd)
		hs, err := m.Spawn(launcher.SpawnSpec{Agent: "desk", Runtime: config.RuntimeHost, Cwd: dp})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Kill(hs.ID) })
		_, err = m.Spawn(launcher.SpawnSpec{Agent: "clone", Runtime: config.RuntimeBox, Cwd: work})
		wantBusy(t, err, hs.Info().Name)
		if fd.calls != 1 {
			t.Fatalf("Desk prepared %d times: a clone spawn must not prepare it", fd.calls)
		}
	})
	t.Run("Host in Desk first, then a private copy whose folder holds Desk", func(t *testing.T) {
		home := realDir(t)
		work := filepath.Join(home, "work")
		dp := filepath.Join(work, "desk")
		if err := os.MkdirAll(filepath.Join(work, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dp, 0o755); err != nil {
			t.Fatal(err)
		}
		l := cloneLauncher{tieredLauncher: tieredLauncher{argv: []string{"sh", "-c", "sleep 30"}, runtime: config.RuntimeBox}}
		m, _ := cloneManager(t, l, &fakeCloneHooks{copyDir: work})
		m.SetDesk(&fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{Mounts: deskMounts(dp)}})
		hs, err := m.Spawn(launcher.SpawnSpec{Agent: "desk", Runtime: config.RuntimeHost, Cwd: dp})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Kill(hs.ID) })
		_, err = m.Spawn(launcher.SpawnSpec{Agent: "other", Runtime: config.RuntimeBox, Cwd: work, ParentID: "clone-1"})
		wantBusy(t, err, hs.Info().Name)
	})
	t.Run("a private copy inside Desk", func(t *testing.T) {
		home := realDir(t)
		dp := filepath.Join(home, "desk")
		repo := filepath.Join(dp, "sub", "repo")
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		l := cloneLauncher{tieredLauncher: tieredLauncher{argv: []string{"sh", "-c", "sleep 30"}, runtime: config.RuntimeBox}}
		m, _ := cloneManager(t, l, &fakeCloneHooks{copyDir: repo})
		m.SetDesk(&fakeDesk{path: dp, name: "desk", recorded: true})
		h := &holdSetup{m: m, dp: dp}
		drop := h.pend(deskUse{role: deskRoleHost, path: repo})
		_, err := m.Spawn(launcher.SpawnSpec{Agent: "desk", Runtime: config.RuntimeBox, Cwd: repo, ParentID: "clone-1"})
		wantBusy(t, err)
		drop()
		bs, err := m.Spawn(launcher.SpawnSpec{Agent: "desk", Runtime: config.RuntimeBox, Cwd: repo, ParentID: "clone-1"})
		if err != nil {
			t.Fatalf("private-copy spawn with no Host session: %v", err)
		}
		t.Cleanup(func() { _ = m.Kill(bs.ID) })
		h.noPending(t)
		// The live private-copy session is a boxed use of its folder: it stays in
		// the snapshot holdDesk compares (a Host spawn in that folder is also met
		// by the .git refusal first, so the comparison is made directly).
		u := deskUseOf(m.desk, config.RuntimeBox, "desk", repo)
		if u.role != deskRoleBox || u.whole || !deskConflict(u, deskUse{role: deskRoleHost, path: filepath.Join(repo, "x")}) {
			t.Fatalf("use of a private copy inside Desk = %+v", u)
		}
	})
}

func TestDeskGitRefusalAppliesInsideDesk(t *testing.T) {
	h := newHoldSetup(t)
	sub := filepath.Join(h.dp, "notes")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.dp, ".git"), []byte("gitdir: x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := h.host(t, sub)
	if !errors.Is(err, desk.ErrGitInDesk) || !strings.Contains(err.Error(), h.dp) {
		t.Fatalf("err = %v, want desk.ErrGitInDesk naming %s", err, h.dp)
	}
	h.noPending(t)
	// A Host spawn elsewhere is not asked.
	os1, err := h.host(t, h.other)
	h.live(t, os1, err)
}

// Desk that is not recorded (a folder at the default path that CuliBox did not
// make) is the user's own: a Host spawn inside it is ordinary.
func TestDeskHoldInsideUnrecordedDeskIsOrdinary(t *testing.T) {
	h := newHoldSetup(t)
	h.fd.recorded = false
	sub := filepath.Join(h.dp, "notes")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.dp, ".git"), []byte("gitdir: x"), 0o644); err != nil {
		t.Fatal(err)
	}
	hs, err := h.host(t, sub)
	h.live(t, hs, err)
	if len(h.boxes.claims) != 0 {
		t.Fatalf("claims = %v", h.boxes.claims)
	}
}

// A boxed spawn in a workspace that holds a Desk that is not CuliBox's (marker
// missing) still goes through the hold: a live Host Desk session refuses it.
func TestDeskHoldBoxHoldingNotReadyDeskIsHeld(t *testing.T) {
	h := newHoldSetup(t)
	hs, err := h.host(t, h.dp)
	hh := h.live(t, hs, err)
	h.fd.err = fmt.Errorf("%w: test", desk.ErrNotReady)
	_, err = h.boxed(t, h.ws)
	wantBusy(t, err, hh.Info().Name)
	h.noPending(t)
}

// A conflict with only a spawn in flight is worded as such: no session to name, so the step is to stop it once it has started.
func TestDeskHoldPendingOnlyWording(t *testing.T) {
	h := newHoldSetup(t)
	defer h.pend(deskUse{role: deskRoleBox, whole: true, path: h.dp})()
	_, err := h.host(t, h.dp)
	wantBusy(t, err, "Another session is starting in this folder or one that overlaps it",
		"Once it has started, stop it, then start this session again.")
	if strings.Contains(err.Error(), "Try again once") {
		t.Fatalf("waiting does not clear it, the started session refuses the retry: %q", err)
	}
}

// A box over Desk/sub can swap any name in it, so a Host session whose folder is
// reached through a link that sits in Desk/sub can be sent elsewhere by it, even
// when the folder itself is not in Desk/sub (#404): the link spelled in the path
// (Desk/sub/link -> Desk/other), and a chain whose middle link sits there
// (Desk/x -> Desk/sub/y -> Desk/other), which neither spelling shows. Both
// orders. A link outside Desk/sub to the same folder is not held.
func TestDeskHoldHostThroughALinkInTheBoxFolder(t *testing.T) {
	for _, c := range []struct {
		name    string
		host    func(sub, other, dp string) string
		refused bool
	}{
		{"a link in the box folder", func(sub, other, dp string) string { return filepath.Join(sub, "link") }, true},
		{"a chain through a link in the box folder", func(sub, other, dp string) string { return filepath.Join(dp, "x") }, true},
		{"a link outside the box folder", func(sub, other, dp string) string { return filepath.Join(dp, "plain") }, false},
	} {
		for _, hostFirst := range []bool{false, true} {
			name := c.name + " box first"
			if hostFirst {
				name = c.name + " Host first"
			}
			t.Run(name, func(t *testing.T) {
				h := newHoldSetup(t)
				sub, _, other := deskTree(t, h)
				for _, l := range [][2]string{
					{other, filepath.Join(sub, "link")},
					{filepath.Join(sub, "y"), filepath.Join(h.dp, "x")},
					{other, filepath.Join(sub, "y")},
					{other, filepath.Join(h.dp, "plain")},
				} {
					if err := os.Symlink(l[0], l[1]); err != nil {
						t.Fatal(err)
					}
				}
				hostCwd := c.host(sub, other, h.dp)
				var first, second *Session
				var err error
				if hostFirst {
					first, err = h.host(t, hostCwd)
					h.live(t, first, err)
					second, err = h.boxed(t, sub)
				} else {
					first, err = h.boxed(t, sub)
					h.live(t, first, err)
					second, err = h.host(t, hostCwd)
				}
				if c.refused {
					wantBusy(t, err, first.Info().Name)
				} else {
					h.live(t, second, err)
				}
				h.noPending(t)
			})
		}
	}
}

// A boxed session outside Desk can still change a link that a live Host Desk
// session's path walks through: Desk/a -> elsewhere/l -> Desk/other ends inside
// Desk, so the Host start is allowed, and a box over elsewhere could later point
// l at a folder holding a .git (#404). The Host side's claim refuses such a box
// when the box runs first; a boxed spawn after the Host session, or while its
// spawn is in flight, must be held too. A box outside Desk off the walk is not.
func TestDeskHoldBoxOutsideDeskOnAHostSessionsWalk(t *testing.T) {
	setup := func(t *testing.T) (*holdSetup, string, string) {
		h := newHoldSetup(t)
		_, _, inner := deskTree(t, h)
		l := filepath.Join(h.other, "l")
		if err := os.Symlink(inner, l); err != nil {
			t.Fatal(err)
		}
		a := filepath.Join(h.dp, "a")
		if err := os.Symlink(l, a); err != nil {
			t.Fatal(err)
		}
		off := realDir(t)
		return h, a, off
	}
	t.Run("Host first, then a box over the link's folder", func(t *testing.T) {
		h, a, _ := setup(t)
		hs, err := h.host(t, a)
		h.live(t, hs, err)
		_, err = h.boxed(t, h.other)
		wantBusy(t, err, hs.Info().Name)
		h.noPending(t)
	})
	t.Run("a Host spawn in flight, then a box over the link's folder", func(t *testing.T) {
		h, a, _ := setup(t)
		drop := h.pend(deskUse{role: deskRoleHost, path: a})
		_, err := h.boxed(t, h.other)
		drop()
		wantBusy(t, err)
		h.noPending(t)
	})
	t.Run("Host first, then a box off the walk", func(t *testing.T) {
		h, a, off := setup(t)
		hs, err := h.host(t, a)
		h.live(t, hs, err)
		bs, err := h.boxed(t, off)
		h.live(t, bs, err)
		h.noPending(t)
	})
	t.Run("a box outside Desk with no Host session", func(t *testing.T) {
		h, _, _ := setup(t)
		bs, err := h.boxed(t, h.other)
		h.live(t, bs, err)
		h.noPending(t)
	})
}

// The Host spawn's claim walks the spelling the session starts at as well as
// Desk's own (#404): a link on the way that sits in a box's folder is a name that
// box can change, though Desk's spelling of the folder does not pass it. The box
// layer walks each (box.ClaimCovering); here, that the session's spelling reaches
// it whenever it is not Desk's.
func TestDeskHoldClaimsThroughTheSessionsSpelling(t *testing.T) {
	h := newHoldSetup(t)
	sub, _, other := deskTree(t, h)
	out := realDir(t)
	toSub := filepath.Join(out, "s")
	if err := os.Symlink(sub, toSub); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(sub, "link")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		cwd, claim string
		also       []string
	}{
		{filepath.Join(toSub, "link"), other, []string{filepath.Join(toSub, "link")}},
		{filepath.Join(sub, "link"), filepath.Join(sub, "link"), nil},
	} {
		h.boxes.mu.Lock()
		h.boxes.claims, h.boxes.claimAlso = nil, nil
		h.boxes.mu.Unlock()
		hs, err := h.host(t, c.cwd)
		h.live(t, hs, err)
		h.boxes.mu.Lock()
		claims, also := slices.Clone(h.boxes.claims), slices.Clone(h.boxes.claimAlso)
		h.boxes.mu.Unlock()
		if len(claims) != 1 || claims[0] != c.claim || !slices.Equal(also[0], c.also) {
			t.Fatalf("Host in %s: claims = %q also %q, want %q also %q", c.cwd, claims, also, c.claim, c.also)
		}
		// The spelling the claim gets passes Desk/sub, the box folder that holds the link.
		spelled := append([]string{claims[0]}, also[0]...)
		w, err := box.WalkPath(spelled[len(spelled)-1])
		if err != nil || !slices.Contains(w.Looked, sub) {
			t.Fatalf("the walk of %q does not look in %s: %+v %v", spelled[len(spelled)-1], sub, w, err)
		}
		if err := h.m.Kill(hs.ID); err != nil {
			t.Fatal(err)
		}
		waitStatus(t, hs, statusExited, 5*time.Second)
	}
}

// A boxed spawn is judged on the folder its box mounts (#404): the spelling is
// resolved once, the hold judges that folder, and Wrap is told it
// (BoxKey.Resolved, which box.Wrap refuses to differ from its own resolution).
// The session's cwd stays as typed. A live boxed session is judged on its box's
// folder too (its workspace), not on where its cwd leads now: after the link is
// re-pointed, a Host start in the mounted folder is refused and one where the
// link now leads is not. A gated Desk spawn tells Wrap Desk's own folder.
func TestDeskHoldBoxedSpawnJudgesTheFolderItsBoxMounts(t *testing.T) {
	h := newHoldSetup(t)
	sub, _, other := deskTree(t, h)
	link := filepath.Join(realDir(t), "l")
	if err := os.Symlink(sub, link); err != nil {
		t.Fatal(err)
	}
	var held []deskUse
	h.boxes.mu.Lock()
	h.boxes.onWrap = func() {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		held = nil
		for _, p := range h.m.deskPending {
			held = append(held, *p)
		}
	}
	h.boxes.mu.Unlock()
	bs, err := h.boxed(t, link)
	b := h.live(t, bs, err)
	h.boxes.mu.Lock()
	key, cwd := h.boxes.lastKey, h.boxes.lastCwd
	h.boxes.mu.Unlock()
	if len(held) != 1 || held[0].role != deskRoleBox || held[0].path != sub {
		t.Fatalf("the hold during Wrap = %+v, want one box use of %s", held, sub)
	}
	if key.Resolved != sub || cwd != link || b.Info().Cwd != link {
		t.Fatalf("Wrap got cwd %q Resolved %q, session cwd %q; want %q, %q, %q", cwd, key.Resolved, b.Info().Cwd, link, sub, link)
	}

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	_, err = h.host(t, sub)
	wantBusy(t, err, b.Info().Name)
	hs, err := h.host(t, other)
	h.live(t, hs, err)
	h.noPending(t)

	// Desk's own folder through a link: Wrap is told Desk's folder, where the
	// spawn now runs.
	toDesk := filepath.Join(realDir(t), "d")
	if err := os.Symlink(h.dp, toDesk); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Kill(hs.ID); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, hs, statusExited, 5*time.Second)
	gs, err := h.boxed(t, toDesk)
	h.live(t, gs, err)
	h.boxes.mu.Lock()
	key, cwd = h.boxes.lastKey, h.boxes.lastCwd
	h.boxes.mu.Unlock()
	if key.Resolved != h.dp || cwd != h.dp {
		t.Fatalf("gated Desk spawn: Wrap got cwd %q Resolved %q, want %q for both", cwd, key.Resolved, h.dp)
	}
}
