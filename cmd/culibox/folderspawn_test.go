package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/session"
)

func folderPick(name string) config.LibraryPick {
	return config.LibraryPick{Kind: config.LibraryKindFolder, Name: name}
}

// folderRig is a Library with folders on a real disk, under a path a program
// folder may have, and a guard whose places are p.
type folderRig struct {
	base  string
	st    *library.Store
	guard *toolGuard
	p     *toolPlaces
	h     folderHooks
}

func newFolderRig(t *testing.T, names ...string) folderRig {
	t.Helper()
	base, err := filepath.EvalSymlinks(shortRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	r := folderRig{base: base, st: openLibrary(t, t.TempDir()), guard: knownGuard(), p: testPlaces()}
	for _, n := range names {
		r.program(t, n, "run-"+n)
		if err := r.st.Add(folderEntry(n, r.dir(n)), "", "test"); err != nil {
			t.Fatal(err)
		}
		r.guard.Commit(r.dir(n))
	}
	r.guard.use(r.p)
	r.h = folderHooks{st: r.st, guard: r.guard}
	return r
}

func (r folderRig) dir(name string) string { return filepath.Join(r.base, name) }

func (r folderRig) program(t *testing.T, folder, name string) {
	t.Helper()
	if err := os.MkdirAll(r.dir(folder), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dir(folder), name), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestToolFoldersOfThePicks(t *testing.T) {
	r := newFolderRig(t, "ops", "aws")
	r.program(t, "ops", "deploy.sh")
	got, drops := r.h.ToolFolders([]config.LibraryPick{folderPick("ops"), folderPick("nope"), folderPick("aws")}, filepath.Join(r.base, "ws"))
	if len(got) != 2 || len(drops) != 1 {
		t.Fatalf("folders %+v, drops %+v", got, drops)
	}
	// By entry name, whatever the order of the ticks: the first wins a name on
	// the path.
	if got[0].Name != "aws" || got[1].Name != "ops" || got[1].Path != r.dir("ops") || !slices.Equal(got[1].Programs, []string{"deploy.sh", "run-ops"}) {
		t.Errorf("folders = %+v", got)
	}
	if runtime.GOOS != "darwin" && got[1].ID == nil { // a Mac's box VM reads it
		t.Error("no identity, so nothing tells the folder from one put in its place")
	}
	want := bundle.Drop{Kind: "folder", Name: "nope", Entry: "nope", Code: bundle.CodeNotInLibrary, Reason: library.ReasonNotInLibrary}
	if drops[0] != want {
		t.Errorf("drop = %+v, want %+v", drops[0], want)
	}

	// What the box image had when the folder was added goes with it, but only
	// when it was asked: without box_asked the list says nothing (a row edited
	// by hand), and a program would be missing from the start note.
	e := folderEntry("facts", r.dir("facts"))
	r.program(t, "facts", "git")
	e.Facts = &library.FolderFacts{BoxHas: []string{"git"}, BoxAsked: true, Checked: time.Now()}
	r.program(t, "unasked", "git")
	un := folderEntry("unasked", r.dir("unasked"))
	un.Facts = &library.FolderFacts{BoxHas: []string{"git"}, Checked: time.Now()}
	if err := r.st.Add(un, "", "test"); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.h.ToolFolders([]config.LibraryPick{folderPick("unasked")}, ""); len(got) != 1 || got[0].BoxHas != nil {
		t.Errorf("the box was not asked: folders = %+v", got)
	}
	if err := r.st.Add(e, "", "test"); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.h.ToolFolders([]config.LibraryPick{folderPick("facts")}, ""); len(got) != 1 || !slices.Equal(got[0].BoxHas, []string{"git"}) {
		t.Errorf("folders = %+v", got)
	}

	// The Library is off: nothing loads, and each pick is named.
	if got, drops := (folderHooks{guard: r.guard}).ToolFolders([]config.LibraryPick{folderPick("ops")}, ""); len(got) != 0 || len(drops) != 1 || drops[0].Code != bundle.CodeNotInLibrary {
		t.Errorf("without a store: %+v, %+v", got, drops)
	}
}

func TestToolFoldersLeftOut(t *testing.T) {
	one := func(r folderRig, ws string) bundle.Drop {
		t.Helper()
		got, drops := r.h.ToolFolders([]config.LibraryPick{folderPick("ops")}, ws)
		if len(got) != 0 || len(drops) != 1 {
			t.Fatalf("folders %+v, drops %+v; want one drop", got, drops)
		}
		return drops[0]
	}
	unsafe := func(why string) string { return "CuliBox cannot use its folder: " + why } // row W30d after the name

	r := newFolderRig(t, "ops")
	if err := os.RemoveAll(r.dir("ops")); err != nil {
		t.Fatal(err)
	}
	if d := one(r, ""); d != bundle.FolderDrop("ops", bundle.CodeFolderGone, "") {
		t.Errorf("deleted: %+v", d)
	}
	if err := os.WriteFile(r.dir("ops"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if d := one(r, ""); d.Code != bundle.CodeFolderUnsafe || d.Reason != unsafe("there is no folder at this path") {
		t.Errorf("a file now: %+v", d)
	}

	r = newFolderRig(t, "ops")
	if d := one(r, r.base); d != bundle.FolderDrop("ops", bundle.CodeFolderWritable, "") {
		t.Errorf("in the spawn's own workspace: %+v", d)
	}
	r.p.shares = func() (box.ShareView, error) { return box.ShareView{}, nil }
	if d := one(r, ""); d != bundle.FolderDrop("ops", bundle.CodeFolderNotShared, "") {
		t.Errorf("not shared: %+v", d)
	}
	r.p.shares = nil
	if err := os.Chmod(r.dir("ops"), 0o777); err != nil {
		t.Fatal(err)
	}
	if d := one(r, ""); d.Code != bundle.CodeFolderUnsafe || d.Reason != unsafe("other users of this computer can change it") {
		t.Errorf("world-writable: %+v", d)
	}

	// The check could not be made: left out like an unsafe one, the cause in the
	// log and not on the page.
	r = newFolderRig(t, "ops")
	r.p.recorded = func() ([]string, error) { return nil, errors.New("S3CRET") }
	var d bundle.Drop
	logs := captureLog(t, func() { d = one(r, "") })
	if d.Code != bundle.CodeFolderUnsafe || d.Reason != unsafe(reasonFolderNotChecked) || !strings.Contains(logs, "S3CRET") {
		t.Errorf("not checked: %+v, log %q", d, logs)
	}
}

// A folder with more entries than are read still gives the names it read.
func TestFolderProgramsPartialKeepsTheNames(t *testing.T) {
	if got := programsOf("/srv/x", func(string) ([]string, error) { return []string{"a", "b"}, library.ErrFolderPartial }); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("partial: %q", got)
	}
	if got := programsOf("/srv/x", func(string) ([]string, error) { return nil, os.ErrPermission }); got != nil {
		t.Errorf("unreadable: %q", got)
	}
}

func TestToolGuardMounted(t *testing.T) {
	g := knownGuard("/srv/a")
	one, two := g.Mounted([]string{"/srv/a", "/srv/b"}), g.Mounted([]string{"/srv/a"})
	wantPaths(t, "Dirs", guardDirs(g), "/srv/a", "/srv/b")
	if d := g.Dirs()[0]; d != box.ToolsDirProtected("/srv/a") {
		t.Errorf("a folder of the Library is worded %+v", d)
	}

	// Removed from the Library: held while a session has it.
	g.Drop("/srv/a")
	wantPaths(t, "Dirs, removed while mounted", guardDirs(g), "/srv/a", "/srv/b")
	wantPaths(t, "Paths, removed while mounted", g.Paths(), "/srv/a", "/srv/b")
	d := g.Dirs()[0]
	if !d.Inside || !d.WriteOnly || strings.Contains(d.What, "in the library") || !strings.Contains(d.Why, "end those sessions") {
		t.Errorf("the refusal of a folder only sessions hold: %+v", d)
	}
	one()
	one() // once only: the other session still holds it
	wantPaths(t, "Dirs, one session ended", guardDirs(g), "/srv/a")
	two()
	if d, p := g.Dirs(), g.Paths(); len(d) != 0 || len(p) != 0 {
		t.Errorf("after the last session: %v, %v", d, p)
	}

	// Still in the Library when the last session ends.
	g.Commit("/srv/a")
	g.Mounted([]string{"/srv/a"})()
	wantPaths(t, "Dirs, in the Library", guardDirs(g), "/srv/a")
}

// The hole this closes: the folder left the Library, a session still runs its
// programs, and another box asks for it as its workspace.
func TestRemovedFolderIsNoWorkspaceWhileMounted(t *testing.T) {
	g := knownGuard()
	l := guardedLayer(t, g)
	tools := filepath.Join(resolvedTemp(t), "tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	wrap := func() error {
		_, _, _, err := l.boxes.Wrap(t.Context(), tools, "s-1", box.BoxKey{}, []string{"true"}, nil, nil)
		return err
	}
	g.Commit(tools)
	release := (folderHooks{guard: g}).Mounted([]string{tools})
	g.Drop(tools)
	if err := wrap(); !errors.Is(err, box.ErrUnboxableWorkspace) || !strings.Contains(err.Error(), "end those sessions first") {
		t.Errorf("a box took a folder a session runs programs from: %v", err)
	}
	release()
	if err := wrap(); errors.Is(err, box.ErrUnboxableWorkspace) {
		t.Errorf("after the last session ended it is still refused: %v", err)
	}
}

// hangFolders stands in for a disk that does not answer, under dir: every look
// at a folder there blocks until back.
func hangFolders(t *testing.T, dir string) (back func()) {
	t.Helper()
	gone := make(chan struct{})
	back = sync.OnceFunc(func() { close(gone) })
	old := box.ToolReads
	box.ToolReads = &box.FolderReads{Answer: 200 * time.Millisecond, Check: 200 * time.Millisecond, Look: func(p string) error {
		if box.Within(p, dir, false) || box.Within(dir, p, false) { // by path: Overlaps looks at the disk itself
			<-gone
		}
		return nil
	}}
	t.Cleanup(func() { back(); box.ToolReads = old })
	return back
}

// A project that picks a folder on a disk that does not answer: the folder is
// left out, the guard refuses the box, a host session starts, and once the
// folder is out of the Library the next box starts though the read is still
// stuck.
func TestHungFolderIsLeftOutAndRefusesBoxes(t *testing.T) {
	r := newFolderRig(t, "a", "net")
	l := guardedLayer(t, r.guard)
	ws := filepath.Join(r.base, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	start := func() error {
		if err := r.guard.SpawnGate(); err != nil {
			return err
		}
		_, _, _, err := l.boxes.Wrap(t.Context(), ws, "s-1", box.BoxKey{}, []string{"true"}, nil, nil)
		return err
	}
	back := hangFolders(t, r.dir("net"))

	begin := time.Now()
	folders, drops := r.h.ToolFolders([]config.LibraryPick{folderPick("net"), folderPick("a")}, ws)
	if len(folders) != 1 || folders[0].Name != "a" || len(folders[0].Programs) != 1 {
		t.Errorf("folders = %+v, want a with its program", folders)
	}
	want := bundle.FolderDrop("net", bundle.CodeFolderUnsafe, box.ErrFolderNoAnswer.Error())
	if len(drops) != 1 || !reflect.DeepEqual(drops[0], want) {
		t.Errorf("drops = %+v, want %+v", drops, want)
	}
	if err := start(); !errors.Is(err, box.ErrUnboxableWorkspace) || !strings.Contains(err.Error(), r.dir("net")) || !strings.Contains(err.Error(), box.ErrFolderNoAnswer.Error()) {
		t.Errorf("a box = %v, want a refusal that names the folder", err)
	}
	if d := time.Since(begin); d > 5*time.Second {
		t.Errorf("it took %v", d)
	}

	// Still mounted by a live session: the step is to end it.
	release := r.h.Mounted([]string{r.dir("net")})
	r.guard.Drop(r.dir("net"))
	if err := start(); !errors.Is(err, box.ErrUnboxableWorkspace) || !strings.Contains(err.Error(), "try again first, and if it still does not answer, "+mountedUnreadStep) || strings.Contains(err.Error(), "from the Library") {
		t.Errorf("a box while a session has the folder = %v, want the step for that", err)
	}
	release()
	if err := start(); errors.Is(err, box.ErrUnboxableWorkspace) {
		t.Errorf("a box after the folder was removed = %v", err)
	}
	r.guard.Commit(r.dir("net"))
	back()
	if err := start(); errors.Is(err, box.ErrUnboxableWorkspace) && !strings.Contains(err.Error(), box.ErrFolderNoAnswer.Error()) {
		t.Errorf("a box on a disk that is back = %v", err)
	}
}

// The check and the listing of a folder have a time limit of their own.
func TestHungFolderCheckIsLeftOut(t *testing.T) {
	r := newFolderRig(t, "a")
	hangFolders(t, "/nowhere")
	stuck := make(chan struct{})
	defer close(stuck)
	oldCheck, oldList := checkFolder, folderPrograms
	t.Cleanup(func() { checkFolder, folderPrograms = oldCheck, oldList })
	picks := []config.LibraryPick{folderPick("a")}

	folderPrograms = func(string) ([]string, error) { <-stuck; return []string{"late"}, nil }
	if folders, _ := r.h.ToolFolders(picks, ""); len(folders) != 1 || len(folders[0].Programs) != 0 {
		t.Errorf("folders = %+v, want one with no names", folders)
	}

	box.ToolReads = &box.FolderReads{Answer: time.Second, Check: 200 * time.Millisecond}
	checkFolder = func(library.FolderEnv, string) (library.FolderVerdict, error) {
		<-stuck
		return library.FolderVerdict{}, nil
	}
	folders, drops := r.h.ToolFolders(picks, "")
	if len(folders) != 0 || len(drops) != 1 || !strings.Contains(drops[0].Reason, box.ErrFolderNoAnswer.Error()) {
		t.Errorf("folders = %+v, drops = %+v; want the folder left out", folders, drops)
	}
	if reason, bad := guardedLayer(t, r.guard).boxes.Unboxable(resolvedTemp(t)); bad {
		t.Errorf("a stuck check refuses another box: %s", reason)
	}
}

// A start that waited behind others for the check of a folder says that.
func TestFolderCheckBehindOthers(t *testing.T) {
	r := newFolderRig(t, "a")
	hangFolders(t, "/nowhere")
	box.ToolReads.Check = 5 * time.Second
	begun, release := make(chan struct{}), make(chan struct{})
	oldCheck := checkFolder
	var wg sync.WaitGroup
	t.Cleanup(func() { close(release); wg.Wait(); checkFolder = oldCheck })
	checkFolder = func(library.FolderEnv, string) (library.FolderVerdict, error) {
		begun <- struct{}{}
		<-release
		return library.FolderVerdict{}, nil
	}
	picks := []config.LibraryPick{folderPick("a")}
	for range 4 {
		wg.Go(func() { r.h.ToolFolders(picks, "") })
	}
	for range 4 {
		<-begun
	}
	box.ToolReads.Check = 200 * time.Millisecond // of the next start only
	if _, drops := r.h.ToolFolders(picks, ""); len(drops) != 1 || !strings.Contains(drops[0].Reason, "other starts are still reading that folder; try again") {
		t.Errorf("drops = %+v, want the reason", drops)
	}
}

// A folder is compared with every place a box writes. One of those on a disk that
// does not answer is what the left-out line names, and the folder itself stays
// free for boxes of other projects.
func TestHungPlaceIsNamed(t *testing.T) {
	r := newFolderRig(t, "a")
	hung := r.dir("net")
	r.p.registry = func() []string { return []string{hung} }
	hangFolders(t, hung)
	box.ToolReads.Check = 5 * time.Second
	folders, drops := r.h.ToolFolders([]config.LibraryPick{folderPick("a")}, "")
	if len(folders) != 0 || len(drops) != 1 || !strings.Contains(drops[0].Reason, "("+hung+")") || strings.Contains(drops[0].Reason, box.ErrFolderNoAnswer.Error()) {
		t.Errorf("folders = %+v, drops = %+v; want the place named", folders, drops)
	}
	if reason, bad := guardedLayer(t, r.guard).boxes.Unboxable(resolvedTemp(t)); bad {
		t.Errorf("another box is refused: %s", reason)
	}
}

// The folders are resolved beside the Library's own preview, which answers
// nothing for a program that takes no Library content.
func TestLibraryPreviewFuncToolFolders(t *testing.T) {
	r := newFolderRig(t, "ops", "aws", "docs")
	if err := os.RemoveAll(r.dir("aws")); err != nil {
		t.Fatal(err)
	}
	var src session.LibraryPreviewer
	p := config.AgentConfig{Name: "p", ContextPaths: []string{r.dir("docs")},
		Library: []config.LibraryPick{{Kind: "skill", Name: "pre-flight"}, folderPick("ops"), folderPick("aws"), folderPick("docs")}}
	for _, bin := range []string{"claude", "bash"} {
		p.Bin = bin
		h := &fakeLibHooks{set: library.SessionSet{Skills: []library.SkillCopy{{Name: "pre-flight"}}, Drops: []bundle.Drop{{Kind: "skill", Name: "x", Code: bundle.CodeImage}}}}
		pv, err := libraryPreviewFunc(func(config.AgentConfig) config.Bindings { return config.Bindings{} }, h, src, r.h, nil, false)("p", account.Resolved{IsDefault: true}, p)
		if err != nil {
			t.Fatal(err)
		}
		if len(pv.Folders) != 1 || pv.Folders[0].Name != "ops" || !slices.Equal(pv.Folders[0].Programs, []string{"run-ops"}) {
			t.Errorf("%s: folders = %+v", bin, pv.Folders)
		}
		want := []bundle.Drop{bundle.FolderDrop("aws", bundle.CodeFolderGone, ""), bundle.FolderDrop("docs", bundle.CodeFolderOverlap, "")}
		if n := len(pv.LeftOut); n < 2 || !reflect.DeepEqual(pv.LeftOut[n-2:], want) || (bin == "claude") != (n == 3) {
			t.Errorf("%s: left out = %+v", bin, pv.LeftOut)
		}
	}
}

// aliveBackend is a machine where the agent of session p-1 outlived CuliBox and
// cannot be attached again.
type aliveBackend struct{}

func (aliveBackend) Create(string, string, []string, []string) error { return os.ErrPermission }
func (aliveBackend) Attach(string, uint16, uint16) (*exec.Cmd, *os.File, io.Reader, error) {
	return nil, nil, nil, os.ErrPermission
}
func (aliveBackend) Alive(string) bool       { return true }
func (aliveBackend) InnerAlive(string) bool  { return true }
func (aliveBackend) InnerGone(string) bool   { return false }
func (aliveBackend) Kill(string) error       { return nil }
func (aliveBackend) List() ([]string, error) { return []string{"p-1"}, nil }

// main cannot be run here: its text says that the preview asks the same folders
// as a spawn, and wireFolderSpawn sets the hook with the Library off too, since
// sessions from before the restart can still have folders mounted.
func TestMainWiresToolFolders(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`libraryPreviewFunc\(pm\.DraftBindings, libHooks, libPreviewSrc, newPreviewFolders\(folderHooks\{libStore, tools\}\), `).Match(b) {
		t.Error("main.go: the preview does not ask the guard's folders")
	}
	g := knownGuard()
	side := filepath.Join(t.TempDir(), "sessions.json")
	if err := os.WriteFile(side, []byte(`{"p-1":{"agent":"p","runtime":"box","box":"b","tool_folders":["/srv/ops"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(nil, aliveBackend{}, 1<<10, time.Minute)
	if err := mgr.SetSidecarPath(side); err != nil {
		t.Fatal(err)
	}
	wireFolderSpawn(mgr, nil, g)
	if err := mgr.Reconcile(); err != nil {
		t.Fatal(err)
	}
	wantPaths(t, "Dirs after a restart with the Library off", guardDirs(g), "/srv/ops")
}
