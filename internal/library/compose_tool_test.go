package library

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/toolstore"
)

func toolPicks(names ...string) []config.LibraryPick {
	var out []config.LibraryPick
	for _, n := range names {
		out = append(out, config.LibraryPick{Kind: "tool", Name: n})
	}
	return out
}

// readyTools answers as a store where each tool of vids is installed.
func readyTools(vids map[string]string) func(string) (InstalledTool, ToolState) {
	return func(name string) (InstalledTool, ToolState) {
		vid, ok := vids[name]
		if !ok {
			return InstalledTool{}, ToolState{State: ToolNotInstalled}
		}
		return InstalledTool{ToolVersion: ToolVersion{Entry: name, Vid: vid, Host: "/store/" + name}, Programs: []string{name}}, ToolState{State: ToolReady}
	}
}

func versionsOf(ms []ToolVersion) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.String())
	}
	return out
}

func TestResolveToolsOnlyProjectTools(t *testing.T) {
	entries := []Entry{toolEntry("kctx"), toolEntry("tofu"), mcpEntry("grafana")}
	picks := append(toolPicks("tofu"), config.LibraryPick{Kind: "mcp", Name: "kctx"}, config.LibraryPick{Kind: "folder", Name: "kctx"})
	asked := map[string]int{}
	ready := readyTools(map[string]string{"kctx": "1", "tofu": "2.0-ab"})
	mounts, path, loaded, drops := ResolveTools(entries, picks, nil, func(n string) (InstalledTool, ToolState) { asked[n]++; return ready(n) })
	if want := []ToolVersion{{Entry: "tofu", Vid: "2.0-ab", Host: "/store/tofu"}}; !reflect.DeepEqual(mounts, want) {
		t.Errorf("mounts %+v", mounts)
	}
	if mounts != nil && mounts[0].BoxDir() != "/opt/culibox-tools/tofu/2.0-ab" {
		t.Errorf("in the box at %q", mounts[0].BoxDir())
	}
	if !slices.Equal(path, []string{"/opt/culibox-tools/tofu/2.0-ab/bin"}) || !reflect.DeepEqual(loaded, []LoadedTool{{Name: "tofu", Programs: []string{"tofu"}}}) || drops != nil {
		t.Errorf("path %q, loaded %+v, drops %+v", path, loaded, drops)
	}
	if !reflect.DeepEqual(asked, map[string]int{"tofu": 1}) {
		t.Errorf("asked about %v; a tool that is off is nobody's business", asked)
	}
}

func TestResolveToolsDropCodes(t *testing.T) {
	entries := []Entry{toolEntry("arm"), toolEntry("bad"), toolEntry("busy"), toolEntry("dark"), toolEntry("mac"), toolEntry("new")}
	states := map[string]string{"arm": ToolNoArch, "bad": ToolFailed, "busy": ToolInstalling, "dark": ToolUnknown, "mac": toolNotShared, "new": ToolNotInstalled}
	mounts, path, loaded, drops := ResolveTools(entries, toolPicks("new", "mac", "gone", "dark", "busy", "bad", "arm"), nil,
		func(n string) (InstalledTool, ToolState) { return InstalledTool{}, ToolState{State: states[n]} })
	if mounts != nil || path != nil || loaded != nil {
		t.Errorf("mounts %+v, path %q, loaded %+v", mounts, path, loaded)
	}
	d := func(name, code, reason string) bundle.Drop {
		return bundle.Drop{Kind: "tool", Name: name, Entry: name, Code: code, Reason: reason}
	}
	want := []bundle.Drop{
		d("arm", "tool_arch", "not available for this computer's processor"),
		d("bad", "tool_failed", "install failed"),
		d("busy", "tool_missing", "not installed yet"),
		d("dark", "image", "not available in this box"),
		d("gone", "not_in_library", "is not in the library"),
		d("mac", "vm_not_shared", "needs a box VM restart first: press Apply in Settings › VM folders"),
		d("new", "tool_missing", "not installed yet"),
	}
	if !reflect.DeepEqual(drops, want) {
		t.Errorf("drops\n%+v\nwant\n%+v", drops, want)
	}
}

func TestResolveToolsNameOrder(t *testing.T) {
	entries := []Entry{toolEntry("a"), toolEntry("b"), toolEntry("c")}
	ready := readyTools(map[string]string{"a": "1", "b": "1", "c": "1"})
	for _, picks := range [][]config.LibraryPick{toolPicks("a", "b", "c"), toolPicks("c", "a", "b"), toolPicks("b", "c", "a", "b")} {
		mounts, path, loaded, _ := ResolveTools(entries, picks, nil, ready)
		if got := versionsOf(mounts); !slices.Equal(got, []string{"a@1", "b@1", "c@1"}) || len(path) != 3 || len(loaded) != 3 || !strings.Contains(path[0], "/a/") {
			t.Errorf("%v: mounts %q, path %q, loaded %+v", picks, got, path, loaded)
		}
	}
}

func TestResolveToolsMCPToolMountedNotOnPath(t *testing.T) {
	entries := []Entry{toolEntry("both"), toolEntry("srv"), toolEntry("srv2")}
	mounts, path, loaded, drops := ResolveTools(entries, toolPicks("both"), []string{"srv", "both", "srv2", "gone"}, readyTools(map[string]string{"both": "1", "srv": "1"}))
	if got := versionsOf(mounts); !slices.Equal(got, []string{"both@1", "srv@1"}) {
		t.Errorf("mounts %q", got)
	}
	if !slices.Equal(path, []string{"/opt/culibox-tools/both/1/bin"}) || len(loaded) != 1 || loaded[0].Name != "both" {
		t.Errorf("path %q, loaded %+v", path, loaded)
	}
	if drops != nil {
		t.Errorf("drops %+v; the server's own line says it", drops)
	}
}

// A name or a version that could mean another path never gets near a mount,
// whatever the store would answer.
func TestResolveToolsBadNames(t *testing.T) {
	good := toolEntry("kctx")
	for _, vid := range []string{"", ".", "..", "../x", "1/2", "a:b", "a,b", "1 2", "-v", "1\n", strings.Repeat("1", 65)} {
		mounts, path, loaded, drops := ResolveTools([]Entry{good}, toolPicks("kctx"), []string{"kctx"}, readyTools(map[string]string{"kctx": vid}))
		if mounts != nil || path != nil || loaded != nil || len(drops) != 1 || drops[0].Code != bundle.CodeImage {
			t.Errorf("vid %q: mounts %+v, path %q, loaded %+v, drops %+v", vid, mounts, path, loaded, drops)
		}
	}
	for _, name := range []string{"..", "a/b", "a:b", "a,readonly=false", "A"} {
		e := good
		e.Name = name
		if mounts, path, _, _ := ResolveTools([]Entry{e}, toolPicks(name), nil, readyTools(map[string]string{name: "1"})); mounts != nil || path != nil {
			t.Errorf("name %q: mounts %+v, path %q", name, mounts, path)
		}
	}
	// A store that answers about another tool than the one asked for.
	other := func(string) (InstalledTool, ToolState) { return readyTools(map[string]string{"other": "1"})("other") }
	if mounts, _, _, drops := ResolveTools([]Entry{good}, toolPicks("kctx"), nil, other); mounts != nil || len(drops) != 1 {
		t.Errorf("another tool: %+v, %+v", mounts, drops)
	}
}

// A program is loaded by the rule it was added by: a capital or a "+" is no reason
// to say nothing about it, or to leave out the server that runs it.
func TestSessionToolsKeepsEveryProgramName(t *testing.T) {
	g := newToolEnv(t)
	g.set(func() { g.out = map[string]string{"Tool++": linuxAMD64} })
	if _, err := g.add("mytool", "Tool++"); err != nil {
		t.Fatal(err)
	}
	got, release := g.SessionTools(toolPicks("mytool"))
	release()
	if len(got.Loaded) != 1 || !slices.Equal(got.Loaded[0].Programs, []string{"Tool++"}) {
		t.Errorf("loaded %+v", got.Loaded)
	}
}

// That nobody is signed in is said of a tool of CuliBox's own list, by its code; an
// added entry cannot say it.
func TestResolveToolsNoSignin(t *testing.T) {
	entry := func(name, origin, notice string) Entry {
		e := toolEntry(name)
		e.Origin, e.Tool.Notice = origin, notice
		return e
	}
	_, _, loaded, _ := ResolveTools([]Entry{entry("cloud", OriginShipped, toolNoticeNoSignin), entry("mine", OriginAdded, toolNoticeNoSignin), entry("plain", OriginShipped, "")}, toolPicks("cloud", "mine", "plain"), nil,
		readyTools(map[string]string{"cloud": "1", "mine": "1", "plain": "1"}))
	if len(loaded) != 3 || !loaded[0].NoSignin || loaded[1].NoSignin || loaded[2].NoSignin {
		t.Errorf("loaded %+v", loaded)
	}
}

// A tool pick is the tool branch's: it adds nothing and says nothing here, in the
// library or not, and whatever the entry of that name looks like.
func TestResolveSendsToolPicksToToolBranch(t *testing.T) {
	for name, entries := range map[string][]Entry{
		"the tool is in the library": {toolEntry("mytool")},
		"the tool is gone":           nil,
		"an mcp server of the name":  {mcpEntry("mytool")},
	} {
		if got := Resolve(entries, toolPicks("mytool"), nil, nil, "agentbox-env", ResolveEnv{}); !reflect.DeepEqual(got, SessionSet{}) {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

func TestSessionToolsMountsWhatIsInstalled(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	g.install("shiptool")
	got, release := g.SessionTools(toolPicks("shiptool"))
	host, id, err := g.tools.Store.VersionDir("amd64", "shiptool", "1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	want := SessionTools{Mounts: []ToolVersion{{Entry: "shiptool", Vid: "1.2.3", Host: host, ID: id}}, Path: []string{"/opt/culibox-tools/shiptool/1.2.3/bin"},
		Loaded: []LoadedTool{{Name: "shiptool", Programs: []string{"tool"}}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	// The path is the folder that holds the programs, seen through the mount.
	if _, err := os.Stat(filepath.Join(host, strings.TrimPrefix(got.Path[0], got.Mounts[0].BoxDir()), "tool")); err != nil {
		t.Error(err)
	}
	// Held: neither an uninstall nor a sweep takes it before the release.
	if err := g.UninstallTool("shiptool", "web"); err != nil {
		t.Fatal(err)
	}
	if err := g.SweepTools(); err != nil {
		t.Fatal(err)
	}
	if n := len(g.dirNames("store/amd64/shiptool")); n != 1 {
		t.Errorf("%d versions left while one is held", n)
	}
	again, release2 := g.SessionTools(toolPicks("shiptool"))
	defer release2()
	if again.Mounts != nil || len(again.Drops) != 1 || again.Drops[0].Code != bundle.CodeToolMissing {
		t.Errorf("after the uninstall: %+v", again)
	}
	release()
	release()
	if err := g.SweepTools(); err != nil {
		t.Fatal(err)
	}
	if n := len(g.dirNames("store/amd64/shiptool")); n != 0 {
		t.Errorf("%d versions left after the release", n)
	}
}

// After an update of CuliBox the version that is there is older than the pin. It
// is used, with the programs it was installed with.
func TestSessionToolsOlderVersion(t *testing.T) {
	g := newToolEnv(t)
	e := g.ship("shiptool")
	g.install("shiptool")
	e.Tool.Version, e.Tool.Programs = "2.0.0", []ToolProgram{{Name: "newname", Path: "tool"}}
	for i := range e.Tool.Files {
		e.Tool.Files[i].SHA256 = strings.Repeat("cd", 32)
	}
	shipped[len(shipped)-1] = e
	got, release := g.SessionTools(toolPicks("shiptool"))
	defer release()
	if v := versionsOf(got.Mounts); !slices.Equal(v, []string{"shiptool@1.2.3"}) || len(got.Loaded) != 1 || !slices.Equal(got.Loaded[0].Programs, []string{"tool"}) {
		t.Errorf("got %+v", got)
	}
}

func TestSessionToolsBoxHas(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	g.install("shiptool")
	has := func() []string {
		got, release := g.SessionTools(toolPicks("shiptool"))
		release()
		if len(got.Loaded) != 1 {
			t.Fatalf("got %+v", got)
		}
		return got.Loaded[0].BoxHas
	}
	g.set(func() { g.has = []string{"sh", "tool"} })
	if got := has(); !slices.Equal(got, []string{"tool"}) {
		t.Errorf("box has %q", got)
	}
}

// slowImage answers about programs only once let go.
type slowImage struct {
	ToolImage
	let   chan struct{}
	asked chan struct{}
}

func (i slowImage) Has(p []string) (map[string]bool, error) {
	i.asked <- struct{}{}
	<-i.let
	return map[string]bool{p[0]: true}, nil
}

// Docker that does not answer holds a start back for a moment only, and one
// question waits at a time.
func TestSessionToolsDoNotWaitForDocker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		img := slowImage{let: make(chan struct{}), asked: make(chan struct{}, 10)}
		s := &Service{}
		s.SetTools(&Tools{Image: img})
		for range 3 {
			from := time.Now()
			if got := s.boxHas(s.toolset(), []string{"tool"}); got != nil {
				t.Errorf("an answer from nowhere: %v", got)
			}
			if d := time.Since(from); d != toolHasWait {
				t.Errorf("waited %v", d)
			}
		}
		if n := len(img.asked); n != 1 {
			t.Errorf("%d questions at once", n)
		}
		close(img.let)
		synctest.Wait()
		if got := s.boxHas(s.toolset(), []string{"tool"}); !got["tool"] {
			t.Errorf("docker is back: %v", got)
		}
	})
}

// archImage answers about its processor after some time.
type archImage struct {
	ToolImage
	takes time.Duration
	err   error
	asked atomic.Int32
}

func (i *archImage) Arch() (toolstore.Arch, error) {
	i.asked.Add(1)
	time.Sleep(i.takes)
	return "other", i.err
}

// A box gets the tools of its image's processor. Just after CuliBox started nobody
// knows that one yet, and what a page is told then (shownArch) is only a guess.
func TestSessionArchWaitsForTheAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		img := &archImage{takes: toolArchWait - time.Second}
		s := &Service{now: time.Now}
		s.SetTools(&Tools{Image: img})
		// The question of a page runs already, so this start does not ask itself.
		s.mu.Lock()
		s.toolArchAsk = make(chan struct{})
		s.mu.Unlock()
		go func() {
			a, _ := img.Arch()
			s.mu.Lock()
			defer s.mu.Unlock()
			s.toolArch, s.toolArchAt = a, s.now()
			close(s.toolArchAsk)
			s.toolArchAsk = nil
		}()
		if got := s.sessionArch(s.toolset()); got != "other" {
			t.Errorf("a start gets the tools for %q", got)
		}
		from := time.Now()
		if got := s.sessionArch(s.toolset()); got != "other" || time.Since(from) != 0 || img.asked.Load() != 1 {
			t.Errorf("known: %q after %v", got, time.Since(from))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		img := &archImage{takes: time.Hour}
		s := &Service{now: time.Now}
		s.SetTools(&Tools{Image: img})
		for range 2 {
			from := time.Now()
			if got := s.sessionArch(s.toolset()); got != toolstore.Arch(runtime.GOARCH) || time.Since(from) != toolArchWait {
				t.Errorf("no answer: %q after %v", got, time.Since(from))
			}
		}
		if n := img.asked.Load(); n != 1 {
			t.Errorf("%d questions at once", n)
		}
		time.Sleep(time.Hour) // the question ends
	})
	// Docker was away a moment ago (a Mac's box VM that was off): a start asks again.
	synctest.Test(t, func(t *testing.T) {
		img := &archImage{err: errors.New("no docker")}
		s := &Service{now: time.Now}
		s.SetTools(&Tools{Image: img})
		if got := s.sessionArch(s.toolset()); got != toolstore.Arch(runtime.GOARCH) {
			t.Errorf("without docker: %q", got)
		}
		img.err = nil
		if got := s.sessionArch(s.toolset()); got != "other" || img.asked.Load() != 2 {
			t.Errorf("docker is back: %q after %d questions", got, img.asked.Load())
		}
	})
}

func TestSessionToolsNotShared(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	g.install("shiptool")
	var asked []string
	for want, answer := range map[string]error{"": nil, bundle.CodeVMNotShared: ErrNotShared, bundle.CodeImage: errors.New("the list is damaged")} {
		g.tools.Shared = func(host string) error { asked = append(asked, host); return answer }
		got, release := g.SessionTools(toolPicks("shiptool"))
		release()
		if want == "" {
			if len(got.Mounts) != 1 || got.Drops != nil {
				t.Errorf("shared: %+v", got)
			}
			continue
		}
		if got.Mounts != nil || got.Path != nil || got.Loaded != nil || len(got.Drops) != 1 || got.Drops[0].Code != want {
			t.Errorf("%v: %+v", answer, got)
		}
	}
	if host := filepath.Join(g.dir, "store", "amd64", "shiptool", "1.2.3"); len(asked) != 3 || asked[0] != host {
		t.Errorf("asked about %q, want %q", asked, host)
	}
}

func TestSessionToolsDamagedStoreOrNone(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	if err := os.WriteFile(filepath.Join(g.dir, "state.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{bundle.CodeToolUnknown, bundle.CodeImage} {
		got, release := g.SessionTools(append(toolPicks("shiptool"), config.LibraryPick{Kind: "mcp", Name: "x"}))
		release()
		if len(got.Drops) != 1 || got.Drops[0].Code != code || got.Mounts != nil {
			t.Errorf("got %+v, want %s", got, code)
		}
		g.SetTools(nil)
	}
	// Without a tool pick nothing is asked, not even docker.
	g.SetTools(&Tools{})
	if got, release := g.SessionTools([]config.LibraryPick{{Kind: "mcp", Name: "x"}}); !reflect.DeepEqual(got, SessionTools{}) || release == nil {
		t.Errorf("got %+v", got)
	}
	g.SetTools(g.tools) // for the clean-up
}

// A version that is damaged, or was swapped for a link, is not mounted.
func TestSessionToolsOnlyTheStoresOwnFolder(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	g.install("shiptool")
	dir := filepath.Join(g.dir, "store", string(toolstore.ArchAMD64), "shiptool", "1.2.3")
	if err := os.Rename(dir, dir+"-real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+"-real", dir); err != nil {
		t.Fatal(err)
	}
	got, release := g.SessionTools(toolPicks("shiptool"))
	release()
	if got.Mounts != nil || got.Path != nil || len(got.Drops) != 1 {
		t.Errorf("a link in the store is mounted: %+v", got)
	}
}

// The names of the programs come from a file of the store. One that is no name of
// a program is not said to a page or an agent.
func TestSessionToolsProgramNames(t *testing.T) {
	g := newToolEnv(t)
	g.ship("shiptool")
	g.install("shiptool")
	dir := filepath.Join(g.dir, "store", string(toolstore.ArchAMD64), "shiptool", "1.2.3")
	rec, ok := g.tools.Store.Ready("amd64", "shiptool", "1.2.3")
	if !ok {
		t.Fatal("not installed")
	}
	rec.Programs = append(rec.Programs, toolstore.Program{Name: "a b\nc", Path: "tool"})
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "install.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "install.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	got, release := g.SessionTools(toolPicks("shiptool"))
	release()
	if len(got.Loaded) != 1 || !slices.Equal(got.Loaded[0].Programs, []string{"tool"}) {
		t.Errorf("got %+v", got)
	}
}
