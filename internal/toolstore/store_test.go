package toolstore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/datacompat"
)

var testNow = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

// openStore is a store in a new data folder. Free disk is faked: the test's
// temp folder may be a small tmpfs, under the store's floor.
func openStore(t *testing.T) (*Store, string) {
	t.Helper()
	data := t.TempDir()
	s, err := Open(data, func() time.Time { return testNow })
	if err != nil {
		t.Fatal(err)
	}
	s.free = func(string) (uint64, error) { return 1 << 40, nil }
	t.Cleanup(func() { writable(data) })
	return s, filepath.Join(data, DirName)
}

// writable gives every folder back its owner write bit, so t.TempDir can go.
func writable(dir string) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
}

func mustWrite(t *testing.T, p, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

// stage writes a tiny finished tree into tmp/<job>/tree, as the import and the
// bin step leave one, and returns its path under the store.
func stage(t *testing.T, s *Store, dir, job string) string {
	t.Helper()
	rel, err := s.NewTmp(job)
	if err != nil {
		t.Fatal(err)
	}
	rel += "/tree"
	tree := filepath.Join(dir, filepath.FromSlash(rel))
	mustWrite(t, filepath.Join(tree, "files/bin/tofu"), "#!/bin/sh\n", 0o755|os.ModeSetuid)
	mustWrite(t, filepath.Join(tree, "files/share/doc"), "doc", 0o644)
	if err := os.MkdirAll(filepath.Join(tree, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../files/bin/tofu", filepath.Join(tree, "bin/tofu")); err != nil {
		t.Fatal(err)
	}
	return rel
}

func place(t *testing.T, s *Store, dir, arch, entry, vid string) {
	t.Helper()
	rel := stage(t, s, dir, "job")
	if err := s.Place(arch, entry, vid, rel, Record{Version: vid}); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearTmp(); err != nil {
		t.Fatal(err)
	}
}

// An install.json of an earlier CuliBox has the address's path too. It is still
// a version that is there.
func TestStoreReadsARecordWithASourcePath(t *testing.T) {
	s, dir := openStore(t)
	place(t, s, dir, "amd64", "tofu", "1")
	name := filepath.Join(dir, storeDir, "amd64", "tofu", "1", recordFile)
	old := `{"entry":"tofu","vid":"1","arch":"amd64","version":"v1","source_host":"github.com","source_path":"/o/r/tool.tar.gz"}`
	if err := errors.Join(os.Chmod(name, 0o600), os.WriteFile(name, []byte(old), 0o600)); err != nil {
		t.Fatal(err)
	}
	if rec, ok := s.Ready("amd64", "tofu", "1"); !ok || rec.Version != "v1" || rec.SourceHost != "github.com" {
		t.Errorf("ready %v, record %+v", ok, rec)
	}
}

// snapshot lists everything under dir with its mode, and the content of files
// and links, without following a link.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		fmt.Fprintf(&b, "%s %s", rel, fi.Mode())
		switch {
		case fi.Mode().IsRegular():
			c, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, " %q", c)
		case fi.Mode()&fs.ModeSymlink != 0:
			to, err := os.Readlink(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, " -> %s", to)
		}
		b.WriteByte('\n')
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func refusedCode(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Code
	}
	return ""
}

func TestStoreLayoutAndModes(t *testing.T) {
	s, dir := openStore(t)
	rel := stage(t, s, dir, "job1")
	rec := Record{Installer: "release", Version: "1.0", Programs: []Program{{Name: "tofu", Path: "bin/tofu"}}, Actor: "me"}
	if err := s.Place("amd64", "tofu", "1.0", rel, rec); err != nil {
		t.Fatal(err)
	}
	v := filepath.Join(dir, "store/amd64/tofu/1.0")
	if got := names(t, v); !slices.Equal(got, []string{"bin", "files", "install.json"}) {
		t.Fatalf("version folder holds %v", got)
	}
	for p, want := range map[string]fs.FileMode{
		".": fs.ModeDir | 0o700, "store": fs.ModeDir | 0o700, "tmp": fs.ModeDir | 0o700, "logs": fs.ModeDir | 0o700,
		"store/amd64": fs.ModeDir | 0o700, "store/amd64/tofu": fs.ModeDir | 0o700,
		"store/amd64/tofu/1.0": fs.ModeDir | 0o700, "store/amd64/tofu/1.0/files": fs.ModeDir | 0o700,
		"store/amd64/tofu/1.0/files/bin": fs.ModeDir | 0o700, "store/amd64/tofu/1.0/bin": fs.ModeDir | 0o700,
		"store/amd64/tofu/1.0/files/bin/tofu": 0o500, "store/amd64/tofu/1.0/files/share/doc": 0o400,
		"store/amd64/tofu/1.0/install.json": 0o400,
	} {
		fi, err := os.Lstat(filepath.Join(dir, p))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != want {
			t.Errorf("%s: mode %s, want %s", p, fi.Mode(), want)
		}
	}
	if to, err := os.Readlink(filepath.Join(v, "bin/tofu")); err != nil || to != "../files/bin/tofu" {
		t.Errorf("bin/tofu -> %q, %v", to, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the staged tree is still there: %v", err)
	}

	got, ok := s.Ready("amd64", "tofu", "1.0")
	if !ok {
		t.Fatal("not ready")
	}
	want := rec
	want.Entry, want.Vid, want.Arch, want.FinishedAt = "tofu", "1.0", ArchAMD64, testNow
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Errorf("record = %+v\nwant %+v", got, want)
	}
	for _, miss := range [][3]string{{"arm64", "tofu", "1.0"}, {"amd64", "tofu", "2.0"}, {"amd64", "other", "1.0"}} {
		if _, ok := s.Ready(miss[0], miss[1], miss[2]); ok {
			t.Errorf("Ready%v = true", miss)
		}
	}

	host, id, err := s.VersionDir("amd64", "tofu", "1.0")
	if err != nil || host != v {
		t.Fatalf("VersionDir = %q, %v; want %q", host, err, v)
	}
	if runtime.GOOS == "linux" && id == nil {
		t.Error("VersionDir gave no identity")
	}
	if _, _, err := s.VersionDir("amd64", "tofu", "2.0"); !errors.Is(err, ErrNotFound) {
		t.Errorf("VersionDir of a missing version: %v", err)
	}
}

func TestStorePlaceRefuses(t *testing.T) {
	s, dir := openStore(t)
	place(t, s, dir, "amd64", "tofu", "1.0")
	before := snapshot(t, filepath.Join(dir, "store"))

	rel := stage(t, s, dir, "again")
	if err := s.Place("amd64", "tofu", "1.0", rel, Record{}); !errors.Is(err, ErrExists) {
		t.Errorf("an existing vid: %v", err)
	}
	for _, bad := range []string{"", "tmp", "store/amd64/tofu/1.0", "tmp/../store/amd64/tofu/1.0", "/etc", "tmp/nothing/tree", "tmp/again"} {
		if err := s.Place("amd64", "tofu", "2.0", bad, Record{}); err == nil {
			t.Errorf("Place from %q passed", bad)
		}
	}
	pipe := stage(t, s, dir, "pipe")
	if err := syscall.Mkfifo(filepath.Join(dir, filepath.FromSlash(pipe), "files/pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Place("amd64", "tofu", "2.0", pipe, Record{}); err == nil {
		t.Error("a tree with a FIFO was placed")
	}
	if after := snapshot(t, filepath.Join(dir, "store")); after != before {
		t.Errorf("store/ changed:\n%s\nwas:\n%s", after, before)
	}
}

func TestStoreNeverHalfVisible(t *testing.T) {
	s, dir := openStore(t)
	empty := snapshot(t, filepath.Join(dir, "store"))

	// While a tree is written, nothing is under store/.
	rel := stage(t, s, dir, "job1")
	if got := snapshot(t, filepath.Join(dir, "store")); got != empty {
		t.Errorf("staging shows under store/:\n%s", got)
	}

	// A Place that fails at the rename leaves store/ as it was.
	rename := s.rename
	s.rename = func(*os.Root, string, string) error { return errors.New("injected") }
	if err := s.Place("amd64", "tofu", "1.0", rel, Record{}); err == nil {
		t.Fatal("Place passed with a failing rename")
	}
	if got := snapshot(t, filepath.Join(dir, "store")); got != empty {
		t.Errorf("a failed Place left this under store/:\n%s", got)
	}
	if _, ok := s.Ready("amd64", "tofu", "1.0"); ok {
		t.Error("ready after a failed Place")
	}
	if err := s.ClearTmp(); err != nil {
		t.Fatal(err)
	}
	if got := names(t, filepath.Join(dir, "tmp")); len(got) != 0 {
		t.Errorf("tmp/ holds %v after ClearTmp", got)
	}

	// Remove takes the whole version out of store/ in one step before it
	// deletes anything, so a delete that stops part way leaves no half tool.
	s.rename = rename
	place(t, s, dir, "amd64", "tofu", "1.0")
	whole := snapshot(t, filepath.Join(dir, "store/amd64/tofu/1.0"))
	var moved string
	s.rename = func(r *os.Root, from, to string) error {
		if from != "store/amd64/tofu/1.0" {
			return rename(r, from, to)
		}
		if got := snapshot(t, filepath.Join(dir, from)); got != whole {
			t.Errorf("something was deleted before the version left store/:\n%s", got)
		}
		moved = to
		return rename(r, from, to)
	}
	if err := s.Remove("amd64", "tofu", "1.0"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(moved, "tmp/") {
		t.Errorf("removed by way of %q, want a folder in tmp/", moved)
	}
	// The processor's folder stays; nothing of the tool does.
	if got := names(t, filepath.Join(dir, "store/amd64")); len(got) != 0 {
		t.Errorf("store/amd64 after Remove: %v", got)
	}
	if got := names(t, filepath.Join(dir, "tmp")); len(got) != 0 {
		t.Errorf("tmp/ holds %v after Remove", got)
	}
}

func TestStoreRemoveNeverFollows(t *testing.T) {
	s, dir := openStore(t)
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "keep"), "mine", 0o400)
	if err := os.Chmod(outside, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(outside, 0o700) })
	before := snapshot(t, outside)

	rel := stage(t, s, dir, "job")
	if err := os.Symlink(outside, filepath.Join(dir, filepath.FromSlash(rel), "files/out")); err != nil {
		t.Fatal(err)
	}
	if err := s.Place("amd64", "tofu", "1.0", rel, Record{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove("amd64", "tofu", "1.0"); err != nil {
		t.Fatal(err)
	}
	if after := snapshot(t, outside); after != before {
		t.Errorf("the folder outside changed:\n%s\nwas:\n%s", after, before)
	}
	if err := s.Remove("amd64", "tofu", "1.0"); err != nil {
		t.Errorf("removing what is not there: %v", err)
	}
}

func TestStoreRefusesLinks(t *testing.T) {
	for _, at := range []string{"", "store", "store/amd64", "store/amd64/tofu", "store/amd64/tofu/1.0"} {
		t.Run("at tools/"+at, func(t *testing.T) {
			s, dir := openStore(t)
			place(t, s, dir, "amd64", "tofu", "1.0")
			rel := stage(t, s, dir, "next")
			link := filepath.Join(dir, at)
			away := filepath.Join(t.TempDir(), "away")
			if err := os.Rename(link, away); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(away, link); err != nil {
				t.Fatal(err)
			}
			before := snapshot(t, away)

			if _, ok := s.Ready("amd64", "tofu", "1.0"); ok {
				t.Error("Ready = true")
			}
			if _, _, err := s.VersionDir("amd64", "tofu", "1.0"); err == nil {
				t.Error("VersionDir passed")
			}
			// Another version of the same entry; for the vid link, the same one.
			vid := "2.0"
			if at == "store/amd64/tofu/1.0" {
				vid = "1.0"
			}
			if err := s.Place("amd64", "tofu", vid, rel, Record{}); err == nil {
				t.Error("Place passed")
			}
			if err := s.Remove("amd64", "tofu", "1.0"); err == nil {
				t.Error("Remove passed")
			}
			if err := s.Sweep(func(string, string, string) bool { return false }); err == nil {
				t.Error("Sweep passed")
			}
			if _, err := s.Usage(); err == nil {
				t.Error("Usage passed")
			}
			// A link at the store's own folders stops everything else too.
			if at == "" || at == "store" {
				if _, err := s.NewTmp("more"); err == nil {
					t.Error("NewTmp passed")
				}
				if err := s.ClearTmp(); err == nil {
					t.Error("ClearTmp passed")
				}
				if _, err := s.State(); err == nil {
					t.Error("State passed")
				}
				if err := s.SetCurrent("amd64", "tofu", "1.0"); err == nil {
					t.Error("SetCurrent passed")
				}
				if _, err := Open(filepath.Dir(dir), nil); err == nil {
					t.Error("Open passed")
				}
			}
			if after := snapshot(t, away); after != before {
				t.Errorf("the link's target changed:\n%s\nwas:\n%s", after, before)
			}
			if fi, err := os.Lstat(link); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
				t.Errorf("the link is gone: %v", err)
			}
		})
	}
}

func TestStoreRefusesLinkedFiles(t *testing.T) {
	s, dir := openStore(t)
	place(t, s, dir, "amd64", "tofu", "1.0")
	for _, name := range []string{"state.json", "store/amd64/tofu/1.0/install.json"} {
		p := filepath.Join(dir, name)
		away := filepath.Join(dir, "away")
		if name == "state.json" {
			mustWrite(t, away, `{"version":1}`, 0o600)
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Rename(p, away); err != nil {
			t.Fatal(err)
		}
		// A relative link that stays inside the store: os.Root would follow it.
		to, err := filepath.Rel(filepath.Dir(p), away)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.State(); !errors.Is(err, ErrCorrupt) {
		t.Errorf("a linked state.json: %v", err)
	}
	if _, ok := s.Ready("amd64", "tofu", "1.0"); ok {
		t.Error("ready with a linked install.json")
	}
}

func TestStoreBadNames(t *testing.T) {
	s, dir := openStore(t)
	rel := stage(t, s, dir, "job")
	before := snapshot(t, dir)
	for _, c := range [][3]string{
		{"386", "tofu", "1.0"}, {"..", "tofu", "1.0"}, {"amd64", "..", "1.0"}, {"amd64", "a/b", "1.0"},
		{"amd64", "tofu", ".."}, {"amd64", "tofu", "a:b"}, {"amd64", "tofu", ""},
	} {
		if err := s.Place(c[0], c[1], c[2], rel, Record{}); err == nil {
			t.Errorf("Place%v passed", c)
		}
		if err := s.Remove(c[0], c[1], c[2]); err == nil {
			t.Errorf("Remove%v passed", c)
		}
		if _, _, err := s.VersionDir(c[0], c[1], c[2]); err == nil {
			t.Errorf("VersionDir%v passed", c)
		}
		if _, ok := s.Ready(c[0], c[1], c[2]); ok {
			t.Errorf("Ready%v = true", c)
		}
		if err := s.SetCurrent(c[0], c[1], c[2]); err == nil {
			t.Errorf("SetCurrent%v passed", c)
		}
		if err := s.SetFailed(c[0], c[1], c[2], CodeDisk); err == nil {
			t.Errorf("SetFailed%v passed", c)
		}
	}
	for _, job := range []string{"", "..", "a/b", ".x", "A"} {
		if _, err := s.NewTmp(job); err == nil {
			t.Errorf("NewTmp(%q) passed", job)
		}
	}
	if after := snapshot(t, dir); after != before {
		t.Errorf("the store changed:\n%s\nwas:\n%s", after, before)
	}
	if _, err := s.NewTmp("job"); err == nil {
		t.Error("NewTmp of a job that has a folder passed")
	}
}

func TestStoreStateFile(t *testing.T) {
	s, dir := openStore(t)
	st, err := s.State()
	if err != nil || len(st.Current) != 0 || len(st.Failed) != 0 {
		t.Fatalf("State of a new store = %+v, %v", st, err)
	}
	if err := s.SetFailed("amd64", "tofu", "1.0", CodeChecksum); err != nil {
		t.Fatal(err)
	}
	if err := s.SetFailed("arm64", "tofu", "1.0", CodeDisk); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"version":1,"current":{},"failed":{"tofu":{` +
		`"amd64":{"vid":"1.0","code":"checksum","at":"2026-12-22T10:00:00Z"},` +
		`"arm64":{"vid":"1.0","code":"disk","at":"2026-12-22T10:00:00Z"}}}}` + "\n"
	if string(b) != want {
		t.Errorf("state.json = %s\nwant %s", b, want)
	}

	// A success ends that processor's failure only.
	place(t, s, dir, "amd64", "tofu", "1.0")
	st, err = s.State()
	if err != nil {
		t.Fatal(err)
	}
	if st.Current["tofu"][ArchAMD64] != "1.0" || len(st.Failed["tofu"]) != 1 || st.Failed["tofu"][ArchARM64].Code != CodeDisk {
		t.Errorf("State = %+v", st)
	}

	// Remove forgets what state.json says about that version, and only that one.
	place(t, s, dir, "amd64", "kubectl", "9")
	if err := s.Remove("amd64", "tofu", "1.0"); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove("arm64", "tofu", "1.0"); err != nil {
		t.Fatal(err)
	}
	st, err = s.State()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Current) != 1 || st.Current["kubectl"][ArchAMD64] != "9" || len(st.Failed) != 0 {
		t.Errorf("State after Remove = %+v", st)
	}
}

func TestStoreStateFileRefused(t *testing.T) {
	for name, c := range map[string]struct {
		content string
		want    error
	}{
		"newer":          {`{"version":2,"current":[]}`, datacompat.ErrNewer},
		"not JSON":       {`{`, ErrCorrupt},
		"no version":     {`{}`, ErrCorrupt},
		"bad name":       {`{"version":1,"current":{"../x":{"amd64":"1"}}}`, ErrCorrupt},
		"bad processor":  {`{"version":1,"current":{"tofu":{"386":"1"}}}`, ErrCorrupt},
		"bad vid":        {`{"version":1,"current":{"tofu":{"amd64":".."}}}`, ErrCorrupt},
		"bad failed vid": {`{"version":1,"failed":{"tofu":{"amd64":{"vid":"a/b"}}}}`, ErrCorrupt},
		"too large":      {`{"version":1}` + strings.Repeat(" ", 1<<20), ErrCorrupt},
	} {
		t.Run(name, func(t *testing.T) {
			s, dir := openStore(t)
			place(t, s, dir, "amd64", "tofu", "1.0")
			rel := stage(t, s, dir, "next")
			mustWrite(t, filepath.Join(dir, "state.json"), c.content, 0o600)
			before := snapshot(t, dir)
			_, err := s.State()
			for op, err := range map[string]error{
				"State":      err,
				"SetCurrent": s.SetCurrent("amd64", "tofu", "1.0"),
				"SetFailed":  s.SetFailed("amd64", "tofu", "1.0", CodeDisk),
				"Place":      s.Place("amd64", "tofu", "2.0", rel, Record{}),
				"Remove":     s.Remove("amd64", "tofu", "1.0"),
				"Sweep":      s.Sweep(func(string, string, string) bool { return false }),
			} {
				if !errors.Is(err, c.want) {
					t.Errorf("%s: %v, want %v", op, err, c.want)
				}
			}
			if after := snapshot(t, dir); after != before {
				t.Errorf("the store changed:\n%.2000s\nwas:\n%.2000s", after, before)
			}
		})
	}
}

func TestStoreSweepKeeps(t *testing.T) {
	s, dir := openStore(t)
	place(t, s, dir, "amd64", "tofu", "1.0")
	place(t, s, dir, "amd64", "tofu", "2.0")
	place(t, s, dir, "arm64", "tofu", "1.0")
	place(t, s, dir, "amd64", "eksctl", "1.0")
	// Not the store's: left alone.
	mustWrite(t, filepath.Join(dir, "store/.DS_Store"), "x", 0o600)
	mustWrite(t, filepath.Join(dir, "store/amd64/.DS_Store"), "x", 0o600)
	mustWrite(t, filepath.Join(dir, "store/riscv64/tofu/1.0/x"), "x", 0o600)

	// Current versions stay whatever keep says; these two are no longer current.
	for _, c := range [][2]string{{"arm64", "tofu"}, {"amd64", "eksctl"}} {
		if err := s.ClearCurrent(c[0], c[1]); err != nil {
			t.Fatal(err)
		}
	}

	var asked []string
	err := s.Sweep(func(arch, entry, vid string) bool {
		asked = append(asked, arch+"/"+entry+"/"+vid)
		_, ready := s.Ready(arch, entry, vid) // keep may ask the store
		return !ready
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(asked)
	if want := []string{"amd64/eksctl/1.0", "amd64/tofu/1.0", "arm64/tofu/1.0"}; !slices.Equal(asked, want) {
		t.Errorf("asked %v, want %v", asked, want)
	}
	for p, want := range map[string][]string{
		"store":            {".DS_Store", "amd64", "arm64", "riscv64"},
		"store/amd64":      {".DS_Store", "tofu"},
		"store/amd64/tofu": {"2.0"},
		"store/arm64":      {},
		"tmp":              {},
	} {
		if got := names(t, filepath.Join(dir, p)); !slices.Equal(got, want) {
			t.Errorf("%s holds %v, want %v", p, got, want)
		}
	}
}

func TestStoreUsage(t *testing.T) {
	s, dir := openStore(t)
	if n, err := s.Usage(); err != nil || n != 0 {
		t.Fatalf("Usage of a new store = %d, %v", n, err)
	}
	mustWrite(t, filepath.Join(dir, "store/amd64/tofu/1.0/files/a"), "12345", 0o400)
	mustWrite(t, filepath.Join(dir, "tmp/job/tree/files/b"), "123", 0o600)
	mustWrite(t, filepath.Join(dir, "logs/tofu/1.0.log"), "not counted", 0o600)
	if err := os.Symlink("a", filepath.Join(dir, "store/amd64/tofu/1.0/files/link")); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Usage(); err != nil || n != 8 {
		t.Errorf("Usage = %d, %v; want 8", n, err)
	}
}

func TestStoreBounds(t *testing.T) {
	s, dir := openStore(t)
	if s.Limits != DefaultLimits() {
		t.Errorf("Limits = %+v", s.Limits)
	}
	rel := stage(t, s, dir, "job")
	used, err := s.Usage()
	if err != nil {
		t.Fatal(err)
	}
	s.Limits.StoreBytes, s.Limits.FreeBytes = used+10, 100
	free := uint64(1000)
	s.free = func(string) (uint64, error) { return free, nil }

	if err := s.Room(10); err != nil {
		t.Errorf("Room up to the bound: %v", err)
	}
	if err := s.Room(11); refusedCode(err) != CodeStoreFull {
		t.Errorf("Room past the store's bound: %v", err)
	}
	s.Limits.StoreBytes = 1 << 30
	if err := s.Room(900); err != nil {
		t.Errorf("Room down to the floor: %v", err)
	}
	var r *Refusal
	if err := s.Room(901); !errors.As(err, &r) || r.Code != CodeDisk || r.Limit != 1001 {
		t.Errorf("Room under the floor: %v (%+v)", err, r)
	}
	if err := s.Room(-1); err == nil {
		t.Error("Room(-1) passed")
	}

	// Place checks both again: the tree is on the disk by then.
	free = 99
	if err := s.Place("amd64", "tofu", "1.0", rel, Record{}); refusedCode(err) != CodeDisk {
		t.Errorf("Place on a full disk: %v", err)
	}
	free = 1000
	s.Limits.StoreBytes = used - 1
	if err := s.Place("amd64", "tofu", "1.0", rel, Record{}); refusedCode(err) != CodeStoreFull {
		t.Errorf("Place in a full store: %v", err)
	}
	if got := names(t, filepath.Join(dir, "store")); len(got) != 0 {
		t.Errorf("store/ holds %v", got)
	}
	s.free = func(string) (uint64, error) { return 0, errors.New("statfs") }
	s.Limits.StoreBytes = 1 << 30
	if err := s.Room(0); err == nil {
		t.Error("Room passed with no free-disk answer")
	}
}

func TestStoreFreeDiskIsReal(t *testing.T) {
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.free(s.dir); err != nil || n == 0 {
		t.Errorf("free = %d, %v", n, err)
	}
}

func TestStoreClearTmp(t *testing.T) {
	s, dir := openStore(t)
	stage(t, s, dir, "job")
	locked := filepath.Join(dir, "tmp/job/tree/files/bin")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, "tmp/stray"), "x", 0o400)
	if err := s.ClearTmp(); err != nil {
		t.Fatal(err)
	}
	if got := names(t, filepath.Join(dir, "tmp")); len(got) != 0 {
		t.Errorf("tmp/ holds %v", got)
	}
}

// The deletion is a plain function: a refused import has a tree and no store.
func TestRemoveTreeNeedsNoStore(t *testing.T) {
	root, at := programTree(t, map[string]string{"shut/x": "x"})
	if err := os.Chmod(filepath.Join(at, "shut"), 0o500); err != nil {
		t.Fatal(err)
	}
	var visited []string
	if err := removeTree(root, programRel, func(rel string) { visited = append(visited, rel) }); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Lstat(programRel); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the tree is still there: %v", err)
	}
	if len(visited) == 0 {
		t.Error("the visit hook was told nothing")
	}
}

// An uninstall takes every version of the entry on every processor, with what is
// written about them, and nothing of another entry.
func TestStoreUninstall(t *testing.T) {
	s, dir := openStore(t)
	place(t, s, dir, "amd64", "tofu", "1")
	place(t, s, dir, "amd64", "tofu", "2")
	place(t, s, dir, "arm64", "tofu", "1")
	place(t, s, dir, "amd64", "tofu2", "1")
	for _, v := range [][2]string{{"amd64", "3"}, {"arm64", "3"}} {
		if err := s.SetFailed(v[0], "tofu", v[1], CodeChecksum); err != nil {
			t.Fatal(err)
		}
		if err := s.saveLog(v[0], "tofu", v[1], "x"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.saveLog("amd64", "tofu2", "1", "x"); err != nil {
		t.Fatal(err)
	}
	release := s.Hold("amd64", "tofu", "1")
	if err := s.Uninstall("tofu", nil); err != nil {
		t.Fatal(err)
	}
	st, err := s.State()
	if err != nil || len(st.Failed) != 0 || len(st.Current) != 1 || st.Current["tofu2"][ArchAMD64] != "1" {
		t.Errorf("state %+v, %v", st, err)
	}
	if got := names(t, filepath.Join(dir, "store/amd64/tofu")); !slices.Equal(got, []string{"1"}) {
		t.Errorf("left %q, want the held version", got)
	}
	if got := names(t, filepath.Join(dir, "store/arm64")); len(got) != 0 {
		t.Errorf("arm64 holds %q", got)
	}
	if got := names(t, filepath.Join(dir, "logs/amd64")); !slices.Equal(got, []string{"tofu2"}) {
		t.Errorf("logs of %q", got)
	}
	if got := names(t, filepath.Join(dir, "logs/arm64")); len(got) != 0 {
		t.Errorf("logs of %q", got)
	}
	if got, err := s.Entries(); err != nil || !slices.Equal(got, []string{"tofu", "tofu2"}) {
		t.Errorf("entries %q, %v", got, err)
	}
	// Nothing mounts it any more: the next sweep takes it.
	release()
	if err := s.Sweep(func(_, _, _ string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Entries(); err != nil || !slices.Equal(got, []string{"tofu2"}) {
		t.Errorf("entries %q, %v", got, err)
	}
	if err := s.Uninstall("tofu", nil); err != nil {
		t.Errorf("an entry that is not there: %v", err)
	}
	if err := s.Uninstall("../x", nil); err == nil {
		t.Error("a bad name")
	}
}

// A version a box mounts stays until nobody keeps it, but it is not in use any more.
func TestStoreUninstallKeeps(t *testing.T) {
	s, dir := openStore(t)
	place(t, s, dir, "amd64", "tofu", "1")
	place(t, s, dir, "amd64", "tofu", "2")
	place(t, s, dir, "arm64", "tofu", "2")
	keep := func(arch, entry, vid string) bool { return arch == "amd64" && entry == "tofu" && vid == "2" }
	if err := s.Uninstall("tofu", keep); err != nil {
		t.Fatal(err)
	}
	if st, err := s.State(); err != nil || len(st.Current) != 0 {
		t.Errorf("state %+v, %v", st, err)
	}
	if got := names(t, filepath.Join(dir, "store/amd64/tofu")); !slices.Equal(got, []string{"2"}) {
		t.Errorf("left %q", got)
	}
	if got := names(t, filepath.Join(dir, "store/arm64")); len(got) != 0 {
		t.Errorf("arm64 holds %q", got)
	}
	if err := s.Sweep(keep); err != nil || len(names(t, filepath.Join(dir, "store/amd64/tofu"))) != 1 {
		t.Errorf("a sweep while it is kept: %v", err)
	}
	if err := s.Sweep(func(_, _, _ string) bool { return false }); err != nil || len(names(t, filepath.Join(dir, "store/amd64"))) != 0 {
		t.Errorf("a sweep after that: %v", err)
	}
}

func TestStoreNewVid(t *testing.T) {
	s, dir := openStore(t)
	long := strings.Repeat("9", 64)
	for _, v := range []string{"1.2.3", "1.2.3-2", "RC", long} {
		place(t, s, dir, "amd64", "tofu", v)
	}
	for version, want := range map[string]string{
		"0.1": "0.1", "1.2.3": "1.2.3-3", "rc": "rc-2", long: long[:62] + "-2", // a Mac's disk does not tell capitals apart
		"v1 (beta)/x": "v1--beta--x", "._1": "1", "é": "v", "": "v", long + "1": long[:62] + "-2",
	} {
		got, err := s.NewVid("amd64", "tofu", version)
		if err != nil || got != want || !ValidVid(got) {
			t.Errorf("%q gives %q, %v; want %q", version, got, err, want)
		}
	}
	if got, err := s.NewVid("arm64", "tofu", "1.2.3"); err != nil || got != "1.2.3" {
		t.Errorf("the other processor: %q, %v", got, err)
	}
	if _, err := s.NewVid("amd64", "..", "1"); err == nil {
		t.Error("a bad entry")
	}
}
