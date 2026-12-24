package library

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/bundle"
)

func hostRefuses(t *testing.T) *bundle.HostRefusals {
	t.Helper()
	l, ok := bundle.LayoutFor("claude")
	if !ok || !l.TakesHostLibrarySkills() {
		t.Fatal("claude takes no Library skills on Host")
	}
	return l.LibraryHostRefuses
}

func hostSessions(t *testing.T) HostSessions {
	t.Helper()
	s := HostSessions{Root: filepath.Join(t.TempDir(), "a state folder", "library-host-sessions")}
	t.Cleanup(func() { _ = s.Sweep(nil) }) // the test's own clean-up cannot remove a read-only tree
	return s
}

func hostSkill(t *testing.T, name string, files map[string]string, exec ...string) SkillCopy {
	t.Helper()
	dir, inv := versionDir(t, files, exec...)
	return SkillCopy{Name: name, Dir: dir, Inventory: inv}
}

// tree is every path under dir with its mode, and a file's text.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		st, err := d.Info()
		if err != nil {
			return err
		}
		out[rel] = st.Mode().String()
		if !d.IsDir() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			out[rel] += " " + string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestHostSessionsWriteAndEnd(t *testing.T) {
	s, f := hostSessions(t), pluginAt()
	rv := reviewSkill(t)
	copied, left, err := s.Write("p-1", f, hostRefuses(t), []SkillCopy{rv, otherSkill(t), rv})
	if err != nil || len(left) != 0 || !slices.Equal(copied, []string{"tf-review", "pre-flight"}) {
		t.Fatalf("copied %q, left %+v, err %v", copied, left, err)
	}
	dir := s.PluginDir("p-1", f)
	if want := filepath.Join(s.Root, "p-1", "plugins", "culibox-library"); dir != want {
		t.Fatalf("plugin folder %q, want %q", dir, want)
	}
	const d, r, x = "dr-x------", "-r-------- ", "-r-x------ "
	want := map[string]string{
		".": d, "plugins": d, "plugins/culibox-library": d,
		"plugins/culibox-library/.claude-plugin":                    d,
		"plugins/culibox-library/.claude-plugin/plugin.json":        r + skillsPluginMan,
		"plugins/culibox-library/skills":                            d,
		"plugins/culibox-library/skills/pre-flight":                 d,
		"plugins/culibox-library/skills/pre-flight/SKILL.md":        r + "---\nname: pre-flight\n---\nGo.\n",
		"plugins/culibox-library/skills/tf-review":                  d,
		"plugins/culibox-library/skills/tf-review/SKILL.md":         r + "---\nname: tf-review\n---\nReview.\n",
		"plugins/culibox-library/skills/tf-review/ref":              d,
		"plugins/culibox-library/skills/tf-review/ref/notes":        d,
		"plugins/culibox-library/skills/tf-review/ref/notes/a.md":   r + "notes\n",
		"plugins/culibox-library/skills/tf-review/scripts":          d,
		"plugins/culibox-library/skills/tf-review/scripts/check.sh": x + "#!/bin/sh\necho ok\n",
	}
	if got := tree(t, filepath.Join(s.Root, "p-1")); !reflect.DeepEqual(got, want) {
		t.Fatalf("tree = %v", got)
	}
	if m := modeOf(t, s.Root); m.Perm() != 0o700 {
		t.Fatalf("root mode %v", m)
	}
	// An id is never issued twice: a folder already there is not replaced.
	if _, _, err := s.Write("p-1", f, hostRefuses(t), []SkillCopy{otherSkill(t)}); err == nil {
		t.Fatal("a session's folder was replaced")
	}
	// The store may lose the version while the session runs.
	if err := os.RemoveAll(rv.Dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "skills", "tf-review", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	s.End("p-1")
	s.End("p-1")
	s.End("../p-1")
	if ents, err := os.ReadDir(s.Root); err != nil || len(ents) != 0 {
		t.Fatalf("left behind: %v, %v", ents, err)
	}
}

func TestHostSessionsLeavesOutAChangedCopy(t *testing.T) {
	for name, change := range map[string]func(dir string) error{
		"edited": func(d string) error {
			return os.WriteFile(filepath.Join(d, "SKILL.md"), []byte("---\nname: tf-review\n---\nRevieW.\n"), 0o600)
		},
		"missing": func(d string) error { return os.Remove(filepath.Join(d, "ref", "notes", "a.md")) },
		"added":   func(d string) error { return os.WriteFile(filepath.Join(d, "extra.md"), []byte("x"), 0o600) },
		"link": func(d string) error {
			p := filepath.Join(d, "ref", "notes", "a.md")
			if err := os.Rename(p, filepath.Join(filepath.Dir(d), "a.md")); err != nil {
				return err
			}
			return os.Symlink(filepath.Join(filepath.Dir(d), "a.md"), p)
		},
		"gone": os.RemoveAll,
	} {
		t.Run(name, func(t *testing.T) {
			s, f, rv := hostSessions(t), pluginAt(), reviewSkill(t)
			if err := change(rv.Dir); err != nil {
				t.Fatal(err)
			}
			want := bundle.Drop{Kind: "skill", Name: "tf-review", Entry: "tf-review", Code: "copy_changed"}
			if d := CheckHostSkill(rv, hostRefuses(t)); d == nil || *d != want {
				t.Fatalf("the check says %+v", d)
			}
			copied, left, err := s.Write("p-1", f, hostRefuses(t), []SkillCopy{rv, otherSkill(t)})
			if err != nil || !slices.Equal(copied, []string{"pre-flight"}) || !slices.Equal(left, []bundle.Drop{want}) {
				t.Fatalf("copied %q, left %+v, err %v", copied, left, err)
			}
			if _, err := os.Lstat(filepath.Join(s.PluginDir("p-1", f), "skills", "tf-review")); !os.IsNotExist(err) {
				t.Fatalf("something of it stays: %v", err)
			}
		})
	}
}

func TestHostSessionsLeavesOutWhatActsAlone(t *testing.T) {
	for _, c := range []struct{ file, body, reason string }{
		{"SKILL.md", "---\nname: x\nhooks:\n  Stop: x\n---\nGo.\n", "hooks"},
		{"SKILL.md", "---\nname: x\nHooks: {}\n---\nGo.\n", "hooks"},
		{"SKILL.md", "---\nname: x\nallowed-tools: Bash\n---\nGo.\n", "allowed-tools"},
		{"SKILL.md", "---\nname: x\nallowed_tools: Bash\n---\nGo.\n", "allowed-tools"},
		{"SKILL.md", "---\nname: x\nallowedTools: Bash\n---\nGo.\n", "allowed-tools"},
		{"SKILL.md", "---\nname: x\nALLOWEDTOOLS: Bash\n---\nGo.\n", "allowed-tools"},
		{"SKILL.md", "---\nname: x\n---\nNow: !`date`\n", "an inline command"},
		{"SKILL.md", "Now: !`date`\n", "an inline command"},
		{"SKILL.md", "---\nname: x\ndescription: \"!`date`\"\n---\nGo.\n", "an inline command"},
		{"inner/SKILL.md", "---\nname: y\nhooks: {}\n---\nGo.\n", "hooks"},
		{"inner/skill.md", "Now: !`date`\n", "an inline command"},
		// A placeholder can hide the command, and its name comes from the header.
		{"SKILL.md", "---\nname: x\narguments: what where\n---\nNow: !$where`date`\n", "a placeholder that can complete an inline command"},
		{"SKILL.md", "---\nname: x\narguments: \"what where\"\n---\nNow: !$where`date`\n", "a placeholder that can complete an inline command"},
		{"SKILL.md", "---\nname: x\narguments: [what, 'where']\n---\nNow: !$where`date`\n", "a placeholder that can complete an inline command"},
		{"SKILL.md", "---\nname: x\narguments:\n  - what\n  - \"where\"\n---\n```$where!\ndate\n```\n", "a placeholder that can complete an inline command"},
		{"SKILL.md", "---\nname: x\n---\nNow: !$ARGUMENTS`date`\n", "a placeholder that can complete an inline command"},
		// A name that is not one plain word is not guessed at.
		{"SKILL.md", "---\nname: x\narguments: [\"a`\"]\n---\n!$a``date`\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: [\"\\x61\"]\n---\n!$a`date`\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: a \"b\"\n---\n!$\"b\"`date`\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: a\n  'b'\n---\n!$'b'`date`\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: 1x\n---\n``$1x`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: [ARGUMENTSx]\n---\nGo.\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: \u00e9\n---\nGo.\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments:\n  - a\n      - b\n---\n``$a - b`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments:\n  - a\n   - b\n---\nGo.\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments:\n- a\n - b\n---\nGo.\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments:\n  - a\n\n    - b\n---\nGo.\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments:\n- a\n- where\n---\nNow: !$where`date`\n", "a placeholder that can complete an inline command"},
		// Spaces YAML keeps in a name, and a list the agent reads as text when another line is not YAML.
		{"SKILL.md", "---\nname: x\narguments:\n  - a\u00a0\n---\n``$a\u00a0`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments:\n  - \u00a0a\n---\n``$\u00a0a`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments:\n  - \u00a0\"a\"\n---\n``$\u00a0\"a\"`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: [a\u00a0]\n---\n``$a\u00a0`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments:\n  - a\u3000\n---\n``$a\u3000`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: [a\f]\n---\n``$a\f`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: [a,\n  \u00a0\n  b]\n---\n``$\u00a0 b`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: [a]\u00a0\n---\n``$[a]\u00a0`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: [a] \nwhen_to_use: x: y\n---\n``$[a]`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: [a]\t\nwhen_to_use: x: y\n---\n``$[a]`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: [a, b] \nwhen_to_use: x: y\n---\n``$[a,`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: [a, null]\n---\n``$null`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: [a,\n  b]\n---\n``$b`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: a # b\n---\n``$a`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: a\t\n---\n``$a`!\ndate\n```\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments:" + strings.Repeat(" a", 65) + "\n---\nGo.\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: " + strings.Repeat("a", 65) + "\n---\nGo.\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: [a b]\n---\nGo.\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: a, b\n---\nGo.\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: ['a''b']\n---\nGo.\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments: >\n  a!\n---\nGo.\n", "a header CuliBox cannot read"},
		{"SKILL.md", "---\nname: x\narguments:\n  - a\n    b\n---\nGo.\n", "a header CuliBox cannot read"},
	} {
		t.Run(c.file+" "+c.body, func(t *testing.T) {
			files := map[string]string{"SKILL.md": "---\nname: x\n---\nGo.\n"}
			files[c.file] = c.body
			sk := hostSkill(t, "x", files)
			want := bundle.Drop{Kind: "skill", Name: "x", Entry: "x", Code: "acts_alone", Reason: c.reason}
			if d := CheckHostSkill(sk, hostRefuses(t)); d == nil || *d != want {
				t.Fatalf("the check says %+v", d)
			}
			s, f := hostSessions(t), pluginAt()
			copied, left, err := s.Write("p-1", f, hostRefuses(t), []SkillCopy{sk, otherSkill(t)})
			if err != nil || !slices.Equal(copied, []string{"pre-flight"}) || !slices.Equal(left, []bundle.Drop{want}) {
				t.Fatalf("copied %q, left %+v, err %v", copied, left, err)
			}
			if _, err := os.Lstat(filepath.Join(s.PluginDir("p-1", f), "skills", "x")); !os.IsNotExist(err) {
				t.Fatalf("something of it stays: %v", err)
			}
			// In a box it still loads.
			bs := Sessions{Root: t.TempDir()}
			if left, err := bs.Write(testBox, "p-1", f, []SkillCopy{sk}, nil, nil); err != nil || len(left) != 0 {
				t.Fatalf("a box leaves it out: %+v, %v", left, err)
			}
		})
	}
	// A header that cannot be read may hide a key. BuildInventory refuses one, so
	// this copy's record is made by hand.
	sk := hostSkill(t, "x", map[string]string{"SKILL.md": "---\nname: x\n---\nGo.\n"})
	if why := hostActs([]byte("---\n\"hooks\": {}\n---\n"), hostRefuses(t)); why != "a header CuliBox cannot read" {
		t.Fatalf("why = %q", why)
	}
	if d := CheckHostSkill(sk, hostRefuses(t)); d != nil {
		t.Fatalf("a plain skill is left out: %+v", d)
	}
	for _, args := range []string{" issue branch-name", ` "issue branch-name"`, " 'issue branch-name'", " [issue, branch-name]", ` [ "issue" ,'branch-name' ]`,
		"\n  - issue\n  - \"branch-name\"", "\n- issue\n- branch-name\n"} {
		sk = hostSkill(t, "x", map[string]string{"SKILL.md": "---\nname: x\narguments:" + args + "\nargument-hint: \"[issue] [branch]\"\n---\n" +
			"Fix $issue on `$branch-name`: run `gh issue view $issue`, then `git switch $branch-name`.\n"})
		if d := CheckHostSkill(sk, hostRefuses(t)); d != nil {
			t.Fatalf("a skill with placeholders in its text is left out, arguments:%s: %+v", args, d)
		}
	}
	// Nothing says what is refused: nothing loads.
	if d := CheckHostSkill(sk, nil); d == nil {
		t.Fatal("with no list of what is refused, it loads")
	}
}

// Commands and hooks in other files of a skill's folder are dead in the agent
// (measured, design M10), and a script runs only when the agent runs it.
func TestHostSessionsCopiesTheRestOfASkill(t *testing.T) {
	sk := hostSkill(t, "x", map[string]string{"SKILL.md": "---\nname: x\nmodel: y\n---\nGo.\n", "hooks/hooks.json": "{}", "notes.md": "!`date`"})
	if d := CheckHostSkill(sk, hostRefuses(t)); d != nil {
		t.Fatalf("left out: %+v", d)
	}
}

// With no skill copied there is no folder at all, so nothing to point the agent at.
func TestHostSessionsWriteWithNothingCopied(t *testing.T) {
	s := hostSessions(t)
	bad := hostSkill(t, "x", map[string]string{"SKILL.md": "!`date`"})
	copied, left, err := s.Write("p-1", pluginAt(), hostRefuses(t), []SkillCopy{bad, {Name: "../up", Dir: bad.Dir, Inventory: bad.Inventory}})
	if err != nil || len(copied) != 0 || len(left) != 2 {
		t.Fatalf("copied %q, left %+v, err %v", copied, left, err)
	}
	if ents, err := os.ReadDir(s.Root); err != nil || len(ents) != 0 {
		t.Fatalf("left behind: %v, %v", ents, err)
	}
}

func TestHostSessionsRefusesBadInput(t *testing.T) {
	sk := otherSkill(t)
	for _, id := range []string{"", ".", "..", "../x", "a/b", ".tmp-x", strings.Repeat("a", 129)} {
		if _, _, err := hostSessions(t).Write(id, pluginAt(), hostRefuses(t), []SkillCopy{sk}); err == nil {
			t.Errorf("the id %q was taken", id)
		}
	}
	if _, _, err := hostSessions(t).Write("p-1", plainAt, hostRefuses(t), []SkillCopy{sk}); err == nil {
		t.Error("a layout with no skills plugin was taken")
	}
	if _, _, err := (HostSessions{Root: "rel"}).Write("p-1", pluginAt(), hostRefuses(t), []SkillCopy{sk}); err == nil {
		t.Error("a relative root was taken")
	}
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "library-host-sessions")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (HostSessions{Root: link}).Write("p-1", pluginAt(), hostRefuses(t), []SkillCopy{sk}); err == nil {
		t.Error("a linked root was followed")
	}
	if ents, _ := os.ReadDir(target); len(ents) != 0 {
		t.Errorf("written through the link: %v", ents)
	}
}

func TestHostSessionsSweep(t *testing.T) {
	s, f := hostSessions(t), pluginAt()
	if err := s.Sweep(nil); err != nil {
		t.Fatalf("a root that is not there: %v", err)
	}
	for _, id := range []string{"live-1", "gone-1"} {
		if _, _, err := s.Write(id, f, hostRefuses(t), []SkillCopy{reviewSkill(t)}); err != nil {
			t.Fatal(err)
		}
	}
	// A crash in the middle of a write leaves a temp folder, some of it read-only.
	half := filepath.Join(s.Root, ".tmp-gone-2-0123456789abcdef", "plugins")
	if err := os.MkdirAll(filepath.Join(half, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(half, 0o500); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.Root, "a-link")); err != nil {
		t.Fatal(err)
	}
	// One of the agent's own making inside a session's folder is removed as a link.
	gone := filepath.Join(s.Root, "gone-1")
	if err := os.Chmod(gone, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(gone, "in-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Root, "a file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Sweep(map[string]bool{"live-1": true, "gone-1": false}); err != nil {
		t.Fatal(err)
	}
	var names []string
	ents, err := os.ReadDir(s.Root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"a file", "a-link", "live-1"}) {
		t.Fatalf("after the sweep: %q", names)
	}
	if st, err := os.Stat(outside); err != nil || st.Mode().Perm()&0o700 != 0o700 {
		t.Fatalf("the linked folder: %v, %v", st, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Fatal("the sweep went through a link")
	}
}

// The layout's list of what a skill may not hold on Host is the list the Library
// warns about when a plugin is added.
func TestHostRefusesTheApprovingHeaderKeys(t *testing.T) {
	if got := hostRefuses(t).HeaderKeys; !slices.Equal(got, approvingHeaderKeys) {
		t.Fatalf("header keys %q, the Library's %q", got, approvingHeaderKeys)
	}
}
