package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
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
	g.pm.home = filepath.Join(g.base, "home")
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

// pagePut is the page's save of a project: what it read, changed by edit.
func (g *turnOffRig) pagePut(t *testing.T, name string, edit func(doc map[string]any)) (code int, field, msg string) {
	t.Helper()
	r := do(g.s.handleProfile, storeReq("GET", "/api/profiles/"+name, "", "http://"+host, credCookie))
	var doc map[string]any
	if err := json.Unmarshal(r.Body.Bytes(), &doc); err != nil {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	edit(doc)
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
	cwd, moved := g.dir(t, "proj"), g.dir(t, "moved")
	g.boxed(t, "p", cwd, folderPick("tools"))
	g.boxed(t, "q", cwd, folderPick("tools"))
	looks := hungFolder(t, tools)

	// With another change to what the checks read, they run as before, and the
	// folder is still asked.
	for what, c := range map[string]struct {
		field string
		edit  func(doc map[string]any)
	}{
		"the default folder moves": {"default_cwd", func(d map[string]any) { d["library"], d["default_cwd"] = docPicks(), moved }},
		"another pick is added":    {"default_cwd", func(d map[string]any) { d["library"] = docPicks("other") }},
		"a pick is only added":     {"default_cwd", func(d map[string]any) { d["library"] = docPicks("tools", "other") }},
		"nothing is turned off":    {"default_cwd", func(d map[string]any) { d["replyable"] = true }},
	} {
		code, field, msg := g.pagePut(t, "q", c.edit)
		if code != 400 || field != c.field || !strings.Contains(msg, "does not answer") {
			t.Errorf("%s: %d %q %q, want the refusal of a folder that does not answer on %s", what, code, field, msg, c.field)
		}
	}
	if got := g.picks("q"); !slices.Equal(got, []string{"tools"}) {
		t.Errorf("a refused save changed the picks: %v", got)
	}

	before := looks.Load()
	if code, field, msg := g.pagePut(t, "p", func(d map[string]any) { d["library"] = docPicks() }); code != 200 {
		t.Fatalf("unticking the hung folder = %d %q %q", code, field, msg)
	}
	if got := g.picks("p"); len(got) != 0 {
		t.Errorf("picks = %v, want none", got)
	}
	if looks.Load() != before {
		t.Error("the save looked at the folder that does not answer")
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
	const tools, other = "/srv/ops/tools", "/srv/ops/other"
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
	p.ContextPaths = []string{tools, "/srv/docs"}
	wantFieldError(t, "a readable folder added", g.pm.Save(p), "library[0]", wordsFolderReadable)

	// Another entry is removed; the overlapping pick stays.
	if in, err := g.pm.TurnOffLibrary("folder", "other"); in != nil || err != nil {
		t.Fatalf("TurnOffLibrary = %v, %v", in, err)
	}
	if got, want := fmt.Sprint(g.picks("p")), "[tools grafana]"; got != want {
		t.Errorf("picks = %s, want %s", got, want)
	}
}
