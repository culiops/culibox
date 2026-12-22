package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/toolstore"
)

// fakeToolSessions is the sessions as the tool store sees them.
type fakeToolSessions struct {
	mu    sync.Mutex
	hooks session.StoreTools
	kept  []string
	asked int
}

func (f *fakeToolSessions) SetStoreTools(h session.StoreTools) { f.hooks = h }

func (f *fakeToolSessions) KeepsTool(entry, vid string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	return slices.Contains(f.kept, entry+"@"+vid)
}

func (f *fakeToolSessions) keep(names ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kept = names
}

func (f *fakeToolSessions) questions() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked
}

// placeTool puts, in the store of root, an installed version of a tool with one program
// named for the tool, and makes it the current one.
func placeTool(t *testing.T, st *toolstore.Store, root, arch, name, vid string) {
	t.Helper()
	rel, err := st.NewTmp("0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "tools", rel)
	for _, d := range []string{"files", "bin"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "files", name), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../files/"+name, filepath.Join(dir, "bin", name)); err != nil {
		t.Fatal(err)
	}
	rec := toolstore.Record{Entry: name, Vid: vid, Arch: toolstore.Arch(arch), Version: vid, Programs: []toolstore.Program{{Name: name, Path: name}}}
	if err := st.Place(arch, name, vid, rel, rec); err != nil {
		t.Fatal(err)
	}
}

// toolWire is wireLibraryTools with a docker that is away: the processor is then
// this machine's.
type toolWire struct {
	svc   *library.Service
	state string
}

func newToolWire(t *testing.T, mgr toolSessions, names ...string) toolWire {
	t.Helper()
	data, state := t.TempDir(), t.TempDir()
	st, svc, _, err := newLibrary(data, state, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := toolstore.Open(state, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		e := library.Entry{Name: n, Kind: library.KindTool, Source: library.Source{Type: library.SourceRelease}, Tool: &library.ToolSpec{Version: "1",
			Files:    []library.ToolFile{{Arch: runtime.GOARCH, URL: "https://example.com/tool.zip", SHA256: strings.Repeat("ab", 32), Size: 1, Format: "zip"}},
			Programs: []library.ToolProgram{{Name: n, Path: n}}}}
		if err := st.Add(e, "", "web"); err != nil {
			t.Fatal(err)
		}
		placeTool(t, store, state, runtime.GOARCH, n, "1")
	}
	docker := func(context.Context, []string, []string, io.Reader, io.Writer, io.Writer) error {
		return os.ErrNotExist
	}
	tools, stop := wireLibraryTools(svc, mgr, &boxLayer{dockerBin: "docker", stateRoot: state}, "img:1", "DEV", nil, docker)
	if tools == nil {
		t.Fatal("the tool store is off")
	}
	t.Cleanup(stop)
	return toolWire{svc: svc, state: state}
}

func (w toolWire) there(name string) bool {
	_, err := os.Lstat(filepath.Join(w.state, "tools", "store", runtime.GOARCH, name, "1"))
	return err == nil
}

func toolPick(name string) config.LibraryPick {
	return config.LibraryPick{Kind: config.LibraryKindTool, Name: name}
}

// A session gets the store's version, and the end of one frees what it had
// without waiting for the next clean-up.
func TestWireLibraryToolsGivesSessionsTheStore(t *testing.T) {
	mgr := &fakeToolSessions{kept: []string{"mine@1"}}
	w := newToolWire(t, mgr, "mine")
	got, release := mgr.hooks.SessionTools([]config.LibraryPick{toolPick("mine")})
	release()
	if len(got.Mounts) != 1 || got.Mounts[0].Host != filepath.Join(w.state, "tools", "store", runtime.GOARCH, "mine", "1") {
		t.Fatalf("tools = %+v", got)
	}
	if err := w.svc.Remove(library.KindTool, "mine", "web"); err != nil {
		t.Fatal(err)
	}
	if !w.there("mine") {
		t.Fatal("a session's version went with its entry")
	}
	mgr.hooks.SessionEnded() // of another session
	n := mgr.questions()
	mgr.hooks.SessionEnded()
	waitFor(t, "a clean-up after a session's end", func() bool { return mgr.questions() > n })
	if !w.there("mine") {
		t.Fatal("the clean-up took a session's version")
	}
	mgr.keep()
	mgr.hooks.SessionEnded()
	waitFor(t, "the removal", func() bool { return !w.there("mine") })
}

// The first clean-up after a restart reads the session records: it comes before
// the sessions are attached again.
func TestSweepKeepsLiveSessionVersions(t *testing.T) {
	manager := func(t *testing.T, records string) *session.Manager {
		mgr := session.NewManager(nil, aliveBackend{}, 1<<10, time.Minute)
		side := filepath.Join(t.TempDir(), "sessions.json")
		if err := os.WriteFile(side, []byte(records), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := mgr.SetSidecarPath(side); err != nil {
			t.Fatal(err)
		}
		return mgr
	}
	for name, c := range map[string]struct {
		mgr  *session.Manager
		want []string
	}{
		"runs":            {manager(t, `{"p-1":{"agent":"p","runtime":"box","box":"b","tools":["one@1"]}}`), []string{"one"}},
		"ended":           {manager(t, `{"p-1":{"agent":"p","runtime":"box","box":"b","tools":["one@1"],"ended_at":"2026-12-01T00:00:00Z"}}`), nil},
		"no records read": {session.NewManager(nil, aliveBackend{}, 1<<10, time.Minute), []string{"one", "two"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newToolWire(t, &fakeToolSessions{kept: []string{"one@1", "two@1"}}, "one", "two")
			for _, n := range []string{"one", "two"} {
				if err := w.svc.Remove(library.KindTool, n, "web"); err != nil {
					t.Fatal(err)
				}
			}
			// The restart: the same store, wired to the real sessions.
			layer := &boxLayer{dockerBin: "docker", stateRoot: w.state}
			swept := make(chan struct{})
			tools, err := newLibraryTools(layer, "img:1", "DEV", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			connectTools(tools, c.mgr, layer)
			w.svc.SetTools(tools)
			stop := startLibraryTools(func(context.Context) error { return nil }, func() error { defer close(swept); return w.svc.SweepTools() }, nil, time.Hour, t.Errorf)
			<-swept
			stop()
			var left []string
			for _, n := range []string{"one", "two"} {
				if w.there(n) {
					left = append(left, n)
				}
			}
			if !slices.Equal(left, c.want) {
				t.Errorf("left %q, want %q", left, c.want)
			}
		})
	}
}

// Many ends in one sweep make one more, and none waits.
func TestASessionsEndIsAnotherSweep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ended := make(chan struct{}, 1)
		h := storeHooks{ended: ended}
		sweeps := 0
		stop := startLibraryTools(func(context.Context) error { return nil },
			func() error { sweeps++; time.Sleep(time.Second); return nil }, ended, time.Hour, t.Errorf)
		defer stop()
		synctest.Wait()
		for range 5 {
			h.SessionEnded()
		}
		time.Sleep(time.Minute)
		if sweeps != 2 {
			t.Errorf("%d sweeps, want the first and one more", sweeps)
		}
	})
}

// On a Mac a tool whose version the box VM does not share is left out with that
// reason, so no box is refused over it.
func TestToolsAskWhatTheVMShares(t *testing.T) {
	old, root := vmLayerWithoutToolStore(t)
	old.stateRoot = root
	tools, err := newLibraryTools(old, "img:1", "DEV", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	connectTools(tools, &fakeToolSessions{kept: []string{"mine@1"}}, old)
	ver := filepath.Join(root, "tools", "store", runtime.GOARCH, "mine", "1")
	if tools.Shared == nil || tools.Keep == nil {
		t.Fatal("not connected")
	}
	if tools.Shared(ver) != library.ErrNotShared {
		t.Error("the VM is not asked")
	}
	if !tools.Keep(runtime.GOARCH, "mine", "1") || tools.Keep(runtime.GOARCH, "mine", "2") {
		t.Error("the sessions are not asked")
	}
	linux := &library.Tools{}
	connectTools(linux, &fakeToolSessions{}, &boxLayer{})
	if linux.Shared != nil {
		t.Error("a machine without a box VM asks one")
	}
}

// The folder that is made for the VM's mount and the store are one, whichever is
// first.
func TestDataMountDirsAndTheToolStoreAgree(t *testing.T) {
	for name, storeFirst := range map[string]bool{"the VM's folders first": false, "the store first": true} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dirs := func() {
				if err := boxvm.EnsureDataMountDirs(root); err != nil {
					t.Fatal(err)
				}
			}
			if !storeFirst {
				dirs()
			}
			st, err := toolstore.Open(root, nil)
			if err != nil {
				t.Fatal(err)
			}
			placeTool(t, st, root, "arm64", "mine", "1")
			if storeFirst {
				dirs()
			}
			ver, _, err := st.VersionDir("arm64", "mine", "1")
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(boxvm.DataMounts(root), func(m boxvm.Mount) bool { return strings.HasPrefix(ver, m.Location+"/") })
			if i < 0 || boxvm.DataMounts(root)[i].Writable {
				t.Errorf("%s is not in a read-only folder of the VM", ver)
			}
		})
	}
}

// The preview asks the store beside the folders, for a program that takes no
// Library content too.
func TestLibraryPreviewFuncStoreTools(t *testing.T) {
	mgr := &fakeToolSessions{kept: []string{"mine@1"}}
	newToolWire(t, mgr, "mine")
	p := config.AgentConfig{Name: "p", Bin: "bash", Library: []config.LibraryPick{toolPick("mine"), toolPick("gone")}}
	pv, err := libraryPreviewFunc(func(config.AgentConfig) config.Bindings { return config.Bindings{} }, &fakeLibHooks{}, nil, nil, mgr.hooks, false)("p", account.Resolved{IsDefault: true}, p)
	if err != nil {
		t.Fatal(err)
	}
	if want := []library.LoadedTool{{Name: "mine", Programs: []string{"mine"}}}; !reflect.DeepEqual(pv.Tools, want) {
		t.Errorf("tools = %+v", pv.Tools)
	}
	if len(pv.LeftOut) != 1 || pv.LeftOut[0].Name != "gone" || pv.LeftOut[0].Code != bundle.CodeNotInLibrary {
		t.Errorf("left out = %+v", pv.LeftOut)
	}
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`libraryPreviewFunc\(.*, mgr\.StoreTools\(\), brokerSvc != nil\)`).Match(b) {
		t.Error("main.go: the preview does not ask the tool store")
	}
	// The records are read before the first clean-up can ask about them.
	records, wired := strings.Index(string(b), "mgr.SetSidecarPath("), strings.Index(string(b), "= wireLibraryTools(")
	if records < 0 || wired < records {
		t.Error("main.go: the tool store is wired before the session records are read")
	}
}
