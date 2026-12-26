package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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

// Two ways of writing what means the same count as one, and every real change of
// a field written two ways still runs the checks. In each row a pick is taken off
// too.
func TestTurnsPicksOffOnly(t *testing.T) {
	a, b := folderPick("a"), folderPick("b")
	mcp := func(tokens ...string) config.LibraryPick {
		return config.LibraryPick{Kind: "mcp", Name: "grafana", Tokens: tokens}
	}
	base := config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, DefaultCwd: "/srv/p",
		Library: []config.LibraryPick{a, b, mcp("one", "two")}}
	gh := func(perms map[string]string) *config.GitHubBinding {
		return &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "acme", App: "cb", Repos: []string{"r"}}}, Permissions: perms}
	}
	off := func(p *config.AgentConfig) { p.Library = []config.LibraryPick{a, mcp("one", "two")} }
	type edit = func(p *config.AgentConfig)
	opts := func(o map[string]any) edit { return func(p *config.AgentConfig) { p.Options = o } }
	baseIs := func(v string) edit { return func(p *config.AgentConfig) { p.Base = v } }
	tokens := func(v ...string) edit { return func(p *config.AgentConfig) { p.Tokens = v } }
	conns := func(v ...string) edit { return func(p *config.AgentConfig) { p.AWSConnections = v } }
	perms := func(v map[string]string) edit { return func(p *config.AgentConfig) { p.GitHub = gh(v) } }
	env := func(v string) edit { return func(p *config.AgentConfig) { p.Env = map[string]string{"A": v} } }
	const rm, mode = config.CriticalRmKey, config.PermissionModeKey
	for _, c := range []struct {
		name        string
		stored, now edit // the two forms; nil leaves the field out
		want        bool
	}{
		{"one off", nil, nil, true},
		// Written two ways.
		{"an option off and not set", nil, opts(map[string]any{rm: false}), true},
		{"an option not set and off", opts(map[string]any{rm: false}), nil, true},
		{"base inherit and not set", nil, baseIs(config.BaseInherit), true},
		{"tokens in another order", tokens("x", "y"), tokens("y", "x"), true},
		{"connections in another order", conns("x", "y"), conns("y", "x"), true},
		{"the default permissions and none", perms(nil), perms(config.DefaultGitHubPermissions()), true},
		{"a left pick's tokens in another order", nil, func(p *config.AgentConfig) { p.Library = []config.LibraryPick{a, mcp("two", "one")} }, true},
		{"a left pick's empty token list", nil, func(p *config.AgentConfig) {
			p.Library = []config.LibraryPick{{Kind: a.Kind, Name: a.Name, Tokens: []string{}}, mcp("one", "two")}
		}, true},
		// Real changes of those fields.
		{"an option on", nil, opts(map[string]any{rm: true}), false},
		{"an option off again", opts(map[string]any{rm: true}), opts(map[string]any{rm: false}), false},
		{"an enum picked", nil, opts(map[string]any{mode: "plan"}), false},
		{"an enum gone", opts(map[string]any{mode: "plan"}), opts(map[string]any{rm: false}), false},
		{"base clean", nil, baseIs(config.BaseClean), false},
		{"base login to inherit", baseIs(config.BaseLogin), baseIs(config.BaseInherit), false},
		{"a token added", nil, tokens("x"), false},
		{"a token swapped", tokens("x"), tokens("y"), false},
		{"a connection gone", conns("x", "y"), conns("x"), false},
		{"a connection swapped", conns("x"), conns("y"), false},
		{"a permission changed", perms(nil), perms(map[string]string{"contents": "write"}), false},
		{"permissions narrowed", perms(config.DefaultGitHubPermissions()), perms(map[string]string{"contents": "read"}), false},
		{"a binding added", nil, perms(nil), false},
		{"a binding's websites", perms(nil), func(p *config.AgentConfig) { p.GitHub = gh(nil); p.GitHub.EgressAllow = []string{"example.com"} }, false},
		{"a left pick's token gone", nil, func(p *config.AgentConfig) { p.Library = []config.LibraryPick{a, mcp("one")} }, false},
		// Never written two ways.
		{"spaces around an env value", env("v"), env(" v "), false},
		{"a working folder spelled another way", nil, func(p *config.AgentConfig) { p.DefaultCwd = "/srv/p/" }, false},
		{"readable folders in another order", func(p *config.AgentConfig) { p.ContextPaths = []string{"/a", "/b"} },
			func(p *config.AgentConfig) { p.ContextPaths = []string{"/b", "/a"} }, false},
		{"websites in another order", func(p *config.AgentConfig) { p.EgressAllow = []string{"a.com", "b.com"} },
			func(p *config.AgentConfig) { p.EgressAllow = []string{"b.com", "a.com"} }, false},
		{"secrets in another order", func(p *config.AgentConfig) { p.Secrets = []string{"A", "B"} },
			func(p *config.AgentConfig) { p.Secrets = []string{"B", "A"} }, false},
		{"private copy on", nil, func(p *config.AgentConfig) { p.CloneOf = "/srv/repo" }, false},
		{"host tier", nil, func(p *config.AgentConfig) { p.Runtime = config.RuntimeHost }, false},
	} {
		was, p := base, base
		off(&p)
		if c.stored != nil {
			c.stored(&was)
			c.stored(&p)
		}
		// p starts from the stored form; a row with a now replaces its field, and a
		// row with only a stored leaves it out again.
		switch {
		case c.now != nil:
			c.now(&p)
		case c.stored != nil:
			p.Options = nil
		}
		if got := turnsPicksOffOnly(was, p); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// The picks themselves: these are not a pick taken off.
	for name, picks := range map[string][]config.LibraryPick{
		"none off":       base.Library,
		"one added":      {a, folderPick("c")},
		"one twice":      {a, a},
		"places changed": {b, a},
	} {
		p := base
		p.Library = picks
		if turnsPicksOffOnly(base, p) {
			t.Errorf("%s: taken for a pick turned off", name)
		}
	}
	p := base
	p.Library = nil
	if !turnsPicksOffOnly(base, p) {
		t.Error("all off: not taken for picks turned off")
	}
}

// A field a pick gets later is part of the pick: a change of it is a change.
func TestEveryFieldOfALeftPickIsCompared(t *testing.T) {
	left := config.LibraryPick{Kind: "mcp", Name: "grafana"}
	was := config.AgentConfig{Name: "p", Bin: "claude", Library: []config.LibraryPick{folderPick("a"), left}}
	for i := range reflect.TypeOf(left).NumField() {
		changed := left
		f := reflect.ValueOf(&changed).Elem().Field(i)
		switch f.Interface().(type) {
		case string:
			f.SetString("other")
		case []string:
			f.Set(reflect.ValueOf([]string{"other"}))
		case bool:
			f.SetBool(true)
		default:
			t.Fatalf("no change is known for the pick's field %s", reflect.TypeOf(left).Field(i).Name)
		}
		p := was
		p.Library = []config.LibraryPick{changed}
		if turnsPicksOffOnly(was, p) {
			t.Errorf("a change of %s is taken for no change", reflect.TypeOf(left).Field(i).Name)
		}
	}
}

// What the phone posts for an untick (testdata/phone-untick.json, held to the
// real form by phone-untick-skip.test.js), given to the real server while the
// unticked folder does not answer. The stored project is held to what GET
// answers, and the options to the built-in ones, so neither side drifts alone.
func TestThePhonesUntickGetsPastAHungFolder(t *testing.T) {
	raw, err := os.ReadFile("testdata/phone-untick.json")
	if err != nil {
		t.Fatal(err)
	}
	g := newTurnOffRig(t)
	cwd, tools := g.dir(t, "proj"), g.dir(t, "net/tools")
	g.folder(t, "tools", tools)
	g.folder(t, "other", g.dir(t, "net/other"))
	var fx struct {
		Options []config.OptionDef
		Stored  map[string]any
		Posted  map[string]any
	}
	if err := json.Unmarshal([]byte(strings.ReplaceAll(string(raw), `"/srv/p"`, `"`+cwd+`"`)), &fx); err != nil {
		t.Fatal(err)
	}
	// A config that declares no option has the built-in ones.
	empty := filepath.Join(g.base, "config.json")
	if err := os.WriteFile(empty, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(empty)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fx.Options, cfg.Options) {
		t.Fatalf("the fixture's options are not the built-in ones:\n%+v\n%+v", fx.Options, cfg.Options)
	}
	g.pm.options = cfg.Options
	g.pm.setSeeds(nil, cfg.Options)
	var stored config.AgentConfig
	b, _ := json.Marshal(fx.Stored)
	if err := json.Unmarshal(b, &stored); err != nil {
		t.Fatal(err)
	}
	if err := g.pm.store.Save(stored); err != nil {
		t.Fatal(err)
	}
	r := do(g.s.handleProfile, storeReq("GET", "/api/profiles/p", "", "http://"+host, credCookie))
	var got map[string]any
	if err := json.Unmarshal(r.Body.Bytes(), &got); err != nil {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	fx.Posted["rev"], fx.Posted["schema"] = got["rev"], got["schema"]
	delete(got, "rev")
	delete(got, "schema")
	if !reflect.DeepEqual(got, fx.Stored) {
		t.Fatalf("GET answers %v, the fixture stores %v", got, fx.Stored)
	}

	hungFolder(t, tools)
	b, _ = json.Marshal(fx.Posted)
	w := do(g.s.handleProfile, storeReq("PUT", "/api/profiles/p", string(b), "http://"+host, credCookie))
	if w.Code != 200 {
		t.Fatalf("PUT = %d %s", w.Code, w.Body)
	}
	p, _ := g.pm.Get("p")
	// What is saved is what the request says, not the compared form.
	if !slices.Equal(g.picks("p"), []string{"other"}) || p.Base != config.BaseInherit || p.Options[config.CriticalRmKey] != false {
		t.Errorf("saved %v, base %q, options %v", g.picks("p"), p.Base, p.Options)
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
	wantFieldError(t, "a readable folder added", g.pm.Save(p), "library[0]", wordsFolderReadable("tools", tools))

	// Another entry is removed; the overlapping pick stays.
	if in, err := g.pm.TurnOffLibrary("folder", "other"); in != nil || err != nil {
		t.Fatalf("TurnOffLibrary = %v, %v", in, err)
	}
	if got, want := fmt.Sprint(g.picks("p")), "[tools grafana]"; got != want {
		t.Errorf("picks = %s, want %s", got, want)
	}
}

// A save compares the program folders with context_paths on the disk. While one of
// them does not answer, everything else about projects still does.
func TestASaveOverAHungFolderHoldsNobodyUp(t *testing.T) {
	g := newTurnOffRig(t)
	tools := g.dir(t, "net/tools")
	g.folder(t, "tools", tools)
	p := config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, ContextPaths: []string{g.dir(t, "docs")},
		Library: []config.LibraryPick{folderPick("tools")}}
	looks := hungFolder(t, tools)
	box.ToolReads.Answer = 3 * time.Second // long enough to see who waits
	done := make(chan error, 1)
	go func() { done <- g.pm.Save(p) }()
	for looks.Load() == 0 {
		select {
		case err := <-done:
			t.Fatalf("the save never looked at the folder: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
	}
	read := make(chan struct{})
	go func() { g.pm.Get("p"); close(read) }()
	select {
	case <-read:
	case <-time.After(time.Second):
		t.Error("a read of a project waits for the folder's disk")
	}
	if err := <-done; err != nil {
		t.Errorf("Save = %v", err)
	}
}
