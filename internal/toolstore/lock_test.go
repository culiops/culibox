package toolstore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/datacompat"
)

// within runs f and reports whether it came back in time. It never stops f.
func within(d time.Duration, f func()) (<-chan struct{}, bool) {
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
		return done, true
	case <-time.After(d):
		return done, false
	}
}

func current(t *testing.T, s *Store, arch, entry string) string {
	t.Helper()
	st, err := s.State()
	if err != nil {
		t.Fatal(err)
	}
	return st.Current[entry][Arch(arch)]
}

// keepCurrent is the keep a boot sweep builds: what state.json calls current.
func keepCurrent(s *Store) func(arch, entry, vid string) bool {
	return func(arch, entry, vid string) bool {
		st, err := s.State()
		return err != nil || st.Current[entry][Arch(arch)] == vid
	}
}

// A walk of a large tool takes many seconds. A session start reads the store,
// so none of these may wait for one.
func TestStoreReadsNeverWaitOnAWalk(t *testing.T) {
	for name, op := range map[string]func(s *Store, staged string) error{
		"Place":  func(s *Store, staged string) error { return s.Place("amd64", "tofu", "3.0", staged, Record{}) },
		"Usage":  func(s *Store, _ string) error { _, err := s.Usage(); return err },
		"Room":   func(s *Store, _ string) error { return s.Room(1) },
		"Remove": func(s *Store, _ string) error { return s.Remove("amd64", "tofu", "2.0") },
		"Sweep": func(s *Store, _ string) error {
			return s.Sweep(func(_, _, vid string) bool { return vid != "2.0" })
		},
		"ClearTmp": func(s *Store, _ string) error { return s.ClearTmp() },
	} {
		t.Run(name, func(t *testing.T) {
			s, dir := openStore(t)
			place(t, s, dir, "amd64", "tofu", "1.0")
			place(t, s, dir, "amd64", "tofu", "2.0")
			if err := s.SetCurrent("amd64", "tofu", "1.0"); err != nil {
				t.Fatal(err)
			}
			staged := stage(t, s, dir, "next")

			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			s.visit = func(string) {
				once.Do(func() { close(entered); <-release })
			}
			result := make(chan error, 1)
			go func() { result <- op(s, staged) }()
			select {
			case <-entered:
			case err := <-result:
				t.Fatalf("%s ended without a walk: %v", name, err)
			}

			reads, ok := within(5*time.Second, func() {
				defer s.Hold("amd64", "tofu", "1.0")()
				if _, ready := s.Ready("amd64", "tofu", "1.0"); !ready {
					t.Error("not ready during the walk")
				}
				if _, err := s.State(); err != nil {
					t.Error(err)
				}
				if _, _, err := s.VersionDir("amd64", "tofu", "1.0"); err != nil {
					t.Error(err)
				}
			})
			if !ok {
				t.Error("Hold, Ready, State or VersionDir waited for the walk")
			}
			close(release)
			<-reads
			if err := <-result; err != nil {
				t.Error(err)
			}
		})
	}
}

// Place names the version current in the same step that makes it visible, so
// no sweep and no reader sees one without the other.
func TestStorePlaceMakesItCurrent(t *testing.T) {
	s, dir := openStore(t)
	if err := s.SetFailed("amd64", "tofu", "1.0", CodeDisk); err != nil {
		t.Fatal(err)
	}
	if err := s.SetFailed("arm64", "tofu", "1.0", CodeDisk); err != nil {
		t.Fatal(err)
	}
	rename := s.rename
	var read <-chan struct{}
	var seen string
	s.rename = func(r *os.Root, from, to string) error {
		if err := rename(r, from, to); err != nil {
			return err
		}
		var back bool
		read, back = within(100*time.Millisecond, func() {
			st, err := s.State()
			if err != nil {
				t.Error(err)
			}
			seen = st.Current["tofu"][ArchAMD64]
		})
		if back {
			t.Error("State was read between the rename and the current entry")
		}
		return nil
	}
	if err := s.Place("amd64", "tofu", "1.0", stage(t, s, dir, "job"), Record{}); err != nil {
		t.Fatal(err)
	}
	s.rename = rename
	<-read
	if seen != "1.0" {
		t.Errorf("current = %q, want 1.0", seen)
	}
	st, err := s.State()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Failed["tofu"][ArchAMD64]; ok || st.Failed["tofu"][ArchARM64].Code != CodeDisk {
		t.Errorf("failures after Place = %+v", st.Failed)
	}
	if err := s.Sweep(keepCurrent(s)); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Ready("amd64", "tofu", "1.0"); !ok {
		t.Error("the boot sweep removed a placed version")
	}
}

// A sweep that starts while a version is being placed does not take it.
func TestStoreSweepDuringPlace(t *testing.T) {
	s, dir := openStore(t)
	staged := stage(t, s, dir, "job")
	entered, release := make(chan struct{}), make(chan struct{})
	rename := s.rename
	s.rename = func(r *os.Root, from, to string) error {
		if from == staged {
			close(entered)
			<-release
		}
		return rename(r, from, to)
	}
	placed, swept := make(chan error, 1), make(chan error, 1)
	go func() { placed <- s.Place("amd64", "tofu", "1.0", staged, Record{}) }()
	<-entered
	keep := keepCurrent(s)
	go func() { swept <- s.Sweep(keep) }()
	time.Sleep(50 * time.Millisecond)
	close(release)
	if err := <-placed; err != nil {
		t.Fatal(err)
	}
	if err := <-swept; err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Ready("amd64", "tofu", "1.0"); !ok {
		t.Error("the sweep removed the version being placed")
	}
}

// A crash after the rename and before state.json leaves a whole version that is
// not current. The boot sweep removes it.
func TestStoreCrashBeforeCurrent(t *testing.T) {
	s, dir := openStore(t)
	place(t, s, dir, "amd64", "tofu", "1.0")
	staged := stage(t, s, dir, "job")
	rename := s.rename
	s.rename = func(r *os.Root, from, to string) error {
		if err := rename(r, from, to); err != nil {
			return err
		}
		panic("crash")
	}
	func() {
		defer func() { _ = recover() }()
		_ = s.Place("amd64", "tofu", "2.0", staged, Record{})
		t.Error("no crash")
	}()
	s.rename = rename
	if _, ok := s.Ready("amd64", "tofu", "2.0"); !ok {
		t.Error("the version is not whole")
	}
	if got := current(t, s, "amd64", "tofu"); got != "1.0" {
		t.Errorf("current = %q, want 1.0", got)
	}
	if err := s.Sweep(keepCurrent(s)); err != nil {
		t.Fatal(err)
	}
	if got := names(t, filepath.Join(dir, "store/amd64/tofu")); !slices.Equal(got, []string{"1.0"}) {
		t.Errorf("after the sweep: %v", got)
	}
}

// When state.json cannot be written, the version goes back to tmp/.
func TestStorePlaceWithoutState(t *testing.T) {
	s, dir := openStore(t)
	staged := stage(t, s, dir, "job")
	// A folder that is not empty where state.json's temp file belongs.
	mustWrite(t, filepath.Join(dir, fmt.Sprintf("state.json.tmp.%d", os.Getpid()), "x"), "", 0o600)
	if err := s.Place("amd64", "tofu", "1.0", staged, Record{}); err == nil {
		t.Fatal("Place passed")
	}
	if got := snapshot(t, filepath.Join(dir, "store")); got != ". drwx------\n" {
		t.Errorf("store/ holds:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(staged), "files/bin/tofu")); err != nil {
		t.Errorf("the tree did not go back: %v", err)
	}
}

func TestStoreSetCurrentNeedsTheVersion(t *testing.T) {
	s, dir := openStore(t)
	if err := s.SetCurrent("amd64", "tofu", "1.0"); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetCurrent of nothing: %v", err)
	}
	place(t, s, dir, "amd64", "tofu", "1.0")
	place(t, s, dir, "amd64", "tofu", "2.0")
	if err := s.SetCurrent("amd64", "tofu", "1.0"); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][3]string{{"arm64", "tofu", "1.0"}, {"amd64", "tofu", "3.0"}} {
		if err := s.SetCurrent(c[0], c[1], c[2]); !errors.Is(err, ErrNotFound) {
			t.Errorf("SetCurrent%v: %v", c, err)
		}
	}
	if got := current(t, s, "amd64", "tofu"); got != "1.0" {
		t.Errorf("current = %q", got)
	}
}

// What is not whole is not ready, has no folder to mount and cannot be current.
func TestStoreNotWhole(t *testing.T) {
	relink := func(t *testing.T, p string) {
		t.Helper()
		if err := os.Rename(p, p+".real"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Base(p)+".real", p); err != nil {
			t.Fatal(err)
		}
	}
	gone := func(t *testing.T, p string) {
		t.Helper()
		if err := os.Rename(p, p+".gone"); err != nil {
			t.Fatal(err)
		}
	}
	for name, breakIt := range map[string]func(t *testing.T, v string){
		"no install.json": func(t *testing.T, v string) { gone(t, filepath.Join(v, "install.json")) },
		"another version's install.json": func(t *testing.T, v string) {
			gone(t, filepath.Join(v, "install.json"))
			mustWrite(t, filepath.Join(v, "install.json"), `{"entry":"tofu","vid":"9","arch":"amd64"}`, 0o400)
		},
		"no files":     func(t *testing.T, v string) { gone(t, filepath.Join(v, "files")) },
		"no bin":       func(t *testing.T, v string) { gone(t, filepath.Join(v, "bin")) },
		"files a link": func(t *testing.T, v string) { relink(t, filepath.Join(v, "files")) },
		"bin a link":   func(t *testing.T, v string) { relink(t, filepath.Join(v, "bin")) },
	} {
		t.Run(name, func(t *testing.T) {
			s, dir := openStore(t)
			place(t, s, dir, "amd64", "tofu", "1.0")
			breakIt(t, filepath.Join(dir, "store/amd64/tofu/1.0"))
			if _, ok := s.Ready("amd64", "tofu", "1.0"); ok {
				t.Error("Ready = true")
			}
			if host, _, err := s.VersionDir("amd64", "tofu", "1.0"); err == nil {
				t.Errorf("VersionDir = %q", host)
			}
			if err := s.SetCurrent("amd64", "tofu", "1.0"); err == nil {
				t.Error("SetCurrent passed")
			}
		})
	}
}

func TestStorePlaceRefusesTheTree(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, tree string){
		"files a link": func(t *testing.T, tree string) {
			if err := os.Rename(filepath.Join(tree, "files"), filepath.Join(tree, "../real")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../real", filepath.Join(tree, "files")); err != nil {
				t.Fatal(err)
			}
		},
		"bin a link": func(t *testing.T, tree string) {
			if err := os.Rename(filepath.Join(tree, "bin"), filepath.Join(tree, "../real")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../real", filepath.Join(tree, "bin")); err != nil {
				t.Fatal(err)
			}
		},
		"another file":   func(t *testing.T, tree string) { mustWrite(t, filepath.Join(tree, ".dl"), "x", 0o600) },
		"another folder": func(t *testing.T, tree string) { mustWrite(t, filepath.Join(tree, "lib/x"), "x", 0o600) },
		"install.json a folder": func(t *testing.T, tree string) {
			mustWrite(t, filepath.Join(tree, "install.json/x"), "x", 0o600)
		},
		"install.json a link": func(t *testing.T, tree string) {
			if err := os.Symlink("files/share/doc", filepath.Join(tree, "install.json")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, dir := openStore(t)
			staged := stage(t, s, dir, "job")
			spoil(t, filepath.Join(dir, filepath.FromSlash(staged)))
			before := snapshot(t, dir)
			if err := s.Place("amd64", "tofu", "1.0", staged, Record{}); err == nil {
				t.Error("Place passed")
			}
			if after := snapshot(t, dir); after != before {
				t.Errorf("the store changed:\n%s\nwas:\n%s", after, before)
			}
		})
	}
}

func TestStoreOpenResetsModes(t *testing.T) {
	s, dir := openStore(t)
	for _, d := range []string{"", "store", "tmp", "logs"} {
		if err := os.Chmod(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Open(filepath.Dir(s.dir), nil); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"", "store", "tmp", "logs"} {
		fi, err := os.Lstat(filepath.Join(dir, d))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != fs.ModeDir|0o700 {
			t.Errorf("%q: %s", d, fi.Mode())
		}
	}
}

func TestStoreHold(t *testing.T) {
	s, dir := openStore(t)
	place(t, s, dir, "amd64", "tofu", "1.0")
	place(t, s, dir, "amd64", "tofu", "2.0")
	if err := s.SetCurrent("amd64", "tofu", "1.0"); err != nil {
		t.Fatal(err)
	}
	s.Hold("amd64", "tofu", "9")() // a version that is not there
	one := s.Hold("amd64", "tofu", "1.0")
	two := s.Hold("amd64", "tofu", "1.0")

	before := snapshot(t, dir)
	if err := s.Remove("amd64", "tofu", "1.0"); !errors.Is(err, ErrInUse) {
		t.Errorf("Remove of a held version: %v", err)
	}
	if after := snapshot(t, dir); after != before {
		t.Errorf("Remove of a held version changed the store:\n%s", after)
	}
	one()
	one() // releasing twice does not release the other hold
	if err := s.Sweep(func(string, string, string) bool { return false }); err != nil {
		t.Errorf("Sweep with a held version: %v", err)
	}
	if got := names(t, filepath.Join(dir, "store/amd64/tofu")); !slices.Equal(got, []string{"1.0"}) {
		t.Errorf("after the sweep: %v", got)
	}
	if _, _, err := s.VersionDir("amd64", "tofu", "1.0"); err != nil {
		t.Error(err)
	}
	two()
	if err := s.Remove("amd64", "tofu", "1.0"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Ready("amd64", "tofu", "1.0"); ok {
		t.Error("still ready")
	}
}

// A start writes its record and then lets go of its hold. A clean-up that asked for
// the record before it was there must not look for the hold only after that.
func TestSweepBetweenAHoldAndARecord(t *testing.T) {
	for name, clean := range map[string]func(s *Store, keep func(arch, entry, vid string) bool) error{
		"sweep":     func(s *Store, keep func(string, string, string) bool) error { return s.Sweep(keep) },
		"uninstall": func(s *Store, keep func(string, string, string) bool) error { return s.Uninstall("tofu", keep) },
	} {
		t.Run(name, func(t *testing.T) {
			s, dir := openStore(t)
			place(t, s, dir, "amd64", "tofu", "1.0")
			if err := s.ClearCurrent("amd64", "tofu"); err != nil {
				t.Fatal(err)
			}
			release := s.Hold("amd64", "tofu", "1.0")
			record := false
			keep := func(string, string, string) bool {
				was := record
				record = true // the start goes on right after this answer
				release()
				return was
			}
			if err := clean(s, keep); err != nil {
				t.Fatal(err)
			}
			if got := names(t, filepath.Join(dir, "store/amd64/tofu")); !slices.Equal(got, []string{"1.0"}) {
				t.Errorf("a version in use is gone: %v", got)
			}
		})
	}
}

// The tree is on the disk before it shows in store/, and the folders that name
// it are synced after, before state.json says it is current.
func TestStorePlaceIsDurable(t *testing.T) {
	s, dir := openStore(t)
	var steps []string
	state := func() string {
		b, err := os.ReadFile(filepath.Join(dir, "state.json"))
		if errors.Is(err, fs.ErrNotExist) {
			return "no state"
		}
		return string(b)
	}
	syncTree, syncDir, rename := s.syncTree, s.syncDir, s.rename
	s.syncTree = func(tree *os.Root) error {
		if _, err := tree.Lstat("install.json"); err != nil {
			t.Error("the tree was synced before install.json was written")
		}
		steps = append(steps, "tree")
		return syncTree(tree)
	}
	s.rename = func(r *os.Root, from, to string) error {
		steps = append(steps, "rename "+to)
		return rename(r, from, to)
	}
	s.syncDir = func(r *os.Root, name string) error {
		if state() != "no state" {
			t.Error("state.json was written before " + name + " was synced")
		}
		steps = append(steps, "dir "+name)
		return syncDir(r, name)
	}
	if err := s.Place("amd64", "tofu", "1.0", stage(t, s, dir, "job"), Record{}); err != nil {
		t.Fatal(err)
	}
	want := []string{"tree", "rename store/amd64/tofu/1.0", "dir store/amd64/tofu", "dir store/amd64", "dir store"}
	if !slices.Equal(steps, want) {
		t.Errorf("steps = %q\nwant %q", steps, want)
	}

	// A tree that cannot be made durable is not placed.
	fail := errors.New("injected")
	before := snapshot(t, filepath.Join(dir, "store"))
	wasState := state()
	s.syncTree = func(*os.Root) error { return fail }
	s.syncDir = syncDir
	if err := s.Place("amd64", "tofu", "2.0", stage(t, s, dir, "two"), Record{}); !errors.Is(err, fail) {
		t.Errorf("Place with a failing tree sync: %v", err)
	}
	s.syncTree = syncTree
	s.syncDir = func(*os.Root, string) error { return fail }
	if err := s.Place("amd64", "tofu", "3.0", stage(t, s, dir, "three"), Record{}); !errors.Is(err, fail) {
		t.Errorf("Place with a failing folder sync: %v", err)
	}
	if after := snapshot(t, filepath.Join(dir, "store")); after != before {
		t.Errorf("store/ changed:\n%s", after)
	}
	if got := state(); got != wasState {
		t.Errorf("state.json = %s", got)
	}
}

// Where there is no syncfs, every file and folder of the tree is synced, with
// the modes it will keep.
func TestStorePlaceSyncsEachFile(t *testing.T) {
	s, dir := openStore(t)
	s.syncEach = true
	var got []string
	s.syncFile = func(f *os.File) error {
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		got = append(got, fmt.Sprintf("%s %s", fi.Name(), fi.Mode().Perm()))
		return syncFile(f)
	}
	if err := s.Place("amd64", "tofu", "1.0", stage(t, s, dir, "job"), Record{}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	want := []string{
		"bin -rwx------", "bin -rwx------", "doc -r--------",
		"files -rwx------", "share -rwx------", "tofu -r-x------",
	}
	if !slices.Equal(got, want) {
		t.Errorf("synced %q\nwant %q", got, want)
	}
}

// A version cannot become current between a sweep's question and its removal.
func TestStoreSetCurrentDuringSweep(t *testing.T) {
	s, dir := openStore(t)
	place(t, s, dir, "amd64", "tofu", "1.0")
	place(t, s, dir, "amd64", "tofu", "2.0")
	asked, release := make(chan struct{}), make(chan struct{})
	swept := make(chan error, 1)
	go func() {
		swept <- s.Sweep(func(_, _, vid string) bool {
			if vid == "1.0" {
				close(asked)
				<-release
			}
			return vid != "1.0"
		})
	}()
	<-asked
	var err error
	set, back := within(100*time.Millisecond, func() { err = s.SetCurrent("amd64", "tofu", "1.0") })
	if back {
		t.Error("SetCurrent did not wait for the sweep")
	}
	close(release)
	<-set
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("SetCurrent of a swept version: %v", err)
	}
	if e := <-swept; e != nil {
		t.Fatal(e)
	}
	if got := current(t, s, "amd64", "tofu"); got != "2.0" {
		t.Errorf("current = %q, want 2.0", got)
	}
}

// The order a keep read from State before the Sweep goes wrong in: State is
// read while a version is being placed, and the Sweep waits behind the Place.
// What keep says about a current version does not count.
func TestStoreSweepWithStaleKeep(t *testing.T) {
	s, dir := openStore(t)
	entered, release := make(chan struct{}), make(chan struct{})
	syncTree := s.syncTree
	s.syncTree = func(tree *os.Root) error {
		close(entered)
		<-release
		return syncTree(tree)
	}
	staged := stage(t, s, dir, "job")
	placed, swept := make(chan error, 1), make(chan error, 1)
	go func() { placed <- s.Place("amd64", "tofu", "1.0", staged, Record{}) }()
	<-entered
	before, err := s.State() // does not name the version yet
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		swept <- s.Sweep(func(arch, entry, vid string) bool { return before.Current[entry][Arch(arch)] == vid })
	}()
	time.Sleep(50 * time.Millisecond)
	close(release)
	if err := <-placed; err != nil {
		t.Fatal(err)
	}
	if err := <-swept; err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Ready("amd64", "tofu", "1.0"); !ok {
		t.Error("the sweep removed the version placed before it ran")
	}
	if got := current(t, s, "amd64", "tofu"); got != "1.0" {
		t.Errorf("current = %q, want 1.0", got)
	}
}

// The record names its version field by field: parts that only join to the
// same path are another record.
func TestStoreRecordFieldsMatch(t *testing.T) {
	for _, rec := range []string{
		`{"arch":"amd64/tofu","entry":".","vid":"1.0"}`,
		`{"arch":"amd64","entry":"tofu/1.0","vid":"."}`,
		`{"arch":"arm64","entry":"tofu","vid":"1.0"}`,
		`{"arch":"amd64","entry":"other","vid":"1.0"}`,
		`{"arch":"amd64","entry":"tofu","vid":"2.0"}`,
	} {
		s, dir := openStore(t)
		place(t, s, dir, "amd64", "tofu", "1.0")
		p := filepath.Join(dir, "store/amd64/tofu/1.0/install.json")
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		mustWrite(t, p, rec, 0o400)
		if _, ok := s.Ready("amd64", "tofu", "1.0"); ok {
			t.Errorf("ready with %s", rec)
		}
	}
}

func TestStoreRemoveTmp(t *testing.T) {
	s, dir := openStore(t)
	stage(t, s, dir, "failed")
	stage(t, s, dir, "check-1")
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "keep"), "mine", 0o400)
	before := snapshot(t, outside)
	if err := os.Symlink(outside, filepath.Join(dir, "tmp/failed/tree/files/out")); err != nil {
		t.Fatal(err)
	}
	// A folder a removal would stop at without its write bit.
	if err := os.Chmod(filepath.Join(dir, "tmp/failed/tree/files/bin"), 0o500); err != nil {
		t.Fatal(err)
	}

	for _, job := range []string{"", ".", "..", "a/b", "../store", "check-1/tree", ".del-0"} {
		if err := s.RemoveTmp(job); err == nil {
			t.Errorf("RemoveTmp(%q) passed", job)
		}
	}
	if err := s.RemoveTmp("failed"); err != nil {
		t.Fatal(err)
	}
	if got := names(t, filepath.Join(dir, "tmp")); !slices.Equal(got, []string{"check-1"}) {
		t.Errorf("tmp/ holds %v", got)
	}
	if after := snapshot(t, outside); after != before {
		t.Errorf("the folder outside changed:\n%s", after)
	}
	if err := s.RemoveTmp("failed"); err != nil {
		t.Errorf("removing what is not there: %v", err)
	}
}

func TestStoreClearCurrent(t *testing.T) {
	s, dir := openStore(t)
	place(t, s, dir, "amd64", "tofu", "1.0")
	place(t, s, dir, "arm64", "tofu", "1.0")
	place(t, s, dir, "amd64", "eksctl", "1.0")
	release := s.Hold("amd64", "tofu", "1.0")
	files := snapshot(t, filepath.Join(dir, "store"))

	// It does not wait for a walk.
	s.writers.Lock()
	cleared, ok := within(5*time.Second, func() {
		if err := s.ClearCurrent("amd64", "tofu"); err != nil {
			t.Error(err)
		}
	})
	s.writers.Unlock()
	<-cleared
	if !ok {
		t.Error("ClearCurrent waited for the writers' lock")
	}

	st, err := s.State()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Current["tofu"][ArchAMD64]; ok || st.Current["tofu"][ArchARM64] != "1.0" || st.Current["eksctl"][ArchAMD64] != "1.0" {
		t.Errorf("current = %v", st.Current)
	}
	if after := snapshot(t, filepath.Join(dir, "store")); after != files {
		t.Errorf("store/ changed:\n%s", after)
	}
	if _, _, err := s.VersionDir("amd64", "tofu", "1.0"); err != nil {
		t.Errorf("the held version: %v", err)
	}
	if err := s.Remove("amd64", "tofu", "1.0"); !errors.Is(err, ErrInUse) {
		t.Errorf("Remove of the held version: %v", err)
	}
	// Not current any more, so a sweep takes it once nothing holds it.
	release()
	if err := s.Sweep(func(string, string, string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Ready("amd64", "tofu", "1.0"); ok {
		t.Error("the sweep left a version nothing names")
	}
	if _, ok := s.Ready("arm64", "tofu", "1.0"); !ok {
		t.Error("the sweep removed another processor's current version")
	}

	if err := s.ClearCurrent("amd64", "nothing"); err != nil {
		t.Errorf("clearing what is not current: %v", err)
	}
	for _, c := range [][2]string{{"386", "tofu"}, {"amd64", ".."}, {"amd64", "a/b"}} {
		if err := s.ClearCurrent(c[0], c[1]); err == nil {
			t.Errorf("ClearCurrent%v passed", c)
		}
	}
	mustWrite(t, filepath.Join(dir, "state.json.new"), `{"version":2}`, 0o600)
	if err := os.Rename(filepath.Join(dir, "state.json.new"), filepath.Join(dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearCurrent("arm64", "tofu"); !errors.Is(err, datacompat.ErrNewer) {
		t.Errorf("a newer state.json: %v", err)
	}
}
