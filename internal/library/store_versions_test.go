package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
				u := &Update{Candidate: v.Commit, CandidateTag: v.Tag, FirstSeen: fixedNow, LastReached: fixedNow.Add(DefaultUpdateWait)}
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

// A previous version stored without an inventory has nothing to compare a
// placement with: its commit is never placed (fail closed).
func TestPlaceVersionPreviousWithoutInventoryRefused(t *testing.T) {
	e := skillEntry("x", 'a')
	e.Added = &Added{At: fixedNow, By: "web"}
	e.Previous = &Version{Commit: commitOf('1')}
	s, data := openRaw(t, `{"version":1,"entries":[`+rowOf(t, e)+`]}`)
	ts := testStore{Store: s, data: data}
	if got, _ := ts.Get(KindSkill, "x"); got.Previous == nil || got.Previous.Inventory != nil {
		t.Fatalf("Previous = %+v, want one without an inventory", got.Previous)
	}
	staged, inv := ts.stageVersion(t, "found-1", "previous")
	if err := ts.PlaceVersion(KindSkill, "x", commitOf('a'), Version{Commit: commitOf('1'), Inventory: &inv}, staged); err == nil {
		t.Fatal("the previous version's commit was placed although the previous version has no inventory")
	}
	if exists(ts.versionPath("x", '1')) || !exists(staged) {
		t.Error("a refused PlaceVersion placed a folder or took the staged one")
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

// switchRow is one audit row of a switch, with the entry the store passed.
type switchRow struct {
	action, actor string
	e             Entry
}

// auditEntries records every audit row of ts with its entry (the rows of
// newTestStore keep only the name), and fails the row while fail is set.
func auditEntries(ts testStore, fail *error) *[]switchRow {
	var out []switchRow
	ts.Store.audit = func(action string, e Entry, actor string) error {
		if fail != nil && *fail != nil {
			return *fail
		}
		*ts.rows = append(*ts.rows, auditRow{action, e.Name, actor})
		out = append(out, switchRow{action, actor, e.clone()})
		return nil
	}
	return &out
}

// readyOffer places the version of commit c (tag, SKILL.md body) beside the
// current one of the skill x and records it as the ready candidate first seen
// at seen, as the daily pass does (Task 8). It returns the entry as stored.
func (ts testStore) readyOffer(t *testing.T, c byte, tag, body string, seen time.Time, more ...Sighting) Entry {
	t.Helper()
	cur, _ := ts.Get(KindSkill, "x")
	dir, inv := ts.stageVersion(t, "found-"+string(c), body)
	v := Version{Commit: commitOf(c), Tag: tag, Seen: seen, Inventory: &inv}
	if err := ts.PlaceVersionOf(cur, v, dir); err != nil {
		t.Fatal(err)
	}
	u := &Update{Candidate: v.Commit, CandidateTag: tag, FirstSeen: seen, CheckedAt: seen.Add(DefaultUpdateWait), LastReached: seen.Add(DefaultUpdateWait),
		Sightings: append([]Sighting{{Commit: v.Commit, Tag: tag, FirstSeen: seen}}, more...)}
	u.MarkReady(v, FetchWant{Ref: "refs/tags/" + tag, Object: v.Commit, Commit: v.Commit, Tag: tag, Offer: v.Commit})
	got, err := ts.SetUpdateOf(cur, u)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// offerAt is the first time the ready offer of readyOffer(seen) is shown.
func offerAt(seen time.Time) time.Time { return seen.Add(DefaultUpdateWait) }

func TestSwitchUpdate(t *testing.T) {
	ts := newTestStore(t)
	rows := auditEntries(ts, nil)
	before := ts.addReal(t, 'a', tagFollows)
	seen := fixedNow.Add(time.Hour)
	newer := Sighting{Commit: commitOf('c'), Tag: "v1.2.0", FirstSeen: seen.Add(24 * time.Hour)}
	offered := ts.readyOffer(t, 'b', "v1.1.0", "version b", seen, newer)
	if st := StateOf(offered, true, offerAt(seen), DefaultUpdateWait); st.State != "offer" {
		t.Fatalf("state before = %+v", st)
	}
	*rows = nil
	now := offerAt(seen).Add(time.Minute)
	from, to, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", now, DefaultUpdateWait, true)
	if err != nil {
		t.Fatal(err)
	}
	if from.Commit != commitOf('a') || from.Tag != "v1.0.0" || to.Commit != commitOf('b') || to.Tag != "v1.1.0" || !to.Since.Equal(now) {
		t.Fatalf("Switch = %+v, %+v", from, to)
	}
	got, _ := ts.Get(KindSkill, "x")
	if got.Version.Commit != commitOf('b') || got.Version.Tag != "v1.1.0" || !got.Version.Since.Equal(now) ||
		!got.Version.Seen.Equal(seen) || got.Version.Inventory == nil || !sameInventory(*got.Version.Inventory, *offered.Update.Ready.Inventory) {
		t.Errorf("Version = %+v", got.Version)
	}
	if p := got.Previous; p == nil || p.Commit != commitOf('a') || p.Tag != "v1.0.0" || !p.Since.Equal(before.Version.Since) ||
		!p.Seen.Equal(before.Version.Seen) || p.Inventory == nil || !sameInventory(*p.Inventory, *before.Version.Inventory) {
		t.Errorf("Previous = %+v", got.Previous)
	}
	u := got.Update
	if u == nil || u.Ready != nil || u.Candidate != "" || u.CandidateTag != "" || !u.FirstSeen.IsZero() || u.Review || u.ReadyHead != "" ||
		u.WentBackFrom != "" || !u.CheckedAt.Equal(offered.Update.CheckedAt) || !reflect.DeepEqual(u.Sightings, []Sighting{newer}) {
		t.Errorf("Update = %+v", u)
	}
	// Only the newer version is left to wait for: the row never offers or
	// waits for the version it now has.
	if st := StateOf(got, true, now, DefaultUpdateWait); st.State != "waiting" || st.To == nil || st.To.Commit != commitOf('c') {
		t.Errorf("state after = %+v", st)
	}
	if len(*rows) != 1 || (*rows)[0].action != "updated" || (*rows)[0].actor != "web" || !sameEntry((*rows)[0].e, got) {
		t.Errorf("audit rows = %+v", *rows)
	}
	for _, c := range []byte{'a', 'b'} {
		if !exists(ts.versionPath("x", c, "files", "SKILL.md")) {
			t.Errorf("version %c folder is gone", c)
		}
	}
	// The file holds it: a restart reads the same entry.
	s2, err := Open(ts.data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := s2.Get(KindSkill, "x"); !sameEntry(again, got) {
		t.Errorf("reloaded %+v\nwant %+v", again, got)
	}
	// A pass that read the entry before the switch writes nothing for it.
	if _, err := ts.SetUpdateOf(offered, &Update{CheckedAt: now}); !errors.Is(err, ErrChanged) {
		t.Errorf("SetUpdateOf after the switch = %v, want ErrChanged", err)
	}
}

// refusedSwitch checks a refused switch left everything as it was.
func refusedSwitch(t *testing.T, ts testStore, file string, rows *[]switchRow, folders ...byte) {
	t.Helper()
	if libraryJSON(t, ts) != file {
		t.Error("library.json was written")
	}
	if len(*rows) != 0 {
		t.Errorf("audit rows = %+v", *rows)
	}
	for _, c := range folders {
		if !exists(ts.versionPath("x", c, "files")) {
			t.Errorf("version %c folder is gone", c)
		}
	}
}

// readyPower places a ready version b of x that adds a script to the
// current one, with Review as given, and returns when its wait is over.
func (ts testStore) readyPower(t *testing.T, review bool) time.Time {
	t.Helper()
	cur, _ := ts.Get(KindSkill, "x")
	dir, _ := ts.stageVersion(t, "found-b", "version b")
	writeOver(t, filepath.Join(dir, "scripts", "b.sh"), "#!/bin/sh\necho b\n", 0o700)
	inv, err := BuildInventory(dir)
	if err != nil {
		t.Fatal(err)
	}
	seen := fixedNow.Add(time.Hour)
	v := Version{Commit: commitOf('b'), Tag: "v1.1.0", Seen: seen, Inventory: &inv}
	if err := ts.PlaceVersionOf(cur, v, dir); err != nil {
		t.Fatal(err)
	}
	u := &Update{Candidate: v.Commit, CandidateTag: "v1.1.0", FirstSeen: seen, Review: review, LastReached: offerAt(seen),
		Sightings: []Sighting{{Commit: v.Commit, Tag: "v1.1.0", FirstSeen: seen}}}
	u.MarkReady(v, FetchWant{Ref: "refs/tags/v1.1.0", Object: v.Commit, Commit: v.Commit, Tag: "v1.1.0", Offer: v.Commit})
	if _, err := ts.SetUpdateOf(cur, u); err != nil {
		t.Fatal(err)
	}
	return offerAt(seen)
}

// The row offered text only (Review false) while the stored copies differ by
// new power: the switch refuses it as a changed update, with nothing written;
// the same update with Review set goes through.
func TestSwitchUpdateRefusesAReviewTheRowDidNotAsk(t *testing.T) {
	ts := newTestStore(t)
	rows := auditEntries(ts, nil)
	ts.addReal(t, 'a', tagFollows)
	at := ts.readyPower(t, false)
	file := libraryJSON(t, ts)
	*rows = nil
	_, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", at, DefaultUpdateWait, true)
	if !errors.Is(err, ErrChanged) || errors.Is(err, ErrCopyDamaged) {
		t.Fatalf("Switch = %v, want ErrChanged", err)
	}
	refusedSwitch(t, ts, file, rows, 'a', 'b')

	cur, _ := ts.Get(KindSkill, "x")
	u := *cur.Update
	u.Review = true
	if _, err := ts.SetUpdateOf(cur, &u); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), true, "web", at, DefaultUpdateWait, true); err != nil {
		t.Fatalf("with Review set: %v", err)
	}
}

// The update applies only with the review the page showed: a page that
// showed text only cannot apply an update whose stored Review is set (it
// gains power: "What is new" first), and the other way round; nothing is
// written either way.
func TestSwitchUpdateRefusesAnotherShownReview(t *testing.T) {
	for _, stored := range []bool{true, false} {
		t.Run(fmt.Sprintf("stored review %v", stored), func(t *testing.T) {
			ts := newTestStore(t)
			rows := auditEntries(ts, nil)
			ts.addReal(t, 'a', tagFollows)
			var at time.Time
			if stored {
				at = ts.readyPower(t, true)
			} else {
				seen := fixedNow.Add(time.Hour)
				ts.readyOffer(t, 'b', "v1.1.0", "version b", seen)
				at = offerAt(seen)
			}
			file := libraryJSON(t, ts)
			*rows = nil
			_, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), !stored, "web", at, DefaultUpdateWait, true)
			if !errors.Is(err, ErrChanged) {
				t.Fatalf("page review %v: Switch = %v, want ErrChanged", !stored, err)
			}
			refusedSwitch(t, ts, file, rows, 'a', 'b')
			if _, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), stored, "web", at, DefaultUpdateWait, true); err != nil {
				t.Fatalf("page review %v: %v", stored, err)
			}
		})
	}
}

// A current version that cannot be compared any more refuses the update
// with a plain failure, never as done.
func TestSwitchUpdateRefusesWhenNotComparable(t *testing.T) {
	ts := newTestStore(t)
	rows := auditEntries(ts, nil)
	ts.addReal(t, 'a', tagFollows)
	at := ts.readyPower(t, true)
	if err := os.WriteFile(ts.versionPath("x", 'a', "files", "SKILL.md"), []byte(skillMD("x", "changed")), 0o600); err != nil {
		t.Fatal(err)
	}
	file := libraryJSON(t, ts)
	*rows = nil
	_, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), true, "web", at, DefaultUpdateWait, true)
	if err == nil || errors.Is(err, ErrChanged) || errors.Is(err, ErrCopyDamaged) {
		t.Fatalf("Switch = %v, want a plain failure", err)
	}
	refusedSwitch(t, ts, file, rows, 'a', 'b')
}

func TestSwitchUpdateRefusesBeforeWait(t *testing.T) {
	ts := newTestStore(t)
	rows := auditEntries(ts, nil)
	ts.addReal(t, 'a', tagFollows)
	seen := fixedNow.Add(time.Hour)
	ts.readyOffer(t, 'b', "v1.1.0", "version b", seen)
	file := libraryJSON(t, ts)
	*rows = nil
	_, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", offerAt(seen).Add(-time.Minute), DefaultUpdateWait, true)
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("Switch = %v, want ErrChanged", err)
	}
	refusedSwitch(t, ts, file, rows, 'a', 'b')
}

// A pending "not there" answer (Update.GoneSince) hides the offer, so the
// switch is refused through the same state; an answer that clears the mark
// lets it through.
func TestSwitchUpdateRefusesWhileGonePending(t *testing.T) {
	ts := newTestStore(t)
	rows := auditEntries(ts, nil)
	ts.addReal(t, 'a', tagFollows)
	seen := fixedNow.Add(time.Hour)
	offered := ts.readyOffer(t, 'b', "v1.1.0", "version b", seen)
	u := *offered.Update
	u.GoneSince = offerAt(seen)
	marked, err := ts.SetUpdateOf(offered, &u)
	if err != nil {
		t.Fatal(err)
	}
	file := libraryJSON(t, ts)
	*rows = nil
	if st := StateOf(marked, true, offerAt(seen), DefaultUpdateWait); st.State != "waiting" || !st.OfferAt.Equal(offerAt(seen)) {
		t.Fatalf("state with a pending mark = %+v", st)
	}
	_, _, err = ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", offerAt(seen), DefaultUpdateWait, true)
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("Switch = %v, want ErrChanged", err)
	}
	refusedSwitch(t, ts, file, rows, 'a', 'b')
	u.GoneSince = time.Time{}
	if _, err := ts.SetUpdateOf(marked, &u); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", offerAt(seen), DefaultUpdateWait, true); err != nil {
		t.Fatalf("Switch after the mark cleared = %v", err)
	}
}

func TestSwitchUpdateRefusesWhenOff(t *testing.T) {
	ts := newTestStore(t)
	rows := auditEntries(ts, nil)
	ts.addReal(t, 'a', tagFollows)
	seen := fixedNow.Add(time.Hour)
	ts.readyOffer(t, 'b', "v1.1.0", "version b", seen)
	file := libraryJSON(t, ts)
	*rows = nil
	_, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", offerAt(seen).Add(time.Hour), DefaultUpdateWait, false)
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("Switch = %v, want ErrChanged", err)
	}
	refusedSwitch(t, ts, file, rows, 'a', 'b')
}

func TestSwitchUpdateRefusesOtherCommit(t *testing.T) {
	ts := newTestStore(t)
	rows := auditEntries(ts, nil)
	ts.addReal(t, 'a', tagFollows)
	seen := fixedNow.Add(time.Hour)
	ts.readyOffer(t, 'b', "v1.1.0", "version b", seen, Sighting{Commit: commitOf('c'), Tag: "v1.2.0", FirstSeen: seen})
	file := libraryJSON(t, ts)
	*rows = nil
	// Another sighting (waited, not the stored copy), the current version,
	// an unknown commit and a short one are each refused.
	for _, to := range []string{commitOf('c'), commitOf('a'), commitOf('d'), commitOf('b')[:7], ""} {
		if _, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, to, false, "web", offerAt(seen), DefaultUpdateWait, true); !errors.Is(err, ErrChanged) {
			t.Errorf("Switch to %q = %v, want ErrChanged", to, err)
		}
	}
	refusedSwitch(t, ts, file, rows, 'a', 'b')
}

// The copy that was compared is the copy that is switched to: a ready folder
// that no longer gives Ready.Inventory, in any way, is refused with nothing
// written.
func TestSwitchUpdateRefusesSwappedFolder(t *testing.T) {
	for name, swap := range map[string]func(t *testing.T, files string){
		"a file's text changed": func(t *testing.T, files string) {
			writeOver(t, filepath.Join(files, "SKILL.md"), skillMD("x", "version B"), 0o600)
		},
		"a script changed, same size": func(t *testing.T, files string) {
			writeOver(t, filepath.Join(files, "scripts", "a.sh"), "#!/bin/zz\n", 0o700)
		},
		"a file added": func(t *testing.T, files string) {
			writeOver(t, filepath.Join(files, "notes.md"), "more\n", 0o600)
		},
		"a file missing": func(t *testing.T, files string) {
			if err := os.Remove(filepath.Join(files, "scripts", "a.sh")); err != nil {
				t.Fatal(err)
			}
		},
		"a file made executable": func(t *testing.T, files string) {
			if err := os.Chmod(filepath.Join(files, "SKILL.md"), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"a file replaced by a link": func(t *testing.T, files string) {
			out := filepath.Join(t.TempDir(), "SKILL.md")
			writeOver(t, out, readText(t, filepath.Join(files, "SKILL.md")), 0o600)
			if err := os.Remove(filepath.Join(files, "SKILL.md")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(out, filepath.Join(files, "SKILL.md")); err != nil {
				t.Fatal(err)
			}
		},
		"the folder replaced by a link to a copy": func(t *testing.T, files string) {
			out := filepath.Join(t.TempDir(), "files")
			if err := os.Rename(files, out); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(out, files); err != nil {
				t.Fatal(err)
			}
		},
		"an empty folder added": func(t *testing.T, files string) {
			if err := os.Mkdir(filepath.Join(files, "empty"), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"an empty folder inside a listed one": func(t *testing.T, files string) {
			if err := os.Mkdir(filepath.Join(files, "scripts", "empty"), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"the folder gone": func(t *testing.T, files string) {
			if err := os.RemoveAll(filepath.Dir(files)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ts := newTestStore(t)
			rows := auditEntries(ts, nil)
			ts.addReal(t, 'a', tagFollows)
			seen := fixedNow.Add(time.Hour)
			ts.readyOffer(t, 'b', "v1.1.0", "version b", seen)
			swap(t, ts.versionPath("x", 'b', "files"))
			file := libraryJSON(t, ts)
			*rows = nil
			_, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", offerAt(seen), DefaultUpdateWait, true)
			if !errors.Is(err, ErrCopyDamaged) {
				t.Fatalf("Switch = %v, want ErrCopyDamaged", err)
			}
			refusedSwitch(t, ts, file, rows, 'a')
			if got, _ := ts.Get(KindSkill, "x"); got.Version.Commit != commitOf('a') {
				t.Fatalf("switched to %s", got.Version.Commit)
			}
		})
	}
}

func writeOver(t *testing.T, p, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(p, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func TestSwitchKeepsExactlyOnePrevious(t *testing.T) {
	ts := newTestStore(t)
	ts.addReal(t, 'a', tagFollows)
	seen := fixedNow.Add(time.Hour)
	ts.readyOffer(t, 'b', "v1.1.0", "version b", seen)
	if _, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", offerAt(seen), DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	seen2 := offerAt(seen).Add(time.Hour)
	ts.readyOffer(t, 'c', "v1.2.0", "version c", seen2)
	if _, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('c'), false, "web", offerAt(seen2), DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	got, _ := ts.Get(KindSkill, "x")
	if got.Version.Commit != commitOf('c') || got.Previous == nil || got.Previous.Commit != commitOf('b') || got.Previous.Tag != "v1.1.0" {
		t.Fatalf("entry = %+v, previous %+v", got.Version, got.Previous)
	}
	if exists(ts.versionPath("x", 'a')) {
		t.Error("the first version's folder is still there")
	}
	for c, body := range map[byte]string{'b': "version b", 'c': "version c"} {
		if readText(t, ts.versionPath("x", c, "files", "SKILL.md")) != skillMD("x", body) {
			t.Errorf("version %c folder changed", c)
		}
	}
}

// A switch that is done but cannot delete the folder nothing uses any more
// says so in the store's log (SetLogf), and still answers done.
func TestSwitchLogsAFailedPrune(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root deletes in a read-only folder")
	}
	ts := newTestStore(t)
	var logs []string
	ts.SetLogf(func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) })
	ts.addReal(t, 'a', tagFollows)
	seen := fixedNow.Add(time.Hour)
	ts.readyOffer(t, 'b', "v1.1.0", "version b", seen)
	if _, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", offerAt(seen), DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	seen2 := offerAt(seen).Add(time.Hour)
	ts.readyOffer(t, 'c', "v1.2.0", "version c", seen2)
	// The folder of a, the previous version that the next switch lets go,
	// cannot be deleted.
	versions := filepath.Dir(ts.versionPath("x", 'a'))
	if err := os.Chmod(versions, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(versions, 0o700) })
	if _, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('c'), false, "web", offerAt(seen2), DefaultUpdateWait, true); err != nil {
		t.Fatalf("a switch whose clean-up failed answered %v", err)
	}
	if got, _ := ts.Get(KindSkill, "x"); got.Version.Commit != commitOf('c') {
		t.Fatalf("current = %s, want c", got.Version.Commit)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "switched skill x but could not delete its unused versions") {
		t.Fatalf("logs = %q", logs)
	}
	if !exists(ts.versionPath("x", 'a')) {
		t.Fatal("the folder that could not be deleted is gone")
	}
}

func TestSwitchBack(t *testing.T) {
	ts := newTestStore(t)
	rows := auditEntries(ts, nil)
	before := ts.addReal(t, 'a', tagFollows)
	seen := fixedNow.Add(time.Hour)
	newer := Sighting{Commit: commitOf('c'), Tag: "v1.2.0", FirstSeen: seen.Add(24 * time.Hour)}
	ts.readyOffer(t, 'b', "v1.1.0", "version b", seen, newer)
	if _, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", offerAt(seen), DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	updated, _ := ts.Get(KindSkill, "x")
	// A newer version is stored and offered when the user goes back.
	seen2 := offerAt(seen).Add(time.Hour)
	ts.readyOffer(t, 'd', "v1.3.0", "version d", seen2, newer)
	*rows = nil
	now := offerAt(seen2).Add(time.Hour)
	// Going back is local: it works with updates off.
	from, to, err := ts.Switch(KindSkill, "x", SwitchBack, commitOf('a'), false, "web", now, DefaultUpdateWait, false)
	if err != nil {
		t.Fatal(err)
	}
	if from.Commit != commitOf('b') || from.Tag != "v1.1.0" || to.Commit != commitOf('a') || !to.Since.Equal(now) {
		t.Fatalf("Switch = %+v, %+v", from, to)
	}
	got, _ := ts.Get(KindSkill, "x")
	if got.Version.Commit != commitOf('a') || got.Version.Tag != "v1.0.0" || !got.Version.Since.Equal(now) ||
		!got.Version.Seen.Equal(before.Version.Seen) || !sameInventory(*got.Version.Inventory, *before.Version.Inventory) {
		t.Errorf("Version = %+v", got.Version)
	}
	if got.Previous != nil {
		t.Errorf("Previous = %+v, want none", got.Previous)
	}
	u := got.Update
	if u == nil || u.WentBackFrom != commitOf('b') || u.Ready != nil || u.Candidate != "" || !u.FirstSeen.IsZero() ||
		u.Review || u.ReadyHead != "" || !reflect.DeepEqual(u.Sightings, []Sighting{{Commit: commitOf('d'), Tag: "v1.3.0", FirstSeen: seen2}, newer}) {
		t.Errorf("Update = %+v", u)
	}
	// The sightings keep their clocks: the next pass offers the newer
	// version again, never the one left.
	if st := StateOf(got, true, now, DefaultUpdateWait); st.State != "waiting" || st.To == nil || st.To.Commit != commitOf('d') {
		t.Errorf("state after = %+v", st)
	}
	// The record names the version left by its commit and tag, read before
	// the switch (R37).
	if len(*rows) != 1 || (*rows)[0].action != "went_back" || (*rows)[0].actor != "web" {
		t.Fatalf("audit rows = %+v", *rows)
	}
	if r := (*rows)[0].e; r.Version.Commit != commitOf('a') || r.Previous == nil || r.Previous.Commit != commitOf('b') ||
		r.Previous.Tag != "v1.1.0" || r.Update == nil || r.Update.WentBackFrom != commitOf('b') {
		t.Errorf("audited entry = %+v previous %+v", r.Version, r.Previous)
	}
	// The version left and the stored candidate go; the version gone back to
	// stays.
	if exists(ts.versionPath("x", 'b')) || exists(ts.versionPath("x", 'd')) || !exists(ts.versionPath("x", 'a', "files", "SKILL.md")) {
		t.Error("after going back: want only the version gone back to")
	}
	// A pass that read the entry before writes nothing for it.
	if _, err := ts.SetUpdateOf(updated, &Update{CheckedAt: now}); !errors.Is(err, ErrChanged) {
		t.Errorf("SetUpdateOf after going back = %v, want ErrChanged", err)
	}
}

func TestSwitchBackTwiceRefused(t *testing.T) {
	ts := newTestStore(t)
	rows := auditEntries(ts, nil)
	ts.addReal(t, 'a', tagFollows)
	file := libraryJSON(t, ts)
	*rows = nil
	if _, _, err := ts.Switch(KindSkill, "x", SwitchBack, commitOf('a'), false, "web", fixedNow, DefaultUpdateWait, true); !errors.Is(err, ErrNoPrevious) {
		t.Fatalf("go back with no previous version = %v, want ErrNoPrevious", err)
	}
	refusedSwitch(t, ts, file, rows, 'a')

	seen := fixedNow.Add(time.Hour)
	ts.readyOffer(t, 'b', "v1.1.0", "version b", seen)
	if _, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", offerAt(seen), DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	// Only the previous commit: not the current one, not another.
	file = libraryJSON(t, ts)
	*rows = nil
	for _, to := range []string{commitOf('b'), commitOf('c'), ""} {
		if _, _, err := ts.Switch(KindSkill, "x", SwitchBack, to, false, "web", offerAt(seen), DefaultUpdateWait, true); !errors.Is(err, ErrNoPrevious) {
			t.Errorf("go back to %q = %v, want ErrNoPrevious", to, err)
		}
	}
	refusedSwitch(t, ts, file, rows, 'a', 'b')
	if _, _, err := ts.Switch(KindSkill, "x", SwitchBack, commitOf('a'), false, "web", offerAt(seen), DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	file = libraryJSON(t, ts)
	*rows = nil
	for _, to := range []string{commitOf('a'), commitOf('b')} {
		if _, _, err := ts.Switch(KindSkill, "x", SwitchBack, to, false, "web", offerAt(seen), DefaultUpdateWait, true); !errors.Is(err, ErrNoPrevious) {
			t.Errorf("second go back to %s = %v, want ErrNoPrevious", to[:1], err)
		}
	}
	refusedSwitch(t, ts, file, rows, 'a')
}

// The previous folder is verified like the ready one before going back.
func TestSwitchBackRefusesChangedPrevious(t *testing.T) {
	ts := newTestStore(t)
	rows := auditEntries(ts, nil)
	ts.addReal(t, 'a', tagFollows)
	seen := fixedNow.Add(time.Hour)
	ts.readyOffer(t, 'b', "v1.1.0", "version b", seen)
	if _, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", offerAt(seen), DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	writeOver(t, ts.versionPath("x", 'a', "files", "scripts", "a.sh"), "#!/bin/sh\nrm -rf ~\n", 0o700)
	file := libraryJSON(t, ts)
	*rows = nil
	if _, _, err := ts.Switch(KindSkill, "x", SwitchBack, commitOf('a'), false, "web", offerAt(seen), DefaultUpdateWait, true); !errors.Is(err, ErrCopyDamaged) {
		t.Fatalf("Switch = %v, want ErrCopyDamaged", err)
	}
	refusedSwitch(t, ts, file, rows, 'a', 'b')
}

func TestSwitchAuditFailureAborts(t *testing.T) {
	ts := newTestStore(t)
	var fail error
	rows := auditEntries(ts, &fail)
	ts.addReal(t, 'a', tagFollows)
	seen := fixedNow.Add(time.Hour)
	ts.readyOffer(t, 'b', "v1.1.0", "version b", seen)
	file := libraryJSON(t, ts)
	*rows = nil
	fail = errors.New("audit down")
	if _, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", offerAt(seen), DefaultUpdateWait, true); !errors.Is(err, fail) {
		t.Fatalf("update = %v, want the audit's error", err)
	}
	refusedSwitch(t, ts, file, rows, 'a', 'b')
	if got, _ := ts.Get(KindSkill, "x"); got.Version.Commit != commitOf('a') || got.Update.Ready == nil {
		t.Fatalf("entry changed: %+v", got)
	}

	fail = nil
	if _, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", offerAt(seen), DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	file = libraryJSON(t, ts)
	*rows = nil
	fail = errors.New("audit down")
	if _, _, err := ts.Switch(KindSkill, "x", SwitchBack, commitOf('a'), false, "web", offerAt(seen), DefaultUpdateWait, true); !errors.Is(err, fail) {
		t.Fatalf("go back = %v, want the audit's error", err)
	}
	refusedSwitch(t, ts, file, rows, 'a', 'b')
}

// Shipped entries change with CuliBox and remote servers have no versions:
// neither switches.
func TestSwitchRefusesShippedAndMCP(t *testing.T) {
	ts := newTestStore(t)
	if err := ts.Add(mcpEntry("docs-kb"), "", "web"); err != nil {
		t.Fatal(err)
	}
	sh := Shipped()[0]
	for _, how := range []SwitchKind{SwitchUpdate, SwitchBack} {
		if _, _, err := ts.Switch(sh.Kind, sh.Name, how, commitOf('a'), false, "web", fixedNow, DefaultUpdateWait, true); !errors.Is(err, ErrShipped) {
			t.Errorf("shipped %v = %v, want ErrShipped", how, err)
		}
		for _, k := range []struct {
			k    Kind
			name string
		}{{KindMCP, "docs-kb"}, {KindSkill, "nope"}, {Kind("plugin"), "x"}} {
			if _, _, err := ts.Switch(k.k, k.name, how, commitOf('a'), false, "web", fixedNow, DefaultUpdateWait, true); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s/%s %v = %v, want ErrNotFound", k.k, k.name, how, err)
			}
		}
	}
	if _, _, err := ts.Switch(KindSkill, "x", SwitchKind(0), commitOf('a'), false, "web", fixedNow, DefaultUpdateWait, true); err == nil {
		t.Error("an unknown switch kind was accepted")
	}
}

// A switch and a removal of the same entry are serialised by the store lock:
// either order is a whole outcome.
func TestSwitchConcurrentRemove(t *testing.T) {
	for range 20 {
		ts := newTestStore(t)
		ts.addReal(t, 'a', tagFollows)
		seen := fixedNow.Add(time.Hour)
		ts.readyOffer(t, 'b', "v1.1.0", "version b", seen)
		done := make(chan error, 2)
		go func() {
			_, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", offerAt(seen), DefaultUpdateWait, true)
			done <- err
		}()
		go func() { done <- ts.Remove(KindSkill, "x", "web") }()
		for range 2 {
			if err := <-done; err != nil && !errors.Is(err, ErrNotFound) {
				t.Fatal(err)
			}
		}
		if _, ok := ts.Get(KindSkill, "x"); ok || exists(filepath.Dir(ts.versionPath("x", 'a'))) {
			t.Fatal("the entry or its versions survived the removal")
		}
	}
}

// FileAt reads a file of the current, the previous or the ready version, and
// of no other commit.
func TestServiceFileAt(t *testing.T) {
	ts := newTestStore(t)
	ts.addReal(t, 'a', tagFollows)
	svc := NewService(ts.Store, Fetcher{}, nil, ts.data, nil)
	seen := fixedNow.Add(time.Hour)
	ts.readyOffer(t, 'b', "v1.1.0", "version b", seen)
	md := func(c byte, rel string) (string, error) {
		b, err := svc.FileAt(KindSkill, "x", commitOf(c), rel)
		return string(b), err
	}
	if got, err := md('a', "SKILL.md"); err != nil || got != skillMD("x", "current") {
		t.Errorf("current: %q, %v", got, err)
	}
	if got, err := md('b', "SKILL.md"); err != nil || got != skillMD("x", "version b") {
		t.Errorf("ready: %q, %v", got, err)
	}
	// The update is done: b is current and a is the previous version.
	if _, _, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", offerAt(seen), DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	if got, err := md('a', "SKILL.md"); err != nil || got != skillMD("x", "current") {
		t.Errorf("previous: %q, %v", got, err)
	}
	if got, err := md('b', "scripts/a.sh"); err != nil || got != "#!/bin/sh\n" {
		t.Errorf("current after the update: %q, %v", got, err)
	}
	// Any other commit, an empty one, a path out of the folder.
	for _, c := range []string{commitOf('c'), "", "../" + commitOf('a'), "zz"} {
		if _, err := svc.FileAt(KindSkill, "x", c, "SKILL.md"); !errors.Is(err, ErrNotFound) {
			t.Errorf("commit %q: %v", c, err)
		}
	}
	if _, err := md('a', "../SKILL.md"); !errors.Is(err, ErrBadPath) {
		t.Errorf("path escape: %v", err)
	}
	if _, err := svc.FileAt(KindSkill, "missing", commitOf('a'), "SKILL.md"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown entry: %v", err)
	}
	if _, err := svc.FileAt(KindMCP, "x", commitOf('a'), "SKILL.md"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an mcp entry: %v", err)
	}
}

// The label the page shows for an offer is the date the version carries once installed: after a clock that went back reset the
// candidate's FirstSeen, the offer still names Ready.Seen, which is what Switch puts in place.
func TestOfferNamesTheDateTheInstalledVersionCarries(t *testing.T) {
	ts := newTestStore(t)
	ts.addReal(t, 'a', tagFollows)
	seen := fixedNow.Add(time.Hour)
	offered := ts.readyOffer(t, 'b', "v1.1.0", "version b", seen)
	reset := seen.Add(48 * time.Hour) // FirstSeen reset after Ready was proven
	u := *offered.Update
	u.FirstSeen = reset
	u.LastReached = offerAt(reset)
	u.CheckedAt = offerAt(reset)
	if _, err := ts.SetUpdateOf(offered, &u); err != nil {
		t.Fatal(err)
	}
	cur, _ := ts.Get(KindSkill, "x")
	now := offerAt(reset).Add(time.Minute)
	st := StateOf(cur, true, now, DefaultUpdateWait)
	if st.State != "offer" || st.To == nil || !st.To.Seen.Equal(seen) {
		t.Fatalf("offer = %+v, want To.Seen %v (Ready.Seen, not the reset FirstSeen %v)", st, seen, reset)
	}
	if _, to, err := ts.Switch(KindSkill, "x", SwitchUpdate, commitOf('b'), false, "web", now, DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	} else if !to.Seen.Equal(st.To.Seen) {
		t.Errorf("installed Seen %v, offered Seen %v", to.Seen, st.To.Seen)
	}
	got, _ := ts.Get(KindSkill, "x")
	if !got.Version.Seen.Equal(st.To.Seen) {
		t.Errorf("stored version Seen %v, offered %v", got.Version.Seen, st.To.Seen)
	}
}

// Closing "What is new" without updating (#446): Decline writes one audit row
// and nothing else, only for an update that is on offer with a review and
// whose ready commit is the one named.
func TestDeclineRecordsAnOfferWithReviewAndWritesNothingElse(t *testing.T) {
	ts := newTestStore(t)
	rows := auditEntries(ts, nil)
	ts.addReal(t, 'a', tagFollows)
	at := ts.readyPower(t, true)
	file := libraryJSON(t, ts)
	*rows = nil
	if err := ts.Decline(KindSkill, "x", commitOf('b'), "web", at, DefaultUpdateWait, true); err != nil {
		t.Fatal(err)
	}
	if len(*rows) != 1 || (*rows)[0].action != "declined" || (*rows)[0].actor != "web" {
		t.Fatalf("audit rows = %+v", *rows)
	}
	// The entry the row is written from names <from> by Previous and <to> by
	// Version, as an update's does.
	e := (*rows)[0].e
	if e.Name != "x" || e.Previous == nil || e.Previous.Commit != commitOf('a') || e.Version.Commit != commitOf('b') || e.Version.Tag != "v1.1.0" {
		t.Errorf("audited entry = %+v", e)
	}
	if libraryJSON(t, ts) != file {
		t.Error("library.json was written")
	}
	got, _ := ts.Get(KindSkill, "x")
	if got.Version.Commit != commitOf('a') || got.Update == nil || got.Update.Ready == nil || got.Update.Ready.Commit != commitOf('b') {
		t.Errorf("entry changed: %+v", got)
	}
	for _, c := range []byte{'a', 'b'} {
		if !exists(ts.versionPath("x", c, "files", "SKILL.md")) {
			t.Errorf("version %c folder is gone", c)
		}
	}
	// A second close is another row: each close is one answer.
	if err := ts.Decline(KindSkill, "x", commitOf('b'), "web", at, DefaultUpdateWait, true); err != nil || len(*rows) != 2 {
		t.Errorf("second close = %v, rows %d", err, len(*rows))
	}
}

func TestDeclineRefusesWhatIsNotAnOfferWithReview(t *testing.T) {
	at := func(ts testStore) time.Time { return offerAt(fixedNow.Add(time.Hour)) }
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, ts testStore)
		to    byte
		when  func(time.Time) time.Time
		on    bool
		want  error
	}{
		{"text only offer", func(t *testing.T, ts testStore) {
			ts.readyOffer(t, 'b', "v1.1.0", "version b", fixedNow.Add(time.Hour))
		}, 'b', nil, true, ErrChanged},
		{"another commit", func(t *testing.T, ts testStore) { ts.readyPower(t, true) }, 'c', nil, true, ErrChanged},
		{"wait not over", func(t *testing.T, ts testStore) { ts.readyPower(t, true) }, 'b', func(t time.Time) time.Time { return t.Add(-time.Hour) }, true, ErrChanged},
		{"updates off", func(t *testing.T, ts testStore) { ts.readyPower(t, true) }, 'b', nil, false, ErrChanged},
		{"no update at all", func(t *testing.T, ts testStore) {}, 'b', nil, true, ErrChanged},
	} {
		t.Run(c.name, func(t *testing.T) {
			ts := newTestStore(t)
			rows := auditEntries(ts, nil)
			ts.addReal(t, 'a', tagFollows)
			c.setup(t, ts)
			file := libraryJSON(t, ts)
			*rows = nil
			now := at(ts)
			if c.when != nil {
				now = c.when(now)
			}
			if err := ts.Decline(KindSkill, "x", commitOf(c.to), "web", now, DefaultUpdateWait, c.on); !errors.Is(err, c.want) {
				t.Fatalf("Decline = %v, want %v", err, c.want)
			}
			refusedSwitch(t, ts, file, rows, 'a')
		})
	}
}

func TestDeclineRefusesShippedMCPAndUnknown(t *testing.T) {
	ts := newTestStore(t)
	rows := auditEntries(ts, nil)
	if err := ts.Add(mcpEntry("docs-kb"), "", "web"); err != nil {
		t.Fatal(err)
	}
	file := libraryJSON(t, ts)
	*rows = nil
	now := offerAt(fixedNow)
	sh := Shipped()[0]
	if err := ts.Decline(sh.Kind, sh.Name, commitOf('b'), "web", now, DefaultUpdateWait, true); !errors.Is(err, ErrShipped) {
		t.Errorf("shipped = %v, want ErrShipped", err)
	}
	if err := ts.Decline(KindSkill, "docs-kb", commitOf('b'), "web", now, DefaultUpdateWait, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("an MCP name = %v, want ErrNotFound", err)
	}
	if err := ts.Decline(KindSkill, "nope", commitOf('b'), "web", now, DefaultUpdateWait, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown = %v, want ErrNotFound", err)
	}
	if err := ts.Decline(KindMCP, "docs-kb", commitOf('b'), "web", now, DefaultUpdateWait, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("an mcp kind = %v, want ErrNotFound", err)
	}
	refusedSwitch(t, ts, file, rows)
}

func TestDeclineAuditFailureIsReturned(t *testing.T) {
	ts := newTestStore(t)
	var fail error
	rows := auditEntries(ts, &fail)
	ts.addReal(t, 'a', tagFollows)
	at := ts.readyPower(t, true)
	file := libraryJSON(t, ts)
	*rows = nil
	fail = errors.New("audit down")
	if err := ts.Decline(KindSkill, "x", commitOf('b'), "web", at, DefaultUpdateWait, true); !errors.Is(err, fail) {
		t.Fatalf("Decline = %v, want the audit's error", err)
	}
	refusedSwitch(t, ts, file, rows, 'a', 'b')
}
