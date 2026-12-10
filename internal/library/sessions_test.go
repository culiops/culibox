package library

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
)

const (
	testBox  = "ab-box-0123456789ab"
	testBox2 = "ab-box-ba9876543210"
	skillsAt = ".claude/skills"
)

// versionDir makes a skill's version folder (as the store keeps it: files 0600,
// scripts 0700) and returns it with its inventory.
func versionDir(t *testing.T, files map[string]string, exec ...string) (string, *Inventory) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "files")
	for p, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o600)
		for _, x := range exec {
			if x == p {
				mode = 0o700
			}
		}
		if err := os.WriteFile(full, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	inv, err := BuildInventory(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, &inv
}

func reviewSkill(t *testing.T) SkillCopy {
	t.Helper()
	dir, inv := versionDir(t, map[string]string{
		"SKILL.md":         "---\nname: tf-review\n---\nReview.\n",
		"scripts/check.sh": "#!/bin/sh\necho ok\n",
		"ref/notes/a.md":   "notes\n",
	}, "scripts/check.sh")
	return SkillCopy{Name: "tf-review", Dir: dir, Inventory: inv}
}

func otherSkill(t *testing.T) SkillCopy {
	t.Helper()
	dir, inv := versionDir(t, map[string]string{"SKILL.md": "---\nname: pre-flight\n---\nGo.\n"})
	return SkillCopy{Name: "pre-flight", Dir: dir, Inventory: inv}
}

func notAvailable(name string) bundle.Drop {
	return bundle.Drop{Kind: "skill", Name: name, Code: bundle.CodeImage, Reason: "not available in this box"}
}

func modeOf(t *testing.T, p string) fs.FileMode {
	t.Helper()
	st, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode()
}

// noTemp fails when a write left a temp folder in the box folder.
func noTemp(t *testing.T, s Sessions, boxName string) {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(s.Root, boxName))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") {
			t.Fatalf("a temp folder was left: %s", e.Name())
		}
	}
}

func TestSessionsBoxMount(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	mt, err := s.BoxMount(testBox)
	if err != nil {
		t.Fatal(err)
	}
	want := box.Mount{Host: filepath.Join(s.Root, testBox), Box: "/opt/agent-library", Optional: true}
	if !reflect.DeepEqual(mt, want) {
		t.Fatalf("mount = %+v", mt)
	}
	if m := modeOf(t, mt.Host); !m.IsDir() || m.Perm() != 0o700 {
		t.Fatalf("box folder mode %v", m)
	}
	if m := modeOf(t, s.Root); m.Perm() != 0o700 {
		t.Fatalf("root mode %v", m)
	}
	if _, err := s.BoxMount(testBox); err != nil {
		t.Fatalf("asking again: %v", err)
	}
	for _, bad := range []string{"", "ab-box-test", "../" + testBox, testBox + "/x", "ab-box-0123456789AB"} {
		if _, err := s.BoxMount(bad); err == nil {
			t.Fatalf("box name %q was taken", bad)
		}
	}
	// A link where the box folder belongs is refused, never followed.
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(s.Root, testBox2)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BoxMount(testBox2); err == nil {
		t.Fatal("a symlinked box folder was taken")
	}
	if _, err := (Sessions{Root: "relative"}).BoxMount(testBox); err == nil {
		t.Fatal("a relative root was taken")
	}
}

func TestSessionsWriteCopies(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	review, other := reviewSkill(t), otherSkill(t)
	doc := []byte(`{"mcpServers":{}}` + "\n")
	left, err := s.Write(testBox, "claude-3", skillsAt, []SkillCopy{review, other}, doc)
	if err != nil || len(left) != 0 {
		t.Fatalf("left %+v, err %v", left, err)
	}
	sess := filepath.Join(s.Root, testBox, "claude-3")
	for _, p := range []string{sess, filepath.Join(sess, ".claude"), filepath.Join(sess, ".claude", "skills"),
		filepath.Join(sess, ".claude", "skills", "tf-review", "ref", "notes")} {
		if m := modeOf(t, p); !m.IsDir() || m.Perm() != 0o700 {
			t.Fatalf("%s: mode %v", p, m)
		}
	}
	if b, err := os.ReadFile(filepath.Join(sess, "mcp.json")); err != nil || string(b) != string(doc) {
		t.Fatalf("mcp.json = %q, %v", b, err)
	}
	if m := modeOf(t, filepath.Join(sess, "mcp.json")); m.Perm() != 0o600 {
		t.Fatalf("mcp.json mode %v", m)
	}
	for _, sk := range []SkillCopy{review, other} {
		for _, f := range sk.Inventory.Files {
			got := filepath.Join(sess, ".claude", "skills", sk.Name, filepath.FromSlash(f.Path))
			b, err := os.ReadFile(got)
			if err != nil {
				t.Fatal(err)
			}
			src, _ := os.ReadFile(filepath.Join(sk.Dir, filepath.FromSlash(f.Path)))
			if string(b) != string(src) {
				t.Fatalf("%s differs from the version's", got)
			}
			want := fs.FileMode(0o600)
			if f.Exec {
				want = 0o700
			}
			if m := modeOf(t, got); !m.IsRegular() || m.Perm() != want {
				t.Fatalf("%s: mode %v, want %v", got, m, want)
			}
		}
	}
	noTemp(t, s, testBox)

	// A session without a config gets no mcp.json; one without skills no skills folder.
	if _, err := s.Write(testBox, "claude-4", skillsAt, []SkillCopy{other}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(s.Root, testBox, "claude-4", "mcp.json")); !os.IsNotExist(err) {
		t.Fatalf("mcp.json without a document: %v", err)
	}
	if _, err := s.Write(testBox, "claude-5", skillsAt, nil, doc); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(s.Root, testBox, "claude-5", ".claude")); !os.IsNotExist(err) {
		t.Fatalf("a skills folder without skills: %v", err)
	}
}

// A symlink planted in a version folder is refused: that skill is left out
// whole (nothing of it is copied), and the other skill still is.
func TestSessionsWriteRefusesASymlinkInTheVersion(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	review, other := reviewSkill(t), otherSkill(t)
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(review.Dir, "ref", "link.md")); err != nil {
		t.Fatal(err)
	}
	left, err := s.Write(testBox, "claude-3", skillsAt, []SkillCopy{review, other}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(left, []bundle.Drop{notAvailable("tf-review")}) {
		t.Fatalf("left = %+v", left)
	}
	skills := filepath.Join(s.Root, testBox, "claude-3", ".claude", "skills")
	if _, err := os.Lstat(filepath.Join(skills, "tf-review")); !os.IsNotExist(err) {
		t.Fatalf("a partial skill was left: %v", err)
	}
	if _, err := os.Stat(filepath.Join(skills, "pre-flight", "SKILL.md")); err != nil {
		t.Fatalf("the good skill was not copied: %v", err)
	}
	noTemp(t, s, testBox)
}

// Every file is checked against the version's inventory, so a version folder
// that changed after it was added (a file grown, edited, removed or added, the
// folder gone, a pipe or a link in it) leaves that skill out, never half of it.
func TestSessionsWriteVerifiesTheInventory(t *testing.T) {
	cases := []struct {
		name  string
		spoil func(t *testing.T, sk *SkillCopy)
	}{
		{"a file of another size", func(t *testing.T, sk *SkillCopy) {
			writeTo(t, filepath.Join(sk.Dir, "SKILL.md"), "---\nname: tf-review\n---\nReview and more.\n")
		}},
		{"a file of the same size, other bytes", func(t *testing.T, sk *SkillCopy) {
			writeTo(t, filepath.Join(sk.Dir, "SKILL.md"), "---\nname: tf-review\n---\nReviex.\n")
		}},
		{"a file missing", func(t *testing.T, sk *SkillCopy) {
			if err := os.Remove(filepath.Join(sk.Dir, "ref", "notes", "a.md")); err != nil {
				t.Fatal(err)
			}
		}},
		{"a file the inventory does not list", func(t *testing.T, sk *SkillCopy) {
			writeTo(t, filepath.Join(sk.Dir, "extra.sh"), "#!/bin/sh\n")
		}},
		{"a folder the inventory does not list", func(t *testing.T, sk *SkillCopy) {
			if err := os.Mkdir(filepath.Join(sk.Dir, "empty"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"the version folder removed", func(t *testing.T, sk *SkillCopy) {
			if err := os.RemoveAll(sk.Dir); err != nil {
				t.Fatal(err)
			}
		}},
		{"the version folder a symlink", func(t *testing.T, sk *SkillCopy) {
			moved := sk.Dir + ".real"
			if err := os.Rename(sk.Dir, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, sk.Dir); err != nil {
				t.Fatal(err)
			}
		}},
		{"the version folder a pipe", func(t *testing.T, sk *SkillCopy) {
			if err := os.RemoveAll(sk.Dir); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(sk.Dir, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"a pipe where a file is listed", func(t *testing.T, sk *SkillCopy) {
			p := filepath.Join(sk.Dir, "ref", "notes", "a.md")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(p, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"a pipe where a folder is listed", func(t *testing.T, sk *SkillCopy) {
			p := filepath.Join(sk.Dir, "ref", "notes")
			if err := os.RemoveAll(p); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(p, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"no inventory", func(t *testing.T, sk *SkillCopy) { sk.Inventory = nil }},
		{"an inventory path that leaves the skill", func(t *testing.T, sk *SkillCopy) {
			sk.Inventory.Files = append(sk.Inventory.Files, FileRec{Path: "../x", Size: 1, SHA256: "00"})
		}},
		{"a relative version folder", func(t *testing.T, sk *SkillCopy) { sk.Dir = "files" }},
		{"a bad skill name", func(t *testing.T, sk *SkillCopy) { sk.Name = "../tf-review" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
			review, other := reviewSkill(t), otherSkill(t)
			c.spoil(t, &review)
			done := make(chan struct{})
			var left []bundle.Drop
			var err error
			go func() {
				defer close(done)
				left, err = s.Write(testBox, "claude-3", skillsAt, []SkillCopy{review, other}, nil)
			}()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("Write hung")
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(left, []bundle.Drop{notAvailable(review.Name)}) {
				t.Fatalf("left = %+v", left)
			}
			skills := filepath.Join(s.Root, testBox, "claude-3", ".claude", "skills")
			ents, _ := os.ReadDir(skills)
			if len(ents) != 1 || ents[0].Name() != "pre-flight" {
				t.Fatalf("skills folder holds %v", ents)
			}
			noTemp(t, s, testBox)
		})
	}
}

func writeTo(t *testing.T, p, body string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A sum that matches decides, not the name: the check reads the bytes.
func TestSessionsWriteChecksTheSum(t *testing.T) {
	sk := otherSkill(t)
	sum := sha256.Sum256([]byte("---\nname: pre-flight\n---\nGo.\n"))
	if sk.Inventory.Files[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("inventory sum %s", sk.Inventory.Files[0].SHA256)
	}
	sk.Inventory.Files[0].SHA256 = strings.Repeat("0", 64)
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	left, err := s.Write(testBox, "claude-3", skillsAt, []SkillCopy{sk}, nil)
	if err != nil || !reflect.DeepEqual(left, []bundle.Drop{notAvailable("pre-flight")}) {
		t.Fatalf("left %+v, err %v", left, err)
	}
}

func TestSessionsWriteRefusesBadNames(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	sk := otherSkill(t)
	for _, c := range []struct{ box, id, skills string }{
		{"ab-box-test", "claude-3", skillsAt},
		{testBox, "", skillsAt},
		{testBox, ".tmp-claude-3", skillsAt},
		{testBox, "../claude-3", skillsAt},
		{testBox, "a/b", skillsAt},
		{testBox, "claude-3", "../skills"},
		{testBox, "claude-3", "/skills"},
		{testBox, "claude-3", "mcp.json"},
		{testBox, "claude-3", ""},
	} {
		if _, err := s.Write(c.box, c.id, c.skills, []SkillCopy{sk}, []byte("{}")); err == nil {
			t.Fatalf("%+v was taken", c)
		}
	}
	if _, err := os.Lstat(filepath.Join(s.Root, testBox, "claude-3")); !os.IsNotExist(err) {
		t.Fatalf("a refused write left a folder: %v", err)
	}
}

// Session ids are never issued twice, so a folder already there is not this
// session's: the write fails whole and leaves nothing behind.
func TestSessionsWriteNeverReplacesAFolder(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	if _, err := s.Write(testBox, "claude-3", skillsAt, nil, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(testBox, "claude-3", skillsAt, nil, []byte("two")); err == nil {
		t.Fatal("a second write replaced the folder")
	}
	if b, _ := os.ReadFile(filepath.Join(s.Root, testBox, "claude-3", "mcp.json")); string(b) != "one" {
		t.Fatalf("mcp.json = %q", b)
	}
	noTemp(t, s, testBox)
}

func TestSessionsEnd(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	if _, err := s.Write(testBox, "claude-3", skillsAt, []SkillCopy{otherSkill(t)}, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(testBox, "claude-4", skillsAt, nil, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	s.End(testBox, "claude-3")
	if _, err := os.Lstat(filepath.Join(s.Root, testBox, "claude-3")); !os.IsNotExist(err) {
		t.Fatalf("the ended session's folder is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Root, testBox, "claude-4", "mcp.json")); err != nil {
		t.Fatalf("another session's folder went: %v", err)
	}
	s.End(testBox, "claude-3") // twice is fine
	s.End(testBox, "../"+testBox)
	s.End("../x", "claude-4")
	if _, err := os.Stat(filepath.Join(s.Root, testBox, "claude-4")); err != nil {
		t.Fatalf("a bad name removed something: %v", err)
	}
	// A box folder that is a link is never followed.
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, "claude-9"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.Root, testBox2)); err != nil {
		t.Fatal(err)
	}
	s.End(testBox2, "claude-9")
	if _, err := os.Stat(filepath.Join(outside, "claude-9")); err != nil {
		t.Fatalf("End followed a link: %v", err)
	}
	(Sessions{Root: filepath.Join(t.TempDir(), "none")}).End(testBox, "claude-3") // no root: nothing to do
}

func TestSessionsSweep(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	for _, w := range []struct{ box, id string }{{testBox, "claude-1"}, {testBox, "claude-2"}, {testBox2, "claude-7"}} {
		if _, err := s.Write(w.box, w.id, skillsAt, []SkillCopy{otherSkill(t)}, []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	// A temp folder a crash left, an empty box folder, a stray file in a box
	// folder, a link at a box name and a name that is not a box's.
	if err := os.Mkdir(filepath.Join(s.Root, testBox, ".tmp-claude-5-00ff"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BoxMount("ab-box-aaaaaaaaaaaa"); err != nil {
		t.Fatal(err)
	}
	writeTo(t, filepath.Join(s.Root, testBox, "stray"), "x")
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, "claude-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.Root, "ab-box-bbbbbbbbbbbb")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(s.Root, "not-a-box"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := s.Sweep(map[string]map[string]bool{testBox: {"claude-2": true}}); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(filepath.Join(s.Root, testBox))
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 || ents[0].Name() != "claude-2" {
		t.Fatalf("box folder holds %v", ents)
	}
	for _, gone := range []string{testBox2, "ab-box-aaaaaaaaaaaa"} {
		if _, err := os.Lstat(filepath.Join(s.Root, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s is still there: %v", gone, err)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "claude-1")); err != nil {
		t.Fatalf("Sweep followed a link: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Root, "not-a-box")); err != nil {
		t.Fatalf("Sweep removed a folder that is not a box's: %v", err)
	}
	if err := (Sessions{Root: filepath.Join(t.TempDir(), "none")}).Sweep(nil); err != nil {
		t.Fatalf("no root: %v", err)
	}
}

// The copy is checked against the entry's own inventory, so Resolve hands it on.
func TestResolveGivesTheInventoryToCopy(t *testing.T) {
	e := skillEntry("tf-review", 'a')
	vd := func(Kind, string, string) (string, error) { return "/data/library/x/files", nil }
	got := Resolve([]Entry{e}, []config.LibraryPick{{Kind: "skill", Name: "tf-review"}}, nil, vd, bundle.EntryLauncher)
	if len(got.Skills) != 1 || got.Skills[0].Inventory == nil || !reflect.DeepEqual(*got.Skills[0].Inventory, *e.Version.Inventory) {
		t.Fatalf("skills = %+v", got.Skills)
	}
}

// A running box keeps its folder: Sweep removes a box folder only when no
// session of that box is live, with a Library folder or not. The container's
// bind mount names that folder; one made again later would not show in it.
func TestSessionsSweepKeepsARunningBoxsFolder(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	if _, err := s.Write(testBox, "claude-1", skillsAt, nil, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BoxMount(testBox2); err != nil {
		t.Fatal(err)
	}
	live := map[string]map[string]bool{testBox: {"bash-4": true}, testBox2: {"claude-9": true}}
	if err := s.Sweep(live); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{testBox, testBox2} {
		if st, err := os.Lstat(filepath.Join(s.Root, b)); err != nil || !st.IsDir() {
			t.Fatalf("the folder of running box %s went: %v", b, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(s.Root, testBox, "claude-1")); !os.IsNotExist(err) {
		t.Fatalf("an ended session's folder stayed: %v", err)
	}
	// A box listed with no live session is not running.
	if err := s.Sweep(map[string]map[string]bool{testBox: {"bash-4": false}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(s.Root, testBox)); !os.IsNotExist(err) {
		t.Fatalf("a box with no live session kept its folder: %v", err)
	}
}
