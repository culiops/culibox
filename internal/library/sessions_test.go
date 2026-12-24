package library

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
)

const (
	testBox   = "ab-box-0123456789ab"
	testBox2  = "ab-box-ba9876543210"
	skillsAt  = ".claude/skills"
	pluginsAt = "plugins"
)

// plainAt is a folder whose skills are not a plugin.
var plainAt = Folder{Skills: skillsAt, Plugins: pluginsAt}

// skillsPluginMan is the skills plugin's manifest in these tests.
const skillsPluginMan = `{"name": "culibox-library", "version": "1.0.0"}` + "\n"

// pluginAt is a folder whose skills are the plugin culibox-library, as the
// claude layout lays it out.
func pluginAt() Folder {
	return Folder{Skills: "plugins/culibox-library/skills", Plugins: pluginsAt, SkillsPlugin: "culibox-library",
		SkillsFiles: map[string][]byte{".claude-plugin/plugin.json": []byte(skillsPluginMan)}}
}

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
	return bundle.Drop{Kind: "skill", Name: name, Entry: name, Code: bundle.CodeImage, Reason: "not available in this box"}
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

// #438: on macOS a box runs in the VM, which sees only the folders it shares. A
// VM set up before the Library folder was shared still has the old list, and
// docker in it would refuse the bind of a source it lacks, which would refuse
// every boxed spawn. With Shared set and answering no, the box gets no Library
// mount (the session layer then leaves the Library out and says so), and no
// folder is made on the host either.
func TestSessionsBoxMountNeedsTheFolderSharedWithTheVM(t *testing.T) {
	root := filepath.Join(t.TempDir(), "library-sessions")
	var asked []string
	shared := false
	s := Sessions{Root: root, Shared: func(host string) error {
		asked = append(asked, host)
		if shared {
			return nil
		}
		return ErrNotShared
	}}
	_, err := s.BoxMount(testBox)
	if !errors.Is(err, ErrNotShared) {
		t.Fatalf("not shared: err = %v, want ErrNotShared", err)
	}
	if !strings.Contains(err.Error(), "press Apply in Settings") {
		t.Errorf("the refusal does not say how to fix it: %v", err)
	}
	if !reflect.DeepEqual(asked, []string{root}) {
		t.Errorf("Shared was asked about %v, want the sessions folder %s", asked, root)
	}
	if _, err := os.Lstat(root); err == nil {
		t.Error("a folder was made although the VM does not share it")
	}
	shared = true
	mt, err := s.BoxMount(testBox)
	if err != nil {
		t.Fatalf("shared: %v", err)
	}
	if want := (box.Mount{Host: filepath.Join(root, testBox), Box: "/opt/agent-library", Optional: true}); !reflect.DeepEqual(mt, want) {
		t.Fatalf("mount = %+v", mt)
	}
}

func TestSessionsWriteCopies(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	review, other := reviewSkill(t), otherSkill(t)
	doc := []byte(`{"mcpServers":{}}` + "\n")
	left, err := s.Write(testBox, "claude-3", plainAt, []SkillCopy{review, other}, nil, doc)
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
	if _, err := s.Write(testBox, "claude-4", plainAt, []SkillCopy{other}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(s.Root, testBox, "claude-4", "mcp.json")); !os.IsNotExist(err) {
		t.Fatalf("mcp.json without a document: %v", err)
	}
	if _, err := s.Write(testBox, "claude-5", plainAt, nil, nil, doc); err != nil {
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
	left, err := s.Write(testBox, "claude-3", plainAt, []SkillCopy{review, other}, nil, nil)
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
				left, err = s.Write(testBox, "claude-3", plainAt, []SkillCopy{review, other}, nil, nil)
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
	left, err := s.Write(testBox, "claude-3", plainAt, []SkillCopy{sk}, nil, nil)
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
		if _, err := s.Write(c.box, c.id, Folder{Skills: c.skills, Plugins: pluginsAt}, []SkillCopy{sk}, nil, []byte("{}")); err == nil {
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
	if _, err := s.Write(testBox, "claude-3", plainAt, nil, nil, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(testBox, "claude-3", plainAt, nil, nil, []byte("two")); err == nil {
		t.Fatal("a second write replaced the folder")
	}
	if b, _ := os.ReadFile(filepath.Join(s.Root, testBox, "claude-3", "mcp.json")); string(b) != "one" {
		t.Fatalf("mcp.json = %q", b)
	}
	noTemp(t, s, testBox)
}

func TestSessionsEnd(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	if _, err := s.Write(testBox, "claude-3", plainAt, []SkillCopy{otherSkill(t)}, nil, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(testBox, "claude-4", plainAt, nil, nil, []byte("{}")); err != nil {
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
		if _, err := s.Write(w.box, w.id, plainAt, []SkillCopy{otherSkill(t)}, nil, []byte("{}")); err != nil {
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
	got := Resolve([]Entry{e}, []config.LibraryPick{{Kind: "skill", Name: "tf-review"}}, nil, vd, bundle.EntryLauncher, ResolveEnv{})
	if len(got.Skills) != 1 || got.Skills[0].Inventory == nil || !reflect.DeepEqual(*got.Skills[0].Inventory, *e.Version.Inventory) {
		t.Fatalf("skills = %+v", got.Skills)
	}
}

// A running box keeps its folder: Sweep removes a box folder only when no
// session of that box is live, with a Library folder or not. The container's
// bind mount names that folder; one made again later would not show in it.
func TestSessionsSweepKeepsARunningBoxsFolder(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	if _, err := s.Write(testBox, "claude-1", plainAt, nil, nil, []byte("{}")); err != nil {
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

// readPipe reads the box's pipe script and its mode.
func readPipe(t *testing.T, s Sessions, boxName string) (string, fs.FileMode) {
	t.Helper()
	p := filepath.Join(s.Root, boxName, PipeScriptName)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), modeOf(t, p)
}

// With a pipe script, every session folder write keeps the box's copy of it
// current (0644, replaced whole): a new build's script reaches the box at its
// next session. A link at its path is refused and not followed.
func TestSessionsWriteKeepsPipeScript(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions"), PipeScript: []byte("// one\n")}
	if _, err := s.Write(testBox, "claude-1", plainAt, nil, nil, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if body, m := readPipe(t, s, testBox); body != "// one\n" || !m.IsRegular() || m.Perm() != 0o644 {
		t.Fatalf("script %q mode %v", body, m)
	}
	s.PipeScript = []byte("// two, longer\n")
	if _, err := s.Write(testBox, "claude-2", plainAt, nil, nil, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if body, m := readPipe(t, s, testBox); body != "// two, longer\n" || m.Perm() != 0o644 {
		t.Fatalf("rewritten script %q mode %v", body, m)
	}
	noTemp(t, s, testBox)
	// Without a script nothing is written: a box folder holds session folders only.
	plain := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	if _, err := plain.Write(testBox, "claude-1", plainAt, nil, nil, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(plain.Root, testBox, PipeScriptName)); !os.IsNotExist(err) {
		t.Fatalf("a script was written without one: %v", err)
	}
	// A session id that is the script's name is refused, with a script at hand
	// or not: a folder there would block the script.
	for _, w := range []Sessions{s, plain} {
		if _, err := w.Write(testBox, PipeScriptName, plainAt, nil, nil, []byte("{}")); err == nil {
			t.Fatal("a session folder took the script's name")
		}
	}
	// Ending a "session" of the script's name leaves the script alone.
	s.End(testBox, PipeScriptName)
	if body, _ := readPipe(t, s, testBox); body != "// two, longer\n" {
		t.Fatalf("End removed the script: %q", body)
	}

	// A link planted at the script's path: refused, the session folder is not
	// written, and the link's target is untouched.
	target := filepath.Join(t.TempDir(), "target.js")
	writeTo(t, target, "keep")
	if err := os.Remove(filepath.Join(s.Root, testBox, PipeScriptName)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(s.Root, testBox, PipeScriptName)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(testBox, "claude-3", plainAt, nil, nil, []byte("{}")); err == nil {
		t.Fatal("a symlinked script path was taken")
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "keep" {
		t.Fatalf("the link's target changed: %q %v", b, err)
	}
	if m := modeOf(t, filepath.Join(s.Root, testBox, PipeScriptName)); m&fs.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v", m)
	}
	if _, err := os.Lstat(filepath.Join(s.Root, testBox, "claude-3")); !os.IsNotExist(err) {
		t.Fatalf("the session folder was written: %v", err)
	}
	noTemp(t, s, testBox)
	// A folder at the script's path is refused the same way.
	if err := os.Remove(filepath.Join(s.Root, testBox, PipeScriptName)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(s.Root, testBox, PipeScriptName), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(testBox, "claude-4", plainAt, nil, nil, []byte("{}")); err == nil {
		t.Fatal("a folder at the script path was taken")
	}
}

// A box with a live session keeps its pipe script across the start's sweep: a
// restored session's agent that starts the pipe again finds it. With a script
// at hand the sweep writes it again, so a new build's reaches the box; a link
// at its name is removed like any stray entry.
func TestSweepKeepsPipeScriptForLiveBox(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions"), PipeScript: []byte("// old\n")}
	if _, err := s.Write(testBox, "claude-1", plainAt, nil, nil, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	live := map[string]map[string]bool{testBox: {"claude-1": true}}
	// A build with no script at hand keeps the file as it is.
	if err := (Sessions{Root: s.Root}).Sweep(live); err != nil {
		t.Fatal(err)
	}
	if body, m := readPipe(t, s, testBox); body != "// old\n" || m.Perm() != 0o644 {
		t.Fatalf("script %q mode %v", body, m)
	}
	// A build with one writes its own.
	s.PipeScript = []byte("// new\n")
	if err := s.Sweep(live); err != nil {
		t.Fatal(err)
	}
	if body, m := readPipe(t, s, testBox); body != "// new\n" || m.Perm() != 0o644 {
		t.Fatalf("script %q mode %v", body, m)
	}
	noTemp(t, s, testBox)
	// A live box whose session has no Library folder keeps it too.
	if err := s.Sweep(map[string]map[string]bool{testBox: {"bash-2": true}}); err != nil {
		t.Fatal(err)
	}
	if body, _ := readPipe(t, s, testBox); body != "// new\n" {
		t.Fatalf("script %q", body)
	}
	if _, err := os.Lstat(filepath.Join(s.Root, testBox, "claude-1")); !os.IsNotExist(err) {
		t.Fatalf("an ended session's folder stayed: %v", err)
	}
	// A link at the script's name is not a script: it goes, its target stays.
	target := filepath.Join(t.TempDir(), "target.js")
	writeTo(t, target, "keep")
	p := filepath.Join(s.Root, testBox, PipeScriptName)
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	if err := s.Sweep(live); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatalf("the link at the script's name stayed: %v", err)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "keep" {
		t.Fatalf("the link's target changed: %q %v", b, err)
	}
	// Only that exact name is kept: a stray file beside it goes.
	writeTo(t, filepath.Join(s.Root, testBox, "culibox-mcp.js.bak"), "x")
	if err := s.Sweep(live); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(s.Root, testBox, "culibox-mcp.js.bak")); !os.IsNotExist(err) {
		t.Fatalf("a stray file stayed: %v", err)
	}
}

// A box with no live session loses its pipe script with its folder.
func TestSweepRemovesPipeScriptWithBox(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions"), PipeScript: []byte("// pipe\n")}
	if _, err := s.Write(testBox, "claude-1", plainAt, nil, nil, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	for _, live := range []map[string]map[string]bool{nil, {testBox: {"claude-1": false}}} {
		if err := s.Sweep(live); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(s.Root, testBox)); !os.IsNotExist(err) {
			t.Fatalf("the box folder stayed: %v", err)
		}
		if _, err := s.Write(testBox, "claude-1", plainAt, nil, nil, []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
}

// SpawnHooks.Resolve forwards the hooks' Tokens and StoreLocked, and the
// spawn's broker flag, to the resolver: each one alone changes the outcome for
// a bearer entry of the real store.
func TestSpawnHooksForwardsTokensStoreLockedAndBroker(t *testing.T) {
	st, err := Open(t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Add(kbBearerEntry(), "", "web"); err != nil {
		t.Fatal(err)
	}
	picks := []config.LibraryPick{mcpPick("docs-kb", "")}
	tk := kbBearerTok("kb-tok", config.TokenEgress{Host: "kb.example.com"})
	hooks := func(locked bool, tokens ...config.StaticToken) SpawnHooks {
		return SpawnHooks{Store: st,
			Tokens:      func() []config.StaticToken { return tokens },
			StoreLocked: func() bool { return locked }}
	}
	code := func(s SessionSet) string {
		if len(s.Drops) != 1 {
			return "none"
		}
		return s.Drops[0].Code
	}

	got := hooks(false, tk).Resolve(picks, config.Bindings{}, "agentbox-env", true, "", nil)
	if len(got.MCP) != 1 || len(got.Grants) != 1 || len(got.Drops) != 0 {
		t.Fatalf("loaded: %+v", got)
	}
	if got := hooks(true, tk).Resolve(picks, config.Bindings{}, "agentbox-env", true, "", nil); code(got) != bundle.CodeStoreLocked || len(got.Grants) != 0 {
		t.Fatalf("store locked: %+v", got)
	}
	if got := hooks(false).Resolve(picks, config.Bindings{}, "agentbox-env", true, "", nil); code(got) != bundle.CodeCredential || len(got.Grants) != 0 {
		t.Fatalf("no token: %+v", got)
	}
	if got := hooks(false, tk).Resolve(picks, config.Bindings{}, "agentbox-env", false, "", nil); code(got) == "none" || len(got.Grants) != 0 {
		t.Fatalf("no broker: %+v", got)
	}
	// Unset hooks read as no tokens: the entry is left out, not loaded.
	if got := (SpawnHooks{Store: st}).Resolve(picks, config.Bindings{}, "agentbox-env", true, "", nil); len(got.Grants) != 0 || code(got) != bundle.CodeCredential {
		t.Fatalf("unset hooks: %+v", got)
	}
}

// BearerGrant is the one snapshot of a bearer entry, and refuses what is not one.
func TestBearerGrant(t *testing.T) {
	e := kbBearerEntry()
	g, ok := BearerGrant(e)
	want := config.LibraryGrant{Name: "docs-kb", URL: "https://kb.example.com/mcp", Host: "kb.example.com", Token: "kb-tok", Added: e.Added.At}
	if !ok || g != want {
		t.Fatalf("BearerGrant = %+v, %v", g, ok)
	}
	for name, mut := range map[string]func(*Entry){
		"skill":    func(e *Entry) { e.Kind = KindSkill },
		"no auth":  func(e *Entry) { e.Needs.Auth = "" },
		"git":      func(e *Entry) { e.Source.Type = "git" },
		"2 hosts":  func(e *Entry) { e.Needs.Hosts = []string{"a.example.com", "b.example.com"} },
		"no host":  func(e *Entry) { e.Needs.Hosts = nil },
		"no token": func(e *Entry) { e.Needs.Token = "" },
	} {
		c := kbBearerEntry()
		mut(&c)
		if _, ok := BearerGrant(c); ok {
			t.Errorf("%s: a grant for an entry that is not a bearer entry", name)
		}
	}
	e.Added = nil
	if g, ok := BearerGrant(e); !ok || !g.Added.IsZero() {
		t.Fatalf("no add time: %+v, %v", g, ok)
	}
}

// acmePlugin is a plugin copy with a script, a nested folder and two composed
// servers named in Servers.
func acmePlugin(t *testing.T) PluginCopy {
	t.Helper()
	return namedPlugin(t, "acme")
}

// namedPlugin is acmePlugin under another name, its plugin.json saying so:
// the agent names a plugin by that file (#453 review I1).
func namedPlugin(t *testing.T, name string) PluginCopy {
	t.Helper()
	dir, inv := versionDir(t, map[string]string{
		".claude-plugin/plugin.json": "{\"name\":\"" + name + "\"}\n",
		"skills/x/SKILL.md":          "---\nname: x\n---\nGo.\n",
		"bin/run":                    "#!/bin/sh\necho ok\n",
	}, "bin/run")
	return PluginCopy{Name: name, Dir: dir, Inventory: inv, Servers: []string{PluginServerName(name, "db"), PluginServerName(name, "web")}}
}

func notAvailablePlugin(name string) bundle.Drop {
	return bundle.Drop{Kind: "plugin", Name: name, Entry: name, Code: bundle.CodeImage, Reason: "not available in this box"}
}

// pluginDoc is a session MCP config with a plugin's two servers and another.
func pluginDoc() []byte {
	return []byte(`{"mcpServers":{"mine":{"command":"npx"},"plugin_acme_db":{"command":"/p/acme/bin/db"},"plugin_acme_web":{"type":"http","url":"https://mcp.example.com/mcp"}}}` + "\n")
}

func mcpServerNames(t *testing.T, doc []byte) []string {
	t.Helper()
	var d struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		t.Fatal(err)
	}
	var out []string
	for n := range d.MCPServers {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

func TestSessionsWritePlugin(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	pc := acmePlugin(t)
	doc := pluginDoc()
	left, err := s.Write(testBox, "claude-3", plainAt, nil, []PluginCopy{pc}, doc)
	if err != nil || len(left) != 0 {
		t.Fatalf("left %+v, err %v", left, err)
	}
	sess := filepath.Join(s.Root, testBox, "claude-3")
	for _, p := range []string{filepath.Join(sess, "plugins"), filepath.Join(sess, "plugins", "acme"),
		filepath.Join(sess, "plugins", "acme", ".claude-plugin"), filepath.Join(sess, "plugins", "acme", "skills", "x")} {
		if m := modeOf(t, p); !m.IsDir() || m.Perm() != 0o700 {
			t.Fatalf("%s: mode %v", p, m)
		}
	}
	for _, f := range pc.Inventory.Files {
		got := filepath.Join(sess, "plugins", "acme", filepath.FromSlash(f.Path))
		b, err := os.ReadFile(got)
		if err != nil {
			t.Fatal(err)
		}
		src, _ := os.ReadFile(filepath.Join(pc.Dir, filepath.FromSlash(f.Path)))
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
	if m := modeOf(t, filepath.Join(sess, "plugins", "acme", "bin", "run")); m.Perm() != 0o700 {
		t.Fatalf("the script lost its exec bit: %v", m)
	}
	if b, err := os.ReadFile(filepath.Join(sess, "mcp.json")); err != nil || string(b) != string(doc) {
		t.Fatalf("mcp.json = %q, %v", b, err)
	}
	if _, err := os.Lstat(filepath.Join(sess, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("a skills folder without skills: %v", err)
	}
	noTemp(t, s, testBox)
}

// A plugin whose copy does not match its inventory is left out whole, with its
// servers: nothing of it stays in the folder and its composed servers are not in
// the session's MCP config. The other plugin and the other servers stay.
func TestSessionsWritePluginMismatchLeftOut(t *testing.T) {
	cases := []struct {
		name  string
		spoil func(t *testing.T, pc *PluginCopy)
	}{
		{"a changed file", func(t *testing.T, pc *PluginCopy) {
			writeTo(t, filepath.Join(pc.Dir, "skills", "x", "SKILL.md"), "---\nname: x\n---\nGone.\n")
		}},
		{"an added file", func(t *testing.T, pc *PluginCopy) {
			writeTo(t, filepath.Join(pc.Dir, "hooks.sh"), "#!/bin/sh\n")
		}},
		{"a missing file", func(t *testing.T, pc *PluginCopy) {
			if err := os.Remove(filepath.Join(pc.Dir, "bin", "run")); err != nil {
				t.Fatal(err)
			}
		}},
		{"a symlink planted in the version folder", func(t *testing.T, pc *PluginCopy) {
			secret := filepath.Join(t.TempDir(), "secret")
			writeTo(t, secret, "s3cret")
			if err := os.Symlink(secret, filepath.Join(pc.Dir, "skills", "link.md")); err != nil {
				t.Fatal(err)
			}
		}},
		{"a file swapped for a link", func(t *testing.T, pc *PluginCopy) {
			secret := filepath.Join(t.TempDir(), "secret")
			writeTo(t, secret, "s3cret")
			p := filepath.Join(pc.Dir, "skills", "x", "SKILL.md")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(secret, p); err != nil {
				t.Fatal(err)
			}
		}},
		{"no inventory", func(t *testing.T, pc *PluginCopy) { pc.Inventory = nil }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
			bad := acmePlugin(t)
			c.spoil(t, &bad)
			good := namedPlugin(t, "good")
			good.Servers = []string{PluginServerName("good", "db")}
			doc := []byte(`{"mcpServers":{"mine":{"command":"npx"},"plugin_acme_db":{"command":"a"},"plugin_acme_web":{"url":"https://mcp.example.com/mcp"},"plugin_good_db":{"command":"g"}}}` + "\n")
			left, err := s.Write(testBox, "claude-3", plainAt, nil, []PluginCopy{bad, good}, doc)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(left, []bundle.Drop{notAvailablePlugin("acme")}) {
				t.Fatalf("left = %+v", left)
			}
			sess := filepath.Join(s.Root, testBox, "claude-3")
			ents, _ := os.ReadDir(filepath.Join(sess, "plugins"))
			if len(ents) != 1 || ents[0].Name() != "good" {
				t.Fatalf("plugins folder holds %v", ents)
			}
			b, err := os.ReadFile(filepath.Join(sess, "mcp.json"))
			if err != nil {
				t.Fatal(err)
			}
			if got := mcpServerNames(t, b); !reflect.DeepEqual(got, []string{"mine", "plugin_good_db"}) {
				t.Fatalf("servers of the written config = %v: the left-out plugin's must be gone", got)
			}
			noTemp(t, s, testBox)
		})
	}
}

// A plugin left out with no config to write leaves no config either.
func TestSessionsWritePluginLeftOutWithoutADoc(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	bad := acmePlugin(t)
	writeTo(t, filepath.Join(bad.Dir, "extra"), "x")
	left, err := s.Write(testBox, "claude-3", plainAt, nil, []PluginCopy{bad}, nil)
	if err != nil || !reflect.DeepEqual(left, []bundle.Drop{notAvailablePlugin("acme")}) {
		t.Fatalf("left %+v, err %v", left, err)
	}
	if _, err := os.Lstat(filepath.Join(s.Root, testBox, "claude-3", "mcp.json")); !os.IsNotExist(err) {
		t.Fatalf("mcp.json without a document: %v", err)
	}
}

func TestSessionsWritePluginAndSkills(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	pc, sk := acmePlugin(t), reviewSkill(t)
	left, err := s.Write(testBox, "claude-3", plainAt, []SkillCopy{sk}, []PluginCopy{pc}, []byte("{}"))
	if err != nil || len(left) != 0 {
		t.Fatalf("left %+v, err %v", left, err)
	}
	sess := filepath.Join(s.Root, testBox, "claude-3")
	for _, p := range []string{"mcp.json", ".claude/skills/tf-review/SKILL.md", "plugins/acme/bin/run"} {
		if _, err := os.Stat(filepath.Join(sess, p)); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
	// A skill and a plugin of one name do not collide: they have their own folders.
	pc = namedPlugin(t, "tf-review")
	if left, err := s.Write(testBox, "claude-4", plainAt, []SkillCopy{sk}, []PluginCopy{pc}, nil); err != nil || len(left) != 0 {
		t.Fatalf("same name: left %+v, err %v", left, err)
	}
	// The two folders may not be the same or nest.
	for _, c := range [][2]string{{"plugins", "plugins"}, {".claude", ".claude/skills"}, {"plugins/x", "plugins"}, {"mcp.json", "mcp.json"}} {
		if _, err := s.Write(testBox, "claude-5", Folder{Skills: c[0], Plugins: c[1]}, []SkillCopy{sk}, []PluginCopy{pc}, nil); err == nil {
			t.Errorf("folders %v were taken", c)
		}
	}
	// A bad plugins folder is refused only when there is a plugin to copy.
	if _, err := s.Write(testBox, "claude-6", Folder{Skills: skillsAt}, []SkillCopy{sk}, nil, nil); err != nil {
		t.Errorf("no plugin, no plugins folder: %v", err)
	}
	if _, err := s.Write(testBox, "claude-7", Folder{Skills: skillsAt, Plugins: "../plugins"}, nil, []PluginCopy{pc}, nil); err == nil {
		t.Error("a plugins folder out of the session was taken")
	}
	if _, err := os.Lstat(filepath.Join(s.Root, testBox, "claude-5")); !os.IsNotExist(err) {
		t.Errorf("a refused write left a folder: %v", err)
	}
}

// #453: the skills are one plugin of the plugins folder, beside the Library's
// plugins: its manifest and the pinned copies under it, every folder 0700 and
// every file 0600 (0700 for a script), as read-only in the box as the rest.
func TestSessionsWriteSkillsPlugin(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	review, other, pc := reviewSkill(t), otherSkill(t), acmePlugin(t)
	left, err := s.Write(testBox, "claude-3", pluginAt(), []SkillCopy{review, other}, []PluginCopy{pc}, pluginDoc())
	if err != nil || len(left) != 0 {
		t.Fatalf("left %+v, err %v", left, err)
	}
	sess := filepath.Join(s.Root, testBox, "claude-3")
	lib := filepath.Join(sess, "plugins", "culibox-library")
	for _, p := range []string{filepath.Join(sess, "plugins"), lib, filepath.Join(lib, ".claude-plugin"), filepath.Join(lib, "skills"),
		filepath.Join(lib, "skills", "tf-review", "ref", "notes")} {
		if m := modeOf(t, p); !m.IsDir() || m.Perm() != 0o700 {
			t.Fatalf("%s: mode %v", p, m)
		}
	}
	man := filepath.Join(lib, ".claude-plugin", "plugin.json")
	if b, err := os.ReadFile(man); err != nil || string(b) != skillsPluginMan {
		t.Fatalf("manifest = %q, %v", b, err)
	}
	if m := modeOf(t, man); !m.IsRegular() || m.Perm() != 0o600 {
		t.Fatalf("manifest mode %v", m)
	}
	// The plugin holds its manifest and its skills, nothing else.
	if ents, _ := os.ReadDir(lib); len(ents) != 2 {
		t.Fatalf("the skills plugin holds %v", ents)
	}
	for _, sk := range []SkillCopy{review, other} {
		for _, f := range sk.Inventory.Files {
			got := filepath.Join(lib, "skills", sk.Name, filepath.FromSlash(f.Path))
			b, err := os.ReadFile(got)
			src, _ := os.ReadFile(filepath.Join(sk.Dir, filepath.FromSlash(f.Path)))
			if err != nil || string(b) != string(src) {
				t.Fatalf("%s: %q, %v", got, b, err)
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
	if _, err := os.Stat(filepath.Join(sess, "plugins", "acme", "bin", "run")); err != nil {
		t.Fatalf("the Library plugin beside it: %v", err)
	}
	if ents, _ := os.ReadDir(filepath.Join(sess, "plugins")); len(ents) != 2 {
		t.Fatalf("plugins folder holds %v", ents)
	}
	noTemp(t, s, testBox)

	// Skills only: the plugin with its manifest, and no other plugin.
	if left, err := s.Write(testBox, "claude-4", pluginAt(), []SkillCopy{other}, nil, nil); err != nil || len(left) != 0 {
		t.Fatalf("skills only: left %+v, err %v", left, err)
	}
	if b, err := os.ReadFile(filepath.Join(s.Root, testBox, "claude-4", "plugins", "culibox-library", ".claude-plugin", "plugin.json")); err != nil || string(b) != skillsPluginMan {
		t.Fatalf("skills only: manifest %q, %v", b, err)
	}
	// Plugins only, or nothing: no skills plugin, not even an empty one.
	if _, err := s.Write(testBox, "claude-5", pluginAt(), nil, []PluginCopy{pc}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(s.Root, testBox, "claude-5", "plugins", "culibox-library")); !os.IsNotExist(err) {
		t.Fatalf("plugins only: a skills plugin: %v", err)
	}
	if _, err := s.Write(testBox, "claude-6", pluginAt(), nil, nil, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(s.Root, testBox, "claude-6", "plugins")); !os.IsNotExist(err) {
		t.Fatalf("nothing: a plugins folder: %v", err)
	}
}

// A skill whose copy fails its check is left out of the skills plugin, which is
// written with the rest; with no skill left there is no skills plugin at all.
func TestSessionsWriteSkillsPluginLeavesOut(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	review, other := reviewSkill(t), otherSkill(t)
	writeTo(t, filepath.Join(review.Dir, "SKILL.md"), "changed")
	left, err := s.Write(testBox, "claude-3", pluginAt(), []SkillCopy{review, other}, nil, nil)
	if err != nil || !reflect.DeepEqual(left, []bundle.Drop{notAvailable("tf-review")}) {
		t.Fatalf("left %+v, err %v", left, err)
	}
	lib := filepath.Join(s.Root, testBox, "claude-3", "plugins", "culibox-library")
	if ents, _ := os.ReadDir(filepath.Join(lib, "skills")); len(ents) != 1 || ents[0].Name() != "pre-flight" {
		t.Fatalf("skills %v", ents)
	}
	if b, err := os.ReadFile(filepath.Join(lib, ".claude-plugin", "plugin.json")); err != nil || string(b) != skillsPluginMan {
		t.Fatalf("manifest %q, %v", b, err)
	}

	writeTo(t, filepath.Join(other.Dir, "added.md"), "x")
	pc := acmePlugin(t)
	left, err = s.Write(testBox, "claude-4", pluginAt(), []SkillCopy{review, other}, []PluginCopy{pc}, nil)
	if err != nil || !reflect.DeepEqual(left, []bundle.Drop{notAvailable("tf-review"), notAvailable("pre-flight")}) {
		t.Fatalf("left %+v, err %v", left, err)
	}
	sess := filepath.Join(s.Root, testBox, "claude-4")
	if _, err := os.Lstat(filepath.Join(sess, "plugins", "culibox-library")); !os.IsNotExist(err) {
		t.Fatalf("no skill left, yet a skills plugin: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sess, "plugins", "acme", "bin", "run")); err != nil {
		t.Fatalf("the Library plugin: %v", err)
	}
	noTemp(t, s, testBox)
}

// A Library plugin with the skills plugin's name never takes its folder: it is
// left out whole with its servers, whether or not the session has skills.
func TestSessionsWriteSkillsPluginNameTaken(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	bad := acmePlugin(t)
	bad.Name, bad.Servers = "culibox-library", []string{PluginServerName("culibox-library", "db")}
	doc := []byte(`{"mcpServers":{"mine":{"command":"npx"},"plugin_culibox-library_db":{"command":"a"}}}` + "\n")
	for i, skills := range [][]SkillCopy{{otherSkill(t)}, nil} {
		id := []string{"claude-3", "claude-4"}[i]
		left, err := s.Write(testBox, id, pluginAt(), skills, []PluginCopy{bad}, doc)
		if err != nil || !reflect.DeepEqual(left, []bundle.Drop{notAvailablePlugin("culibox-library")}) {
			t.Fatalf("%s: left %+v, err %v", id, left, err)
		}
		sess := filepath.Join(s.Root, testBox, id)
		if _, err := os.Lstat(filepath.Join(sess, "plugins", "culibox-library", "bin")); !os.IsNotExist(err) {
			t.Fatalf("%s: the plugin's files are in the skills plugin: %v", id, err)
		}
		b, err := os.ReadFile(filepath.Join(sess, "mcp.json"))
		if err != nil {
			t.Fatal(err)
		}
		if got := mcpServerNames(t, b); !reflect.DeepEqual(got, []string{"mine"}) {
			t.Fatalf("%s: servers %v", id, got)
		}
	}
	if b, err := os.ReadFile(filepath.Join(s.Root, testBox, "claude-3", "plugins", "culibox-library", ".claude-plugin", "plugin.json")); err != nil || string(b) != skillsPluginMan {
		t.Fatalf("manifest %q, %v", b, err)
	}
}

// #453 review I1 and M3: Claude Code names a plugin by its plugin.json name,
// and from a --plugin-dir folder it loads none without one (measured on claude
// 2.1.325: no plugin.json, {}, a plugin.json with no name and "name": "" all
// leave the plugin out). A copy whose manifest names another plugin, the
// skills plugin (any case), no name, an empty name or a name that is not a
// string, or that has no manifest, is left out whole with its servers.
func TestSessionsWritePluginManifestName(t *testing.T) {
	cases := []struct {
		manifest string // "" for no plugin.json
		ok       bool
	}{
		{`{"name":"acme"}`, true},
		{`{"version":"1"}`, false},
		{"", false},
		{`{"name":""}`, false},
		{`{}`, false},
		{`{"name":"other"}`, false},
		{`{"name":"culibox-library"}`, false},
		{`{"name":"CuliBox-Library"}`, false},
		{`{"name":"ACME"}`, false},
		{`{"name":7}`, false},
		{`not json`, false},
	}
	for _, c := range cases {
		t.Run(c.manifest, func(t *testing.T) {
			files := map[string]string{"skills/x/SKILL.md": "---\nname: x\n---\nGo.\n"}
			if c.manifest != "" {
				files[".claude-plugin/plugin.json"] = c.manifest
			}
			dir, inv := versionDir(t, files)
			pc := PluginCopy{Name: "acme", Dir: dir, Inventory: inv, Servers: []string{PluginServerName("acme", "db")}}
			s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
			doc := []byte(`{"mcpServers":{"mine":{"command":"npx"},"plugin_acme_db":{"command":"a"}}}` + "\n")
			left, err := s.Write(testBox, "claude-3", pluginAt(), []SkillCopy{otherSkill(t)}, []PluginCopy{pc}, doc)
			if err != nil {
				t.Fatal(err)
			}
			sess := filepath.Join(s.Root, testBox, "claude-3")
			_, statErr := os.Lstat(filepath.Join(sess, "plugins", "acme"))
			b, _ := os.ReadFile(filepath.Join(sess, "mcp.json"))
			servers := mcpServerNames(t, b)
			if c.ok {
				if len(left) != 0 || statErr != nil || !reflect.DeepEqual(servers, []string{"mine", "plugin_acme_db"}) {
					t.Fatalf("left %+v, stat %v, servers %v", left, statErr, servers)
				}
				return
			}
			if !reflect.DeepEqual(left, []bundle.Drop{notAvailablePlugin("acme")}) || !os.IsNotExist(statErr) || !reflect.DeepEqual(servers, []string{"mine"}) {
				t.Fatalf("left %+v, stat %v, servers %v", left, statErr, servers)
			}
			if _, err := os.Stat(filepath.Join(sess, "plugins", "culibox-library", "skills", "pre-flight", "SKILL.md")); err != nil {
				t.Fatalf("the skills plugin: %v", err)
			}
		})
	}
}

// A skills plugin folder the session's folder cannot hold whole is refused.
func TestSessionsWriteSkillsPluginBadFolder(t *testing.T) {
	s := Sessions{Root: filepath.Join(t.TempDir(), "library-sessions")}
	sk := otherSkill(t)
	for name, mut := range map[string]func(f *Folder){
		"skills outside the plugin":   func(f *Folder) { f.Skills = "skills" },
		"skills are the plugin":       func(f *Folder) { f.Skills = "plugins/culibox-library" },
		"skills in another plugin":    func(f *Folder) { f.Skills = "plugins/acme/skills" },
		"a plugin name with a slash":  func(f *Folder) { f.SkillsPlugin, f.Skills = "a/b", "plugins/a/b/skills" },
		"a plugin name that is a dot": func(f *Folder) { f.SkillsPlugin, f.Skills = "..", "plugins/../skills" },
		"no plugins folder":           func(f *Folder) { f.Plugins, f.Skills = "", "culibox-library/skills" },
		"a file out of the plugin":    func(f *Folder) { f.SkillsFiles = map[string][]byte{"../x.json": nil} },
		"a file in the skills":        func(f *Folder) { f.SkillsFiles = map[string][]byte{"skills/x/SKILL.md": nil} },
		"a file that is the skills":   func(f *Folder) { f.SkillsFiles = map[string][]byte{"skills": nil} },
		"a file that is the plugin":   func(f *Folder) { f.SkillsFiles = map[string][]byte{".": nil} },
		"an absolute file":            func(f *Folder) { f.SkillsFiles = map[string][]byte{"/x": nil} },
	} {
		f := pluginAt()
		mut(&f)
		if _, err := s.Write(testBox, "claude-3", f, []SkillCopy{sk}, nil, nil); err == nil {
			t.Errorf("%s: %+v was taken", name, f)
		}
	}
	if _, err := os.Lstat(filepath.Join(s.Root, testBox, "claude-3")); !os.IsNotExist(err) {
		t.Errorf("a refused write left a folder: %v", err)
	}
}

func TestWithoutServers(t *testing.T) {
	doc := []byte(`{"extra":1,"mcpServers":{"a":{"command":"x"},"b":{"url":"u"},"c":{}}}`)
	got, err := WithoutServers(doc, []string{"b", "nope"})
	if err != nil {
		t.Fatal(err)
	}
	if names := mcpServerNames(t, got); !reflect.DeepEqual(names, []string{"a", "c"}) || !strings.Contains(string(got), `"extra"`) {
		t.Fatalf("got %s", got)
	}
	if _, err := WithoutServers([]byte("not json"), []string{"a"}); err == nil {
		t.Fatal("bad doc")
	}
}

// Entries and TokenEntries read what the Library and the token entries are now;
// hooks without either have none.
func TestSpawnHooksEntries(t *testing.T) {
	st, err := Open(t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := SpawnHooks{Store: st, Tokens: func() []config.StaticToken { return []config.StaticToken{{Name: "a"}} }}
	has := func() bool {
		return slices.ContainsFunc(h.Entries(), func(e Entry) bool { return e.Name == "docs-kb" })
	}
	if has() {
		t.Error("an entry nobody added is there")
	}
	if err := st.Add(kbBearerEntry(), "", "web"); err != nil {
		t.Fatal(err)
	}
	if !has() {
		t.Error("an entry added since is missing")
	}
	if got := h.TokenEntries(); len(got) != 1 || got[0].Name != "a" {
		t.Errorf("TokenEntries = %+v", got)
	}
	if e, tk := (SpawnHooks{}).Entries(), (SpawnHooks{}).TokenEntries(); e != nil || tk != nil {
		t.Errorf("empty hooks: %+v, %+v", e, tk)
	}
}
