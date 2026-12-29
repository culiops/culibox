package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func change(id, instance string, at int64) SkillChange {
	return SkillChange{ID: id, InstanceID: instance, RunID: "r1", FindingID: "f-" + id, Group: "skill", Skill: "release-notes",
		Whose: "project", Place: "~/code/shop/.claude/skills/release-notes", PathSHA: strings.Repeat("c", 64),
		BeforeSHA: strings.Repeat("a", 64),
		AfterSHA:  strings.Repeat("b", 64), Actor: "web", Before: "old " + id + "\n", At: time.Unix(at, 0)}
}

func withApps(t *testing.T, ids ...string) (*Store, string) {
	t.Helper()
	s, path := openTemp(t)
	for i, id := range ids {
		if err := s.InsertInstance(inst(id, "proj", fmt.Sprintf("app%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	return s, path
}

func changeIDs(t *testing.T, s *Store, instance string) (ids []string) {
	t.Helper()
	list, err := s.SkillChanges(instance)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		ids = append(ids, c.ID)
	}
	return ids
}

func TestSkillChangeKept(t *testing.T) {
	s, path := withApps(t, "i1", "i2")
	first := change("c1", "i1", 100)
	// The old file, byte for byte, whatever it holds.
	first.Before = "---\nname: a\n---\ntail\x00\xff\r\n" + strings.Repeat("x", 256<<10)
	// The second is written in the same second: the order of writing is the order.
	second := change("c2", "i1", 100)
	for _, c := range []SkillChange{first, second, change("c3", "i2", 100)} {
		if err := s.AddSkillChange(c); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.SkillChanges("i1")
	if err != nil || len(list) != 2 || list[0].ID != "c2" || list[1].ID != "c1" || list[0].Before != "" || list[1].Before != "" {
		t.Fatalf("SkillChanges = %d rows, %v; want c2, c1 with no old file", len(list), err)
	}
	got, err := s.SkillChange("i1", "c1")
	if err != nil {
		t.Fatal(err)
	}
	if !got.At.Equal(first.At) || !got.UndoneAt.IsZero() {
		t.Errorf("times %v %v", got.At, got.UndoneAt)
	}
	got.At = first.At
	if !reflect.DeepEqual(got, first) {
		t.Errorf("read back another row than the one stored: id %q skill %q, %d bytes of %d", got.ID, got.Skill, len(got.Before), len(first.Before))
	}
	for _, ask := range [][2]string{{"i2", "c1"}, {"i1", "c3"}, {"i1", "nope"}} {
		if _, err := s.SkillChange(ask[0], ask[1]); !errors.Is(err, ErrNotFound) {
			t.Errorf("SkillChange(%v) = %v, want ErrNotFound", ask, err)
		}
	}
	for _, p := range []string{path, path + "-wal"} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v, want 0600", p, fi, err)
		}
	}
}

// One change of an app is marked as being undone at a time, and a new write takes the mark away.
func TestSkillChangeUndoing(t *testing.T) {
	s, _ := withApps(t, "i1", "i2")
	for _, c := range []SkillChange{change("c1", "i1", 100), change("c2", "i1", 100), change("c3", "i2", 100)} {
		if err := s.AddSkillChange(c); err != nil {
			t.Fatal(err)
		}
	}
	marked := func() (ids []string) {
		for _, instance := range []string{"i1", "i2"} {
			list, err := s.SkillChanges(instance)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range list {
				if c.Undoing {
					ids = append(ids, c.ID)
				}
			}
		}
		return ids
	}
	set := func(instance, id, want string) {
		t.Helper()
		if err := s.SetUndoing(instance, id); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(marked(), " "); got != want {
			t.Fatalf("after SetUndoing(%s, %q): marked %q, want %q", instance, id, got, want)
		}
	}
	set("i2", "c3", "c3")
	set("i1", "c1", "c1 c3")
	set("i1", "c2", "c2 c3")
	set("i1", "", "c3")
	set("i1", "c1", "c1 c3")
	if err := s.AddSkillChange(change("c4", "i1", 100)); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(marked(), " "); got != "c3" {
		t.Fatalf("after a new write: marked %q", got)
	}
}

// A change is written for an app that is there: a delete that came first must not leave a copy of a skill behind.
func TestSkillChangeNeedsItsApp(t *testing.T) {
	s, _ := withApps(t)
	if err := s.AddSkillChange(change("c1", "gone", 100)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("AddSkillChange = %v, want ErrNotFound", err)
	}
	if got := changeIDs(t, s, "gone"); got != nil {
		t.Fatalf("rows %v", got)
	}
}

func TestSkillChangeDropAndUndone(t *testing.T) {
	s, _ := withApps(t, "i1", "i2")
	for _, c := range []SkillChange{change("c1", "i1", 100), change("c2", "i1", 101)} {
		if err := s.AddSkillChange(c); err != nil {
			t.Fatal(err)
		}
	}
	// Another app's press finds neither.
	if err := s.DropSkillChange("i2", "c2"); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkUndone("i2", "c1", time.Unix(200, 0)); !errors.Is(err, ErrNotFound) {
		t.Errorf("MarkUndone of another app's change = %v", err)
	}
	if err := s.MarkUndone("i1", "c1", time.Unix(200, 0)); err != nil {
		t.Fatal(err)
	}
	got, err := s.SkillChange("i1", "c1")
	if err != nil || !got.UndoneAt.Equal(time.Unix(200, 0)) || got.Before != "" {
		t.Fatalf("undone: %+v, %v; want its time and no old file", got, err)
	}
	list, err := s.SkillChanges("i1")
	if err != nil || len(list) != 2 || !list[1].UndoneAt.Equal(time.Unix(200, 0)) {
		t.Fatalf("list %+v, %v", list, err)
	}
	if err := s.DropSkillChange("i1", "c2"); err != nil {
		t.Fatal(err)
	}
	if got := changeIDs(t, s, "i1"); !reflect.DeepEqual(got, []string{"c1"}) {
		t.Fatalf("after the drop: %v", got)
	}
}

func TestSkillChangeKeepsTheNewest(t *testing.T) {
	s, _ := withApps(t, "i1", "i2")
	if err := s.AddSkillChange(change("other", "i2", 1)); err != nil {
		t.Fatal(err)
	}
	add := func(prefix string, n int, undone bool) {
		t.Helper()
		for i := range n {
			c := change(fmt.Sprintf("%s%02d", prefix, i), "i1", 100)
			if err := s.AddSkillChange(c); err != nil {
				t.Fatal(err)
			}
			if undone {
				if err := s.MarkUndone("i1", c.ID, time.Unix(101, 0)); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	add("u", MaxKeptChanges+2, true)
	add("c", MaxKeptChanges+2, false)
	// A write is stored before it is made: storing it takes nothing away.
	if got := changeIDs(t, s, "i1"); len(got) != 2*MaxKeptChanges+4 {
		t.Fatalf("before the trim: %d rows", len(got))
	}
	if err := s.TrimSkillChanges("i1"); err != nil {
		t.Fatal(err)
	}
	got := changeIDs(t, s, "i1")
	if MaxKeptChanges != 50 || len(got) != 100 || got[0] != "c51" || got[49] != "c02" || got[50] != "u51" || got[99] != "u02" {
		t.Fatalf("%d rows: %v", len(got), got)
	}
	if c, err := s.SkillChange("i1", "c02"); err != nil || c.Before != "old c02\n" {
		t.Fatalf("the oldest kept: %q, %v", c.Before, err)
	}
	if got := changeIDs(t, s, "i2"); !reflect.DeepEqual(got, []string{"other"}) {
		t.Fatalf("another app's rows: %v", got)
	}
}

func TestDeleteInstanceDropsSkillChanges(t *testing.T) {
	s, _ := withApps(t, "i1", "i2")
	for _, c := range []SkillChange{change("c1", "i1", 100), change("c2", "i2", 100)} {
		if err := s.AddSkillChange(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteInstance("i1", ""); err != nil {
		t.Fatal(err)
	}
	if got := changeIDs(t, s, "i1"); got != nil {
		t.Fatalf("after the delete: %v", got)
	}
	if got := changeIDs(t, s, "i2"); !reflect.DeepEqual(got, []string{"c2"}) {
		t.Fatalf("another app's rows: %v", got)
	}
}

// A file of an earlier CuliBox has no table of changes: opening it makes one, at the same version.
func TestSkillChangeTableIsAddedToAnOldFile(t *testing.T) {
	s, path := withApps(t, "i1")
	if _, err := s.db.Exec(`DROP TABLE skill_changes`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.AddSkillChange(change("c1", "i1", 100)); err != nil {
		t.Fatal(err)
	}
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil || v != 1 {
		t.Fatalf("user_version %d, %v", v, err)
	}
}

// A skill's old text that is let go is overwritten in the file, not left in pages that are only marked free.
func TestSkillChangeTextLeavesTheFile(t *testing.T) {
	const marker = "MARKER-of-a-skill-nobody-wants-kept"
	long := strings.Repeat(marker+"\n", 3000) // over many pages
	for name, lets := range map[string]func(s *Store) error{
		"the app is deleted": func(s *Store) error { return s.DeleteInstance("i1", "") },
		"an Undo":            func(s *Store) error { return s.MarkUndone("i1", "c1", time.Unix(200, 0)) },
		"a trim": func(s *Store) error {
			for i := range MaxKeptChanges {
				if err := s.AddSkillChange(change(fmt.Sprintf("later%d", i), "i1", 100)); err != nil {
					return err
				}
			}
			return s.TrimSkillChanges("i1")
		},
		"a write that was not made": func(s *Store) error { return s.DropSkillChange("i1", "c1") },
	} {
		t.Run(name, func(t *testing.T) {
			s, path := withApps(t, "i1")
			c := change("c1", "i1", 100)
			c.Before = long
			if err := s.AddSkillChange(c); err != nil {
				t.Fatal(err)
			}
			if err := lets(s); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			for _, p := range []string{path, path + "-wal"} {
				b, err := os.ReadFile(p)
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				if n := strings.Count(string(b), marker); n > 0 {
					t.Errorf("%s still holds the text %d times", filepath.Base(p), n)
				}
			}
		})
	}
}

// An older CuliBox deletes an app and leaves its changes, which it does not know of: they go when the store is opened.
func TestSkillChangesOfAGoneAppAreDropped(t *testing.T) {
	s, path := withApps(t, "i1", "i2")
	for _, c := range []SkillChange{change("c1", "i1", 100), change("c2", "i2", 100)} {
		if err := s.AddSkillChange(c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`DELETE FROM instances WHERE id = 'i1'`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if gone, kept := changeIDs(t, s, "i1"), changeIDs(t, s, "i2"); len(gone) != 0 || len(kept) != 1 {
		t.Errorf("of the gone app %v, of the other %v", gone, kept)
	}
}
