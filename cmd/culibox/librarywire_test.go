package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/web"
)

var _ web.LibraryService = libraryService{}

// The service itself is the web layer's "Add from this machine".
var _ web.LibraryHostService = (*library.Service)(nil)

func writeLibFile(t *testing.T, dataDir, body string) {
	t.Helper()
	d := filepath.Join(dataDir, library.DirName)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, library.FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestNewLibraryWiring(t *testing.T) {
	data, state := t.TempDir(), t.TempDir()
	st, svc, sess, err := newLibrary(data, state, nil, func() []string { return []string{"browser-tools"} })
	if err != nil {
		t.Fatal(err)
	}
	if st == nil || svc == nil {
		t.Fatal("store or service is nil")
	}
	if want := filepath.Join(state, "library-sessions"); sess.Root != want {
		t.Errorf("Sessions.Root = %q, want %q", sess.Root, want)
	}
	// The fetch folder is made inside the library folder, under the data dir.
	tmp := filepath.Join(data, "library", "tmp")
	if fi, err := os.Lstat(tmp); err != nil || !fi.IsDir() {
		t.Fatalf("fetch folder %s: %v", tmp, err)
	}
	// The image's servers are reserved names.
	reserved := strings.Join(st.Reserved(), ",")
	for _, n := range []string{"browser-tools", "grafana"} {
		if !strings.Contains(reserved, n) {
			t.Errorf("%q is not reserved: %s", n, reserved)
		}
	}
	// What the store lists includes the shipped entries.
	if len(libraryService{st, svc}.List()) == 0 {
		t.Error("no shipped entries listed")
	}
}

// The store opens on an absolute data dir even when given a relative one.
func TestNewLibraryMakesTheDataDirAbsolute(t *testing.T) {
	base := t.TempDir()
	t.Chdir(base)
	if _, _, _, err := newLibrary("rel-data", base, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "rel-data", "library", "tmp")); err != nil {
		t.Fatal(err)
	}
}

// A library.json from a newer CuliBox does not stop the wiring: the store
// lists the shipped entries and refuses writes, and the boot logs why once.
func TestNewLibraryNewerFileReadsOnly(t *testing.T) {
	data := t.TempDir()
	writeLibFile(t, data, `{"version":99,"entries":[]}`)
	st, svc, _, err := newLibrary(data, t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	libraryBootSweep(st, svc, data, func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) })
	if len(lines) != 1 || !strings.Contains(lines[0], "newer CuliBox") {
		t.Fatalf("log lines = %q", lines)
	}
	if !libraryKnown(st)("mcp", "grafana") {
		t.Error("shipped entry unknown")
	}
	// The wiring's web adapter answers the refusal.
	if err := (libraryService{st, svc}).LoadErr(); err == nil {
		t.Error("LoadErr is nil")
	}
}

// A store that cannot open is an error from newLibrary: the caller leaves
// srv.Library nil and the spawn without hooks.
func TestNewLibraryFailsWhenTheFolderIsAFile(t *testing.T) {
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, library.DirName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, svc, _, err := newLibrary(data, t.TempDir(), nil, nil); err == nil || st != nil || svc != nil {
		t.Fatalf("newLibrary = %v, %v, %v", st, svc, err)
	}
}

func TestClearLibraryTmp(t *testing.T) {
	data := t.TempDir()
	if _, _, _, err := newLibrary(data, t.TempDir(), nil, nil); err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(data, "library")
	tmp := filepath.Join(lib, "tmp")
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(keep, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"fetch-123/objects", "found-456/skill"} {
		if err := os.MkdirAll(filepath.Join(tmp, d), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tmp, d, "f"), []byte("x"), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(tmp, "found-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "other"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := clearLibraryTmp(lib); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"fetch-123", "found-456", "found-link"} {
		if _, err := os.Lstat(filepath.Join(tmp, gone)); !os.IsNotExist(err) {
			t.Errorf("%s is still there (%v)", gone, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(tmp, "other")); err != nil {
		t.Errorf("an unrelated file was removed: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("a link's target was removed: %v", err)
	}
}

// A link where the folder belongs is refused and followed nowhere.
func TestClearLibraryTmpRefusesALink(t *testing.T) {
	lib := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(outside, "fetch-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(lib, "tmp")); err != nil {
		t.Fatal(err)
	}
	if err := clearLibraryTmp(lib); err == nil {
		t.Error("a linked tmp folder was accepted")
	}
	if _, err := os.Stat(filepath.Join(outside, "fetch-1")); err != nil {
		t.Errorf("the link's target was touched: %v", err)
	}
	if err := ensureLibraryTmp(lib); err == nil {
		t.Error("ensureLibraryTmp accepted a link")
	}
}

// Boot: the leftovers of an earlier run go, the version folder no entry owns
// goes, and every left-out row is logged.
func TestLibraryBootSweep(t *testing.T) {
	data := t.TempDir()
	writeLibFile(t, data, `{"version":1,"entries":[{"name":"grafana","kind":"mcp","origin":"added","source":{"type":"url","url":"https://a.example.com"}}]}`)
	st, svc, _, err := newLibrary(data, t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.LeftOut()) != 1 || st.LoadErr() != nil {
		t.Fatalf("the store left out %v, LoadErr %v", st.LeftOut(), st.LoadErr())
	}
	lib := filepath.Join(data, "library")
	orphan := filepath.Join(lib, "versions", "skill", "ghost", "abc")
	if err := os.MkdirAll(orphan, 0o700); err != nil {
		t.Fatal(err)
	}
	left := filepath.Join(lib, "tmp", "found-old")
	if err := os.MkdirAll(left, 0o700); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	libraryBootSweep(st, svc, data, func(f string, a ...any) { fmt.Fprintf(&buf, f+"\n", a...) })
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Errorf("orphan version folder is still there: %v", err)
	}
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Errorf("fetch leftover is still there: %v", err)
	}
	if !strings.Contains(buf.String(), "library: grafana is now a name CuliBox uses") {
		t.Errorf("log = %q", buf.String())
	}
}

type countSweep struct{ n atomic.Int64 }

func (c *countSweep) Sweep() { c.n.Add(1) }

// The timer sweeps, and after stop it sweeps no more and its goroutine is gone.
func TestStartLibrarySweepStops(t *testing.T) {
	c := &countSweep{}
	stop := startLibrarySweep(c, 5*time.Millisecond)
	deadline := time.Now().Add(5 * time.Second)
	for c.n.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if c.n.Load() < 2 {
		t.Fatal("the timer never swept")
	}
	stop()
	at := c.n.Load()
	time.Sleep(60 * time.Millisecond)
	if c.n.Load() != at {
		t.Errorf("swept after stop: %d -> %d", at, c.n.Load())
	}
	stop() // twice is harmless
}

// awaitShutdown runs StopLibrary.
func TestAwaitShutdownStopsTheLibrarySweep(t *testing.T) {
	var steps []string
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	awaitShutdown(stop, shutdownSteps{
		DetachAll:     func() int { return 0 },
		StopAnalytics: func() {},
		StopLibrary:   func() { steps = append(steps, "library") },
		ShutdownHTTP:  func(context.Context) error { steps = append(steps, "http"); return nil },
	}, func(string, ...any) {})
	if got := strings.Join(steps, ","); got != "library,http" {
		t.Errorf("steps = %s", got)
	}
}

func TestLibraryLiveListsEveryBoxedSession(t *testing.T) {
	got := libraryLive(map[string]string{"s1": "ab-box-aaaaaaaaaaaa", "s2": "ab-box-aaaaaaaaaaaa", "s3": "ab-box-bbbbbbbbbbbb", "host": ""})
	if len(got) != 2 || !got["ab-box-aaaaaaaaaaaa"]["s1"] || !got["ab-box-aaaaaaaaaaaa"]["s2"] || !got["ab-box-bbbbbbbbbbbb"]["s3"] {
		t.Fatalf("libraryLive = %v", got)
	}
}

// The boot sweep keeps the folder of every live boxed session's box, whether
// or not the session has Library content, and removes the folder of a box with
// no live session.
func TestLibrarySweepKeepsLiveBoxFolders(t *testing.T) {
	data, state := t.TempDir(), t.TempDir()
	_, _, sess, err := newLibrary(data, state, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	liveBox, deadBox := "ab-box-0123456789ab", "ab-box-ba9876543210"
	for _, b := range []string{liveBox, deadBox} {
		if _, err := sess.BoxMount(b); err != nil {
			t.Fatal(err)
		}
	}
	// A live session with no folder of its own (no Library content), and a stale
	// session folder of the live box.
	if err := os.Mkdir(filepath.Join(sess.Root, liveBox, "stale"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := sess.Sweep(libraryLive(map[string]string{"live-1": liveBox, "host-1": ""})); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sess.Root, liveBox)); err != nil {
		t.Errorf("a live box's folder was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sess.Root, liveBox, "stale")); !os.IsNotExist(err) {
		t.Errorf("a stale session folder stayed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sess.Root, deadBox)); !os.IsNotExist(err) {
		t.Errorf("a dead box's folder stayed: %v", err)
	}
}

// The bundle probes the Library's shipped programs and the launcher that runs
// them, with or without token entries, once each.
func TestBundleEntryCommands(t *testing.T) {
	has := func(cmds []string, c string) int {
		n := 0
		for _, x := range cmds {
			if x == c {
				n++
			}
		}
		return n
	}
	for _, ts := range [][]config.StaticToken{nil, {{Name: "t", MCP: &config.TokenMCP{Command: "mcp-x"}}}} {
		cmds := bundleEntryCommands(ts)
		if has(cmds, bundle.EntryLauncher) != 1 {
			t.Errorf("%v: launcher count %d", cmds, has(cmds, bundle.EntryLauncher))
		}
		for _, c := range library.ShippedCommands() {
			if has(cmds, c) != 1 {
				t.Errorf("%v: %s count %d", cmds, c, has(cmds, c))
			}
		}
		if len(ts) > 0 && has(cmds, "mcp-x") != 1 {
			t.Errorf("%v: the token entry's command is missing", cmds)
		}
	}
}

// The bundle's image probe asks about the stored plugins' programs too, read
// from the store each time; with the Library off there is nothing to ask.
func TestLibraryPluginCommands(t *testing.T) {
	if libraryPluginCommands(nil) != nil {
		t.Fatal("no store, no func")
	}
	st, _, _, err := newLibrary(t.TempDir(), t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := libraryPluginCommands(st)
	if f == nil || len(f()) != 0 {
		t.Fatalf("a store with no plugin asks about nothing")
	}
}

func TestLibraryKnown(t *testing.T) {
	st, _, _, err := newLibrary(t.TempDir(), t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	known := libraryKnown(st)
	if !known("mcp", "grafana") || known("mcp", "nope") || known("skill", "grafana") {
		t.Error("libraryKnown")
	}
}

type fakeLibHooks struct {
	picks     []config.LibraryPick
	bs        config.Bindings
	broker    bool
	pluginsAt string
	tools     map[string]library.MCPTool
	set       library.SessionSet
}

func (f *fakeLibHooks) Resolve(p []config.LibraryPick, bs config.Bindings, _ string, broker bool, pluginsAt string, tools map[string]library.MCPTool) library.SessionSet {
	f.picks, f.bs, f.broker, f.pluginsAt, f.tools = p, bs, broker, pluginsAt, tools
	return f.set
}
func (f *fakeLibHooks) Sessions() library.Sessions         { return library.Sessions{} }
func (f *fakeLibHooks) HostSessions() library.HostSessions { return library.HostSessions{} }

// The preview resolves the project's picks with its draft bindings and whether
// the broker runs; with the bundle off its source is a nil interface.
func TestLibraryPreviewFunc(t *testing.T) {
	h := &fakeLibHooks{set: library.SessionSet{Skills: []library.SkillCopy{{Name: "pre-flight"}}}}
	var drafted config.AgentConfig
	bs := config.Bindings{Tokens: []config.StaticToken{{Name: "tok"}}}
	var src session.LibraryPreviewer // the bundle is off: a nil interface
	f := libraryPreviewFunc(func(p config.AgentConfig) config.Bindings { drafted = p; return bs }, h, src, nil, nil, true)
	p := config.AgentConfig{Name: "p", Bin: "claude", Library: []config.LibraryPick{{Kind: "skill", Name: "pre-flight"}}}
	pv, err := f("p", account.Resolved{IsDefault: true}, p)
	if err != nil {
		t.Fatal(err)
	}
	if drafted.Name != "p" || len(h.picks) != 1 || h.picks[0].Name != "pre-flight" || len(h.bs.Tokens) != 1 {
		t.Errorf("drafted %q, picks %v, bindings %v", drafted.Name, h.picks, h.bs)
	}
	if len(pv.Skills) != 1 || pv.Skills[0] != "pre-flight" || !h.broker {
		t.Errorf("preview = %+v, broker %v", pv, h.broker)
	}
	if _, err := libraryPreviewFunc(func(config.AgentConfig) config.Bindings { return bs }, h, src, nil, nil, false)("p", account.Resolved{IsDefault: true}, p); err != nil || h.broker {
		t.Errorf("without a broker: %v, broker %v", err, h.broker)
	}
}

// A host without git turns off only adding skills from a repository: the
// store, the shipped entries and the service stay, and a repository check
// answers the generic failure (the web layer's line), not "not found".
func TestNewLibraryWithoutGitKeepsTheRest(t *testing.T) {
	t.Setenv("PATH", "")
	data := t.TempDir()
	var st *library.Store
	var svc *library.Service
	var sess library.Sessions
	var err error
	logs := captureLog(t, func() { st, svc, sess, err = newLibrary(data, t.TempDir(), nil, nil) })
	if err != nil || st == nil || svc == nil || sess.Root == "" {
		t.Fatalf("newLibrary = %v, %v, %v", st, svc, err)
	}
	var shipped []string
	for _, e := range (libraryService{st, svc}).List() {
		shipped = append(shipped, string(e.Kind)+"/"+e.Name)
	}
	if !strings.Contains(strings.Join(shipped, ","), "mcp/grafana") {
		t.Errorf("shipped entries = %v", shipped)
	}
	if !libraryKnown(st)("mcp", "grafana") || st.LoadErr() != nil {
		t.Error("the store is not intact")
	}
	// The fetch is off, and the host log says so: with a public repository
	// address the probe would reach the network, so the answer (ErrFetchOff) is
	// read from the library's own tests; here the service must still be one the
	// web layer can call without a panic.
	if !strings.Contains(logs, "adding skills from a repository is off") {
		t.Errorf("the log does not say the fetch is off: %q", logs)
	}
	if _, err := svc.Check(context.Background(), library.CheckRequest{Address: "http://not-https.example.com/x"}); err == nil {
		t.Error("an http address was accepted")
	}
}

// A <data>/library/tmp that is a file, not a folder, turns off the same part
// and nothing else: the store and the service still come up, the log says why.
func TestNewLibraryWithABadTmpKeepsTheRest(t *testing.T) {
	data := t.TempDir()
	if err := os.MkdirAll(filepath.Join(data, library.DirName), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, library.DirName, libraryTmpDir), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var st *library.Store
	var svc *library.Service
	var sess library.Sessions
	var err error
	logs := captureLog(t, func() { st, svc, sess, err = newLibrary(data, t.TempDir(), nil, nil) })
	if err != nil || st == nil || svc == nil || sess.Root == "" {
		t.Fatalf("newLibrary = %v, %v, %v", st, svc, err)
	}
	if !libraryKnown(st)("mcp", "grafana") || st.LoadErr() != nil {
		t.Error("the store is not intact")
	}
	if !strings.Contains(logs, "adding skills from a repository is off") || !strings.Contains(logs, "not a real folder") {
		t.Errorf("the log does not say why the fetch is off: %q", logs)
	}
}

// The session folders' root carries the pipe script, so the hooks write it:
// a session's folder lands with the broker's script beside it in its box's
// folder, and it is the embedded one, byte for byte.
func TestLibraryWirePipeScript(t *testing.T) {
	_, _, sess, err := newLibrary(t.TempDir(), t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(sess.PipeScript, broker.MCPScript()) || len(sess.PipeScript) == 0 {
		t.Fatalf("PipeScript is %d bytes, want the broker's script (%d)", len(sess.PipeScript), len(broker.MCPScript()))
	}
	hooks := newLibraryHooks(nil, sess, nil, nil)
	if _, err := hooks.Sessions().Write("ab-box-0123456789ab", "claude-1", library.Folder{Skills: ".claude/skills", Plugins: "plugins"}, nil, nil, []byte(`{"mcpServers":{}}`)); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(sess.Root, "ab-box-0123456789ab", library.PipeScriptName))
	if err != nil || !bytes.Equal(got, broker.MCPScript()) {
		t.Fatalf("the box's pipe script: %d bytes, %v", len(got), err)
	}
}

// The spawn hooks carry the live token set and the same store-locked func the
// session manager gets: a bearer entry loads while the store is open, and is
// left out as "credential store locked" the moment it is not; until the token
// holder is filled, the hooks read no tokens.
func TestLibraryWireStoreLocked(t *testing.T) {
	st, _, sess, err := newLibrary(t.TempDir(), t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	e := library.Entry{Name: "kb", Kind: library.KindMCP, Origin: library.OriginAdded,
		Source: library.Source{Type: "url", URL: "https://kb.example.com/mcp"},
		Needs:  library.Needs{Auth: library.AuthBearer, Token: "kb-tok", Hosts: []string{"kb.example.com"}},
		Added:  &library.Added{At: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC), By: "web"}}
	if err := st.Add(e, "", "web"); err != nil {
		t.Fatal(err)
	}
	tok := config.StaticToken{Name: "kb-tok", Value: config.KeyRef{Type: "store", ID: "v1"}, Env: []string{"KB_TOKEN"},
		Egress: []config.TokenEgress{{Host: "kb.example.com"}}}
	var holder atomic.Pointer[tokenSet]
	var locked atomic.Bool
	hooks := newLibraryHooks(st, sess, libraryTokenFunc(&holder), locked.Load)
	picks := []config.LibraryPick{{Kind: "mcp", Name: "kb"}}
	resolve := func() library.SessionSet {
		return hooks.Resolve(picks, config.Bindings{}, "agentbox-env", true, "", nil)
	}
	drop := func(s library.SessionSet) string {
		if len(s.Drops) != 1 {
			return ""
		}
		return s.Drops[0].Code
	}

	if got := resolve(); len(got.Grants) != 0 || drop(got) != bundle.CodeCredential {
		t.Fatalf("before the broker: %+v, want left out for a token", got)
	}
	ts := &tokenSet{}
	ts.Set([]config.StaticToken{tok})
	holder.Store(ts)
	if got := resolve(); len(got.Grants) != 1 || len(got.MCP) != 1 || len(got.Drops) != 0 {
		t.Fatalf("with the token set and the store open: %+v", got)
	}
	locked.Store(true)
	if got := resolve(); len(got.Grants) != 0 || drop(got) != bundle.CodeStoreLocked {
		t.Fatalf("store locked: %+v, want left out as store locked", got)
	}
	// A credential save swaps the set: a token removed since is seen at once.
	locked.Store(false)
	ts.Set(nil)
	if got := resolve(); len(got.Grants) != 0 || drop(got) != bundle.CodeCredential {
		t.Fatalf("token removed: %+v", got)
	}
}

// The service's token resolver is the broker's own (credref.Default): it
// trims one trailing newline of a file-stored value (a value Go would refuse
// as a header otherwise), and a nil store refuses a store reference instead of
// panicking through a typed-nil interface.
func TestLibraryTokenResolver(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tok")
	if err := os.WriteFile(path, []byte("abc123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := libraryTokenResolver(nil)
	v, err := r(config.KeyRef{Type: "file", Path: path})
	if err != nil || string(v) != "abc123" {
		t.Fatalf("file value = %q, %v, want the value without its newline", v, err)
	}
	if v, err := r(config.KeyRef{Type: "store", ID: "x"}); err == nil || len(v) != 0 || !errors.Is(err, credref.ErrStoreNotConfigured) {
		t.Fatalf("nil store: %q, %v, want ErrStoreNotConfigured", v, err)
	}
}

// With the Library or the broker off, the token wiring does nothing (no panic).
func TestWireLibraryTokensNilSafe(t *testing.T) {
	wireLibraryTokens(nil, &tokenSet{}, nil)
	_, svc, _, err := newLibrary(t.TempDir(), t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	wireLibraryTokens(svc, nil, nil)
	wireLibraryTokens(svc, &tokenSet{}, nil)
}

// The token func reads the holder at every call: empty before the broker, the
// broker's set after, and a later swap of that set at once.
func TestLibraryTokenFunc(t *testing.T) {
	var holder atomic.Pointer[tokenSet]
	f := libraryTokenFunc(&holder)
	if got := f(); len(got) != 0 {
		t.Fatalf("before the broker: %v", got)
	}
	ts := &tokenSet{}
	ts.Set([]config.StaticToken{{Name: "a"}})
	holder.Store(ts)
	if got := f(); len(got) != 1 || got[0].Name != "a" {
		t.Fatalf("after: %v", got)
	}
	ts.Set([]config.StaticToken{{Name: "a"}, {Name: "b"}})
	if got := f(); len(got) != 2 {
		t.Fatalf("after a credential save: %v", got)
	}
}

// Library slice 2 (B5): the start writes the record once, naming every
// account whose tick is on (the default account, on with no stored tick, and
// an inheriting named account); a later start, ticks changed, writes nothing.
// The web counter answers for the recorded accounts only.
func TestRecordLibraryNotCarriedAtStart(t *testing.T) {
	data := t.TempDir()
	home := t.TempDir()
	src := filepath.Join(home, ".claude")
	if err := os.MkdirAll(filepath.Join(src, "skills", "deploy"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "skills", "deploy", "SKILL.md"), []byte("---\nname: deploy\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	_, svc, _, err := newLibrary(data, t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	bm, err := bundle.New(bundle.Options{Source: src, Root: filepath.Join(t.TempDir(), "bundles"),
		MCPFile: filepath.Join(home, ".claude.json"), HostHome: home})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetHost(bm.HostSetup)
	accts, err := account.Open(filepath.Join(data, "accounts.json"), data, src)
	if err != nil {
		t.Fatal(err)
	}
	defer accts.Close()
	for _, a := range []account.Account{
		{Name: "work", Provider: account.ProviderClaude, InheritPersonal: true},
		{Name: "solo", Provider: account.ProviderClaude},
	} {
		if _, err := accts.Create(a); err != nil {
			t.Fatal(err)
		}
	}
	var logs []string
	logf := func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	recordLibraryNotCarried(svc, accts, logf)
	p := filepath.Join(data, library.DirName, library.NotCarriedFile)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("no record: %v (logs %q)", err, logs)
	}
	if !strings.Contains(string(b), `"default",`) || !strings.Contains(string(b), `"work"`) || strings.Contains(string(b), `"solo"`) ||
		!strings.Contains(string(b), `"deploy"`) {
		t.Fatalf("record = %s", b)
	}
	count := libraryNotCarriedFunc(svc)
	if c, ok := count("work"); !ok || c != (library.NotCarriedCounts{Skills: 1}) {
		t.Fatalf("work: %+v %v", c, ok)
	}
	if _, ok := count("solo"); ok {
		t.Fatal("solo is not in the record")
	}
	if _, err := accts.SetDefaultInherit(false); err != nil {
		t.Fatal(err)
	}
	recordLibraryNotCarried(svc, accts, logf)
	if again, _ := os.ReadFile(p); string(again) != string(b) {
		t.Fatalf("a later start rewrote the record:\n%s", again)
	}
	if len(logs) != 1 {
		t.Fatalf("logs = %q", logs)
	}
}

// The Host sessions' folder is the real hooks' own, beside the boxes' one, and the
// macOS box VM is never handed it (#485).
func TestLibraryHostSessionsFolder(t *testing.T) {
	state := t.TempDir()
	boxes := library.Sessions{Root: filepath.Join(state, "library-sessions")}
	h := newLibraryHooks(nil, boxes, nil, nil)
	want := filepath.Join(state, "library-host-sessions")
	if got := h.HostSessions().Root; got != want {
		t.Fatalf("root %q, want %q", got, want)
	}
	for _, m := range boxvm.DataMounts(state) {
		if m.Location == want || strings.HasPrefix(want, m.Location+"/") {
			t.Fatalf("the VM shares %s, which shows the Host copies", m.Location)
		}
	}
}

func TestSweepLibraryHostNeedsToKnowWhatRuns(t *testing.T) {
	hs := library.HostSessions{Root: filepath.Join(t.TempDir(), "library-host-sessions")}
	for _, id := range []string{"p-1", "p-2"} {
		if err := os.MkdirAll(filepath.Join(hs.Root, id), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	left := func() (names []string) {
		ents, err := os.ReadDir(hs.Root)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			names = append(names, e.Name())
		}
		return names
	}
	if err := sweepLibraryHost(hs, nil, false); err != nil || len(left()) != 2 {
		t.Fatalf("nobody knew what runs: %v, left %v", err, left())
	}
	if err := sweepLibraryHost(hs, map[string]bool{"p-1": true}, true); err != nil || !slices.Equal(left(), []string{"p-1"}) {
		t.Fatalf("one runs: %v, left %v", err, left())
	}
}

func TestLibraryHostPreviewReadsTheRightFolders(t *testing.T) {
	home, cwd, acctDir, other := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	src := filepath.Join(t.TempDir(), "files")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("---\nname: notes\n---\nGo.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	inv, err := library.BuildInventory(src)
	if err != nil {
		t.Fatal(err)
	}
	hooks := &fakeLibHooks{set: library.SessionSet{Skills: []library.SkillCopy{{Name: "notes", Dir: src, Inventory: &inv}}}}
	p := config.AgentConfig{Name: "p", Bin: "claude", Library: []config.LibraryPick{{Kind: "skill", Name: "notes"}}}
	off := func(dir string) (undo func()) {
		f := filepath.Join(dir, "settings.json")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(`{"enabledPlugins": {"culibox-library@inline": false}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		return func() { _ = os.Remove(f) }
	}
	def, named := account.Resolved{IsDefault: true, ConfigDir: "/not/read"}, account.Resolved{ConfigDir: acctDir}
	ask := func(acct account.Resolved, p config.AgentConfig, defaultCwd string) string {
		pv := libraryHostPreviewFunc(hooks, nil, defaultCwd)(acct, p)
		if len(pv.Skills) == 1 && len(pv.LeftOut) == 0 {
			return "loads"
		}
		if len(pv.LeftOut) == 1 {
			return pv.LeftOut[0].Reason
		}
		t.Fatalf("preview %+v", pv)
		return ""
	}
	if got := ask(def, p, cwd); got != "loads" {
		t.Fatalf("nothing off: %q", got)
	}
	undo := off(filepath.Join(home, ".claude"))
	if a, b := ask(def, p, cwd), ask(named, p, cwd); a != "your settings.json" || b != "loads" {
		t.Fatalf("the default account's settings: %q, another account: %q", a, b)
	}
	undo()
	undo = off(acctDir)
	if a, b := ask(def, p, cwd), ask(named, p, cwd); a != "loads" || b != "your settings.json" {
		t.Fatalf("a named account's settings: default %q, it %q", a, b)
	}
	undo()
	safe := p
	safe.Env = map[string]string{"CLAUDE_CODE_SAFE_MODE": "1"}
	if got := ask(def, safe, cwd); got != "the environment (CLAUDE_CODE_SAFE_MODE)" {
		t.Fatalf("safe mode in the project's env: %q", got)
	}
	opt := p
	opt.Options = map[string]any{"careful": true, "other": true}
	defs := []config.OptionDef{{Key: "careful", Type: config.OptBool, Flag: "--safe-mode"}}
	if pv := libraryHostPreviewFunc(hooks, defs, cwd)(def, opt); len(pv.LeftOut) != 1 || pv.LeftOut[0].Reason != "this project's arguments (--safe-mode)" {
		t.Fatalf("a launch option that is the flag: %+v", pv)
	}
	defs[0].Tier = config.RuntimeBox
	if pv := libraryHostPreviewFunc(hooks, defs, cwd)(def, opt); len(pv.Skills) != 1 {
		t.Fatalf("a box-only option: %+v", pv)
	}
	off(filepath.Join(cwd, ".claude"))
	own := p
	own.DefaultCwd = other
	if a, b := ask(def, p, cwd), ask(def, own, cwd); a != "this folder's .claude/settings.json" || b != "loads" {
		t.Fatalf("the folder's settings: %q, a project with a folder of its own: %q", a, b)
	}
}
