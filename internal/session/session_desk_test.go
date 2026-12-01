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
	path  string
	prep  desk.Prepared
	err   error
	calls int
}

func (f *fakeDesk) Path() string { return f.path }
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

// A spawn whose folder is Desk's, while Desk is not Ours (here: not there), is
// refused with desk.ErrNotReady, before the box layer is touched.
func TestSpawnDeskNotReady(t *testing.T) {
	home := realDir(t)
	d := desk.New(desk.Options{Home: home, DataDir: filepath.Join(home, "data"), DefaultInstance: true})
	m, boxes := deskSpawnManager(t, config.RuntimeBox, d)
	if err := os.MkdirAll(d.Path(), 0o755); err != nil { // the folder exists, but it is not CuliBox's
		t.Fatal(err)
	}
	_, err := m.Spawn(launcher.SpawnSpec{Agent: "any", Cwd: d.Path()})
	if !errors.Is(err, desk.ErrNotReady) {
		t.Fatalf("err = %v, want desk.ErrNotReady", err)
	}
	if w, _, _ := boxes.counts(); w != 0 || boxes.prepares != 0 {
		t.Fatalf("the box layer was used for a refused spawn: wraps=%d prepares=%d", w, boxes.prepares)
	}
	if n := len(m.List()); n != 0 {
		t.Fatalf("%d sessions after a refused spawn", n)
	}
}

// A folder that is not there yet is refused the same way, and Desk is not made.
func TestSpawnDeskAbsentIsNotCreated(t *testing.T) {
	home := realDir(t)
	d := desk.New(desk.Options{Home: home, DataDir: filepath.Join(home, "data"), DefaultInstance: true})
	m, _ := deskSpawnManager(t, config.RuntimeBox, d)
	_, err := m.Spawn(launcher.SpawnSpec{Agent: "any", Cwd: d.Path()})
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
	fd := &fakeDesk{path: dp, prep: desk.Prepared{Mounts: deskMounts(dp)}}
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
	fd := &fakeDesk{path: dp, prep: desk.Prepared{Mounts: deskMounts(dp)}}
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
	fd := &fakeDesk{path: dp, err: fmt.Errorf("%w: test", desk.ErrNotReady)}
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
	fd := &fakeDesk{path: dp, err: fmt.Errorf("%w: test", desk.ErrGuides)}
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
	fd := &fakeDesk{path: dp, prep: desk.Prepared{Mounts: deskMounts(dp), Notice: note}}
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
	fd := &fakeDesk{path: dp}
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
