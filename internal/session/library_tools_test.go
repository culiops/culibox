package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/library"
)

// fakeStoreTools is a tool store that holds tools, answering through the
// Library's own rules.
type fakeStoreTools struct {
	mu      sync.Mutex
	tools   map[string]library.InstalledTool
	has     []string // what the box image has
	mcp     []string // tools an MCP server runs from
	noSign  []string // tools nobody is signed in with
	asked   int
	onAsk   func(n int) // runs before the n-th answer (from 1), outside the lock
	held    int
	ended   int
	onEnded func()
}

func (f *fakeStoreTools) SessionTools(picks []config.LibraryPick) (library.SessionTools, func()) {
	f.mu.Lock()
	f.asked++
	n, fn := f.asked, f.onAsk
	f.mu.Unlock()
	if fn != nil {
		fn(n)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var entries []library.Entry
	for name := range f.tools {
		entries = append(entries, library.Entry{Name: name, Kind: library.KindTool})
	}
	var out library.SessionTools
	out.Mounts, out.Path, out.Loaded, out.Drops = library.ResolveTools(entries, picks, f.mcp, func(name string) (library.InstalledTool, library.ToolState) {
		tool := f.tools[name]
		if tool.Vid == "" {
			return tool, library.ToolState{State: library.ToolNotInstalled}
		}
		return tool, library.ToolState{State: library.ToolReady}
	})
	for _, name := range f.mcp {
		if out.MCP == nil {
			out.MCP = map[string]library.MCPTool{}
		}
		out.MCP[name] = library.MCPTool{InstalledTool: f.tools[name]}
		if f.tools[name].Vid == "" {
			out.MCP[name] = library.MCPTool{Drop: bundle.ToolDrop(name, bundle.CodeToolMissing)}
		}
	}
	for i, l := range out.Loaded {
		out.Loaded[i].NoSignin = slices.Contains(f.noSign, l.Name)
		for _, p := range l.Programs {
			if slices.Contains(f.has, p) {
				out.Loaded[i].BoxHas = append(out.Loaded[i].BoxHas, p)
			}
		}
	}
	f.held++
	return out, sync.OnceFunc(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.held--
	})
}

func (f *fakeStoreTools) SessionEnded() {
	f.mu.Lock()
	f.ended++
	fn := f.onEnded
	f.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (f *fakeStoreTools) set(name, vid string, ino uint64, programs ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tools == nil {
		f.tools = map[string]library.InstalledTool{}
	}
	f.tools[name] = library.InstalledTool{ToolVersion: library.ToolVersion{Entry: name, Vid: vid, Host: toolHost(name, vid), ID: folderID(ino)}, Programs: programs}
}

func (f *fakeStoreTools) counts() (asked, held, ended int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked, f.held, f.ended
}

func toolHost(name, vid string) string { return "/data/tools/store/amd64/" + name + "/" + vid }

// storeRig is toolManager with a tool store that has tofu and kctx.
func storeRig(t *testing.T, picks []config.LibraryPick, folders ...ToolFolder) (toolRig, *fakeStoreTools) {
	t.Helper()
	r := toolManager(t, toolLauncher{picks: picks}, nil, folders...)
	st := &fakeStoreTools{}
	st.set("tofu", "1.12.5", 21, "tofu")
	st.set("kctx", "0.9-ab", 22, "kctx", "kns")
	r.m.SetStoreTools(st)
	return r, st
}

func storeMount(name, vid string, ino uint64) box.Mount {
	mt := box.ToolMount(toolHost(name, vid), "/opt/culibox-tools/"+name+"/"+vid, folderID(ino))
	mt.ReplacedMsg = toolReplacedMsg
	return mt
}

func TestSpawnToolMountsReadOnly(t *testing.T) {
	// A project with tools only, no folder of its own.
	picks := []config.LibraryPick{pick("tool", "tofu"), pick("mcp", "grafana"), pick("tool", "kctx")}
	ws := t.TempDir()
	r, st := storeRig(t, picks)
	r.spawn(t, "p", ws)
	want := []box.Mount{storeMount("kctx", "0.9-ab", 22), storeMount("tofu", "1.12.5", 21)}
	if ms := r.boxes.lastRO; len(ms) < 2 || !reflect.DeepEqual(ms[len(ms)-2:], want) {
		t.Errorf("mounts = %+v, want them to end in %+v", ms, want)
	}
	for _, mt := range want {
		if !mt.CheckID || mt.ID == nil {
			t.Errorf("%s is not checked by identity", mt.Host)
		}
	}
	if got := envOf(r.boxes.lastEnv, config.ToolPathEnv); !slices.Equal(got, []string{"/opt/culibox-tools/kctx/0.9-ab/bin:/opt/culibox-tools/tofu/1.12.5/bin"}) {
		t.Errorf("%s = %q", config.ToolPathEnv, got)
	}
	if n := r.tools.checks(); n != 0 {
		t.Errorf("the folders were checked %d times for a project without one", n)
	}
	if asked, held, _ := st.counts(); asked != 2 || held != 0 {
		t.Errorf("asked %d times, %d answers still held after the start", asked, held)
	}

	shell := toolManager(t, toolLauncher{picks: picks, bin: "/bin/bash"}, nil)
	shell.m.SetStoreTools(st)
	shell.spawn(t, "p", ws)
	if a, s := r.boxes.lastKey.Tools, shell.boxes.lastKey.Tools; a == "" || a != s || a != config.ToolsHash([]string{want[0].Host, want[1].Host}) {
		t.Errorf("key.Tools: agent %q, shell %q", a, s)
	}
	if ms := shell.boxes.lastRO; len(ms) < 2 || !reflect.DeepEqual(ms[len(ms)-2:], want) {
		t.Errorf("the shell's mounts = %+v", ms)
	}
}

func TestSpawnHostTierIgnoresTools(t *testing.T) {
	r, st := storeRig(t, []config.LibraryPick{pick("tool", "tofu")})
	s, err := r.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir(), Runtime: config.RuntimeHost})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.m.Kill(s.ID) })
	// It is not read, and the session says that it works in a box only (#485).
	want := []bundle.Drop{hostDrop("tool", "tofu", bundle.CodeNeedsBox, "")}
	if asked, _, _ := st.counts(); asked != 0 || !slices.Equal(s.Info().BundleDrops, want) {
		t.Errorf("a host spawn asked %d times, says %v", asked, s.Info().BundleDrops)
	}
}

func TestToolPathOnlyProjectTools(t *testing.T) {
	r, _ := storeRig(t, []config.LibraryPick{pick("folder", "ops"), pick("tool", "tofu"), pick("tool", "gone")}, opsFolder())
	s := r.spawn(t, "p", t.TempDir())
	if got := envOf(r.boxes.lastEnv, config.ToolPathEnv); !slices.Equal(got, []string{"/opt/culibox-tools/tofu/1.12.5/bin:/srv/ops"}) {
		t.Errorf("%s = %q, want the project's tool, then its folder", config.ToolPathEnv, got)
	}
	if ms := toolMounts(r.boxes.lastRO, toolHost("kctx", "0.9-ab")); ms != nil {
		t.Errorf("a tool that is off is mounted: %+v", ms)
	}
	if want := []bundle.Drop{{Kind: "tool", Name: "gone", Entry: "gone", Code: bundle.CodeNotInLibrary, Reason: library.ReasonNotInLibrary}}; !reflect.DeepEqual(s.Info().BundleDrops, want) {
		t.Errorf("drops = %+v", s.Info().BundleDrops)
	}

	// Without a tool store the pick still has its line.
	r = toolManager(t, toolLauncher{picks: []config.LibraryPick{pick("tool", "tofu")}}, nil)
	s = r.spawn(t, "p", t.TempDir())
	if d := s.Info().BundleDrops; len(d) != 1 || d[0] != library.NotInBox(library.KindTool, "tofu", "tofu") || r.boxes.lastKey.Tools != "" {
		t.Errorf("without a store: drops %+v, key %q", d, r.boxes.lastKey.Tools)
	}
}

// A tool that only an MCP server runs from is in the box and not on the path.
func TestSpawnToolMountedOffThePath(t *testing.T) {
	r, st := storeRig(t, []config.LibraryPick{pick("mcp", "srv")})
	st.mcp = []string{"kctx"}
	r.spawn(t, "p", t.TempDir())
	if ms := toolMounts(r.boxes.lastRO, toolHost("kctx", "0.9-ab")); len(ms) != 1 || r.boxes.lastKey.Tools == "" {
		t.Errorf("mounts %+v, key %q", r.boxes.lastRO, r.boxes.lastKey.Tools)
	}
	if got := envOf(r.boxes.lastEnv, config.ToolPathEnv); got != nil {
		t.Errorf("%s = %q", config.ToolPathEnv, got)
	}
}

func TestToolPathCap32(t *testing.T) {
	st := &fakeStoreTools{mcp: []string{"srv"}}
	st.set("srv", "1", 1, "srv") // mounted only: it takes no place on the path
	picks := []config.LibraryPick{pick("folder", "a"), pick("folder", "b")}
	for i := range config.MaxToolPathEntries - 1 {
		name := fmt.Sprintf("t%02d", i)
		st.set(name, "1", uint64(i+10), name)
		picks = append(picks, pick("tool", name))
	}
	folders := &fakeToolFolders{folders: []ToolFolder{{Name: "a", Path: "/srv/a", Programs: []string{"x"}}, {Name: "b", Path: "/srv/b", Programs: []string{"t00"}}}}
	s := composeTools(toolSources{folders, st}, picks, "", nil)
	v, err := s.pathValue()
	if dirs := strings.Split(v, ":"); err != nil || len(dirs) != config.MaxToolPathEntries || dirs[0] != "/opt/culibox-tools/t00/1/bin" || dirs[31] != "/srv/a" {
		t.Errorf("path = %q, %v", v, err)
	}
	// What does not fit is not mounted, not held and takes nobody's name.
	if len(s.parts) != 33 || len(s.folders) != 1 || !slices.Equal(s.folderPaths(), []string{"/srv/a"}) {
		t.Errorf("%d parts, folders %+v", len(s.parts), s.folders)
	}
	if want := []bundle.Drop{bundle.ToolCapDrop("folder", "b", 32)}; !reflect.DeepEqual(s.drops, want) {
		t.Errorf("drops = %+v, want %+v", s.drops, want)
	}
	// One more tool: it is the folder that gives way, then the last tool by name.
	st.set("u1", "1", 90, "u1")
	st.set("u2", "1", 91, "u2")
	s = composeTools(toolSources{folders, st}, append(picks, pick("tool", "u2"), pick("tool", "u1")), "", nil)
	if want := []bundle.Drop{bundle.ToolCapDrop("tool", "u2", 32), bundle.ToolCapDrop("folder", "a", 32), bundle.ToolCapDrop("folder", "b", 32)}; !reflect.DeepEqual(s.drops, want) {
		t.Errorf("drops = %+v, want %+v", s.drops, want)
	}
	if len(s.tools) != 32 || slices.ContainsFunc(s.tools, func(l library.LoadedTool) bool { return l.Name == "u2" }) {
		t.Errorf("loaded %+v", s.tools)
	}
	// An MCP server runs from the one without a place: it is mounted all the same.
	st.mcp = []string{"srv", "u2"}
	s = composeTools(toolSources{folders, st}, append(picks, pick("tool", "u2"), pick("tool", "u1")), "", nil)
	i := slices.IndexFunc(s.parts, func(p toolPart) bool { return p.version == "u2@1" })
	if i < 0 || s.parts[i].path != "" || len(s.tools) != 32 || !slices.Contains(s.drops, bundle.ToolCapDrop("tool", "u2", 32)) {
		t.Errorf("parts %+v, drops %+v", s.parts, s.drops)
	}
	if v, err := s.pathValue(); err != nil || strings.Contains(v, "u2") {
		t.Errorf("path = %q, %v", v, err)
	}
}

// An MCP server of the project runs from the version its session's box mounts, and
// a shell of the project shares that box.
func TestSpawnToolMCPServer(t *testing.T) {
	picks := []config.LibraryPick{pick("mcp", "srv")}
	entry := library.Entry{Name: "srv", Kind: library.KindMCP, Origin: library.OriginAdded, Source: library.Source{Type: library.SourceTool, Tool: "kctx", Command: "kns", Args: []string{"serve"}}}
	var keys []string
	for _, bin := range []string{"claude", "bash"} {
		r := libManager(t, bin, account.DefaultResolved(""), libBundles(), picks)
		r.lib.entries = append(r.lib.entries, entry)
		st := &fakeStoreTools{mcp: []string{"kctx"}}
		st.set("kctx", "0.9-ab", 22, "kctx", "kns")
		r.m.SetStoreTools(st)
		s := r.spawn(t, "")
		keys = append(keys, r.boxes.lastKey.Tools)
		if !slices.ContainsFunc(r.boxes.lastRO, func(m box.Mount) bool { return reflect.DeepEqual(m, storeMount("kctx", "0.9-ab", 22)) }) {
			t.Errorf("%s: mounts %+v", bin, r.boxes.lastRO)
		}
		if slices.ContainsFunc(r.boxes.lastEnv, func(e string) bool { return strings.HasPrefix(e, config.ToolPathEnv+"=") }) {
			t.Errorf("%s: a tool nobody turned on is on the path: %q", bin, r.boxes.lastEnv)
		}
		if bin != "claude" {
			continue
		}
		if got, want := r.readLibDoc(t, s.ID)["srv"], map[string]any{"type": "stdio", "command": "/opt/culibox-tools/kctx/0.9-ab/bin/kns", "args": []any{"serve"}}; !reflect.DeepEqual(got, want) || len(s.Info().BundleDrops) != 0 {
			t.Errorf("server %+v, drops %+v", got, s.Info().BundleDrops)
		}
		// The next session, without the tool: the server says what is missing.
		st.set("kctx", "", 0)
		if got, want := r.spawn(t, "").Info().BundleDrops, []bundle.Drop{{Kind: "mcp", Name: "srv", Entry: "srv", Code: bundle.CodeToolMissing, Reason: bundle.ToolDrop("x", bundle.CodeToolMissing).Reason}}; !reflect.DeepEqual(got, want) {
			t.Errorf("drops %+v, want %+v", got, want)
		}
	}
	if keys[0] == "" || keys[0] != keys[1] {
		t.Errorf("the boxes are named for %q", keys)
	}
}

// What was left out is not in the note, nor what has no place on the path (the tool
// of an MCP server), nor a program that the box has itself.
func TestSpawnNoteNamesLoadedToolsOnly(t *testing.T) {
	r := libManager(t, "claude", account.DefaultResolved(""), libBundles(), []config.LibraryPick{pick("mcp", "docs-kb"),
		pick("tool", "kctx"), pick("tool", "tofu"), pick("tool", "gone"), pick("tool", "gitlike"), pick("tool", "opentofu")})
	st := &fakeStoreTools{mcp: []string{"srv"}, has: []string{"kns", "gitlike"}, noSign: []string{"kctx"}}
	st.set("srv", "1", 1, "srv")
	st.set("tofu", "", 0)
	st.set("kctx", "1", 2, "kctx", "kns")
	st.set("gitlike", "1", 3, "gitlike")
	st.set("opentofu", "1", 4, "tofu")
	r.m.SetStoreTools(st)
	r.spawn(t, "hello")
	if got, want := noteOf(t, r.boxes.lastArgv), pageGuidance+" From the CuliBox library for this project: MCP server docs-kb; tools kctx (not signed in to Google Cloud), opentofu (runs as tofu). "+libraryAskSentence; got != want {
		t.Errorf("note = %q\nwant   %q", got, want)
	}
}

// Nothing else of the Library is in the project, or the Library is off.
func TestSpawnNoteWithToolsAlone(t *testing.T) {
	picks := []config.LibraryPick{pick("tool", "kctx")}
	st := &fakeStoreTools{}
	st.set("kctx", "1", 2, "kctx")
	want := pageGuidance + " From the CuliBox library for this project: tool kctx. " + libraryAskSentence
	r := libManager(t, "claude", account.DefaultResolved(""), libBundles(), picks)
	r.m.SetStoreTools(st)
	r.spawn(t, "hello")
	if got := noteOf(t, r.boxes.lastArgv); got != want {
		t.Errorf("note = %q\nwant   %q", got, want)
	}
	off := libManager(t, "claude", account.DefaultResolved(""), libBundles(), picks)
	off.m.SetLibrary(nil)
	off.m.SetStoreTools(st)
	off.spawn(t, "hello")
	if got := noteOf(t, off.boxes.lastArgv); got != want {
		t.Errorf("without the Library's hooks: note = %q", got)
	}
	// A shell takes no note.
	sh := libManager(t, "bash", account.DefaultResolved(""), libBundles(), picks)
	sh.m.SetStoreTools(st)
	sh.spawn(t, "")
	if slices.Contains(sh.boxes.lastArgv, "--append-system-prompt") {
		t.Errorf("a shell got a note: %q", sh.boxes.lastArgv)
	}
}

// A name is said once, for the entry whose program runs: the image's before a tool's,
// a tool's before a later tool's and before a folder's.
func TestSpawnNoteNamesOnlyWhatRuns(t *testing.T) {
	r := libManager(t, "claude", account.DefaultResolved(""), libBundles(), []config.LibraryPick{pick("folder", "ops"), pick("folder", "own"), pick("tool", "helm"),
		pick("tool", "opentofu"), pick("tool", "opentofu-old"), pick("tool", "opentofu-older")})
	st := &fakeStoreTools{has: []string{"helm"}}
	st.set("helm", "1", 1, "helm", "helm-docs")
	st.set("opentofu", "1", 2, "tofu")
	st.set("opentofu-old", "1", 3, "tofu", "tofu-old")
	st.set("opentofu-older", "1", 4, "tofu")
	r.m.SetStoreTools(st)
	r.m.SetToolFolders(&fakeToolFolders{folders: []ToolFolder{{Name: "ops", Path: "/srv/ops", ID: folderID(5), Programs: []string{"tofu", "deploy.sh"}},
		{Name: "own", Path: "/srv/own", ID: folderID(6), Programs: []string{"helm-docs"}}}})
	r.spawn(t, "hello")
	want := pageGuidance + " Programs from the user's " + box.ToolFolderKind + "s: deploy.sh. From the CuliBox library for this project: tools helm (adds helm-docs), opentofu (runs as tofu), opentofu-old (adds tofu-old). " + libraryAskSentence
	if got := noteOf(t, r.boxes.lastArgv); got != want {
		t.Errorf("note = %q\nwant   %q", got, want)
	}
}

// The box image did not answer at the first look, and a folder's programs changed
// since: the note and the lines of the session are both of the last look.
func TestSpawnNoteIsOfTheLastLook(t *testing.T) {
	r := libManager(t, "claude", account.DefaultResolved(""), libBundles(), []config.LibraryPick{pick("folder", "ops"), pick("tool", "kctx")})
	st := &fakeStoreTools{}
	st.set("kctx", "1", 1, "kctx", "kns")
	st.onAsk = func(n int) {
		if n == 2 {
			st.mu.Lock()
			defer st.mu.Unlock()
			st.has = []string{"kctx"}
		}
	}
	r.m.SetStoreTools(st)
	folders := &fakeToolFolders{folders: []ToolFolder{{Name: "ops", Path: "/srv/ops", ID: folderID(5), Programs: []string{"old.sh"}}}}
	folders.onCheck = func(n int) {
		if n == 2 {
			folders.mu.Lock()
			defer folders.mu.Unlock()
			folders.folders = []ToolFolder{{Name: "ops", Path: "/srv/ops", ID: folderID(5), Programs: []string{"new.sh"}}}
		}
	}
	r.m.SetToolFolders(folders)
	s := r.spawn(t, "hello")
	want := pageGuidance + " Programs from the user's " + box.ToolFolderKind + "s: new.sh. From the CuliBox library for this project: tool kctx (adds kns). " + libraryAskSentence
	if got := noteOf(t, r.boxes.lastArgv); got != want {
		t.Errorf("note = %q\nwant   %q", got, want)
	}
	if want := []bundle.Drop{bundle.ToolShadowDrop("tool", "kctx", "kctx")}; !reflect.DeepEqual(s.Info().BundleDrops, want) {
		t.Errorf("lines %+v", s.Info().BundleDrops)
	}
}

// A tool that is turned off while a server still runs from it stays in the box: the
// box is the same one, only its programs cannot be run by name any more.
func TestToolOffKeepsTheBoxOfItsServer(t *testing.T) {
	look := func(picks ...config.LibraryPick) (key, path string) {
		st := &fakeStoreTools{mcp: []string{"kctx"}}
		st.set("kctx", "1", 1, "kctx")
		s := composeTools(toolSources{store: st}, append(picks, pick("mcp", "srv")), "", nil)
		path, err := s.pathValue()
		if err != nil {
			t.Fatal(err)
		}
		return s.key(), path
	}
	onKey, onPath := look(pick("tool", "kctx"))
	offKey, offPath := look()
	if onKey == "" || onKey != offKey {
		t.Errorf("the box is %q with the tool on and %q with it off", onKey, offKey)
	}
	if onPath == "" || offPath != "" {
		t.Errorf("path %q with the tool on and %q with it off", onPath, offPath)
	}
}

func TestToolsHashCoversBothSlices(t *testing.T) {
	key := func(picks ...config.LibraryPick) string {
		r, _ := storeRig(t, picks, opsFolder())
		r.spawn(t, "p", t.TempDir())
		if n, w := r.boxes.nameKey.Tools, r.boxes.lastKey.Tools; r.boxes.nameCalls > 0 && n != w {
			t.Errorf("the box is named for %q and made for %q", n, w)
		}
		return r.boxes.lastKey.Tools
	}
	folder := key(pick("folder", "ops"))
	one := key(pick("folder", "ops"), pick("tool", "tofu"))
	two := key(pick("folder", "ops"), pick("tool", "tofu"), pick("tool", "kctx"))
	if folder == "" || folder == one || one == two || one == key(pick("tool", "tofu")) {
		t.Errorf("keys %q, %q, %q", folder, one, two)
	}
	if again := key(pick("tool", "kctx"), pick("folder", "ops"), pick("tool", "tofu")); again != two {
		t.Errorf("the order of the ticks changed the box: %q, %q", again, two)
	}
}

func TestToolPathShadowing(t *testing.T) {
	st := &fakeStoreTools{has: []string{"helm", "jq"}}
	st.set("a", "1", 1, "helm", "one", "same")
	st.set("b", "1", 2, "same", "two")
	folders := &fakeToolFolders{folders: []ToolFolder{{Name: "ops", Path: "/srv/ops", BoxHas: []string{"jq"}, Programs: []string{"two", "helm", "jq", "own", "one", "two\n"}},
		{Name: "ops-again", Path: "/srv/ops", BoxHas: []string{"jq"}, Programs: []string{"own"}}, // the same folder: its own programs run
		{Name: "ops2", Path: "/srv/ops2", BoxHas: []string{"jq"}, Programs: []string{"own", "jq", "two\n"}}}}
	s := composeTools(toolSources{folders, st}, []config.LibraryPick{pick("folder", "ops"), pick("tool", "b"), pick("tool", "a")}, "", nil)
	want := []bundle.Drop{
		bundle.ToolShadowDrop("tool", "a", "helm"),     // the image has it
		bundle.ToolOtherDrop("tool", "b", "same", "a"), // a comes first
		bundle.ToolOtherDrop("folder", "ops", "one", "a"), bundle.ToolOtherDrop("folder", "ops", "two", "b"),
		bundle.ToolOtherDrop("folder", "ops2", "own", "ops"),
	}
	if got := s.shadows(); s.drops != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("drops %+v, shadows =\n%+v, want\n%+v", s.drops, got, want)
	}
	if len(s.parts) != 4 {
		t.Errorf("%d parts; a tool stays on the path for its other programs", len(s.parts))
	}
}

func TestSpawnToolVersionChangedBeforeWrap(t *testing.T) {
	for name, change := range map[string]func(st *fakeStoreTools){
		"uninstalled":                 func(st *fakeStoreTools) { st.set("tofu", "", 0) },
		"another version":             func(st *fakeStoreTools) { st.set("tofu", "1.12.6", 30, "tofu") },
		"another folder in its place": func(st *fakeStoreTools) { st.set("tofu", "1.12.5", 31, "tofu") },
	} {
		t.Run(name, func(t *testing.T) {
			r, st := storeRig(t, []config.LibraryPick{pick("folder", "ops"), pick("tool", "tofu")}, opsFolder())
			st.onAsk = func(n int) {
				if n == 2 {
					change(st)
				}
			}
			_, err := r.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()})
			if err == nil || err.Error() != "A tool of this project changed while the session started. Start it again." {
				t.Fatalf("err = %v", err)
			}
			if next, _, ok := box.NextOf(err); !ok || next != box.NextRetry || !errors.Is(err, box.ErrUnboxableWorkspace) {
				t.Errorf("err %#v: next %q; want a refusal the page shows with Try again", err, next)
			}
			if w, _, _ := r.boxes.counts(); w != 0 {
				t.Error("a box was made")
			}
			if _, held, _ := st.counts(); held != 0 || len(r.tools.holds()) != 0 {
				t.Errorf("a refused spawn still holds %d answers and %v", held, r.tools.holds())
			}
		})
	}
	// The folder that failed keeps its own words, with a tool beside it.
	r, _ := storeRig(t, []config.LibraryPick{pick("folder", "ops"), pick("tool", "tofu")}, opsFolder())
	r.tools.onCheck = func(n int) {
		if n == 2 {
			r.tools.set()
		}
	}
	if _, err := r.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()}); !errors.Is(err, errToolsChanged) {
		t.Errorf("a folder that changed: %v", err)
	}
	// What a session has of a tool it had at both looks is the last one's identity,
	// also when only one of them knew it (a box VM reads it itself).
	r, st := storeRig(t, []config.LibraryPick{pick("tool", "tofu")})
	st.tools["tofu"] = library.InstalledTool{ToolVersion: library.ToolVersion{Entry: "tofu", Vid: "1.12.5", Host: toolHost("tofu", "1.12.5")}, Programs: []string{"tofu"}}
	st.onAsk = func(n int) {
		if n == 2 {
			st.set("tofu", "1.12.5", 31, "tofu")
		}
	}
	r.spawn(t, "p", t.TempDir())
	if ms := toolMounts(r.boxes.lastRO, toolHost("tofu", "1.12.5")); !reflect.DeepEqual(ms, []box.Mount{storeMount("tofu", "1.12.5", 31)}) {
		t.Errorf("mounts = %+v", ms)
	}
}

// From the first check until the record is written the version is held; from then
// on the record keeps it.
func TestSessionRecordsToolVersions(t *testing.T) {
	r, st := storeRig(t, []config.LibraryPick{pick("tool", "tofu"), pick("tool", "kctx"), pick("folder", "ops")}, opsFolder())
	side := filepath.Join(t.TempDir(), "sessions.json")
	if err := errors.Join(r.m.SetSidecarPath(side), r.m.Reconcile()); err != nil {
		t.Fatal(err)
	}
	r.boxes.onWrap = func() {
		if _, held, _ := st.counts(); held == 0 || r.m.KeepsTool("tofu", "1.12.5") {
			t.Errorf("before the record: %d answers held", held)
		}
	}
	s := r.spawn(t, "p", t.TempDir())
	var rec map[string]sessionMeta
	if b, err := os.ReadFile(side); err != nil || json.Unmarshal(b, &rec) != nil || !slices.Equal(rec[s.ID].Tools, []string{"kctx@0.9-ab", "tofu@1.12.5"}) {
		t.Fatalf("the record holds %+v, %v", rec[s.ID], err)
	}
	for v, want := range map[[2]string]bool{{"tofu", "1.12.5"}: true, {"kctx", "0.9-ab"}: true, {"tofu", "1.12"}: false, {"tofu", "1.12.6"}: false, {"ops", ""}: false} {
		if got := r.m.KeepsTool(v[0], v[1]); got != want {
			t.Errorf("KeepsTool(%v) = %v", v, got)
		}
	}

	// A failed start lets go and records nothing.
	r.boxes.onWrap = nil
	r.boxes.wrapErr = errors.New("no")
	if _, err := r.m.Spawn(launcher.SpawnSpec{Agent: "p", Cwd: t.TempDir()}); err == nil {
		t.Fatal("it started")
	}
	if _, held, _ := st.counts(); held != 0 {
		t.Errorf("%d answers held after a failed start", held)
	}

	// The end of the session frees them, and the store is told after that.
	var free atomic.Bool
	st.mu.Lock()
	st.onEnded = func() {
		if !r.m.KeepsTool("tofu", "1.12.5") {
			free.Store(true)
		}
	}
	st.mu.Unlock()
	if err := r.m.Kill(s.ID); err != nil {
		t.Fatal(err)
	}
	if !free.Load() {
		t.Error("the store was not told once the versions were free")
	}
}

// An agent that ends by itself keeps its record for a while: the version is free
// all the same.
func TestToolVersionFreeOnceTheAgentExits(t *testing.T) {
	l := toolLauncher{picks: []config.LibraryPick{pick("tool", "tofu")}}
	l.argv, l.runtime = []string{"sh", "-c", "exit 0"}, config.RuntimeBox
	r := toolManager(t, l, nil)
	st := &fakeStoreTools{}
	st.set("tofu", "1.12.5", 21, "tofu")
	free := make(chan bool, 1)
	if err := errors.Join(r.m.SetSidecarPath(filepath.Join(t.TempDir(), "sessions.json")), r.m.Reconcile()); err != nil {
		t.Fatal(err)
	}
	st.onEnded = func() { free <- !r.m.KeepsTool("tofu", "1.12.5") } // from here: Reconcile says it once too
	r.m.SetStoreTools(st)
	s := r.spawn(t, "p", t.TempDir())
	select {
	case ok := <-free:
		if _, there := r.m.sidecar.all()[s.ID]; !ok || !there {
			t.Errorf("free %v, record there %v", ok, there)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the store was not told")
	}
}

// Before Reconcile nobody knows what runs, so everything stays. After it a record
// without an end counts as running when its agent does, also one whose session
// could not be attached.
func TestKeepsToolAfterARestart(t *testing.T) {
	side := filepath.Join(t.TempDir(), "sessions.json")
	if err := os.WriteFile(side, []byte(`{
		"p-1":{"agent":"p","runtime":"box","box":"b","tools":["tofu@1"]},
		"p-2":{"agent":"p","runtime":"box","box":"b","tools":["kctx@1"]},
		"p-3":{"agent":"p","runtime":"box","box":"b","tools":["old@1"],"ended_at":"2026-12-01T00:00:00Z"},
		"p-4":{"agent":"p","runtime":"box","box":"b","tools":["off@1"],"stopped_at":"2026-12-01T00:00:00Z"},
		"p-5":{"agent":"p","runtime":"box","box":"b","tools":["left@1"],"left":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	be := newFakeBackend()
	be.seedLive("p-1")
	m := NewManager(toolLauncher{}, failingAttachBackend{be}, 1<<10, time.Minute)
	st := &fakeStoreTools{}
	m.SetStoreTools(st)
	if !m.KeepsTool("any", "1") {
		t.Error("without records nobody knows what runs, so everything stays")
	}
	if err := m.SetSidecarPath(side); err != nil {
		t.Fatal(err)
	}
	keeps := func(when string, want ...string) {
		t.Helper()
		var got []string
		for _, n := range []string{"tofu", "kctx", "old", "off", "left"} {
			if m.KeepsTool(n, "1") {
				got = append(got, n)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: kept %q, want %q", when, got, want)
		}
	}
	keeps("before Reconcile", "tofu", "kctx", "old", "off", "left")
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	keeps("after Reconcile", "tofu") // p-2's agent did not survive, p-5 has no row
	if _, _, ended := st.counts(); ended == 0 {
		t.Error("the store was not told that it can look again")
	}
}

// A session that was found without its record has a box nobody knows the tools of:
// while its agent lives nothing is removed, after another restart too.
func TestKeepsEveryToolOfASessionWithoutARecord(t *testing.T) {
	side := filepath.Join(t.TempDir(), "sessions.json")
	be := newFakeBackend()
	be.seedLive("p-1")
	for _, when := range []string{"found", "found again"} {
		m := NewManager(toolLauncher{}, failingAttachBackend{be}, 1<<10, time.Minute)
		if err := errors.Join(m.SetSidecarPath(side), m.Reconcile()); err != nil {
			t.Fatal(err)
		}
		if !m.KeepsTool("any", "1") {
			t.Errorf("%s: a version of its box can go", when)
		}
		m.sidecar.setEndedAt("p-1", time.Now())
		if m.KeepsTool("any", "1") {
			t.Errorf("%s: everything stays after its end", when)
		}
		m.sidecar.mu.Lock()
		md := m.sidecar.m["p-1"]
		m.sidecar.mu.Unlock()
		md.EndedAt = nil
		m.sidecar.put("p-1", md)
	}
}

// What the box image has can be known only at the last look: the first one asks
// while the box VM is still stopped.
func TestSpawnShadowLinesOfTheLastLook(t *testing.T) {
	r, st := storeRig(t, []config.LibraryPick{pick("tool", "kctx"), pick("tool", "early"), pick("folder", "ops"), pick("folder", "late")}, opsFolder())
	// Neither of these was there at the first look, so neither is in the box.
	r.tools.onCheck = func(n int) {
		if n == 2 {
			r.tools.mu.Lock()
			defer r.tools.mu.Unlock()
			r.tools.folders = []ToolFolder{opsFolder(), {Name: "late", Path: "/srv/late", ID: folderID(41), Programs: []string{"kctx"}}}
		}
	}
	st.onAsk = func(n int) {
		if n == 2 {
			st.set("early", "1", 40, "kctx")
			st.mu.Lock()
			defer st.mu.Unlock()
			st.has = []string{"kns"}
		}
	}
	s := r.spawn(t, "p", t.TempDir())
	if want := []bundle.Drop{{Kind: "tool", Name: "early", Entry: "early", Code: bundle.CodeNotInLibrary, Reason: library.ReasonNotInLibrary}, bundle.ToolShadowDrop("tool", "kctx", "kns")}; !reflect.DeepEqual(s.Info().BundleDrops, want) {
		t.Errorf("drops = %+v", s.Info().BundleDrops)
	}
}

// A copy of a folder hides each program of the other: not one line for each.
func TestToolPathShadowLinesAreBounded(t *testing.T) {
	var programs []string
	for i := range 3 * maxShadowLines {
		programs = append(programs, fmt.Sprintf("p%03d", i))
	}
	s := toolSet{folders: []ToolFolder{{Name: "a", Path: "/a", Programs: programs}, {Name: "b", Path: "/b", Programs: programs}}}
	if got := s.shadows(); len(got) != maxShadowLines || got[0] != bundle.ToolOtherDrop("folder", "b", "p000", "a") {
		t.Errorf("%d lines, first %+v", len(got), got[:min(1, len(got))])
	}
}

// The store and the folders are asked at the same time: a preview has one limit
// for both.
func TestPreviewAsksBothSourcesAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := &fakeStoreTools{onAsk: func(int) { time.Sleep(3 * time.Second) }}
		f := &fakeToolFolders{onCheck: func(int) { time.Sleep(3 * time.Second) }}
		from := time.Now()
		PreviewTools(f, st, []config.LibraryPick{pick("folder", "ops"), pick("tool", "x")}, nil)
		if got := time.Since(from); got != 3*time.Second {
			t.Errorf("a preview took %v", got)
		}
	})
}

func TestPreviewLibraryShowsToolLines(t *testing.T) {
	st := &fakeStoreTools{has: []string{"kns"}, mcp: []string{"srv"}}
	st.set("tofu", "", 0)
	st.set("kctx", "1", 5, "kctx", "kns")
	f := &fakeToolFolders{folders: []ToolFolder{opsFolder()}}
	pv := PreviewTools(f, st, []config.LibraryPick{pick("folder", "ops"), pick("tool", "tofu"), pick("tool", "kctx"), pick("mcp", "x")}, nil)
	if pv.MCP["srv"].Drop.Code != bundle.CodeToolMissing {
		t.Errorf("for its MCP servers: %+v", pv.MCP)
	}
	if want := []library.LoadedTool{{Name: "kctx", Programs: []string{"kctx", "kns"}, BoxHas: []string{"kns"}}}; !reflect.DeepEqual(pv.Tools, want) {
		t.Errorf("tools = %+v", pv.Tools)
	}
	if !reflect.DeepEqual(pv.Folders, []ToolFolder{opsFolder()}) {
		t.Errorf("folders = %+v", pv.Folders)
	}
	if want := []bundle.Drop{bundle.ToolDrop("tofu", bundle.CodeToolMissing), bundle.ToolShadowDrop("tool", "kctx", "kns")}; !reflect.DeepEqual(pv.LeftOut, want) {
		t.Errorf("left out = %+v, want %+v", pv.LeftOut, want)
	}
	if _, held, _ := st.counts(); held != 0 || len(f.holds()) != 0 {
		t.Errorf("a preview holds %d answers and %v", held, f.holds())
	}
}
