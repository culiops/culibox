package boxvm

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/vmshares"
)

func TestMountsAreDataSubfoldersAndShares(t *testing.T) {
	c := testCfg()
	c.Root = "/r"
	c.Shares = []vmshares.Share{{Path: "/Users/a/b", Mode: vmshares.RW}, {Path: "/Users/a/a", Mode: vmshares.RO}}
	want := []Mount{{"/r/boxstate", true}, {"/r/bundle", false}, {"/r/broker", false}, {"/r/ca", false},
		{"/r/library-sessions", false}, {"/r/tools/store", false}, {"/Users/a/a", false}, {"/Users/a/b", true}}
	if got := c.Mounts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Mounts = %v, want %v", got, want)
	}
	for _, m := range c.Mounts() {
		if m.Location == c.Home {
			t.Fatalf("home must not be mounted: %v", m)
		}
	}
}

func TestMountsNeverExposeDataRootControlFiles(t *testing.T) {
	c := testCfg()
	c.Shares = []vmshares.Share{{Path: "/Users/a/work", Mode: vmshares.RW}}
	for _, ctl := range []string{c.Root + "/vm", c.Root + "/docker", c.Root + "/profiles.json"} {
		for _, m := range c.Mounts() {
			if vmshares.Within(ctl, m.Location, false) || vmshares.Within(m.Location, ctl, false) {
				t.Fatalf("mount %q overlaps control path %q", m.Location, ctl)
			}
		}
	}
	// The root itself is the parent of the data subfolders by design; what must
	// hold is that no mount contains it (that would expose everything in it).
	for _, m := range c.Mounts() {
		if vmshares.Within(c.Root, m.Location, false) {
			t.Fatalf("mount %q contains the data root", m.Location)
		}
	}
}

func v032Config() Config {
	c := testCfg()
	c.Root = "/Volumes/fast/ab"
	return c
}

func TestYAMLAllRWIsByteIdenticalToV032(t *testing.T) {
	want, err := os.ReadFile("testdata/v032-colima.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c := v032Config()
	got, err := renderYAML(c, []Mount{{c.Home, true}, {c.Root, true}})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("all-rw YAML drifted from v0.32:\n%s", got)
	}
}

func TestYAMLWritesWritableFalse(t *testing.T) {
	c := testCfg()
	c.Shares = []vmshares.Share{{Path: "/Users/a/ro", Mode: vmshares.RO}}
	y, err := c.YAML()
	if err != nil {
		t.Fatal(err)
	}
	s := string(y)
	for _, w := range []string{"  - location: \"" + c.Root + "/bundle\"\n    writable: false\n",
		"  - location: \"" + c.Root + "/boxstate\"\n    writable: true\n",
		"  - location: \"/Users/a/ro\"\n    writable: false\n"} {
		if !strings.Contains(s, w) {
			t.Fatalf("missing %q in\n%s", w, s)
		}
	}
}

func TestReadMountsRoundTrip(t *testing.T) {
	c := testCfg()
	c.Shares = []vmshares.Share{{Path: "/Users/a/ro", Mode: vmshares.RO}, {Path: "/Users/a/my work", Mode: vmshares.RW}}
	y, err := c.YAML()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "colima.yaml")
	if err := os.WriteFile(p, y, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadMounts(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, c.Mounts()) {
		t.Fatalf("ReadMounts = %v, want %v", got, c.Mounts())
	}
	// the v0.32 file reads back as all-rw
	old, err := ReadMounts("testdata/v032-colima.yaml")
	if err != nil || !reflect.DeepEqual(old, []Mount{{"/Users/a", true}, {"/Volumes/fast/ab", true}}) {
		t.Fatalf("v032 = %v, %v", old, err)
	}
}

func TestReadMountsRejectsOtherShapes(t *testing.T) {
	for name, body := range map[string]string{
		"block-style":   "mounts:\n  - {location: \"/a\", writable: true}\nprovision:\n",
		"no writable":   "mounts:\n  - location: \"/a\"\nprovision:\n",
		"unquoted":      "mounts:\n  - location: /a\n    writable: true\nprovision:\n",
		"bad bool":      "mounts:\n  - location: \"/a\"\n    writable: yes\nprovision:\n",
		"no mounts key": "cpu: 4\nprovision:\n",
		"stray line":    "mounts:\n  - location: \"/a\"\n    writable: true\n    extra: 1\nprovision:\n",
		"never ends":    "mounts:\n  - location: \"/a\"\n    writable: true\n",
	} {
		p := filepath.Join(t.TempDir(), "c.yaml")
		os.WriteFile(p, []byte(body), 0o600)
		if m, err := ReadMounts(p); err == nil {
			t.Errorf("%s: accepted, got %v", name, m)
		}
	}
	if _, err := ReadMounts(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("missing file accepted")
	}
}

func TestNewVMResolvesShares(t *testing.T) {
	real := shortRoot(t)
	link := real + "-link"
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(link) })
	c := testCfg()
	c.Shares = []vmshares.Share{{Path: filepath.Join(link, "proj"), Mode: vmshares.RW}}
	got := NewVM(c, &fakeRunner{}).Config().Shares
	resolved, _ := filepath.EvalSymlinks(real)
	if len(got) != 1 || got[0].Path != filepath.Join(resolved, "proj") || got[0].Mode != vmshares.RW {
		t.Fatalf("shares not resolved: %v", got)
	}
	if c.Shares[0].Path != filepath.Join(link, "proj") {
		t.Fatal("the caller's slice was modified")
	}
}

func TestEnsureDataMountDirs(t *testing.T) {
	root := t.TempDir()
	if err := EnsureDataMountDirs(root); err != nil {
		t.Fatal(err)
	}
	for _, m := range DataMounts(root) {
		fi, err := os.Stat(m.Location)
		if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", m.Location, fi, err)
		}
	}
}

// #235 item 4: colima reads an empty mount list as "mount the home folder
// read-write". No CuliBox writer ever wrote one, so it never reads as applied.
func TestReadMountsRefusesAnEmptyBlock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte("cpu: 4\nmounts:\nprovision:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if m, err := ReadMounts(p); err == nil {
		t.Fatalf("an empty mounts: block was accepted: %v", m)
	}
}

// #235 item 4: an applied list holds the four data mounts, or (a VM set up by
// an older CuliBox) a mount that covers the home folder. Anything else, a
// truncated or hand-edited file, is an error and never reads as applied.
func TestAppliedMountsNeedTheDataMountsOrTheWholeHome(t *testing.T) {
	v := setUpVM(t, &fakeRunner{})
	c := v.Config()
	write := func(ms []Mount) {
		t.Helper()
		y, err := renderYAML(c, ms)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(c.YAMLPath(), y, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	data := DataMounts(c.Root)
	write(data)
	if _, err := v.AppliedMounts(); err != nil {
		t.Fatalf("the four data mounts: %v", err)
	}
	for name, ms := range map[string][]Mount{
		"none":       nil,
		"three":      data[:3],
		"other four": {{"/a", true}, {"/b", true}, {"/c", true}, {"/d", true}},
		"missing ca": append(append([]Mount{}, data[:3]...), Mount{"/Users/x", true}),
		"unrelated":  {{"/zz", false}},
	} {
		write(ms)
		if got, err := v.AppliedMounts(); err == nil {
			t.Errorf("%s: read back as applied: %v", name, got)
		}
	}
	write(nil)
	_, err := v.AppliedMounts()
	for _, want := range []string{"`culibox box share apply`", "`culibox box setup -recreate`"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %v does not say how to recover (%s)", err, want)
		}
	}
	write([]Mount{{c.Home, true}})
	if got, err := v.AppliedMounts(); err != nil || len(got) != 1 {
		t.Errorf("a whole-home list (older CuliBox) must stay readable: %v %v", got, err)
	}
}

// A core data mount at the wrong mode is not the list CuliBox wrote: a writable
// bundle or a read-only boxstate must never read as applied.
func TestAppliedMountsNeedEachCoreDataMountAtItsMode(t *testing.T) {
	v := setUpVM(t, &fakeRunner{})
	c := v.Config()
	write := func(ms []Mount) {
		t.Helper()
		y, err := renderYAML(c, ms)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(c.YAMLPath(), y, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 4; i++ {
		ms := DataMounts(c.Root)
		ms[i].Writable = !ms[i].Writable
		write(ms)
		if got, err := v.AppliedMounts(); err == nil {
			t.Errorf("%s at the wrong mode read back as applied: %v", ms[i].Location, got)
		}
	}
}

func TestMissingDataMountsAndIsDataMount(t *testing.T) {
	c := testCfg()
	c.Root = "/r"
	all := DataMounts(c.Root)
	if got := MissingDataMounts(c, all); len(got) != 0 {
		t.Fatalf("a full list misses %v", got)
	}
	if got := MissingDataMounts(c, all[:4]); len(got) != 2 || got[0].Location != "/r/library-sessions" || got[1].Location != "/r/tools/store" {
		t.Fatalf("the four older mounts miss %v, want the Library folder and the tool store", got)
	}
	flipped := append([]Mount(nil), all...)
	flipped[4].Writable = true
	if got := MissingDataMounts(c, flipped); len(got) != 1 || got[0].Location != "/r/library-sessions" || got[0].Writable {
		t.Fatalf("a Library folder at the wrong mode misses %v", got)
	}
	if got := MissingDataMounts(c, []Mount{{c.Home, true}}); got != nil {
		t.Fatalf("a whole-home list misses %v", got)
	}
	if !IsDataMount("/r", Mount{"/r/ca", false}, false) || IsDataMount("/r", Mount{"/r/ca", true}, false) || IsDataMount("/r", Mount{"/x", false}, false) {
		t.Fatal("IsDataMount must match location and mode")
	}
}

// The box VM sees the tool store and nothing else of tools/: the install state,
// the logs and the half-done work beside it stay out of the VM. Read-only, so a
// box that breaks out of its container cannot plant a program there.
func TestDataMountsHaveToolsReadOnly(t *testing.T) {
	all := DataMounts("/r")
	if len(all) != 6 || all[5] != (Mount{"/r/tools/store", false}) {
		t.Fatalf("DataMounts = %v, want the tool store, read-only, as the sixth", all)
	}
	for _, p := range []string{"/r/tools", "/r/tools/state.json", "/r/tools/logs", "/r/tools/tmp"} {
		for _, m := range all {
			if vmshares.Within(p, m.Location, false) {
				t.Errorf("%s is inside the VM mount %s", p, m.Location)
			}
		}
	}
}

// olderFiveMounts is spelled out, not DataMounts: it is what a build from before
// the tool store wrote.
func olderFiveMounts(root string) []Mount {
	return []Mount{
		{filepath.Join(root, "boxstate"), true},
		{filepath.Join(root, "bundle"), false},
		{filepath.Join(root, "broker"), false},
		{filepath.Join(root, "ca"), false},
		{filepath.Join(root, "library-sessions"), false},
	}
}

func TestOlderVMReportsToolsMissing(t *testing.T) {
	c := testCfg()
	c.Root = "/r"
	got := MissingDataMounts(c, olderFiveMounts(c.Root))
	if !reflect.DeepEqual(got, []Mount{{"/r/tools/store", false}}) {
		t.Fatalf("the five older mounts miss %v, want the tool store", got)
	}
}

// A VM without the tool store still reads as the list CuliBox wrote, so it is a
// folder-list change an apply fixes, never a damaged file (#438's rule).
func TestCheckAppliedWithoutToolsIsAccepted(t *testing.T) {
	v := setUpVM(t, &fakeRunner{})
	c := v.Config()
	y, err := renderYAML(c, olderFiveMounts(c.Root))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.YAMLPath(), y, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.StampPath(), []byte(yamlHash(y)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := v.AppliedMounts(); err != nil || len(got) != 5 {
		t.Fatalf("the older five-mount list must read as applied: %v %v", got, err)
	}
	if k, err := v.DriftKind(); err != nil || k != DriftMountsOnly {
		t.Fatalf("older VM: drift = %v %v, want a folder-list change only", k, err)
	}
}

// Two data folders can end in the same word, and "store" alone says nothing, so
// a data folder is named by its path below the data root.
func TestDataMountNameIsTheRelativePath(t *testing.T) {
	var got []string
	for _, m := range DataMounts("/r") {
		got = append(got, DataMountName("/r", m))
	}
	want := []string{"boxstate", "bundle", "broker", "ca", "library-sessions", "tools/store"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("names = %v, want %v", got, want)
	}
	// The terminal's folder line asks with no root at all.
	if n := DataMountName("", DataMounts("")[5]); n != "tools/store" {
		t.Fatalf("name without a root = %q", n)
	}
}
