package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
}

func (f *fakeDesk) Path() string        { return f.path }
func (f *fakeDesk) ProfileName() string { return f.name }
func (f *fakeDesk) Recorded() bool      { return f.recorded }
func (f *fakeDesk) Prepare() (desk.Prepared, error) {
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
			fd := &fakeDesk{path: dp, name: "desk", recorded: true, prep: desk.Prepared{HasGit: true}}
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
	if got := run(config.RuntimeBox, dp); slices.Contains(got, "--append-system-prompt") {
		t.Fatalf("boxed Desk ExtraArgs = %q", got)
	}
	if got := run(config.RuntimeHost, other); slices.Contains(got, "--append-system-prompt") {
		t.Fatalf("host elsewhere ExtraArgs = %q", got)
	}
}
