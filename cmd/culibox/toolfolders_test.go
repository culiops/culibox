package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxedws"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/store"
	"github.com/culiops/culibox/internal/vmshares"
	"github.com/culiops/culibox/internal/web"
)

func guardDirs(g *toolGuard) []string {
	var out []string
	for _, d := range g.Dirs() {
		out = append(out, d.Path)
	}
	return out
}

func wantPaths(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

// knownGuard is a guard whose Library was read and holds paths.
func knownGuard(paths ...string) *toolGuard {
	g := newToolGuard()
	g.unread = nil
	for _, p := range paths {
		g.Commit(p)
	}
	return g
}

func TestToolGuardPendingCommitDrop(t *testing.T) {
	g := knownGuard("/srv/b")
	wantPaths(t, "Dirs", guardDirs(g), "/srv/b")
	for _, d := range g.Dirs() {
		if d != box.ToolsDirProtected(d.Path) {
			t.Errorf("Dirs holds %+v", d)
		}
	}

	// A check holds its folder, and so does a second one of the same folder.
	one, two := g.Pending("/srv/a"), g.Pending("/srv/a")
	wantPaths(t, "Dirs while checked", guardDirs(g), "/srv/a", "/srv/b")
	wantPaths(t, "Paths while checked", g.Paths(), "/srv/a", "/srv/b")
	one()
	one() // once only: the second check still holds it
	wantPaths(t, "Dirs, one check ended", guardDirs(g), "/srv/a", "/srv/b")
	two()
	wantPaths(t, "Dirs, both ended", guardDirs(g), "/srv/b")

	// Added: the end of its check does not let it go.
	release := g.Pending("/srv/a")
	g.Commit("/srv/a")
	release()
	wantPaths(t, "Dirs, added", guardDirs(g), "/srv/a", "/srv/b")

	// Removed while someone adds it again: the new check still holds it.
	release = g.Pending("/srv/a")
	g.Drop("/srv/a")
	wantPaths(t, "Dirs, removed during a check", guardDirs(g), "/srv/a", "/srv/b")
	release()
	g.Drop("/srv/b")
	if d, p := g.Dirs(), g.Paths(); len(d) != 0 || len(p) != 0 {
		t.Errorf("Dirs, Paths of an empty Library = %v, %v", d, p)
	}
}

func TestToolGuardConcurrent(t *testing.T) {
	g := knownGuard()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				release := g.Pending("/srv/a")
				g.Commit("/srv/b")
				if !slices.Contains(g.Paths(), "/srv/a") || len(g.Dirs()) == 0 {
					t.Error("a folder under check is not listed")
				}
				g.Drop("/srv/b")
				release()
			}
		})
	}
	wg.Wait()
	if p := g.Paths(); len(p) != 0 {
		t.Errorf("Paths = %v at the end", p)
	}
}

func folderEntry(name, path string) library.Entry {
	return library.Entry{Name: name, Kind: library.KindFolder, Origin: library.OriginAdded,
		Source: library.Source{Type: library.SourceFolder, Path: path}}
}

func writeLibraryFile(t *testing.T, data, body string) {
	t.Helper()
	p := filepath.Join(data, library.DirName, library.FileName)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func openLibrary(t *testing.T, data string) *library.Store {
	t.Helper()
	st, err := library.Open(data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestToolGuardFill(t *testing.T) {
	data := t.TempDir()
	st := openLibrary(t, data)
	for _, e := range []library.Entry{folderEntry("ops-b", "/srv/ops-b"), folderEntry("ops-a", "/srv/ops-a")} {
		if err := st.Add(e, "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	g := newToolGuard()
	wantPaths(t, "Paths before the Library is read", g.Paths(), "/")
	g.fill(openLibrary(t, data), data)
	wantPaths(t, "Paths", g.Paths(), "/srv/ops-a", "/srv/ops-b")
	wantPaths(t, "Dirs", guardDirs(g), "/srv/ops-a", "/srv/ops-b")

	g = newToolGuard()
	empty := t.TempDir()
	g.fill(openLibrary(t, empty), empty)
	if p := g.Paths(); len(p) != 0 {
		t.Errorf("Paths of a Library with no file = %v", p)
	}
	if path, ok := libraryFolderPath(st)("ops-a"); !ok || path != "/srv/ops-a" {
		t.Errorf("libraryFolderPath(ops-a) = %q, %v", path, ok)
	}
	if path, ok := libraryFolderPath(st)("gone"); ok || path != "" {
		t.Errorf("libraryFolderPath(gone) = %q, %v", path, ok)
	}
}

// A library.json the store cannot load still names its folders where its rows
// can be read. Where they cannot, nothing says there are none: every path is
// held back from what comes home by itself.
func TestToolGuardFillFromAFileTheStoreRefuses(t *testing.T) {
	const a = `{"name":"a","kind":"folder","origin":"added","source":{"type":"folder","path":"/srv/a"}}`
	for _, c := range []struct {
		name, body string
		dirs       []string
		known      bool
	}{
		{"newer", `{"version":99,"entries":[` + a + `,{"name":"x","kind":"later","source":{"path":7}}]}`, []string{"/srv/a"}, true},
		{"newer, no folder", `{"version":99,"entries":[]}`, nil, true},
		{"one bad row of another kind", `{"version":6,"entries":[{"name":"??","kind":"mcp"},` + a + `]}`, []string{"/srv/a"}, true},
		{"cut", `{"version":6,"entries":[` + a, nil, false},
		{"empty", ``, nil, false},
		{"no entries", `{"version":99}`, nil, false},
		{"a row of no kind", `{"version":6,"entries":[` + a + `,{"name":"b"}]}`, []string{"/srv/a"}, false},
		{"a folder with no path", `{"version":99,"entries":[` + a + `,{"kind":"folder","source":{"type":"folder"}}]}`, []string{"/srv/a"}, false},
		{"a folder no box could mount", `{"version":99,"entries":[` + a + `,{"kind":"folder","source":{"path":"/"}}]}`, []string{"/srv/a"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			data := t.TempDir()
			writeLibraryFile(t, data, c.body)
			st := openLibrary(t, data)
			if st.LoadErr() == nil {
				t.Fatal("the store loads this file; the row tests nothing")
			}
			for what, s := range map[string]*library.Store{"a store with an error": st, "no store": nil} {
				g := newToolGuard()
				g.fill(s, data)
				wantPaths(t, what+": Dirs", guardDirs(g), c.dirs...)
				want := c.dirs
				if !c.known {
					want = append([]string{"/"}, want...)
				}
				wantPaths(t, what+": Paths", g.Paths(), want...)
				if err := g.SpawnGate(); (err == nil) != c.known {
					t.Errorf("%s: SpawnGate = %v", what, err)
				}
				if err := g.ListErr(); (err == nil) != c.known {
					t.Errorf("%s: ListErr = %v", what, err)
				}
			}
		})
	}

	// No store and no file. That is a Library that never held anything only when
	// its folder is a real one, or not there itself.
	for _, c := range []struct {
		name  string
		make  func(lib string) error
		known bool
	}{
		{"no folder", func(string) error { return nil }, true},
		{"an empty folder", func(lib string) error { return os.Mkdir(lib, 0o700) }, true},
		{"a link to nothing", func(lib string) error { return os.Symlink("gone", lib) }, false},
		{"a link to an empty folder", func(lib string) error { return os.Symlink(t.TempDir(), lib) }, false},
		{"a file", func(lib string) error { return os.WriteFile(lib, nil, 0o600) }, false},
		{"its file is a link to nothing", func(lib string) error {
			return errors.Join(os.Mkdir(lib, 0o700), os.Symlink("gone", filepath.Join(lib, library.FileName)))
		}, false},
	} {
		data := t.TempDir()
		lib := filepath.Join(data, library.DirName)
		if err := c.make(lib); err != nil {
			t.Fatal(err)
		}
		g := newToolGuard()
		g.fill(nil, data)
		if p := g.Paths(); (len(p) == 0) != c.known {
			t.Errorf("no store, %s: Paths = %v", c.name, p)
		}
		if err := g.SpawnGate(); (err == nil) != c.known || err != nil && !strings.Contains(err.Error(), lib) {
			t.Errorf("no store, %s: SpawnGate = %v", c.name, err)
		}
	}
}

// A library.json that is a link to nothing is a list that is gone, not one that
// was never made, however the link spells its target.
func TestToolGuardFillFromALinkToNothing(t *testing.T) {
	for name, target := range map[string]string{
		"relative":              "gone.json",
		"relative, in a folder": "gone/library.json",
		"relative, out":         "../gone.json",
		"absolute":              filepath.Join(t.TempDir(), "gone.json"),
	} {
		data := t.TempDir()
		file := filepath.Join(data, library.DirName, library.FileName)
		if err := errors.Join(os.Mkdir(filepath.Dir(file), 0o700), os.Symlink(target, file)); err != nil {
			t.Fatal(err)
		}
		st := openLibrary(t, data)
		if !errors.Is(st.LoadErr(), library.ErrCorrupt) {
			t.Errorf("%s: LoadErr = %v, want ErrCorrupt", name, st.LoadErr())
		}
		g := newToolGuard()
		g.fill(st, data)
		wantPaths(t, name+": Paths", g.Paths(), "/")
		if err := g.SpawnGate(); err == nil || !strings.Contains(err.Error(), file) {
			t.Errorf("%s: SpawnGate = %v, want a refusal that names %s", name, err, file)
		}
	}
}

// While the list is unknown no box starts, and the refusal says what to do. A
// host session starts, and Docker's own reason still refuses once the list is
// read.
func TestUnreadListRefusesBoxesOnly(t *testing.T) {
	data := t.TempDir()
	writeLibraryFile(t, data, "{")
	g := newToolGuard()
	var docker error
	l := launcher.New([]config.AgentConfig{{Name: "bash", Bin: "bash"}}, nil, nil)
	l.SetBoxGate(bothGates(g.SpawnGate, func() error { return docker }))
	build := func(rt string) error {
		_, _, err := l.Build(launcher.SpawnSpec{Agent: "bash", Runtime: rt})
		return err
	}
	if err := build(config.RuntimeBox); !errors.Is(err, box.ErrBoxUnavailable) {
		t.Errorf("a box before the Library is read = %v, want a refusal", err)
	}
	g.fill(nil, data)
	err := build(config.RuntimeBox)
	if !errors.Is(err, box.ErrBoxUnavailable) {
		t.Fatalf("a box with an unread list = %v, want a refusal", err)
	}
	for _, want := range []string{filepath.Join(data, library.DirName, library.FileName), box.ToolFolderKind, "repair or remove", "restart CuliBox"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q lacks %q", err, want)
		}
	}
	if err := build(config.RuntimeHost); err != nil {
		t.Errorf("a host session = %v", err)
	}

	l.SetBoxGate(bothGates(knownGuard().SpawnGate, func() error { return docker }))
	if err := build(config.RuntimeBox); err != nil {
		t.Errorf("a box with a list that was read = %v", err)
	}
	docker = box.ErrSeccompOff
	if err := build(config.RuntimeBox); !errors.Is(err, box.ErrSeccompOff) {
		t.Errorf("a box without seccomp = %v", err)
	}
}

// What stays in the copy while the list is unknown stays there for that reason,
// not because a program folder is in the way.
func TestUnreadListIsTheReasonNothingComesHome(t *testing.T) {
	f := newHomeFx(t)
	f.boxWrites()
	writeLibraryFile(t, f.h.dataDir, "{")
	g := newToolGuard()
	g.fill(nil, f.h.dataDir)
	f.h.toolDirs, f.h.toolDirsErr = g.Paths, g.ListErr
	const step = "repair or remove"
	sum := f.h.ReturnWork(context.Background(), f.c, session.ReturnOpts{Trigger: session.ReturnOnIdle})
	if sum.Copied == nil || sum.Copied.Docs != 0 || sum.Copied.HostLoaded != 0 || !strings.Contains(sum.Copied.Error, step) {
		t.Errorf("Copied = %+v, want no doc and an error with the step", sum.Copied)
	}
	if r := f.h.returnRequest(f.c, clone.ReturnAuto, nil); r.ToolDirsErr == nil || !slices.Contains(r.ToolDirs, "/") {
		t.Errorf("the merge home gets ToolDirs %v, ToolDirsErr %v", r.ToolDirs, r.ToolDirsErr)
	}

	r := newReviewRepo(t)
	r.boxBranch("b", map[string]string{"src/x.go": "package x\n"})
	rf := newReviewFix(t, r)
	rf.c.hooks.toolDirs, rf.c.hooks.toolDirsErr = g.Paths, g.ListErr
	v, err := rf.c.Review(context.Background(), web.CloneReviewSel{Profile: "cl", Branch: "b"})
	if err != nil || len(v.Rows) != 0 || !strings.Contains(v.Error, step) {
		t.Errorf("the review = %v %q, %v; want the step and no rows", v.Rows, v.Error, err)
	}
}

func testPlaces() *toolPlaces {
	none := func() []string { return nil }
	return &toolPlaces{home: "/h", registry: none, sessions: none, projects: none, desk: none,
		clones: noClones, recorded: func() ([]string, error) { return nil, nil }, data: []string{"/data"}}
}

func TestWritableSetHoldsEveryPlace(t *testing.T) {
	p := testPlaces()
	p.registry = func() []string { return []string{"/w/reg", "/w/copy"} }
	p.sessions = func() []string { return []string{"/w/live", "/w/reg", ""} }
	p.projects = func() []string { return []string{"/w/project", "/w/live"} }
	p.desk = func() []string { return []string{"/w/desk"} }
	p.clones = func() []config.Clone { return []config.Clone{{Of: "/src/repo", Dir: "/w/copy"}, {Of: "/src/x"}} }
	p.recorded = func() ([]string, error) { return []string{"/w/copy", "/w/old-copy"}, nil }
	p.data = []string{"/data", "/state", ""}
	g := knownGuard()
	g.use(p)
	want := []library.WritablePlace{
		{Path: "/w/copy", What: "copy"}, {Path: "/w/old-copy", What: "copy"},
		{Path: "/w/reg", What: "workspace"}, {Path: "/w/live", What: "workspace"},
		{Path: "/w/project", What: "workspace"}, {Path: "/w/desk", What: "workspace"},
		{Path: "/data", What: "data"}, {Path: "/state", What: "data"},
	}
	if got := g.Env().Writable(); !slices.Equal(got, want) {
		t.Errorf("Writable() =\n%+v, want\n%+v", got, want)
	}

	// Asked at every call: a session started a moment ago counts.
	p.sessions = func() []string { return []string{"/w/new"} }
	if got := g.Env().Writable(); !slices.Contains(got, library.WritablePlace{Path: "/w/new", What: "workspace"}) {
		t.Errorf("Writable() = %+v lacks a new session's folder", got)
	}
	// A spawn's own workspace, also when nothing recorded it yet.
	if got := g.Env("/w/mine", "").Writable(); !slices.Contains(got, library.WritablePlace{Path: "/w/mine", What: "workspace"}) || len(got) == 0 {
		t.Errorf("Writable() = %+v lacks the spawn's own folder", got)
	}
	// The record of copies cannot be read: an empty list, which no check takes
	// for a pass (library.FolderEnv).
	p.recorded = func() ([]string, error) { return nil, errors.New("damaged") }
	if got := g.Env("/w/mine").Writable(); len(got) != 0 {
		t.Errorf("Writable() with an unreadable record = %+v, want none", got)
	}
}

func TestToolGuardEnv(t *testing.T) {
	if e := newToolGuard().Env(); e.Disk != nil || e.Shared != nil || e.Writable != nil {
		t.Error("a guard with no places gives hooks, so a check would run on nothing")
	}
	base := resolvedTemp(t)
	tools, data := filepath.Join(base, "tools"), filepath.Join(base, "data")
	for _, d := range []string{tools, filepath.Join(data, "x")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	g, p := knownGuard(tools), testPlaces()
	p.protected = []box.ProtectedDir{box.DataDirProtected(data)}
	g.use(p)
	if _, err := g.Env().Disk(tools); err != nil {
		t.Errorf("Disk of a folder already in the Library = %v", err)
	}
	if _, err := g.Env().Disk(filepath.Join(data, "x")); err == nil {
		t.Error("Disk passes a folder in the data folder")
	}
	if err := g.Env().Shared(tools); err != nil {
		t.Errorf("Shared without a VM = %v", err)
	}
	p.shares = func() (box.ShareView, error) { return box.ShareView{Listed: []box.VMShare{{Path: base}}}, nil }
	var ns *box.NotSharedError
	if err := g.Env().Shared(tools); !errors.As(err, &ns) || !ns.Pending || ns.NeedWrite {
		t.Errorf("Shared of a listed folder = %v, want a pending, read-only NotSharedError", err)
	}
	p.shares = func() (box.ShareView, error) { return box.ShareView{}, errors.New("damaged") }
	if err := g.Env().Shared(tools); err == nil || errors.As(err, &ns) {
		t.Errorf("Shared with an unreadable list = %v, want an error that is no NotSharedError", err)
	}
}

// guardedLayer is a Linux layer over a fake docker that asks g.
func guardedLayer(t *testing.T, g *toolGuard) *boxLayer {
	t.Helper()
	l, err := newBoxLayer(config.Config{DockerBin: newFakeDocker(t).bin}, t.TempDir(), t.TempDir(), "linux", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	l.setLiveProtected(g.Dirs)
	return l
}

// An add and a spawn that race: whichever comes first, the other sees it. The
// add lists its folder before it reads where boxes write; the spawn records its
// workspace before it asks the list.
func TestAddPendingBlocksRacingSpawn(t *testing.T) {
	base := resolvedTemp(t)
	tools, ws := filepath.Join(base, "ws", "tools"), filepath.Join(base, "ws")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	g := knownGuard()
	l := guardedLayer(t, g)
	reg, _, err := boxedws.Open(t.TempDir(), l.boxes.UnboxableIgnoringShares)
	if err != nil {
		t.Fatal(err)
	}
	p := testPlaces()
	p.registry = reg.List
	g.use(p)
	record := boxedRecorder(reg, noClones)
	wrap := func() error {
		_, _, _, err := l.boxes.Wrap(context.Background(), ws, "s-1", box.BoxKey{}, []string{"claude"}, nil, nil)
		return err
	}
	mine := library.WritablePlace{Path: ws, What: "workspace"}

	// The add comes first: the spawn is refused.
	release := g.Pending(tools)
	for what, err := range map[string]error{"the folder": record(ws, ""), "a copy": record(filepath.Join(ws, "sub"), ws)} {
		if !errors.Is(err, box.ErrUnboxableWorkspace) || !strings.Contains(err.Error(), box.ToolFolderKind) || !strings.Contains(err.Error(), ws) {
			t.Errorf("recording %s = %v, want a refusal that names the %s", what, err, box.ToolFolderKind)
		}
	}
	if err := wrap(); !errors.Is(err, box.ErrUnboxableWorkspace) || !strings.Contains(err.Error(), box.ToolFolderKind) {
		t.Fatalf("Wrap over a folder under check = %v, want a refusal that names the %s", err, box.ToolFolderKind)
	}
	if slices.Contains(g.Env().Writable(), mine) {
		t.Error("a refused workspace is recorded as one a box wrote")
	}
	release() // the add failed
	if reason, bad := l.boxes.Unboxable(ws); bad {
		t.Errorf("still refused after the check ended: %s", reason)
	}
	if err := wrap(); errors.Is(err, box.ErrUnboxableWorkspace) {
		t.Errorf("Wrap after the check ended = %v", err)
	}
	g.Commit(tools)
	if _, bad := l.boxes.Unboxable(ws); !bad {
		t.Error("a workspace over a folder in the Library passes")
	}
	g.Drop(tools)
	if reason, bad := l.boxes.Unboxable(ws); bad {
		t.Errorf("still refused once the folder is out of the Library: %s", reason)
	}

	// The spawn comes first: the add sees its workspace.
	if err := record(ws, ""); err != nil {
		t.Fatal(err)
	}
	defer g.Pending(tools)()
	if !slices.Contains(g.Env().Writable(), mine) {
		t.Errorf("Writable() = %+v lacks the workspace a spawn recorded first", g.Env().Writable())
	}
	if pl, over := library.OverlapsWritable(tools, g.Env().Writable()); !over || pl != mine {
		t.Errorf("OverlapsWritable = %+v, %v; want the workspace a spawn recorded first", pl, over)
	}
}

// The add ends between a spawn's record and its box: Wrap passes then, so the
// spawn has to stop at the record, or a box runs in a folder nothing remembers
// and the next add of the same folder passes.
func TestSpawnStopsWhereItsWorkspaceIsNotRecorded(t *testing.T) {
	base := resolvedTemp(t)
	tools, ws := filepath.Join(base, "ws", "tools"), filepath.Join(base, "ws")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	g, p := knownGuard(), testPlaces()
	l := guardedLayer(t, g)
	reg, _, err := boxedws.Open(t.TempDir(), boxedFilter(l))
	if err != nil {
		t.Fatal(err)
	}
	p.registry = reg.List
	g.use(p)
	// spawn is the session manager's order; between runs after the record.
	spawn := func(between func()) error {
		err := boxedRecorder(reg, noClones)(ws, "")
		between()
		if err != nil {
			return err
		}
		_, _, _, err = l.boxes.Wrap(context.Background(), ws, "s-1", box.BoxKey{}, []string{"claude"}, nil, nil)
		return err
	}
	if err := spawn(g.Pending(tools)); !errors.Is(err, box.ErrUnboxableWorkspace) || !strings.Contains(err.Error(), box.ToolFolderKind) {
		t.Errorf("the spawn = %v, want a refusal that names the %s", err, box.ToolFolderKind)
	}
	if err := spawn(func() {}); errors.Is(err, box.ErrUnboxableWorkspace) {
		t.Errorf("a spawn after the add ended = %v", err)
	}
	defer g.Pending(tools)()
	if _, over := library.OverlapsWritable(tools, g.Env().Writable()); !over {
		t.Error("the next add of the folder does not see the box's workspace")
	}
}

// A program folder is only read by a box, so a read & write share of the box VM
// may hold it (the usual share of a folder in the home).
func TestToolsFolderNotInVMShareEnv(t *testing.T) {
	l, _, _ := darwinLayer(t, false)
	home := l.vm.Config().Home
	tools := filepath.Join(home, "work", "tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	l.setLiveProtected(knownGuard(tools).Dirs)
	if _, bad := l.boxes.UnboxableIgnoringShares(tools); !bad {
		t.Fatal("the layer does not ask the guard; the rest tests nothing")
	}
	vf := bootVMFolders(l, config.Config{}, func() []config.AgentConfig { return nil }, func() []string { return nil }, noSessionInfo, nil)
	svc, ok := vf.(*vmShareSvc)
	if !ok {
		t.Fatalf("bootVMFolders = %T", vf)
	}
	for _, env := range []vmshares.Env{svc.env, {Protected: l.protected}} {
		for _, d := range env.Protected {
			if strings.Contains(d.What, box.ToolFolderKind) {
				t.Errorf("the VM folder rules hold %+v", d)
			}
		}
	}
}

// A clone_of that holds a program folder is only read by its box: the project
// saves and its repository checks pass. A copy made in the folder is refused.
func TestCloneProfileWithToolsFolderInRepoSaves(t *testing.T) {
	home := resolvedTemp(t)
	t.Setenv("HOME", home)
	of := gitRepo(t, filepath.Join(home, "repo"))
	tools := filepath.Join(of, "tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	g := knownGuard(tools)
	st, err := store.Open(filepath.Join(home, "profiles.json"))
	if err != nil {
		t.Fatal(err)
	}
	pm := web.NewProfileManager(nil, nil, config.RuntimeBox, nil, st, func([]config.AgentConfig) {})
	pm.SetCloneCheck(cloneSaveCheck(testHooks(t, noClones), home, nil))
	pm.SetLiveProtected(g.Dirs)
	p := config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, CloneOf: of, DefaultCwd: filepath.Join(home, "copy")}
	if err := pm.Save(p); err != nil {
		t.Errorf("Save of a project whose repository holds a %s = %v", box.ToolFolderKind, err)
	}
	// The hooks of a spawn run the same repository check.
	h := testHooks(t, noClones)
	h.toolDirs = g.Paths
	if err := h.checkOf(of); err != nil {
		t.Errorf("checkOf = %v", err)
	}
	g.Commit(filepath.Join(home, "bin"))
	p.DefaultCwd = filepath.Join(home, "bin", "copy")
	if err := pm.Save(p); err == nil || !strings.Contains(err.Error(), box.ToolFolderKind) {
		t.Errorf("Save with the copy in a %s = %v, want a refusal", box.ToolFolderKind, err)
	}
}

func TestFolderProbe(t *testing.T) {
	d := newFakeDocker(t)
	probe := folderProbe(bundle.ImageProber{Docker: d.bin, Image: "img"})
	if _, err := probe([]string{"jq"}); err == nil {
		t.Error("no error though the image is not there")
	}
	for name, body := range map[string]string{"image": "sha256:abc\n", "probe": "NOMCP\nOK jq\n"} {
		if err := os.WriteFile(filepath.Join(d.dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := probe([]string{"jq", "nope"})
	if err != nil || !got["jq"] || got["nope"] {
		t.Errorf("probe = %v, %v; want jq only", got, err)
	}
}

// main cannot be run here, so the order is read from its text: the guard is
// there before the box layer and asked by it from its first moment, it is filled
// before anything records or starts a boxed session, and everything that asks
// it is wired.
func TestMainWiresToolGuardBeforeAnySession(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	at := func(re string) int {
		t.Helper()
		k := regexp.MustCompile(re).FindAllStringIndex(src, -1)
		if len(k) != 1 {
			t.Fatalf("main.go has %d of %s, want 1", len(k), re)
		}
		return k[0][0]
	}
	// Each line comes after the one above it.
	last, was := -1, ""
	for _, re := range []string{
		`tools := newToolGuard\(\)`,
		`dk := desk\.New\(`,
		`newBoxLayer\(cfg, `,
		`l\.setLiveProtected\(tools\.Dirs\)`,
		`mgr\.SetBoxes\(boxes\)`,
		`mgr\.SetBoxedRecorder\(`,
		`lnch\.SetBoxGate\(boxGate\)`,
		`newLibrary\(dataDir`,
		`tools\.fill\(libStore, dataDir\)`,
		`h\.toolDirs = tools\.Paths`,
		`mgr\.SetClone\(h\)`,
		`tools\.use\(&toolPlaces\{`,
		`wireFolderSpawn\(mgr, libStore, tools\)`,
		`mgr\.Reconcile\(\)`,
		`seedBoxedRegistry\(boxedReg`,
		`recordBoxedProfiles\(boxedReg`,
		`startApps\(appsDeps`,
		`httpSrv\.Serve\(ln\)`,
	} {
		k := at(re)
		if k < last {
			t.Errorf("main.go: %s comes before %s", re, was)
		}
		last, was = k, re
	}
	for _, re := range []string{
		`boxGate := tools\.SpawnGate`,
		`boxGate = bothGates\(boxGate, launcher\.SeccompGate\(`,
		`h\.toolDirsErr = tools\.ListErr`,
		`Protected: protected, LiveProtected: tools\.Dirs}`,
		`wireFolderService\(libSvc, libStore, tools, `,
		`pm\.SetLiveProtected\(tools\.Dirs\)`,
		`pm\.SetLibraryFolders\(libraryFolderPath\(libStore\)\)`,
		`\n\s+LiveProtected: +tools\.Dirs`, // the web server's
	} {
		at(re)
	}
}

// A folder of the Library is checked against the workspace of the spawn that
// asks, before anything recorded it, and against what the record holds.
func TestFolderOverlapSessionWorkspace(t *testing.T) {
	base, err := filepath.EvalSymlinks(shortRoot(t)) // a path a program folder may have
	if err != nil {
		t.Fatal(err)
	}
	tools := filepath.Join(base, "ws", "tools")
	for _, d := range []string{filepath.Join(tools, "lib"), filepath.Join(base, "other")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	g, p := knownGuard(tools), testPlaces()
	if _, err := library.CheckFolder(g.Env(), tools); err == nil {
		t.Error("a check with no places passes")
	}
	g.use(p)
	for own, how := range map[string]string{
		"":                           "",
		filepath.Join(base, "other"): "",
		tools:                        "is ",
		filepath.Join(base, "ws"):    "is inside ",
		filepath.Join(tools, "lib"):  "holds ",
	} {
		if _, over := library.OverlapsWritable(tools, g.Env(own).Writable()); over != (how != "") {
			t.Errorf("OverlapsWritable with the workspace %q = %v", own, over)
		}
		v, err := library.CheckFolder(g.Env(own), tools)
		if err != nil {
			t.Fatal(err)
		}
		if how == "" && v.Code != "" {
			t.Errorf("CheckFolder with the workspace %q = %+v, want a pass", own, v)
		}
		if how != "" && (v.Code != library.FolderWritable || v.Reason != how+"the folder a box works in ("+own+")") {
			t.Errorf("CheckFolder with the workspace %q = %+v, want %q", own, v, how)
		}
	}
	p.recorded = func() ([]string, error) { return []string{filepath.Join(base, "ws")}, nil }
	if v, err := library.CheckFolder(g.Env(), tools); err != nil || v.Code != library.FolderWritable || !strings.Contains(v.Reason, "a private copy") {
		t.Errorf("CheckFolder in a recorded copy = %+v, %v", v, err)
	}
	p.recorded = func() ([]string, error) { return nil, errors.New("damaged") }
	if _, over := library.OverlapsWritable(tools, g.Env().Writable()); !over {
		t.Error("OverlapsWritable passes with an unreadable record of copies")
	}
	if v, err := library.CheckFolder(g.Env(), tools); err == nil {
		t.Errorf("CheckFolder with an unreadable record of copies = %+v, want an error", v)
	}
}

// The page words a refusal by its rule, so the rule has to reach the session's
// note. A result stored before the field has none.
func TestMergeNoteKeepsTheRule(t *testing.T) {
	for _, c := range []struct{ stored, want string }{
		{`{"reason":"guarded","rule":"tools"}`, `"rule":"tools"`},
		{`{"reason":"guarded"}`, ""},
	} {
		var m clone.MergeResult
		if err := json.Unmarshal([]byte(c.stored), &m); err != nil {
			t.Fatal(err)
		}
		out, err := json.Marshal(mergeNoteOf(&m))
		if err != nil {
			t.Fatal(err)
		}
		if got := string(out); c.want != "" && !strings.Contains(got, c.want) || c.want == "" && strings.Contains(got, `"rule"`) {
			t.Errorf("note of %s = %s", c.stored, got)
		}
	}
}

// Turning a pick off saves a project whose default folder lies over a program
// folder, since it changes nothing there. No box gets in by it: a start asks
// every folder of the Library, and every one a live session still has mounted.
func TestTurnOffSaveLetsNoBoxIntoAProgramFolder(t *testing.T) {
	base := resolvedTemp(t)
	ws := filepath.Join(base, "ws")
	keep, gone := filepath.Join(ws, "keep"), filepath.Join(base, "gone")
	for _, d := range []string{keep, gone} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	g, p := knownGuard(gone), testPlaces()
	st, err := store.Open(filepath.Join(base, "profiles.json"))
	if err != nil {
		t.Fatal(err)
	}
	pm := web.NewProfileManager(nil, nil, config.RuntimeBox, nil, st, func([]config.AgentConfig) {})
	pm.SetLiveProtected(g.Dirs)
	project := config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, DefaultCwd: ws,
		Library: []config.LibraryPick{{Kind: config.LibraryKindFolder, Name: "gone"}}}
	if err := pm.Save(project); err != nil {
		t.Fatal(err)
	}
	g.Commit(keep) // added since, over the project's default folder

	if in, err := pm.TurnOffLibrary("folder", "gone"); in != nil || err != nil {
		t.Fatalf("TurnOffLibrary = %v, %v", in, err)
	}

	l := guardedLayer(t, g)
	reg, _, err := boxedws.Open(t.TempDir(), boxedFilter(l))
	if err != nil {
		t.Fatal(err)
	}
	p.registry = reg.List
	g.use(p)
	refused := func(when string) {
		t.Helper()
		saved, _ := pm.Get("p")
		if err := boxedRecorder(reg, noClones)(saved.DefaultCwd, ""); !errors.Is(err, box.ErrUnboxableWorkspace) {
			t.Errorf("%s: the record = %v, want a refusal", when, err)
		}
		_, _, _, err := l.boxes.Wrap(context.Background(), saved.DefaultCwd, "s-1", box.BoxKey{}, []string{"claude"}, nil, nil)
		if !errors.Is(err, box.ErrUnboxableWorkspace) || !strings.Contains(err.Error(), box.ToolFolderKind) {
			t.Errorf("%s: the box start = %v, want a refusal that names the %s", when, err, box.ToolFolderKind)
		}
	}
	refused("in the Library")
	release := g.Mounted([]string{keep})
	defer release()
	g.Drop(keep)
	refused("removed, and still mounted")
}
