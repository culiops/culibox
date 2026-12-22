package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/vmshares"
)

// bindSource is one host folder a boxed spawn binds, and where it came from.
type bindSource struct{ what, host string }

// boxedBindSourcesUnder returns the host folders under root that a boxed spawn
// binds into a box, each made by the code that makes it in a spawn: the Library
// session folder (newLibrary, the wiring serve uses), a version of a tool
// (newLibraryTools, likewise), the config bundle and its
// personal-MCP folder, the binding's broker folder and the box's broker socket
// folder, and the box's own folders (home, playwright out, conversations, kept).
// What the box package makes only inside a spawn (the CA bundle under ca/) has
// no exported builder: its folder is DataMounts' fourth entry since #235.
func boxedBindSourcesUnder(t *testing.T, root string) []bindSource {
	t.Helper()
	const boxName = "ab-box-0123456789ab"
	var out []bindSource
	add := func(what, host string) { out = append(out, bindSource{what, host}) }

	_, _, sessions, err := newLibrary(t.TempDir(), root, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	mt, err := sessions.BoxMount(boxName)
	if err != nil {
		t.Fatal(err)
	}
	add("library session folder", mt.Host)

	tools, err := newLibraryTools(&boxLayer{dockerBin: "docker", stateRoot: root}, "img:1", "DEV", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	placeTool(t, tools.Store, root, "amd64", "mine", "1")
	ver, _, err := tools.Store.VersionDir("amd64", "mine", "1")
	if err != nil {
		t.Fatal(err)
	}
	add("tool version", ver)

	src := t.TempDir()
	for rel, body := range map[string]string{"CLAUDE.md": "# rules", "skills/demo/SKILL.md": "# demo"} {
		p := filepath.Join(src, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bm, err := bundle.New(bundle.Options{Source: src, Root: bundleRoot(root), MCPFile: bundle.DefaultMCPFile(src)})
	if err != nil {
		t.Fatal(err)
	}
	prov := bundle.NewProvider(bm)
	grant, err := prov.For("claude", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range grant.Mounts {
		add("bundle mount "+m.Box, m.Host)
	}
	smcp, err := prov.SessionMCPMount("0123456789ab")
	if err != nil {
		t.Fatal(err)
	}
	add("personal MCP folder", smcp.Host)

	dir, err := broker.EnsureBindingDir(root, config.Bindings{GitHub: &config.GitHubBinding{
		Owners: []config.GitHubOwner{{Owner: "culiops", App: "a", Repos: []string{"agent-box"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	add("broker binding folder", dir)
	add("broker socket folder", box.BrokerDir(root, boxName))

	add("box conversations", box.ConversationsDir(root, "0123456789ab"))
	add("box kept folders", box.KeptStoreDir(root, "0123456789ab"))
	add("box playwright out", box.OutputDir(root, boxName))
	add("box home (boxstate/<box>)", filepath.Join(filepath.Dir(box.ConversationsRoot(root)), boxName))
	return out
}

// #438: the box VM sees only what boxvm.DataMounts lists, so every host folder a
// boxed spawn binds from under the data root must lie inside one of them. The
// Library session folder was added without one, which would have left a Mac
// box with no Library skills. The sources come from the code that builds them,
// not a list kept here: a new folder fails this test only if it is bound the
// way these are, so a new binding site must be added to the helper above.
func TestEveryBoxedBindSourceUnderTheDataRootIsSharedWithTheVM(t *testing.T) {
	root := t.TempDir()
	mounts := boxvm.DataMounts(root)
	for _, s := range boxedBindSourcesUnder(t, root) {
		if !vmshares.Within(s.host, root, false) {
			t.Errorf("%s: %s is not under the data root %s", s.what, s.host, root)
			continue
		}
		var in *boxvm.Mount
		for i := range mounts {
			if vmshares.Within(s.host, mounts[i].Location, false) {
				in = &mounts[i]
				break
			}
		}
		if in == nil {
			t.Errorf("%s: %s is inside no DataMounts entry, so on macOS the box VM cannot see it", s.what, s.host)
		}
	}
}

// The Library session folder is shared read-only: the VM never writes it, and a
// box mounts it read-only too.
func TestTheLibrarySessionFolderIsSharedReadOnly(t *testing.T) {
	root := t.TempDir()
	_, _, sessions, err := newLibrary(t.TempDir(), root, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range boxvm.DataMounts(root) {
		if m.Location == sessions.Root {
			if m.Writable {
				t.Fatalf("%s is shared writable", m.Location)
			}
			return
		}
	}
	t.Fatalf("the Library sessions root %s is not a DataMounts entry", sessions.Root)
}

func vmLayerWithYAML(t *testing.T, dropLibrary bool) (*boxLayer, string) {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "w438")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	vm := boxvm.NewVM(boxvm.Config{Root: root, Home: root, ColimaBin: "/c", DockerBin: "/d", CPUs: 4, MemoryGiB: 4,
		BrokerPort: 9071, EgressPort: 9072}, boxvm.ExecRunner{})
	cfg := vm.Config()
	y, err := cfg.YAML()
	if err != nil {
		t.Fatal(err)
	}
	if dropLibrary { // what a build from before the Library folder was shared wrote
		old := strings.Replace(string(y), "  - location: \""+filepath.Join(cfg.Root, "library-sessions")+"\"\n    writable: false\n", "", 1)
		if old == string(y) {
			t.Fatal("the Library mount is not in the written YAML")
		}
		y = []byte(old)
	}
	if err := os.MkdirAll(cfg.ProfileDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.YAMLPath(), y, 0o600); err != nil {
		t.Fatal(err)
	}
	// The stamp of what was written: a VM set up by the build that wrote this file.
	sum := sha256.Sum256(y)
	if err := os.WriteFile(cfg.StampPath(), []byte(hex.EncodeToString(sum[:])+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &boxLayer{vm: vm}, cfg.Root
}

// #438: after an upgrade the VM still has its old folder list until it is
// applied. A box then gets no Library mount (and says why) instead of a bind
// source the VM lacks, which docker would refuse for every new box.
func TestDataSharedFollowsTheAppliedFolderList(t *testing.T) {
	l, root := vmLayerWithYAML(t, false)
	lib := filepath.Join(root, "library-sessions")
	if err := l.dataShared()(lib); err != nil {
		t.Errorf("a VM whose colima.yaml holds the Library folder reads as not sharing it: %v", err)
	}
	if err := l.dataShared()(filepath.Join(root, "vm")); !errors.Is(err, library.ErrNotShared) {
		t.Errorf("the VM's own control folder: %v, want ErrNotShared", err)
	}

	old, root := vmLayerWithYAML(t, true)
	lib = filepath.Join(root, "library-sessions")
	if err := old.dataShared()(lib); !errors.Is(err, library.ErrNotShared) {
		t.Errorf("a VM from before the Library folder was shared: %v, want ErrNotShared", err)
	}
	if err := old.dataShared()(filepath.Join(root, "bundle")); err != nil {
		t.Errorf("an older VM does not read as sharing the bundle folder: %v", err)
	}
}

// A folder list that cannot be read (a damaged or hand-edited colima.yaml) is not
// "not shared yet": an apply would refuse it, so the answer must not be the one
// that tells a session to apply. The folder is still kept out.
func TestDataSharedOnAnUnreadableListIsNotTheApplyAnswer(t *testing.T) {
	l, root := vmLayerWithYAML(t, false)
	cfg := l.vm.Config()
	if err := os.WriteFile(cfg.YAMLPath(), []byte("mounts:\nprovision:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := l.dataShared()(filepath.Join(root, "library-sessions"))
	if err == nil || errors.Is(err, library.ErrNotShared) {
		t.Fatalf("err = %v, want a read error that is not ErrNotShared", err)
	}
}

func TestDataSharedIsNilWithoutAVM(t *testing.T) {
	if (&boxLayer{}).dataShared() != nil {
		t.Error("a layer without a VM (Linux) must ask nothing of the Library folder")
	}
	var l *boxLayer
	if l.dataShared() != nil {
		t.Error("no layer must ask nothing of the Library folder")
	}
}

// #438: a folder is CuliBox's own data mount only at its own mode. The Library
// folder shared writable is a share like any other, shown as one, and the apply
// that puts it right is still owed.
func TestAWritableLibraryFolderIsNotHiddenAsCuliBoxData(t *testing.T) {
	l, root := vmLayerWithYAML(t, false)
	cfg := l.vm.Config()
	lib := filepath.Join(root, "library-sessions")
	y, err := os.ReadFile(cfg.YAMLPath())
	if err != nil {
		t.Fatal(err)
	}
	flipped := strings.Replace(string(y), "  - location: \""+lib+"\"\n    writable: false\n", "  - location: \""+lib+"\"\n    writable: true\n", 1)
	if flipped == string(y) {
		t.Fatal("the Library mount is not in the written YAML")
	}
	if err := os.WriteFile(cfg.YAMLPath(), []byte(flipped), 0o600); err != nil {
		t.Fatal(err)
	}
	ctl := newLayerVMControl(l, func() []session.Info { return nil })
	shares, _, setUp, err := ctl.Applied()
	if err != nil || !setUp {
		t.Fatalf("Applied: %v %v", setUp, err)
	}
	if len(shares) != 1 || shares[0].Path != lib || shares[0].Mode != vmshares.RW {
		t.Fatalf("a writable Library folder must show as a user share, got %+v", shares)
	}
	if !ctl.DataPending() {
		t.Error("a Library folder at the wrong mode still owes an apply")
	}
	v, err := l.shareView()
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Check(filepath.Join(lib, "x"), true); err != nil {
		t.Errorf("the VM can write the Library folder, so the share view must say so: %v", err)
	}
}

// The start-time addition of a data folder is audited first, like an apply, and
// an audit that cannot be written stops it.
func TestVMDataMountsHookRecordsTheApplyRowFirst(t *testing.T) {
	var rows []vmAuditRow
	hook := vmDataMountsHook("/r", func(action, name, detail, actor string) error {
		rows = append(rows, vmAuditRow{action, name, detail, actor})
		return nil
	})
	if err := hook([]boxvm.Mount{{Location: "/r/library-sessions"}}); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].action != vmActApplied || rows[0].name != vmApplyName || rows[0].actor != vmActorStart ||
		!strings.Contains(rows[0].detail, "library-sessions") || len(rows[0].detail) > vmDetailMax {
		t.Fatalf("rows = %+v", rows)
	}
	if err := vmDataMountsHook("/r", func(string, string, string, string) error { return errors.New("no audit store") })(nil); err == nil {
		t.Fatal("an audit that cannot be written must stop the change")
	}
}

func TestDataPendingIsTrueOnlyForAVMLackingADataFolder(t *testing.T) {
	cur, _ := vmLayerWithYAML(t, false)
	if newLayerVMControl(cur, func() []session.Info { return nil }).DataPending() {
		t.Error("a VM with every data folder owes nothing")
	}
	old, _ := vmLayerWithYAML(t, true)
	if !newLayerVMControl(old, func() []session.Info { return nil }).DataPending() {
		t.Error("a VM from before the Library folder was shared owes an apply")
	}
}

// #438: a drift that is only the folder list is applied, never recreated: the
// refusal of a spawn must not suggest `box setup -recreate` for it.
func TestRecreateHintIsNotForAFolderListDrift(t *testing.T) {
	old, _ := vmLayerWithYAML(t, true) // stamped by the build that wrote it
	if kind, err := old.vm.DriftKind(); err != nil || kind != boxvm.DriftMountsOnly {
		t.Fatalf("fixture: drift = %v %v, want a folder-list drift", kind, err)
	}
	if h := old.recreateHint(); h != "" {
		t.Errorf("a folder-list drift gets the recreate hint: %q", h)
	}
	other, _ := vmLayerWithYAML(t, false)
	if err := os.WriteFile(other.vm.Config().StampPath(), []byte("not the hash of this config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if h := other.recreateHint(); !strings.Contains(h, "-recreate") {
		t.Errorf("a drift only a recreate fixes lost its hint: %q", h)
	}
	if h := (&boxLayer{}).recreateHint(); h != "" {
		t.Errorf("no VM, hint %q", h)
	}
}

// The tool store is bound into a box from under <data>/tools/store: a VM that
// does not share it yet must say so, so the tools are left out with the reason
// and no box is refused over a missing bind source.
func TestDataSharedForTheToolStoreOnAnOlderVMToolsMissing(t *testing.T) {
	cur, root := vmLayerWithYAML(t, false)
	ver := filepath.Join(root, "tools", "store", "amd64", "opentofu", "v1")
	if err := cur.dataShared()(ver); err != nil {
		t.Errorf("a VM whose colima.yaml holds the tool store reads as not sharing it: %v", err)
	}
	old, root := vmLayerWithoutToolStore(t)
	ver = filepath.Join(root, "tools", "store", "amd64", "opentofu", "v1")
	if err := old.dataShared()(ver); !errors.Is(err, library.ErrNotShared) {
		t.Errorf("a VM from before the tool store was shared: %v, want ErrNotShared", err)
	}
}

// vmLayerWithoutToolStore is a VM as a build from before the tool store left it.
func vmLayerWithoutToolStore(t *testing.T) (*boxLayer, string) {
	t.Helper()
	l, root := vmLayerWithYAML(t, false)
	cfg := l.vm.Config()
	y, err := os.ReadFile(cfg.YAMLPath())
	if err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(string(y), "  - location: \""+filepath.Join(root, "tools", "store")+"\"\n    writable: false\n", "", 1)
	if old == string(y) {
		t.Fatal("the tool store mount is not in the written YAML")
	}
	if err := os.WriteFile(cfg.YAMLPath(), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(old))
	if err := os.WriteFile(cfg.StampPath(), []byte(hex.EncodeToString(sum[:])+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return l, root
}

// The page, the terminal and the audit name a data folder by its path below the
// data root: "store" alone would not say which folder is meant.
func TestDataMountNameIsShownAsTheRelativePath(t *testing.T) {
	old, _ := vmLayerWithoutToolStore(t)
	got := newLayerVMControl(old, func() []session.Info { return nil }).DataPendingFolders()
	if !reflect.DeepEqual(got, []string{"tools/store"}) {
		t.Errorf("DataPendingFolders = %v", got)
	}
	var detail string
	root := old.vm.Config().Root
	hook := vmDataMountsHook(root, func(_, _, d, _ string) error { detail = d; return nil })
	if err := hook([]boxvm.Mount{{Location: filepath.Join(root, "tools", "store")}}); err != nil {
		t.Fatal(err)
	}
	if want := "added tools/store to the stopped box VM at its start; no sessions ended"; detail != want {
		t.Errorf("audit detail = %q, want %q", detail, want)
	}
}
