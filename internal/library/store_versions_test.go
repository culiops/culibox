package library

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"
)

// stageVersion stages a skill folder under <data>/library/tmp/<id> (where the
// fetch stages) whose SKILL.md body is body, and returns it with its real
// inventory.
func (ts testStore) stageVersion(t *testing.T, id, body string) (string, Inventory) {
	t.Helper()
	dir := filepath.Join(ts.data, DirName, "tmp", id, "x")
	for p, c := range map[string]struct {
		text string
		mode os.FileMode
	}{"SKILL.md": {skillMD("x", body), 0o644}, "scripts/a.sh": {"#!/bin/sh\n", 0o755}} {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c.text), c.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(full, c.mode); err != nil {
			t.Fatal(err)
		}
	}
	inv, err := BuildInventory(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, inv
}

// addReal adds the skill x at commit c from a real staged folder with its
// real inventory, following f (nil: no Follows).
func (ts testStore) addReal(t *testing.T, c byte, f *Follows) Entry {
	t.Helper()
	dir, inv := ts.stageVersion(t, "add-"+string(c), "current")
	e := skillEntry("x", c)
	e.Version.Inventory = &inv
	e.Source.Follows = f
	if f != nil && f.Kind == "tag" {
		e.Version.Tag = "v1.0.0"
	}
	if err := ts.Add(e, dir, "web"); err != nil {
		t.Fatal(err)
	}
	got, _ := ts.Get(KindSkill, "x")
	return got
}

func (ts testStore) versionPath(name string, c byte, parts ...string) string {
	return filepath.Join(append([]string{ts.data, DirName, "versions", "skill", name, commitOf(c)}, parts...)...)
}

func readText(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func inode(t *testing.T, p string) uint64 {
	t.Helper()
	st, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Sys().(*syscall.Stat_t).Ino
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func libraryJSON(t *testing.T, ts testStore) string {
	t.Helper()
	return readText(t, filepath.Join(ts.data, DirName, FileName))
}

var tagFollows = &Follows{Kind: "tag", Name: "v1.0.0"}
var branchFollows = &Follows{Kind: "branch", Name: "main"}

func TestPlaceVersionKeepsOtherVersions(t *testing.T) {
	ts := newTestStore(t)
	before := ts.addReal(t, 'a', tagFollows)
	file := libraryJSON(t, ts)
	rows := len(*ts.rows)

	dirB, invB := ts.stageVersion(t, "found-b", "version b")
	if err := ts.PlaceVersion(KindSkill, "x", commitOf('a'), Version{Commit: commitOf('b'), Tag: "v1.1.0", Inventory: &invB}, dirB); err != nil {
		t.Fatal(err)
	}
	dirC, invC := ts.stageVersion(t, "found-c", "version c")
	if err := ts.PlaceVersion(KindSkill, "x", commitOf('a'), Version{Commit: commitOf('c'), Inventory: &invC}, dirC); err != nil {
		t.Fatal(err)
	}
	for c, body := range map[byte]string{'a': "current", 'b': "version b", 'c': "version c"} {
		if got := readText(t, ts.versionPath("x", c, "files", "SKILL.md")); got != skillMD("x", body) {
			t.Errorf("version %c SKILL.md = %q", c, got)
		}
	}
	var stored Inventory
	if err := json.Unmarshal([]byte(readText(t, ts.versionPath("x", 'b', "inventory.json"))), &stored); err != nil || !reflect.DeepEqual(stored, invB) {
		t.Errorf("inventory.json = %+v (%v), want %+v", stored, err, invB)
	}
	for p, want := range map[string]fs.FileMode{
		ts.versionPath("x", 'b', "files"):                 0o700 | fs.ModeDir,
		ts.versionPath("x", 'b', "files", "SKILL.md"):     0o600,
		ts.versionPath("x", 'b', "files", "scripts/a.sh"): 0o700,
	} {
		if st, err := os.Lstat(p); err != nil || st.Mode() != want {
			t.Errorf("%s mode = %v (%v), want %v", p, st.Mode(), err, want)
		}
	}
	if exists(dirB) || exists(dirC) {
		t.Error("a staged folder is still there after it was placed")
	}
	// The entry is untouched: PlaceVersion stores files only.
	if after, _ := ts.Get(KindSkill, "x"); !reflect.DeepEqual(after, before) {
		t.Errorf("the entry changed:\n got %+v\nwant %+v", after, before)
	}
	if libraryJSON(t, ts) != file || len(*ts.rows) != rows {
		t.Error("PlaceVersion wrote library.json or an audit row")
	}
}

func TestPlaceVersionCAS(t *testing.T) {
	ts := newTestStore(t)
	ts.addReal(t, 'a', tagFollows)
	dir, inv := ts.stageVersion(t, "found-b", "version b")
	v := Version{Commit: commitOf('b'), Inventory: &inv}

	if err := ts.PlaceVersion(KindSkill, "x", commitOf('9'), v, dir); !errors.Is(err, ErrChanged) {
		t.Errorf("another base: %v, want ErrChanged", err)
	}
	if err := ts.PlaceVersion(KindSkill, "gone", commitOf('a'), v, dir); !errors.Is(err, ErrChanged) || !errors.Is(err, ErrNotFound) {
		t.Errorf("a removed entry: %v, want ErrChanged and ErrNotFound", err)
	}
	if err := ts.PlaceVersion(KindMCP, "x", commitOf('a'), v, dir); err == nil {
		t.Error("an MCP entry got a version folder")
	}
	for name, bad := range map[string]Version{
		"a bad commit":           {Commit: "main", Inventory: &inv},
		"no inventory":           {Commit: commitOf('b')},
		"the current commit":     {Commit: commitOf('a'), Inventory: &inv},
		"an inventory not of it": {Commit: commitOf('b'), Inventory: &Inventory{Files: []FileRec{{Path: "SKILL.md", Size: 1, SHA256: "00"}}}},
	} {
		if err := ts.PlaceVersion(KindSkill, "x", commitOf('a'), bad, dir); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := ts.PlaceVersion(KindSkill, "x", commitOf('a'), v, t.TempDir()); err == nil {
		t.Error("a staged folder outside the library was accepted")
	}
	// Nothing was placed, the staged folder is where it was, and the current
	// version is untouched.
	if exists(ts.versionPath("x", 'b')) {
		t.Error("a refused PlaceVersion left a version folder")
	}
	if got, _ := BuildInventory(dir); !reflect.DeepEqual(got, inv) {
		t.Error("a refused PlaceVersion changed the staged folder")
	}
	if got := readText(t, ts.versionPath("x", 'a', "files", "SKILL.md")); got != skillMD("x", "current") {
		t.Errorf("the current version changed: %q", got)
	}

	// A store that did not load its file refuses.
	s, data := openRaw(t, `{"version":99,"entries":[]}`)
	if err := s.PlaceVersion(KindSkill, "x", commitOf('a'), v, filepath.Join(data, DirName, "tmp", "x")); !errors.Is(err, ErrNewerFile) {
		t.Errorf("newer file: %v", err)
	}
}

func TestPlaceVersionReusesAnEqualFolder(t *testing.T) {
	ts := newTestStore(t)
	ts.addReal(t, 'a', tagFollows)
	dir, inv := ts.stageVersion(t, "found-1", "version b")
	v := Version{Commit: commitOf('b'), Inventory: &inv}
	if err := ts.PlaceVersion(KindSkill, "x", commitOf('a'), v, dir); err != nil {
		t.Fatal(err)
	}
	ino := inode(t, ts.versionPath("x", 'b', "files"))
	again, inv2 := ts.stageVersion(t, "found-2", "version b")
	v.Inventory = &inv2
	if err := ts.PlaceVersion(KindSkill, "x", commitOf('a'), v, again); err != nil {
		t.Fatal(err)
	}
	if inode(t, ts.versionPath("x", 'b', "files")) != ino {
		t.Error("an equal folder was placed again")
	}
	if !exists(again) {
		t.Error("the staged folder was moved although the stored one was kept")
	}
}

func TestPlaceVersionReplacesADifferentFolder(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, ts testStore){
		"a changed file": func(t *testing.T, ts testStore) {
			if err := os.WriteFile(ts.versionPath("x", 'b', "files", "SKILL.md"), []byte("changed"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"an extra file": func(t *testing.T, ts testStore) {
			if err := os.WriteFile(ts.versionPath("x", 'b', "files", "run.sh"), []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"files is a link": func(t *testing.T, ts testStore) {
			out := t.TempDir()
			if err := os.WriteFile(filepath.Join(out, "keep"), []byte("k"), 0o600); err != nil {
				t.Fatal(err)
			}
			files := ts.versionPath("x", 'b', "files")
			if err := os.Rename(files, filepath.Join(t.TempDir(), "old")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(out, files); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if !exists(filepath.Join(out, "keep")) {
					t.Error("the replace followed the link")
				}
			})
		},
		"the version is a link": func(t *testing.T, ts testStore) {
			v := ts.versionPath("x", 'b')
			if err := os.Rename(v, filepath.Join(t.TempDir(), "old")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), v); err != nil {
				t.Fatal(err)
			}
		},
		"files is missing": func(t *testing.T, ts testStore) {
			if err := os.Rename(ts.versionPath("x", 'b', "files"), filepath.Join(t.TempDir(), "old")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ts := newTestStore(t)
			ts.addReal(t, 'a', tagFollows)
			dir, inv := ts.stageVersion(t, "found-1", "version b")
			v := Version{Commit: commitOf('b'), Inventory: &inv}
			if err := ts.PlaceVersion(KindSkill, "x", commitOf('a'), v, dir); err != nil {
				t.Fatal(err)
			}
			damage(t, ts)
			again, inv2 := ts.stageVersion(t, "found-2", "version b")
			v.Inventory = &inv2
			if err := ts.PlaceVersion(KindSkill, "x", commitOf('a'), v, again); err != nil {
				t.Fatal(err)
			}
			got, err := BuildInventory(ts.versionPath("x", 'b', "files"))
			if err != nil || !reflect.DeepEqual(got, inv) {
				t.Errorf("stored inventory = %+v (%v), want %+v", got, err, inv)
			}
			if st, err := os.Lstat(ts.versionPath("x", 'b', "files")); err != nil || !st.IsDir() {
				t.Errorf("files is not a real folder: %v", err)
			}
			if exists(again) {
				t.Error("the staged folder was not placed")
			}
		})
	}
}

func TestMarkReadySetsReadyHead(t *testing.T) {
	inv := &Inventory{Files: []FileRec{{Path: "SKILL.md"}}}
	v := Version{Commit: commitOf('b'), Inventory: inv}
	var u Update
	u.MarkReady(v, FetchWant{Ref: "refs/heads/main", Object: commitOf('7'), Commit: commitOf('7'), Offer: commitOf('b'), Ancestor: commitOf('a')})
	if u.Ready == nil || u.Ready.Commit != commitOf('b') || u.ReadyHead != commitOf('7') {
		t.Errorf("branch: %+v", u)
	}
	u.MarkReady(Version{Commit: commitOf('c'), Tag: "v1.1.0", Inventory: inv},
		FetchWant{Ref: "refs/tags/v1.1.0", Object: commitOf('c'), Commit: commitOf('c'), Tag: "v1.1.0", Offer: commitOf('c')})
	if u.Ready == nil || u.Ready.Commit != commitOf('c') || u.ReadyHead != "" {
		t.Errorf("tag: %+v", u)
	}
}

func TestSetUpdateCAS(t *testing.T) {
	ts := newTestStore(t)
	ts.addReal(t, 'a', tagFollows)
	rows := len(*ts.rows)
	file := libraryJSON(t, ts)
	u := &Update{CheckedAt: fixedNow, LastReached: fixedNow, Sightings: []Sighting{{Commit: commitOf('b'), Tag: "v1.1.0", FirstSeen: fixedNow}}}

	if err := ts.SetUpdate(KindSkill, "x", commitOf('9'), u); !errors.Is(err, ErrChanged) {
		t.Errorf("another base: %v, want ErrChanged", err)
	}
	if err := ts.SetUpdate(KindSkill, "gone", commitOf('a'), u); !errors.Is(err, ErrChanged) || !errors.Is(err, ErrNotFound) {
		t.Errorf("a removed entry: %v, want ErrChanged and ErrNotFound", err)
	}
	if libraryJSON(t, ts) != file {
		t.Fatal("a refused SetUpdate wrote library.json")
	}
	if err := ts.SetUpdate(KindSkill, "x", commitOf('a'), u); err != nil {
		t.Fatal(err)
	}
	u.CheckedAt = fixedNow.Add(1) // the store keeps its own copy
	got, _ := ts.Get(KindSkill, "x")
	if got.Update == nil || !got.Update.CheckedAt.Equal(fixedNow) || len(got.Update.Sightings) != 1 {
		t.Errorf("Update = %+v", got.Update)
	}
	s2, err := Open(ts.data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := s2.Get(KindSkill, "x"); !reflect.DeepEqual(again.Update, got.Update) {
		t.Errorf("after a reload: %+v, want %+v", again.Update, got.Update)
	}
	if len(*ts.rows) != rows {
		t.Error("SetUpdate wrote an audit row")
	}
	// nil clears the bookkeeping.
	if err := ts.SetUpdate(KindSkill, "x", commitOf('a'), nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := ts.Get(KindSkill, "x"); got.Update != nil {
		t.Errorf("Update = %+v after nil", got.Update)
	}

	s, _ := openRaw(t, `{"version":99,"entries":[]}`)
	if err := s.SetUpdate(KindSkill, "x", commitOf('a'), u); !errors.Is(err, ErrNewerFile) {
		t.Errorf("newer file: %v", err)
	}
	if err := ts.SetUpdate(KindMCP, "x", commitOf('a'), u); err == nil {
		t.Error("an MCP entry got update bookkeeping")
	}
}

// Ready is stored only as a placed, inventoried version, and a branch
// follower's only with the head it was proven at (controller ruling a).
func TestSetUpdateRefusesAnUnprovenReady(t *testing.T) {
	for _, follows := range []*Follows{tagFollows, branchFollows} {
		t.Run(follows.Kind, func(t *testing.T) {
			ts := newTestStore(t)
			ts.addReal(t, 'a', follows)
			dir, inv := ts.stageVersion(t, "found-b", "version b")
			v := Version{Commit: commitOf('b'), Seen: fixedNow, Inventory: &inv}
			w := FetchWant{Ref: "refs/tags/v1.1.0", Object: commitOf('b'), Commit: commitOf('b'), Tag: "v1.1.0", Offer: commitOf('b')}
			if follows.Kind == "branch" {
				w = FetchWant{Ref: "refs/heads/main", Object: commitOf('7'), Commit: commitOf('7'), Offer: commitOf('b'), Ancestor: commitOf('a')}
			} else {
				v.Tag = "v1.1.0"
			}
			ready := func() *Update {
				u := &Update{Candidate: v.Commit, CandidateTag: v.Tag, FirstSeen: fixedNow}
				u.MarkReady(v, w)
				return u
			}
			// Not placed yet.
			if err := ts.SetUpdate(KindSkill, "x", commitOf('a'), ready()); err == nil {
				t.Error("a Ready with no stored folder was accepted")
			}
			if err := ts.PlaceVersion(KindSkill, "x", commitOf('a'), v, dir); err != nil {
				t.Fatal(err)
			}
			bad := map[string]func(u *Update){
				"ready is not the candidate": func(u *Update) { u.Candidate = commitOf('c') },
				"ready without inventory":    func(u *Update) { u.Ready.Inventory = nil },
			}
			if follows.Kind == "branch" {
				bad["no ready head"] = func(u *Update) { u.ReadyHead = "" }
			} else {
				bad["a ready head on a tag"] = func(u *Update) { u.ReadyHead = commitOf('7') }
			}
			for name, damage := range bad {
				u := ready()
				damage(u)
				if err := ts.SetUpdate(KindSkill, "x", commitOf('a'), u); err == nil {
					t.Errorf("%s: accepted", name)
				}
			}
			if got, _ := ts.Get(KindSkill, "x"); got.Update != nil {
				t.Fatalf("a refused Update was stored: %+v", got.Update)
			}
			if err := ts.SetUpdate(KindSkill, "x", commitOf('a'), ready()); err != nil {
				t.Fatal(err)
			}
			got, _ := ts.Get(KindSkill, "x")
			if got.Update.Ready == nil || got.Update.ReadyHead != map[string]string{"tag": "", "branch": commitOf('7')}[follows.Kind] {
				t.Errorf("stored %+v", got.Update)
			}
			if st := StateOf(got, true, fixedNow.Add(DefaultUpdateWait), DefaultUpdateWait); st.State != "offer" {
				t.Errorf("state = %q, want offer", st.State)
			}
		})
	}
}

func TestSetUpdatePrunesUnreferenced(t *testing.T) {
	e := skillEntry("x", 'a')
	e.Source.Follows = tagFollows
	e.Version.Tag = "v1.0.0"
	e.Added = &Added{At: fixedNow, By: "web"}
	e.Previous = &Version{Commit: commitOf('1'), Tag: "v0.9.0"}
	y := skillEntry("y", 'a')
	y.Added = e.Added
	s, data := openRaw(t, `{"version":1,"entries":[`+rowOf(t, e)+`,`+rowOf(t, y)+`]}`)
	ts := testStore{Store: s, data: data}
	for _, c := range []byte{'a', '1', 'b', 'c', 'd'} {
		if err := os.MkdirAll(ts.versionPath("x", c, "files"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(ts.versionPath("y", 'c', "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	nameDir := filepath.Dir(ts.versionPath("x", 'a'))
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "keep"), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(nameDir, commitOf('2'))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nameDir, "stray"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	inv := &Inventory{Files: []FileRec{{Path: "SKILL.md"}}}
	u := &Update{Candidate: commitOf('b'), CandidateTag: "v1.1.0", FirstSeen: fixedNow,
		Ready: &Version{Commit: commitOf('b'), Tag: "v1.1.0", Inventory: inv}}
	if err := ts.SetUpdate(KindSkill, "x", commitOf('a'), u); err != nil {
		t.Fatal(err)
	}
	for c, want := range map[byte]bool{'a': true, '1': true, 'b': true, 'c': false, 'd': false} {
		if exists(ts.versionPath("x", c)) != want {
			t.Errorf("version %c there = %v, want %v", c, !want, want)
		}
	}
	if exists(filepath.Join(nameDir, commitOf('2'))) || exists(filepath.Join(nameDir, "stray")) {
		t.Error("a link or a file in the entry's versions folder survived")
	}
	if !exists(filepath.Join(out, "keep")) {
		t.Error("the prune followed a link")
	}
	if !exists(ts.versionPath("y", 'c')) {
		t.Error("another entry's folder was pruned")
	}
	// The offer withdrawn: its folder goes; current and previous stay.
	if err := ts.SetUpdate(KindSkill, "x", commitOf('a'), &Update{CheckedAt: fixedNow}); err != nil {
		t.Fatal(err)
	}
	if exists(ts.versionPath("x", 'b')) || !exists(ts.versionPath("x", 'a')) || !exists(ts.versionPath("x", '1')) {
		t.Error("after the withdrawal: want only the current and previous versions")
	}
}

func TestSweepKeepsReady(t *testing.T) {
	ts := newTestStore(t)
	ts.addReal(t, 'a', tagFollows)
	dir, inv := ts.stageVersion(t, "found-b", "version b")
	v := Version{Commit: commitOf('b'), Tag: "v1.1.0", Seen: fixedNow, Inventory: &inv}
	if err := ts.PlaceVersion(KindSkill, "x", commitOf('a'), v, dir); err != nil {
		t.Fatal(err)
	}
	u := &Update{Candidate: v.Commit, CandidateTag: v.Tag, FirstSeen: fixedNow}
	u.MarkReady(v, FetchWant{Ref: "refs/tags/v1.1.0", Object: v.Commit, Commit: v.Commit, Tag: v.Tag, Offer: v.Commit})
	if err := ts.SetUpdate(KindSkill, "x", commitOf('a'), u); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ts.versionPath("x", 'c', "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A restart: the boot sweep runs on a freshly loaded store.
	s2, err := Open(ts.data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.SweepVersions(); err != nil {
		t.Fatal(err)
	}
	if !exists(ts.versionPath("x", 'a')) || !exists(ts.versionPath("x", 'b', "files", "SKILL.md")) {
		t.Error("the sweep removed the current or the ready version")
	}
	if exists(ts.versionPath("x", 'c')) {
		t.Error("the sweep kept a version nothing references")
	}
}

// The previous version's folder is never replaced by other files: a version
// of its commit is placed only with the previous version's own inventory.
func TestPlaceVersionPreviousNeedsItsOwnInventory(t *testing.T) {
	data := t.TempDir()
	ts0 := testStore{data: data}
	prevDir, prevInv := ts0.stageVersion(t, "prev", "previous")
	e := skillEntry("x", 'a')
	e.Added = &Added{At: fixedNow, By: "web"}
	e.Previous = &Version{Commit: commitOf('1'), Inventory: &prevInv}
	lib := filepath.Join(data, DirName)
	if err := os.WriteFile(filepath.Join(lib, FileName), []byte(`{"version":1,"entries":[`+rowOf(t, e)+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(data, nil, func() time.Time { return fixedNow })
	if err != nil {
		t.Fatal(err)
	}
	ts := testStore{Store: s, data: data}
	if err := os.MkdirAll(ts.versionPath("x", '1'), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(prevDir, ts.versionPath("x", '1', "files")); err != nil {
		t.Fatal(err)
	}
	ino := inode(t, ts.versionPath("x", '1', "files"))

	other, otherInv := ts.stageVersion(t, "found-1", "other files")
	if err := ts.PlaceVersion(KindSkill, "x", commitOf('a'), Version{Commit: commitOf('1'), Inventory: &otherInv}, other); err == nil {
		t.Fatal("the previous version's commit was placed with other files")
	}
	if inode(t, ts.versionPath("x", '1', "files")) != ino || !exists(other) {
		t.Error("a refused PlaceVersion touched the previous folder or the staged one")
	}
	same, sameInv := ts.stageVersion(t, "found-2", "previous")
	if err := ts.PlaceVersion(KindSkill, "x", commitOf('a'), Version{Commit: commitOf('1'), Inventory: &sameInv}, same); err != nil {
		t.Fatalf("its own inventory: %v", err)
	}
	if inode(t, ts.versionPath("x", '1', "files")) != ino {
		t.Error("the previous folder, equal to its inventory, was placed again")
	}
}

// SetUpdateOf and PlaceVersionOf write only for the entry as the caller read
// it: one switched to another version and back (same commit, another
// previous version), or removed and added again at the same commit, is
// ErrChanged under the store's lock, with nothing written or placed.
func TestUpdateOfRefusesAChangedEntry(t *testing.T) {
	for name, change := range map[string]func(ts testStore){
		"switched away and back": func(ts testStore) { switchedBack(ts.Store, "x") },
		"removed and added again": func(ts testStore) {
			if err := ts.Remove(KindSkill, "x", "web"); err != nil {
				t.Fatal(err)
			}
			ts.addReal(t, 'a', tagFollows)
		},
	} {
		t.Run(name, func(t *testing.T) {
			ts := newTestStore(t)
			prev := ts.addReal(t, 'a', tagFollows)
			// The re-add must differ from prev only where an add does.
			ts.Store.now = func() time.Time { return fixedNow.Add(time.Minute) }
			change(ts)
			before := libraryJSON(t, ts)
			dir, inv := ts.stageVersion(t, "cand", "newer")
			v := Version{Commit: commitOf('c'), Tag: "v1.1.0", Inventory: &inv}
			if err := ts.PlaceVersionOf(prev, v, dir); !errors.Is(err, ErrChanged) {
				t.Fatalf("PlaceVersionOf = %v, want ErrChanged", err)
			}
			if exists(ts.versionPath("x", 'c')) {
				t.Fatal("a version was placed for a changed entry")
			}
			if _, err := ts.SetUpdateOf(prev, &Update{CheckedAt: fixedNow}); !errors.Is(err, ErrChanged) {
				t.Fatalf("SetUpdateOf = %v, want ErrChanged", err)
			}
			if libraryJSON(t, ts) != before {
				t.Fatal("library.json was written for a changed entry")
			}
		})
	}
	// Unchanged: both write, and SetUpdateOf returns the entry as stored.
	ts := newTestStore(t)
	prev := ts.addReal(t, 'a', tagFollows)
	dir, inv := ts.stageVersion(t, "cand", "newer")
	v := Version{Commit: commitOf('c'), Tag: "v1.1.0", Inventory: &inv}
	if err := ts.PlaceVersionOf(prev, v, dir); err != nil {
		t.Fatal(err)
	}
	u := &Update{Candidate: v.Commit, CandidateTag: "v1.1.0", FirstSeen: fixedNow, Ready: &v}
	got, err := ts.SetUpdateOf(prev, u)
	if err != nil {
		t.Fatal(err)
	}
	if cur, _ := ts.Get(KindSkill, "x"); !sameEntry(cur, got) || got.Update.Ready.Commit != v.Commit {
		t.Fatalf("SetUpdateOf returned %+v", got)
	}
}
