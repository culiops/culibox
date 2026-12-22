package library

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
)

// folderTestEnv is a machine in one folder: a home, CuliBox's data folder and
// one workspace a box works in.
type folderTestEnv struct {
	base, home, data, ws string
	FolderEnv
}

func newFolderTestEnv(t *testing.T) folderTestEnv {
	t.Helper()
	base := folderBase(t)
	e := folderTestEnv{base: base, home: folderMkdir(t, base, "u", "home"),
		data: folderMkdir(t, base, "data"), ws: folderMkdir(t, base, "ws")}
	protected := []box.ProtectedDir{box.DataDirProtected(e.data)}
	e.FolderEnv = FolderEnv{
		Disk:     func(p string) (*box.FileID, error) { return box.CheckContextPathID(p, e.home, protected, nil) },
		Shared:   func(string) error { return nil },
		Writable: func() []WritablePlace { return []WritablePlace{{e.ws, "workspace"}} },
	}
	return e
}

func folderWrite(t *testing.T, mode os.FileMode, elem ...string) string {
	t.Helper()
	p := filepath.Join(elem...)
	folderMkdir(t, filepath.Dir(p))
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	folderChmod(t, p, mode) // whatever the umask is
	return p
}

func folderChmod(t *testing.T, p string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func folderFill(t *testing.T, dir string, n int) {
	t.Helper()
	folderMkdir(t, dir)
	for i := range n {
		f, err := os.Create(filepath.Join(dir, fmt.Sprintf("f%d", i)))
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
}

func TestCheckFolderPasses(t *testing.T) {
	e := newFolderTestEnv(t)
	d := folderMkdir(t, e.home, "ops-bin")
	folderWrite(t, 0o755, d, "deploy.sh")
	folderWrite(t, 0o644, d, "lib", "deep", "x.py")
	// A link's own mode is 0777 on Linux; it says nothing about who can write.
	if err := os.Symlink("deploy.sh", filepath.Join(d, "ship")); err != nil {
		t.Fatal(err)
	}
	v, err := CheckFolder(e.FolderEnv, d)
	if err != nil || v.Code != "" || v.Reason != "" || v.NotShared != nil {
		t.Fatalf("CheckFolder = %+v, %v; want a pass", v, err)
	}
	want, err := e.Disk(d)
	if err != nil {
		t.Fatal(err)
	}
	if (v.ID == nil) != (want == nil) || (want != nil && !v.ID.Same(*want)) {
		t.Fatalf("ID = %+v, want %+v", v.ID, want)
	}
}

func TestCheckFolderRefusals(t *testing.T) {
	cases := []struct {
		name         string
		make         func(t *testing.T, e folderTestEnv) string
		code, reason string
	}{
		{"missing", func(t *testing.T, e folderTestEnv) string { return e.home + "/none" }, FolderGone, "there is no folder at this path"},
		{"below a file", func(t *testing.T, e folderTestEnv) string { return folderWrite(t, 0o644, e.home, "f") + "/x" },
			FolderGone, "there is no folder at this path"},
		{"a regular file", func(t *testing.T, e folderTestEnv) string { return folderWrite(t, 0o755, e.home, "prog") },
			FolderFile, "there is no folder at this path"},
		{"not a full path", func(t *testing.T, e folderTestEnv) string { return "ops-bin" }, FolderPath, "there is no folder at this path"},
		{"empty", func(t *testing.T, e folderTestEnv) string { return "" }, FolderPath, "there is no folder at this path"},
		{"not a clean path", func(t *testing.T, e folderTestEnv) string { return e.home + "/x/../y" }, FolderPath, "there is no folder at this path"},
		{"a link in the path", func(t *testing.T, e folderTestEnv) string {
			folderMkdir(t, e.home, "real", "bin")
			if err := os.Symlink("real", e.home+"/link"); err != nil {
				t.Fatal(err)
			}
			return e.home + "/link/bin"
		}, FolderUnsafe, "a part of its path is a link"},
		{"a link", func(t *testing.T, e folderTestEnv) string {
			if err := os.Symlink(folderMkdir(t, e.home, "real"), e.home+"/link"); err != nil {
				t.Fatal(err)
			}
			return e.home + "/link"
		}, FolderUnsafe, "a part of its path is a link"},
		{"home", func(t *testing.T, e folderTestEnv) string { return e.home }, FolderUnsafe, "it is your home folder"},
		{"above home", func(t *testing.T, e folderTestEnv) string { return filepath.Dir(e.home) }, FolderUnsafe, "it holds your home folder"},
		{"below .ssh", func(t *testing.T, e folderTestEnv) string { return folderMkdir(t, e.home, ".ssh", "bin") },
			FolderUnsafe, "it is a system folder or one boxes use for themselves"},
		{"a system folder", func(t *testing.T, e folderTestEnv) string { return "/usr/local/bin" },
			FolderUnsafe, "it is a system folder or one boxes use for themselves"},
		{"the root", func(t *testing.T, e folderTestEnv) string { return "/" },
			FolderUnsafe, "it is a system folder or one boxes use for themselves"},
		{"the data folder", func(t *testing.T, e folderTestEnv) string { return e.data }, FolderUnsafe, "it is part of CuliBox's own folders"},
		{"inside the data folder", func(t *testing.T, e folderTestEnv) string { return folderMkdir(t, e.data, "bin") },
			FolderUnsafe, "it is part of CuliBox's own folders"},
		{"a socket inside", func(t *testing.T, e folderTestEnv) string {
			// Bound from inside the folder: a socket's path has a short limit.
			t.Chdir(folderMkdir(t, e.home, "bin", "a", "b"))
			l, err := net.Listen("unix", "s")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { l.Close() })
			return e.home + "/bin"
		}, FolderUnsafe, "it holds a socket or a named pipe"},
		{"a pipe inside", func(t *testing.T, e folderTestEnv) string {
			if err := syscall.Mkfifo(folderMkdir(t, e.home, "bin", "a")+"/p", 0o600); err != nil {
				t.Fatal(err)
			}
			return e.home + "/bin"
		}, FolderUnsafe, "it holds a socket or a named pipe"},
		{"1001 entries", func(t *testing.T, e folderTestEnv) string { folderFill(t, e.home+"/bin", 1001); return e.home + "/bin" },
			FolderUnsafe, "it holds more than 1000 files"},
		{"20001 entries in the tree", func(t *testing.T, e folderTestEnv) string {
			d := e.home + "/bin"
			for i := range 20 { // 20 folders of 999 files are 20000 entries; the file below is one more
				folderFill(t, fmt.Sprintf("%s/d%d", d, i), 999)
			}
			folderFill(t, d, 1)
			return d
		}, FolderUnsafe, "it is too large to check"},
		{"a hard link", func(t *testing.T, e folderTestEnv) string {
			if err := os.Link(folderWrite(t, 0o755, e.home, "bin", "a", "b", "prog"), e.ws+"/prog"); err != nil {
				t.Fatal(err)
			}
			return e.home + "/bin"
		}, FolderUnsafe, "a file in it also has another name on this computer (a hard link)"},
		{"others can write the folder", func(t *testing.T, e folderTestEnv) string {
			d := folderMkdir(t, e.home, "bin")
			folderChmod(t, d, 0o777|os.ModeSticky)
			return d
		}, FolderUnsafe, "other users of this computer can change it"},
		{"others can write a file", func(t *testing.T, e folderTestEnv) string {
			return filepath.Dir(folderWrite(t, 0o757, e.home, "bin", "prog"))
		}, FolderUnsafe, "other users of this computer can change it"},
		{"others can write a folder in it", func(t *testing.T, e folderTestEnv) string {
			folderChmod(t, folderMkdir(t, e.home, "bin", "lib"), 0o777)
			return e.home + "/bin"
		}, FolderUnsafe, "other users of this computer can change it"},
		{"others can add a file to a sticky folder in it", func(t *testing.T, e folderTestEnv) string {
			folderChmod(t, folderMkdir(t, e.home, "bin", "lib"), 0o777|os.ModeSticky)
			return e.home + "/bin"
		}, FolderUnsafe, "other users of this computer can change it"},
		{"others can write a parent", func(t *testing.T, e folderTestEnv) string {
			d := folderMkdir(t, e.home, "open", "mid", "bin")
			folderChmod(t, e.home+"/open", 0o777)
			return d
		}, FolderUnsafe, "other users of this computer can change it"},
		{"a folder in it that cannot be read", func(t *testing.T, e folderTestEnv) string {
			if os.Geteuid() == 0 {
				t.Skip("root reads any folder")
			}
			locked := folderMkdir(t, e.home, "bin", "a\nb")
			folderChmod(t, locked, 0)
			t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
			return e.home + "/bin"
		}, FolderUnsafe, "CuliBox cannot read everything in it"},
		{"a comma", func(t *testing.T, e folderTestEnv) string { return folderMkdir(t, e.home, "a,b") },
			FolderUnsafe, "its path has a character CuliBox cannot pass to a box"},
		{"a colon", func(t *testing.T, e folderTestEnv) string { return folderMkdir(t, e.home, "a:b") },
			FolderUnsafe, "its path has a character CuliBox cannot pass to a box"},
		{"a control character", func(t *testing.T, e folderTestEnv) string { return e.home + "/a\nb" },
			FolderUnsafe, "its path has a character CuliBox cannot pass to a box"},
		{"in a workspace", func(t *testing.T, e folderTestEnv) string { return folderMkdir(t, e.ws, "bin") },
			FolderWritable, "is inside the folder a box works in (<ws>)"},
		{"a workspace", func(t *testing.T, e folderTestEnv) string { return e.ws }, FolderWritable, "is the folder a box works in (<ws>)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newFolderTestEnv(t)
			v, err := CheckFolder(e.FolderEnv, c.make(t, e))
			if err != nil {
				t.Fatal(err)
			}
			want := FolderVerdict{Code: c.code, Reason: strings.ReplaceAll(c.reason, "<ws>", e.ws)}
			if v != want {
				t.Fatalf("verdict = %+v, want %+v", v, want)
			}
		})
	}
}

// The words of each kind of place (W8p), and the third relation.
func TestCheckFolderWritableWords(t *testing.T) {
	e := newFolderTestEnv(t)
	d := folderMkdir(t, e.home, "ops")
	inner := folderMkdir(t, d, "inner")
	for what, want := range map[string]string{
		"workspace": "holds the folder a box works in (" + inner + ")",
		"copy":      "holds a private copy of a repository (" + inner + ")",
		"data":      "holds CuliBox's data folder (" + inner + ")",
	} {
		e.Writable = func() []WritablePlace { return []WritablePlace{{inner, what}} }
		v, err := CheckFolder(e.FolderEnv, d)
		if err != nil || v != (FolderVerdict{Code: FolderWritable, Reason: want}) {
			t.Errorf("%s: verdict = %+v, %v; want %q", what, v, err, want)
		}
	}
}

func TestCheckFolderStickyParentOK(t *testing.T) {
	e := newFolderTestEnv(t)
	d := folderMkdir(t, e.home, "shared", "bin")
	folderChmod(t, e.home+"/shared", 0o777|os.ModeSticky)
	if v, err := CheckFolder(e.FolderEnv, d); err != nil || v.Code != "" {
		t.Fatalf("verdict = %+v, %v; want a pass", v, err)
	}
}

func TestCheckFolderNotSharedIsNotRefusal(t *testing.T) {
	e := newFolderTestEnv(t)
	d := folderMkdir(t, e.home, "bin")
	ns := &box.NotSharedError{Dir: d, Pending: true}
	e.Shared = func(p string) error {
		if p != d {
			t.Errorf("Shared asked about %q", p)
		}
		return ns
	}
	if v, err := CheckFolder(e.FolderEnv, d); err != nil || v.Code != "" || v.Reason != "" || v.NotShared != ns {
		t.Fatalf("verdict = %+v, %v; want a pass that is not shared", v, err)
	}
	// A folder that is refused is refused, shared or not.
	e.Writable = func() []WritablePlace { return []WritablePlace{{d, "workspace"}} }
	if v, err := CheckFolder(e.FolderEnv, d); err != nil || v.Code != FolderWritable {
		t.Fatalf("verdict = %+v, %v; want %s", v, err, FolderWritable)
	}
}

// What could not be checked is an error and never a pass.
func TestCheckFolderErrors(t *testing.T) {
	broken := errors.New("broken")
	check := func(name string, change func(e *folderTestEnv, d string)) {
		t.Run(name, func(t *testing.T) {
			e := newFolderTestEnv(t)
			d := folderMkdir(t, e.home, "bin")
			change(&e, d)
			if v, err := CheckFolder(e.FolderEnv, d); err == nil || v != (FolderVerdict{}) {
				t.Fatalf("CheckFolder = %+v, %v; want an error only", v, err)
			}
		})
	}
	check("the disk check", func(e *folderTestEnv, _ string) {
		e.Disk = func(string) (*box.FileID, error) { return nil, broken }
	})
	check("the share check", func(e *folderTestEnv, _ string) { e.Shared = func(string) error { return broken } })
	check("no disk check", func(e *folderTestEnv, _ string) { e.Disk = nil })
	check("no share check", func(e *folderTestEnv, _ string) { e.Shared = nil })
	check("no list of places", func(e *folderTestEnv, _ string) { e.Writable = nil })
	check("an empty list of places", func(e *folderTestEnv, _ string) { e.Writable = func() []WritablePlace { return nil } })
	check("no mount table", func(e *folderTestEnv, _ string) { withHostMounts(t, box.HostMounts{}, broken) })
	check("a mount table that was not read", func(e *folderTestEnv, _ string) { withHostMounts(t, box.HostMounts{}, nil) })
}

// The name of a file is the folder's, so an error that holds one is quoted. The
// error keeps its type.
func TestCheckFolderErrorsAreQuoted(t *testing.T) {
	e := newFolderTestEnv(t)
	d := folderMkdir(t, e.home, "bin")
	broken := errors.New("x\n2026/12/22 forged line")
	for name, change := range map[string]func(*FolderEnv){
		"disk":  func(env *FolderEnv) { env.Disk = func(string) (*box.FileID, error) { return nil, broken } },
		"share": func(env *FolderEnv) { env.Shared = func(string) error { return broken } },
	} {
		env := e.FolderEnv
		change(&env)
		if _, err := CheckFolder(env, d); !errors.Is(err, broken) || strings.Contains(err.Error(), "\n") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// folderMounts is the mount table of a machine with one disk and what is
// mounted from it a second time.
func folderMounts(t *testing.T, binds ...[2]string) box.HostMounts {
	t.Helper()
	table := "1 0 8:1 / / rw - ext4 /dev/sda1 rw\n"
	for i, b := range binds {
		table += fmt.Sprintf("%d 1 8:1 %s %s rw - ext4 /dev/sda1 rw\n", i+2, b[0], b[1])
	}
	hm, err := box.ParseHostMounts([]byte(table))
	if err != nil {
		t.Fatal(err)
	}
	return hm
}

func TestCheckFolderMountInside(t *testing.T) {
	e := newFolderTestEnv(t)
	d := folderMkdir(t, e.home, "bin")
	folderWrite(t, 0o755, d, "prog")
	want := FolderVerdict{Code: FolderUnsafe, Reason: "another disk or folder is mounted inside it"}
	for _, point := range []string{folderMkdir(t, d, "lib", "x"), d + "/prog"} {
		withHostMounts(t, folderMounts(t, [2]string{e.ws, point}), nil)
		if v, err := CheckFolder(e.FolderEnv, d); err != nil || v != want {
			t.Errorf("%s: verdict = %+v, %v; want %+v", point, v, err, want)
		}
	}
	withHostMounts(t, folderMounts(t), nil)
	if v, err := CheckFolder(e.FolderEnv, d); err != nil || v.Code != "" {
		t.Errorf("no mount: verdict = %+v, %v; want a pass", v, err)
	}
}

// The table says the folder is a second name of one in the workspace. The disk
// of a test cannot be made to agree, so the answer is an error; a pass would
// mean the table was not asked. (How a confirmed one is worded:
// TestFolderOverlapAlias.)
func TestCheckFolderAsksTheMountTable(t *testing.T) {
	e := newFolderTestEnv(t)
	d := folderMkdir(t, e.home, "bin")
	withHostMounts(t, folderMounts(t, [2]string{folderMkdir(t, e.ws, "tools"), d}), nil)
	if v, err := CheckFolder(e.FolderEnv, d); err == nil {
		t.Errorf("the folder: verdict = %+v, no error", v)
	}
	// The same for what a link leads to.
	far := folderMkdir(t, e.home, "far")
	folderWrite(t, 0o755, far, "prog")
	if err := os.Symlink(far+"/prog", d+"/prog"); err != nil {
		t.Fatal(err)
	}
	withHostMounts(t, folderMounts(t, [2]string{e.ws + "/tools", far}), nil)
	if v, err := CheckFolder(e.FolderEnv, d); err == nil {
		t.Errorf("a link: verdict = %+v, no error", v)
	}
	// And when it is mounted inside the workspace.
	withHostMounts(t, folderMounts(t, [2]string{far, e.ws + "/tools"}), nil)
	if v, err := CheckFolder(e.FolderEnv, d); err == nil {
		t.Errorf("a link to what is mounted in the workspace: verdict = %+v, no error", v)
	}
}

// A place CuliBox cannot find is no proof of an overlap, and none of a pass.
func TestCheckFolderPlaceNotResolved(t *testing.T) {
	e := newFolderTestEnv(t)
	d := folderMkdir(t, e.home, "bin")
	if err := os.Symlink("loop", e.base+"/loop"); err != nil {
		t.Fatal(err)
	}
	place := e.base + "/loop/ws"
	e.Writable = func() []WritablePlace { return []WritablePlace{{place, "copy"}} }
	var logged strings.Builder
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	v, err := CheckFolder(e.FolderEnv, d)
	want := FolderVerdict{Code: FolderUnsafe, Reason: "CuliBox cannot check whether it overlaps a private copy of a repository (" + place + ")"}
	if err != nil || v != want {
		t.Fatalf("verdict = %+v, %v; want %+v", v, err, want)
	}
	if !strings.Contains(logged.String(), "too many levels of symbolic links") {
		t.Errorf("the log does not say why: %s", logged.String())
	}
}

// A program that is a link runs what the link leads to, so a link into a place a
// box can write is refused like a hard link.
func TestCheckFolderLinks(t *testing.T) {
	into := func(name string) string {
		return name + " in it is a link into the folder a box works in (<ws>), which a box can change"
	}
	const unknown = "CuliBox cannot tell where the link prog in it leads"
	for _, c := range []struct {
		name, link, target string
		reason             string // "" passes
	}{
		{"to a program elsewhere", "prog", "<home>/far/prog", ""},
		{"inside the folder", "prog", "real", ""},
		{"to a folder elsewhere", "prog", "<home>/far", ""},
		{"into the workspace", "prog", "<ws>/prog", into("prog")},
		{"to the workspace", "prog", "<ws>", into("prog")},
		{"to a folder that holds the workspace", "prog", "<base>", ""},
		{"by a relative path", "prog", "../../../ws/prog", into("prog")},
		{"by a second link", "prog", "<home>/far/hop", into("prog")},
		{"out again by a link of the workspace", "prog", "<ws>/out/prog", into("prog")},
		{"to nothing", "prog", "<home>/none/prog", ""},
		{"to nothing yet in the workspace", "prog", "<ws>/none/prog", into("prog")},
		{"to itself", "prog", "prog", unknown},
		{"with an odd name", "a\nb\u202e", "<ws>/prog", into(`a\x0ab\xe2\x80\xae`)},
		{"with a long name", strings.Repeat("n", 200), "<ws>/prog", into(strings.Repeat("n", 59) + "…" + strings.Repeat("n", 60))},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newFolderTestEnv(t)
			d := folderMkdir(t, e.home, "bin")
			folderWrite(t, 0o755, d, "real")
			folderWrite(t, 0o755, e.ws, "prog")
			far := folderMkdir(t, e.home, "far")
			folderWrite(t, 0o755, far, "prog")
			r := strings.NewReplacer("<ws>", e.ws, "<home>", e.home, "<base>", e.base)
			for link, target := range map[string]string{
				far + "/hop": e.ws + "/prog", e.ws + "/out": far, filepath.Join(d, c.link): r.Replace(c.target),
			} {
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
			}
			var want FolderVerdict
			if c.reason != "" {
				want = FolderVerdict{Code: FolderUnsafe, Reason: r.Replace(c.reason)}
			}
			v, err := CheckFolder(e.FolderEnv, d)
			v.ID = nil
			if err != nil || v != want {
				t.Fatalf("verdict = %+v, %v; want %+v", v, err, want)
			}
		})
	}
	t.Run("deeper is not looked at", func(t *testing.T) {
		e := newFolderTestEnv(t)
		if err := os.Symlink(e.ws, folderMkdir(t, e.home, "bin", "lib")+"/x"); err != nil {
			t.Fatal(err)
		}
		if v, err := CheckFolder(e.FolderEnv, e.home+"/bin"); err != nil || v.Code != "" {
			t.Fatalf("verdict = %+v, %v; want a pass", v, err)
		}
	})
	if os.Geteuid() != 0 {
		t.Run("behind a folder that cannot be read", func(t *testing.T) {
			e := newFolderTestEnv(t)
			locked := folderMkdir(t, e.home, "locked")
			if err := os.Symlink(locked+"/x/prog", folderMkdir(t, e.home, "bin")+"/prog"); err != nil {
				t.Fatal(err)
			}
			folderChmod(t, locked, 0)
			t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
			if v, err := CheckFolder(e.FolderEnv, e.home+"/bin"); err != nil || v != (FolderVerdict{Code: FolderUnsafe, Reason: unknown}) {
				t.Fatalf("verdict = %+v, %v", v, err)
			}
		})
	}
}

// TestFolderCheckCost logs what the check of a folder costs at a spawn: 200
// programs, 2000 files in two levels below, 50 places a box can write.
//
//	LIB3A_COST=1 go test ./internal/library/ -run TestFolderCheckCost -count=1 -v
func TestFolderCheckCost(t *testing.T) {
	if os.Getenv("LIB3A_COST") != "1" {
		t.Skip("set LIB3A_COST=1 to measure")
	}
	e := newFolderTestEnv(t)
	d := folderCostTree(t, e.home+"/bin")
	var places []WritablePlace
	for i := range 50 {
		places = append(places, WritablePlace{folderMkdir(t, e.base, "places", fmt.Sprintf("p%d", i), "ws"), "workspace"})
	}
	e.Writable = func() []WritablePlace { return places }

	median := func(name string, f func() error) {
		var took []time.Duration
		for range 5 {
			start := time.Now()
			if err := f(); err != nil {
				t.Fatal(err)
			}
			took = append(took, time.Since(start))
		}
		slices.Sort(took)
		t.Logf("%s: median %v of %v (in %s)", name, took[2], took, d)
	}
	check := func() error {
		v, err := CheckFolder(e.FolderEnv, d)
		if err == nil && v.Code != "" {
			err = fmt.Errorf("refused: %+v", v)
		}
		return err
	}
	median("CheckFolder", check)
	median("inventoryFolder", func() error {
		_, err := inventoryFolder(d, nil, "amd64")
		return err
	})
	median("ScanToolFolder", func() error {
		hm, err := box.ReadHostMounts()
		if err == nil {
			_, err = box.ScanToolFolder(d, hm)
		}
		return err
	})
	// The worst case for links: each leads to a folder of its own.
	for i := range 200 {
		far := folderWrite(t, 0o755, e.home, "far", fmt.Sprintf("v%d", i), "bin", "prog")
		if err := os.Symlink(far, filepath.Join(d, fmt.Sprintf("l%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	median("CheckFolder with 200 links", check)
}

// folderCostTree makes 100 shell scripts, 50 Python scripts and 50 copies of a
// compiled program in d, and 2000 files in ten folders and ten more below them.
func folderCostTree(t *testing.T, d string) string {
	t.Helper()
	folderMkdir(t, d)
	bin, err := os.ReadFile("/bin/true")
	if err != nil {
		if bin, err = os.ReadFile("/usr/bin/true"); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 200 {
		name, body := fmt.Sprintf("s%d.sh", i), []byte("#!/bin/sh\necho ok\n")
		switch {
		case i >= 150:
			name, body = fmt.Sprintf("b%d", i), bin
		case i >= 100:
			name, body = fmt.Sprintf("p%d.py", i), []byte("#!/usr/bin/env python3\nprint('ok')\n")
		}
		if err := os.WriteFile(filepath.Join(d, name), body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 10 {
		sub := filepath.Join(d, fmt.Sprintf("lib%d", i))
		folderFill(t, sub, 100)
		folderFill(t, filepath.Join(sub, "deep"), 100)
	}
	return d
}

// A place a box writes whose disk does not answer: the folder is refused in
// time, and the reason names the place, not the folder.
func TestCheckFolderNamesAPlaceThatHangs(t *testing.T) {
	e := newFolderTestEnv(t)
	p := folderMkdir(t, e.base, "tools")
	hung, gone := filepath.Join(e.base, "net"), make(chan struct{})
	old := box.ToolReads
	box.ToolReads = &box.FolderReads{Answer: 200 * time.Millisecond, Check: 5 * time.Second, Look: func(p string) error {
		if p == hung {
			<-gone
		}
		return nil
	}}
	t.Cleanup(func() { close(gone); box.ToolReads = old })
	e.Writable = func() []WritablePlace { return []WritablePlace{{e.ws, "workspace"}, {hung, "copy"}} }
	start := time.Now()
	got, err := CheckFolder(e.FolderEnv, p)
	want := FolderVerdict{Code: FolderUnsafe, Reason: "CuliBox cannot check whether it overlaps a private copy of a repository (" + hung + "), because the disk of that place does not answer"}
	if err != nil || got != want {
		t.Errorf("verdict = %+v, %v; want %+v", got, err, want)
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Errorf("it took %v", d)
	}
}

// A place that other starts still read is not one whose disk is dead.
func TestCheckFolderPlaceBehindOthers(t *testing.T) {
	e := newFolderTestEnv(t)
	p := folderMkdir(t, e.base, "tools")
	place, begun, release := filepath.Join(e.base, "slow"), make(chan struct{}), make(chan struct{})
	old := box.ToolReads
	box.ToolReads = &box.FolderReads{Answer: 5 * time.Second, Check: 5 * time.Second, Look: func(p string) error {
		if p == place {
			begun <- struct{}{}
			<-release
		}
		return nil
	}}
	var wg sync.WaitGroup
	t.Cleanup(func() { close(release); wg.Wait(); box.ToolReads = old })
	for range 4 {
		wg.Go(func() { box.ToolReads.NoAnswer([]string{place}) })
	}
	for range 4 {
		<-begun
	}
	box.ToolReads.Answer = 300 * time.Millisecond // of the next one only
	e.Writable = func() []WritablePlace { return []WritablePlace{{place, "workspace"}} }
	got, err := CheckFolder(e.FolderEnv, p)
	want := FolderVerdict{Code: FolderUnsafe, Reason: "CuliBox cannot check whether it overlaps the folder a box works in (" + place + "): other starts are still reading that folder; try again"}
	if err != nil || got != want {
		t.Errorf("verdict = %+v, %v; want %+v", got, err, want)
	}
}
