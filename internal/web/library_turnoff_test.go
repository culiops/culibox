package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
)

// A save that only turns picks off leaves a project no worse, and it is the way
// out when a program folder stops answering: removing it from the Library and
// unticking it must not ask that very folder.

// turnOffRig is a library rig wired as main.go wires the project save: the
// Library's folders are what a pick names and what no default_cwd may overlap.
type turnOffRig struct {
	*libRig
	base string
}

func newTurnOffRig(t *testing.T) *turnOffRig {
	t.Helper()
	// Under /tmp: the Library takes no folder under a box's home, where TMPDIR
	// can be.
	base, err := os.MkdirTemp("/tmp", "cbturnoff")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	if base, err = filepath.EvalSymlinks(base); err != nil {
		t.Fatal(err)
	}
	g := &turnOffRig{libRig: newLibRig(t), base: base}
	g.withStore(t)
	g.pm.home = g.dir(t, "home")
	// The disk checks of main.go's cloneSaveCheck and contextSaveCheck; their
	// box-owned halves are cmd/culibox's own.
	g.pm.SetCloneCheck(func(c config.Clone) error { return clone.CheckProfile(c, g.pm.home, nil) })
	g.pm.SetContextCheck(func(p string) error {
		_, err := box.CheckContextPathID(p, g.pm.home, nil, nil)
		return err
	})
	g.pm.SetLibraryKnown(func(string, string) bool { return true })
	g.pm.SetLibraryFolders(func(name string) (string, bool) {
		e, ok := g.lib.st.Get(library.KindFolder, name)
		return e.Source.Path, ok
	})
	g.pm.SetLiveProtected(func() []box.ProtectedDir {
		var out []box.ProtectedDir
		for _, e := range g.lib.st.List() {
			if e.Kind == library.KindFolder {
				out = append(out, box.ToolsDirProtected(e.Source.Path))
			}
		}
		return out
	})
	return g
}

func (g *turnOffRig) folder(t *testing.T, name, path string) {
	t.Helper()
	e := library.Entry{Name: name, Kind: library.KindFolder, Origin: library.OriginAdded,
		Source: library.Source{Type: library.SourceFolder, Path: path}}
	if err := g.lib.st.Add(e, "", "web"); err != nil {
		t.Fatal(err)
	}
}

// dir is a folder under the rig's base, made on disk.
func (g *turnOffRig) dir(t *testing.T, rel string) string {
	t.Helper()
	p := filepath.Join(g.base, rel)
	mustMkdirAll(t, p)
	return p
}

// repo is a git repo a private copy can be made from.
func (g *turnOffRig) repo(t *testing.T, rel string) string {
	t.Helper()
	p := g.dir(t, rel)
	if out, err := exec.Command("git", "-C", p, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	return p
}

func (g *turnOffRig) boxed(t *testing.T, name, cwd string, picks ...config.LibraryPick) {
	t.Helper()
	if err := g.pm.Save(config.AgentConfig{Name: name, Bin: "claude", Runtime: config.RuntimeBox, DefaultCwd: cwd, Library: picks}); err != nil {
		t.Fatal(err)
	}
}

func (g *turnOffRig) picks(name string) []string {
	p, _ := g.pm.Get(name)
	var out []string
	for _, k := range p.Library {
		out = append(out, k.Name)
	}
	return out
}

// pagePut is the page's save of a project: what it read, changed by edit, with
// the tier the page shows written again (profilepage.js pfvSaveBlock). The
// page's own picks are in pfvSortPicks' order.
func (g *turnOffRig) pagePut(t *testing.T, name string, edit func(doc map[string]any)) (code int, field, msg string) {
	t.Helper()
	r := do(g.s.handleProfile, storeReq("GET", "/api/profiles/"+name, "", "http://"+host, credCookie))
	var doc map[string]any
	if err := json.Unmarshal(r.Body.Bytes(), &doc); err != nil {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	edit(doc)
	doc["runtime"] = "box"
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	w := do(g.s.handleProfile, storeReq("PUT", "/api/profiles/"+name, string(body), "http://"+host, credCookie))
	var e struct{ Error, Field string }
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	return w.Code, e.Field, e.Error
}

func docPicks(names ...string) []map[string]any {
	out := []map[string]any{}
	for _, n := range names {
		out = append(out, map[string]any{"kind": "folder", "name": n})
	}
	return out
}

// hungFolder makes every look at dir block, as a disk that does not answer
// does, and counts them (internal/box/folderreads.go).
func hungFolder(t *testing.T, dir string) *atomic.Int32 {
	t.Helper()
	reads, gone := box.ToolReads, make(chan struct{})
	looks := &atomic.Int32{}
	box.ToolReads = &box.FolderReads{Answer: 200 * time.Millisecond, Check: 200 * time.Millisecond, Look: func(p string) error {
		if p == dir {
			looks.Add(1)
			<-gone
		}
		_, err := box.WalkPath(p)
		return err
	}}
	t.Cleanup(func() {
		close(gone)
		time.Sleep(200 * time.Millisecond) // the reads left behind end
		box.ToolReads = reads
	})
	return looks
}

// The hung folder is the one removed, or another one: every project's default
// folder would be checked against it.
func TestRemovingAProgramFolderGetsPastAHungOne(t *testing.T) {
	for _, hung := range []string{"tools", "other"} {
		t.Run("hung "+hung, func(t *testing.T) {
			g := newTurnOffRig(t)
			dirs := map[string]string{"tools": g.dir(t, "net/tools"), "other": g.dir(t, "net/other")}
			g.folder(t, "tools", dirs["tools"])
			g.folder(t, "other", dirs["other"])
			g.boxed(t, "a", g.dir(t, "proj-a"), folderPick("tools"))
			g.boxed(t, "b", g.dir(t, "proj-b"), folderPick("tools"), folderPick("other"))
			looks := hungFolder(t, dirs[hung])

			w := g.call("DELETE", "/api/library/entries/folder/tools", "")
			if w.Code != 204 {
				t.Fatalf("DELETE = %d %s", w.Code, w.Body)
			}
			if _, ok := g.lib.st.Get(library.KindFolder, "tools"); ok {
				t.Error("the entry is still in the Library")
			}
			if a, b := g.picks("a"), g.picks("b"); len(a) != 0 || !slices.Equal(b, []string{"other"}) {
				t.Errorf("picks = %v and %v, want none and other", a, b)
			}
			if n := looks.Load(); n != 0 {
				t.Errorf("the removal looked %d times at the folder that does not answer", n)
			}
		})
	}
}

func TestUntickingAHungFolderOnThePage(t *testing.T) {
	g := newTurnOffRig(t)
	tools, other := g.dir(t, "net/tools"), g.dir(t, "net/other")
	g.folder(t, "tools", tools)
	g.folder(t, "other", other)
	cwd, moved, repo := g.dir(t, "proj"), g.dir(t, "moved"), g.repo(t, "repo")
	grafana := config.LibraryPick{Kind: "mcp", Name: "grafana"}
	// p holds what a page's save carries back: every field must come home as it
	// was read.
	full := config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, DefaultCwd: cwd,
		Env: map[string]string{"A": "1"}, ContextPaths: []string{g.dir(t, "docs")}, EgressAllow: []string{"example.com"},
		Replyable: true, Library: []config.LibraryPick{folderPick("tools"), grafana}}
	if err := g.pm.Save(full); err != nil {
		t.Fatal(err)
	}
	g.boxed(t, "q", cwd, folderPick("other"), folderPick("tools"), grafana)
	looks := hungFolder(t, tools)
	mcp := map[string]any{"kind": "mcp", "name": "grafana"}

	// With anything else in the save, the checks run as before, and the folder is
	// still asked.
	for what, edit := range map[string]func(doc map[string]any){
		"the default folder moves":      func(d map[string]any) { d["library"], d["default_cwd"] = docPicks(), moved },
		"a private copy is switched on": func(d map[string]any) { d["library"], d["clone_of"] = docPicks(), repo },
		"another field changes":         func(d map[string]any) { d["library"], d["replyable"] = docPicks(), true },
		"the picks left change places":  func(d map[string]any) { d["library"] = append([]map[string]any{mcp}, docPicks("tools")...) },
		"another pick takes its place":  func(d map[string]any) { d["library"] = docPicks("other", "more", "most") },
		"a pick is only added":          func(d map[string]any) { d["library"] = docPicks("other", "tools", "more", "most") },
		"nothing is turned off":         func(d map[string]any) { d["replyable"] = true },
	} {
		code, field, msg := g.pagePut(t, "q", edit)
		if code != 400 || field != "default_cwd" || !strings.Contains(msg, "does not answer") {
			t.Errorf("%s: %d %q %q, want the refusal of a folder that does not answer on default_cwd", what, code, field, msg)
		}
	}
	if got := g.picks("q"); !slices.Equal(got, []string{"other", "tools", "grafana"}) {
		t.Errorf("a refused save changed the picks: %v", got)
	}

	before := looks.Load()
	if code, field, msg := g.pagePut(t, "p", func(d map[string]any) { d["library"] = []map[string]any{mcp} }); code != 200 {
		t.Fatalf("unticking the hung folder = %d %q %q", code, field, msg)
	}
	if got := g.picks("p"); !slices.Equal(got, []string{"grafana"}) {
		t.Errorf("picks = %v, want grafana", got)
	}
	if looks.Load() != before {
		t.Error("the save looked at the folder that does not answer")
	}
}

// A private copy has a check of its own in every save; it does not read the
// program folders.
func TestRemovingAProgramFolderFromAPrivateCopyProject(t *testing.T) {
	g := newTurnOffRig(t)
	tools := g.dir(t, "net/tools")
	g.folder(t, "tools", tools)
	p := config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, DefaultCwd: filepath.Join(g.base, "copy"),
		CloneOf: g.repo(t, "repo"), Library: []config.LibraryPick{folderPick("tools")}}
	if err := g.pm.Save(p); err != nil {
		t.Fatal(err)
	}
	looks := hungFolder(t, tools)

	if w := g.call("DELETE", "/api/library/entries/folder/tools", ""); w.Code != 204 {
		t.Fatalf("DELETE = %d %s", w.Code, w.Body)
	}
	if got := g.picks("p"); len(got) != 0 {
		t.Errorf("picks = %v, want none", got)
	}
	if n := looks.Load(); n != 0 {
		t.Errorf("the removal looked %d times at the folder that does not answer", n)
	}
}

// The checks are skipped for what was read before them, so the write must be
// over that: a project that was something else meanwhile, and is back, would
// take a pick no check saw.
func TestASkippedCheckIsNotWrittenOverAnotherProject(t *testing.T) {
	g := newTurnOffRig(t)
	cwd := g.dir(t, "proj")
	g.folder(t, "tools", g.dir(t, "net/tools"))
	read := config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, DefaultCwd: cwd,
		ContextPaths: []string{g.dir(t, "docs")}, Library: []config.LibraryPick{folderPick("tools"), {Kind: "mcp", Name: "grafana"}}}
	if err := g.pm.Save(read); err != nil {
		t.Fatal(err)
	}
	// From here the folder over's programs are inside the project's workspace.
	g.folder(t, "over", g.dir(t, "proj/over"))
	stored, ok := g.pm.Get("p")
	if !ok {
		t.Fatal("no project")
	}
	meanwhile := read
	meanwhile.Library = []config.LibraryPick{folderPick("over"), folderPick("tools"), {Kind: "mcp", Name: "grafana"}}
	if err := g.pm.store.Save(meanwhile); err != nil {
		t.Fatal(err)
	}
	// The context check runs after what was read for the skip and before the
	// write: the project goes back to what the page read.
	g.pm.SetContextCheck(func(string) error { return g.pm.store.Save(read) })

	saved := read
	saved.Library = []config.LibraryPick{folderPick("over")}
	if _, err := g.pm.UpdateWith(saved, profileRev(stored), SaveOpts{}); !errors.Is(err, ErrProfileChanged) {
		t.Errorf("save = %v, want ErrProfileChanged", err)
	}
	if got := g.picks("p"); !slices.Equal(got, []string{"tools", "grafana"}) {
		t.Errorf("picks = %v, want them as read", got)
	}
}

func TestTurnsPicksOffOnly(t *testing.T) {
	mcp := func(tokens ...string) config.LibraryPick {
		return config.LibraryPick{Kind: "mcp", Name: "grafana", Tokens: tokens}
	}
	a, b := folderPick("a"), folderPick("b")
	was := config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, DefaultCwd: "/srv/p",
		Library: []config.LibraryPick{a, b, mcp("one", "two")}}
	for _, c := range []struct {
		name string
		edit func(p *config.AgentConfig)
		want bool
	}{
		{"one off", func(p *config.AgentConfig) { p.Library = []config.LibraryPick{a, mcp("one", "two")} }, true},
		{"all off", func(p *config.AgentConfig) { p.Library = nil }, true},
		{"none off", func(*config.AgentConfig) {}, false},
		{"one added", func(p *config.AgentConfig) { p.Library = []config.LibraryPick{a, folderPick("c")} }, false},
		{"one twice", func(p *config.AgentConfig) { p.Library = []config.LibraryPick{a, a} }, false},
		{"places changed", func(p *config.AgentConfig) { p.Library = []config.LibraryPick{b, a} }, false},
		{"a token gone", func(p *config.AgentConfig) { p.Library = []config.LibraryPick{a, mcp("one")} }, false},
		{"tokens change places", func(p *config.AgentConfig) { p.Library = []config.LibraryPick{a, mcp("two", "one")} }, false},
		{"private copy on", func(p *config.AgentConfig) { p.Library, p.CloneOf = nil, "/srv/repo" }, false},
		{"host tier", func(p *config.AgentConfig) { p.Library, p.Runtime = nil, config.RuntimeHost }, false},
		{"websites", func(p *config.AgentConfig) { p.Library, p.EgressAllow = nil, []string{"example.com"} }, false},
	} {
		p := was
		c.edit(&p)
		if got := turnsPicksOffOnly(was, p); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// Ticking a folder that does not answer is refused in time: the comparison of
// the pick with the workspace has a limit too.
func TestTickingAHungFolderIsAnswered(t *testing.T) {
	g := newTurnOffRig(t)
	cwd := g.dir(t, "work")
	tools := g.dir(t, "work/tools")
	g.boxed(t, "p", cwd)
	g.folder(t, "tools", tools)
	looks := hungFolder(t, tools)

	err := g.pm.Save(config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, DefaultCwd: cwd,
		Library: []config.LibraryPick{folderPick("tools")}})
	// W8 would mean the comparison read the folder's disk, with no limit. The
	// default_cwd check still refuses: the two paths alone say they overlap.
	var fe *config.FieldError
	if !errors.As(err, &fe) || fe.Path != "default_cwd" || looks.Load() == 0 {
		t.Errorf("ticking a folder that does not answer = %v after %d looks, want the refusal of the working dir", err, looks.Load())
	}
}

// A project stored with a pick over a folder it can read (the folder entry was
// not known when it was saved) must not block what takes picks off it.
func TestTurningOffGetsPastAStoredOverlap(t *testing.T) {
	g := newTurnOffRig(t)
	tools, other := g.dir(t, "ops/tools"), g.dir(t, "ops/other")
	grafana := config.LibraryPick{Kind: "mcp", Name: "grafana"}
	p := config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, ContextPaths: []string{tools},
		Library: []config.LibraryPick{folderPick("tools"), folderPick("other"), grafana}}
	if err := g.pm.Save(p); err != nil {
		t.Fatal(err)
	}
	g.folder(t, "tools", tools)
	g.folder(t, "other", other)

	// The overlap is still refused where the save could make it worse.
	p.Library = p.Library[:2]
	p.ContextPaths = []string{tools, g.dir(t, "docs")}
	wantFieldError(t, "a readable folder added", g.pm.Save(p), "library[0]", wordsFolderReadable)

	// Another entry is removed; the overlapping pick stays.
	if in, err := g.pm.TurnOffLibrary("folder", "other"); in != nil || err != nil {
		t.Fatalf("TurnOffLibrary = %v, %v", in, err)
	}
	if got, want := fmt.Sprint(g.picks("p")), "[tools grafana]"; got != want {
		t.Errorf("picks = %s, want %s", got, want)
	}
}
