package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/vmshares"
)

// bindSource is one host folder a boxed spawn binds, and where it came from.
type bindSource struct{ what, host string }

// boxedBindSourcesUnder returns the host folders under root that a boxed spawn
// binds into a box, each made by the code that makes it in a spawn: the Library
// session folder (newLibrary, the wiring serve uses), the config bundle and its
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
	return &boxLayer{vm: vm}, cfg.Root
}

// #438: after an upgrade the VM still has its old folder list until it is
// applied. A box then gets no Library mount (and says why) instead of a bind
// source the VM lacks, which docker would refuse for every new box.
func TestDataSharedFollowsTheAppliedFolderList(t *testing.T) {
	l, root := vmLayerWithYAML(t, false)
	lib := filepath.Join(root, "library-sessions")
	if !l.dataShared()(lib) {
		t.Error("a VM whose colima.yaml holds the Library folder reads as not sharing it")
	}
	if l.dataShared()(filepath.Join(root, "vm")) {
		t.Error("the VM's own control folder reads as shared")
	}

	old, root := vmLayerWithYAML(t, true)
	lib = filepath.Join(root, "library-sessions")
	if old.dataShared()(lib) {
		t.Error("a VM from before the Library folder was shared reads as sharing it")
	}
	if !old.dataShared()(filepath.Join(root, "bundle")) {
		t.Error("an older VM does not read as sharing the bundle folder")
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
