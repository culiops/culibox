package library

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
)

// folderBase is a new folder, no link in its path, that a program folder may
// sit below. A temp dir under a place the shape rule refuses (/home/agent in a
// box) is replaced by one in /tmp.
func folderBase(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if config.CheckToolFolderShape(d) == nil {
		return d
	}
	if d, err = os.MkdirTemp("/tmp", "cbtools"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	if d, err = filepath.EvalSymlinks(d); err != nil {
		t.Fatal(err)
	}
	return d
}

func folderMkdir(t *testing.T, elem ...string) string {
	t.Helper()
	p := filepath.Join(elem...)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFolderOverlapBothWays(t *testing.T) {
	base := folderBase(t)
	ws := WritablePlace{folderMkdir(t, base, "work", "ws"), "workspace"}
	folderMkdir(t, ws.Path, "bin")
	copies := WritablePlace{folderMkdir(t, base, "clones", "repo"), "copy"}
	folderMkdir(t, copies.Path, "bin")
	data := WritablePlace{folderMkdir(t, base, "share", "culibox"), "data"}
	folderMkdir(t, data.Path, "bin")
	state := WritablePlace{folderMkdir(t, base, "state", "culibox"), "data"}
	unmade := WritablePlace{filepath.Join(base, "later", "ws"), "workspace"}
	folderMkdir(t, base, "later")
	folderMkdir(t, base, "work", "ws2")
	if err := os.Symlink(ws.Path, filepath.Join(base, "to-ws")); err != nil {
		t.Fatal(err)
	}
	loop := filepath.Join(base, "loop")
	if err := os.Symlink("loop", loop); err != nil {
		t.Fatal(err)
	}
	all := []WritablePlace{ws, copies, data, state, unmade}

	type row struct {
		name   string
		folder string
		places []WritablePlace
		fold   bool
		want   WritablePlace
		how    string
	}
	rows := []row{
		{"inside a workspace", ws.Path + "/bin", all, false, ws, "is inside"},
		{"holds a workspace", base + "/work", all, false, ws, "holds"},
		{"is a workspace", ws.Path, all, false, ws, "is"},
		{"inside a copy", copies.Path + "/bin", all, false, copies, "is inside"},
		{"holds a copy", base + "/clones", all, false, copies, "holds"},
		{"inside the data folder", data.Path + "/bin", all, false, data, "is inside"},
		{"holds the state root", base + "/state", all, false, state, "holds"},
		{"holds a workspace not made yet", base + "/later", all, false, unmade, "holds"},
		{"a link to a workspace", base + "/to-ws", all, false, ws, "is"},
		{"below a link to a workspace", base + "/to-ws/bin", all, false, ws, "is inside"},
		{"a workspace spelled by a link", ws.Path + "/bin", []WritablePlace{{base + "/to-ws", "workspace"}}, false,
			WritablePlace{base + "/to-ws", "workspace"}, "is inside"},
		{"a sibling", base + "/work/ws2", all, false, WritablePlace{}, ""},
		{"a sibling, case ignored", base + "/work/WS2", all, true, WritablePlace{}, ""},
		{"another case, inside", base + "/WORK/Ws/bin", all, true, ws, "is inside"},
		{"another case, holds", base + "/WORK", all, true, ws, "holds"},
		{"another case, equal", base + "/work/WS", all, true, ws, "is"},
		// Fail closed: what cannot be resolved may be the same folder ("?").
		{"a folder that cannot be resolved", loop + "/bin", all, false, ws, "?"},
		{"a place that cannot be resolved", base + "/work/ws2", []WritablePlace{{loop + "/ws", "workspace"}}, false,
			WritablePlace{loop + "/ws", "workspace"}, "?"},
		{"a place that cannot be resolved, then one that overlaps", ws.Path + "/bin",
			[]WritablePlace{{loop + "/ws", "workspace"}, ws}, false, ws, "is inside"},
		{"a relative folder", "work/ws2", all, false, ws, "?"},
		{"a relative place", base + "/work/ws2", []WritablePlace{{"ws", "workspace"}}, false, WritablePlace{"ws", "workspace"}, "?"},
		{"a place without a path", base + "/work/ws2", []WritablePlace{{"", "data"}}, false, WritablePlace{"", "data"}, "?"},
	}
	if runtime.GOOS != "darwin" {
		// On macOS the file system itself says these are one folder.
		rows = append(rows, row{"another case counts as another folder", base + "/work/WS", all, false, WritablePlace{}, ""})
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			o, err := findOverlap(r.folder, r.places, noAlias{}, r.fold)
			if err != nil {
				t.Fatal(err)
			}
			how := o.how
			if o.unsure != "" {
				how += "?"
			}
			if o.place != r.want || how != r.how {
				t.Fatalf("findOverlap(%q) = %+v; want %+v, %q", r.folder, o, r.want, r.how)
			}
			if r.fold {
				return
			}
			if got, ok := OverlapsWritable(r.folder, r.places); ok != (r.how != "") || got != r.want {
				t.Fatalf("OverlapsWritable(%q) = %+v, %v; want %+v", r.folder, got, ok, r.want)
			}
		})
	}
}

// noAlias is a machine where no folder is mounted at a second place.
type noAlias struct{}

func (noAlias) Alias(string, string) (bool, error) { return false, nil }

func (noAlias) PartMountedIn(string, string) (bool, error) { return false, nil }

func (noAlias) MountedAt(string) bool { return false }
func (noAlias) MountsIn(string) bool  { return false }

// aliases maps a mount point to the folder mounted there.
type aliases map[string]string

func (a aliases) Alias(p, dir string) (bool, error) {
	on := func(p string) string {
		for point, src := range a {
			if p == point || strings.HasPrefix(p, point+"/") {
				return src + p[len(point):]
			}
		}
		return p
	}
	p, dir = on(p), on(dir)
	return p == dir || strings.HasPrefix(p, dir+"/"), nil
}

func (a aliases) PartMountedIn(string, string) (bool, error) { return false, nil }

func (a aliases) MountedAt(p string) bool { return a[p] != "" }
func (a aliases) MountsIn(string) bool    { return false }

type brokenAlias struct{ noAlias }

func (brokenAlias) Alias(string, string) (bool, error) { return false, errors.New("no table") }

// One folder mounted at two places overlaps under both names (#308).
func TestFolderOverlapAlias(t *testing.T) {
	base := folderBase(t)
	ws := WritablePlace{folderMkdir(t, base, "ws"), "workspace"}
	folderMkdir(t, ws.Path, "tools", "bin")
	folderMkdir(t, base, "mnt", "bin")
	folderMkdir(t, base, "tools", "sub")
	folderMkdir(t, base, "wsmnt")
	mnt := aliases{base + "/mnt": ws.Path + "/tools"}
	for _, c := range []struct {
		name, folder string
		place        WritablePlace
		mounts       aliases
		how          string
	}{
		{"the folder is mounted from the workspace", base + "/mnt", ws, mnt, "is inside"},
		{"below such a mount", base + "/mnt/bin", ws, mnt, "is inside"},
		{"the workspace is mounted from the folder", base + "/tools", WritablePlace{base + "/wsmnt", "workspace"},
			aliases{base + "/wsmnt": base + "/tools/sub"}, "holds"},
		{"both names of one folder", base + "/mnt", WritablePlace{ws.Path + "/tools", "workspace"}, mnt, "is"},
		{"another folder", base + "/tools", ws, mnt, ""},
	} {
		o, err := findOverlap(c.folder, []WritablePlace{c.place}, c.mounts, false)
		if err != nil || o.how != c.how || o.unsure != "" {
			t.Errorf("%s: findOverlap = %+v, %v; want %q", c.name, o, err, c.how)
		}
	}
	if o, err := findOverlap(base+"/tools", []WritablePlace{ws}, brokenAlias{}, false); err == nil {
		t.Errorf("a table that cannot be followed: findOverlap = %+v, no error", o)
	}
}

type brokenPart struct{ noAlias }

func (brokenPart) PartMountedIn(string, string) (bool, error) { return false, errors.New("no table") }

// A box that can write a part of the folder can change its programs, and so can
// one whose workspace is partly mounted in the folder.
func TestFolderOverlapPartMounted(t *testing.T) {
	e := newFolderTestEnv(t)
	tools := folderMkdir(t, e.home, "tools")
	lib := folderMkdir(t, tools, "lib")
	x := folderMkdir(t, e.ws, "x")
	ws := WritablePlace{e.ws, "workspace"}
	far := folderMkdir(t, e.base, "far", "sub")
	for _, c := range []struct {
		name  string
		binds [][2]string
		how   string
	}{
		{"a part of the folder in the workspace", [][2]string{{lib, x}}, "is inside"},
		{"a program of it", [][2]string{{tools + "/prog", x}}, "is inside"},
		{"a part of the workspace in the folder", [][2]string{{x, lib}}, "holds"},
		{"one folder in both", [][2]string{{far, lib}, {filepath.Dir(far), x}}, "is inside"},
		{"another folder in the workspace", [][2]string{{far, x}}, ""},
	} {
		hm := folderMounts(t, c.binds...)
		o, err := findOverlap(tools, []WritablePlace{ws}, hm, false)
		if err != nil || o.how != c.how || o.unsure != "" {
			t.Errorf("%s: findOverlap = %+v, %v; want %q", c.name, o, err, c.how)
		}
		withHostMounts(t, hm, nil)
		if _, over := OverlapsWritable(tools, []WritablePlace{ws}); over != (c.how != "") {
			t.Errorf("%s: OverlapsWritable = %v", c.name, over)
		}
	}
	withHostMounts(t, folderMounts(t, [2]string{lib, x}), nil)
	want := FolderVerdict{Code: FolderWritable, Reason: "is inside the folder a box works in (" + e.ws + ")"}
	if v, err := CheckFolder(e.FolderEnv, tools); err != nil || v != want {
		t.Errorf("CheckFolder = %+v, %v; want %+v", v, err, want)
	}
	if o, err := findOverlap(tools, []WritablePlace{ws}, brokenPart{}, false); err == nil {
		t.Errorf("a table that cannot be followed: findOverlap = %+v, no error", o)
	}
}

// A box can put a link, a file or a locked folder where a place inside its
// workspace was recorded. The workspace covers that place, so one that leads
// nowhere now must not take every program folder out of every session. A place
// that still leads somewhere keeps its own say.
func TestFolderOverlapPlaceSpoiledInsideAnother(t *testing.T) {
	e := newFolderTestEnv(t)
	tools := folderMkdir(t, e.home, "tools")
	ops := folderMkdir(t, e.home, "ops")
	folderMkdir(t, e.ws, "mounted")
	disk := folderMkdir(t, e.base, "disk")
	folderMkdir(t, disk, "tools")
	for link, target := range map[string]string{
		e.ws + "/loop": "loop", e.ws + "/ops": ops, e.base + "/loop": "loop", e.base + "/ws2": "ws2",
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	folderWrite(t, 0o644, e.ws, "file")
	folderMkdir(t, e.ws, "locked", "sub")
	folderChmod(t, e.ws+"/locked", 0)
	t.Cleanup(func() { folderChmod(t, e.ws+"/locked", 0o755) })

	at := func(p string) WritablePlace { return WritablePlace{p, "workspace"} }
	ws, dir := at(e.ws), at(e.base+"/ws2")
	for _, c := range []struct {
		name, folder string
		places       []WritablePlace
		mounts       mountTable
		want         WritablePlace
		how          string // "?" is unsure
	}{
		{"a loop", tools, []WritablePlace{ws, at(e.ws + "/loop")}, noAlias{}, WritablePlace{}, ""},
		{"a loop, listed first", tools, []WritablePlace{at(e.ws + "/loop"), ws}, noAlias{}, WritablePlace{}, ""},
		{"below a loop", tools, []WritablePlace{ws, at(e.ws + "/loop/a/b")}, noAlias{}, WritablePlace{}, ""},
		{"below a file", tools, []WritablePlace{ws, at(e.ws + "/file/a")}, noAlias{}, WritablePlace{}, ""},
		{"below a locked folder", tools, []WritablePlace{ws, at(e.ws + "/locked/sub")}, noAlias{}, WritablePlace{}, ""},
		{"the workspace itself still counts", e.ws + "/bin", []WritablePlace{at(e.ws + "/loop"), ws}, noAlias{}, ws, "is inside"},
		// What the outer place does not cover.
		{"a loop in no other place", tools, []WritablePlace{ws, at(e.base + "/loop")}, noAlias{}, at(e.base + "/loop"), "?"},
		{"only the start of the name is the same", tools, []WritablePlace{ws, at(e.base + "/ws2/a")}, noAlias{}, at(e.base + "/ws2/a"), "?"},
		{"the outer place is lost as well", tools, []WritablePlace{ws, dir, at(dir.Path + "/a")}, noAlias{}, dir, "?"},
		{"the folder itself is lost", e.base + "/loop/bin", []WritablePlace{ws, at(e.ws + "/loop")}, noAlias{}, ws, "?"},
		// A place inside another can be somewhere else, and was before a box came.
		{"a link to a folder", ops, []WritablePlace{ws, at(e.ws + "/ops")}, noAlias{}, at(e.ws + "/ops"), "is"},
		{"a disk mounted in the workspace", disk + "/tools", []WritablePlace{ws, at(e.ws + "/mounted")},
			aliases{e.ws + "/mounted": disk}, at(e.ws + "/mounted"), "is inside"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if strings.Contains(c.name, "locked") && os.Geteuid() == 0 {
				t.Skip("root can enter it")
			}
			o, err := findOverlap(c.folder, c.places, c.mounts, false)
			how := o.how
			if o.unsure != "" {
				how += "?"
			}
			if err != nil || o.place != c.want || how != c.how {
				t.Fatalf("findOverlap = %+v, %v; want %+v, %q", o, err, c.want, c.how)
			}
			if _, err := newPlaceFinder(c.places, c.mounts, false); c.how == "" && err != nil {
				t.Errorf("newPlaceFinder: %v", err)
			}
		})
	}

	// The links in the folder are asked about the same places. One to a mount
	// point is compared with every place, so a covered one must be out of it.
	places := []WritablePlace{ws, at(e.ws + "/loop"), at(e.ws + "/loop/a")}
	f, err := newPlaceFinder(places, folderMounts(t, [2]string{ops, disk}), false)
	if err != nil {
		t.Fatal(err)
	}
	if pl, err := f.find(disk + "/x"); pl != nil || err != nil {
		t.Errorf("find on a mounted disk = %+v, %v; want none", pl, err)
	}
	if pl, err := f.find(e.ws + "/x"); err != nil || pl == nil || *pl != ws {
		t.Errorf("find in the workspace = %+v, %v; want %+v", pl, err, ws)
	}
	if f, err = newPlaceFinder([]WritablePlace{ws, at(e.ws + "/ops")}, noAlias{}, false); err != nil {
		t.Fatal(err)
	}
	if pl, err := f.find(ops + "/x"); err != nil || pl == nil || pl.Path != e.ws+"/ops" {
		t.Errorf("find where a place inside another leads = %+v, %v; want that place", pl, err)
	}
	for _, lost := range [][]WritablePlace{{at(e.base + "/loop"), ws}, {dir, at(dir.Path + "/a")}} {
		if _, err := newPlaceFinder(lost, noAlias{}, false); !errors.Is(err, syscall.ELOOP) {
			t.Errorf("newPlaceFinder(%+v): %v; want the loop", lost, err)
		}
	}

	if err := os.Symlink("../ops", tools+"/link"); err != nil {
		t.Fatal(err)
	}
	e.Writable = func() []WritablePlace { return places }
	if v, err := CheckFolder(e.FolderEnv, tools); err != nil || v.Code != "" {
		t.Errorf("CheckFolder = %+v, %v; want a pass", v, err)
	}
	if pl, over := OverlapsWritable(tools, places); over {
		t.Errorf("OverlapsWritable = %+v; want none", pl)
	}
}

func TestPlaceFinder(t *testing.T) {
	base := folderBase(t)
	ws := WritablePlace{folderMkdir(t, base, "ws"), "workspace"}
	folderMkdir(t, ws.Path, "tools", "bin")
	folderMkdir(t, base, "mnt", "bin")
	if err := os.Symlink(ws.Path, base+"/to-ws"); err != nil {
		t.Fatal(err)
	}
	later := WritablePlace{base + "/later/ws", "copy"}
	places := []WritablePlace{{base + "/to-ws", "workspace"}, later}
	f, err := newPlaceFinder(places, aliases{base + "/mnt": places[0].Path + "/tools"}, true) // the fake compares spellings
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{
		"/":                  "",
		base:                 "",
		base + "/ws2":        "",
		base + "/later":      "",
		ws.Path:              places[0].Path,
		ws.Path + "/none/x":  places[0].Path,
		later.Path + "/x":    later.Path,
		base + "/LATER/WS/x": later.Path,
		base + "/mnt":        places[0].Path,
		base + "/mnt/bin/x":  places[0].Path,
	} {
		pl, err := f.find(p)
		got := ""
		if pl != nil {
			got = pl.Path
		}
		if err != nil || got != want {
			t.Errorf("find(%s) = %q, %v; want %q", p, got, err, want)
		}
	}
}

func TestOverlapsWritableWithoutMountTable(t *testing.T) {
	base := folderBase(t)
	pl := WritablePlace{folderMkdir(t, base, "ws"), "workspace"}
	withHostMounts(t, box.HostMounts{}, errors.New("denied"))
	if got, ok := OverlapsWritable(folderMkdir(t, base, "tools"), []WritablePlace{pl}); !ok || got != pl {
		t.Fatalf("OverlapsWritable = %+v, %v; want an overlap", got, ok)
	}
}

func withHostMounts(t *testing.T, hm box.HostMounts, err error) {
	t.Helper()
	old := readHostMounts
	readHostMounts = func() (box.HostMounts, error) { return hm, err }
	t.Cleanup(func() { readHostMounts = old })
}

// No place at all means the list could not be made: the data folder is always in
// a true one. It must not read as "nothing overlaps".
func TestOverlapsWritableWithoutPlaces(t *testing.T) {
	if _, ok := OverlapsWritable(t.TempDir(), nil); !ok {
		t.Fatal("an empty list of writable places reads as no overlap")
	}
}
