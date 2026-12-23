package session

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/toolstore"
)

type thisImage struct{}

func (thisImage) Arch() (toolstore.Arch, error)         { return toolstore.Arch(runtime.GOARCH), nil }
func (thisImage) Has([]string) (map[string]bool, error) { return nil, nil }

// realStoreTools is the hook as serve wires it, with a sweep at once.
type realStoreTools struct{ *library.Service }

func (r realStoreTools) SessionEnded() { _ = r.SweepTools() }

// Uninstalling a tool while a session runs takes it from the next session and leaves
// the files under the running one until it ends.
func TestUninstallWhileASessionRuns(t *testing.T) {
	data := t.TempDir()
	st, err := library.Open(data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	e := library.Entry{Name: "mine", Kind: library.KindTool, Source: library.Source{Type: library.SourceRelease}, Tool: &library.ToolSpec{Version: "1",
		Files:    []library.ToolFile{{Arch: runtime.GOARCH, URL: "https://example.com/tool.zip", SHA256: strings.Repeat("ab", 32), Size: 1, Format: "zip"}},
		Programs: []library.ToolProgram{{Name: "mine", Path: "mine"}}}}
	if err := st.Add(e, "", "web"); err != nil {
		t.Fatal(err)
	}
	store, err := toolstore.Open(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := store.NewTmp("0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"files", "bin"} {
		if err := os.MkdirAll(filepath.Join(data, "tools", rel, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Place(runtime.GOARCH, "mine", "1", rel, toolstore.Record{Entry: "mine", Vid: "1", Arch: toolstore.Arch(runtime.GOARCH), Version: "1", Programs: []toolstore.Program{{Name: "mine", Path: "mine"}}}); err != nil {
		t.Fatal(err)
	}

	r := toolManager(t, toolLauncher{picks: []config.LibraryPick{pick("tool", "mine")}}, nil)
	if err := errors.Join(r.m.SetSidecarPath(filepath.Join(data, "sessions.json")), r.m.Reconcile()); err != nil {
		t.Fatal(err)
	}
	keep := func(_, entry, vid string) bool { return r.m.KeepsTool(entry, vid) }
	svc := library.NewService(st, library.Fetcher{}, nil, data, nil)
	svc.SetTools(&library.Tools{Store: store, Runner: &toolstore.Runner{}, Image: thisImage{}, Keep: keep})
	r.m.SetStoreTools(realStoreTools{svc})

	s := r.spawn(t, "p", t.TempDir())
	ver := filepath.Join(data, "tools", "store", runtime.GOARCH, "mine", "1")
	if ms := toolMounts(r.boxes.lastRO, ver); len(ms) != 1 || ms[0].Box != "/opt/culibox-tools/mine/1" || len(s.Info().BundleDrops) != 0 {
		t.Fatalf("mounts %+v, drops %+v", r.boxes.lastRO, s.Info().BundleDrops)
	}
	// What Service.UninstallTool does with a shipped tool: its entry stays.
	if err := store.Uninstall("mine", keep); err != nil {
		t.Fatal(err)
	}
	if err := svc.SweepTools(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(ver); err != nil {
		t.Fatalf("the running session's version is gone: %v", err)
	}
	next := r.spawn(t, "p", t.TempDir())
	if d := next.Info().BundleDrops; len(d) != 1 || d[0] != bundle.ToolDrop("mine", bundle.CodeToolMissing) || r.boxes.lastKey.Tools != "" {
		t.Errorf("the next session: drops %+v, key %q", d, r.boxes.lastKey.Tools)
	}
	if err := r.m.Kill(next.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(ver); err != nil {
		t.Fatalf("the end of another session took it: %v", err)
	}
	if err := r.m.Kill(s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(ver); !os.IsNotExist(err) {
		t.Errorf("after the session's end: %v", err)
	}
}
