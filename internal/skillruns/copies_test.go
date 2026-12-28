package skillruns

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A copy, the Library's or a plugin's, lies outside the folder a box works in:
// it is judged by where it was made from. kit is that folder here.

func copyRig(t *testing.T) (w *world, kit string) {
	t.Helper()
	w = newWorld(t)
	kit = filepath.Join(w.home, "repos", "kit")
	w.mkdir(kit)
	w.boxedIn(kit)
	return w, kit
}

// copyMark runs the skill name once on the Host, loaded from dir, and returns
// the mark of the text that was handed over.
func (w *world) copyMark(name, dir string) bool {
	w.t.Helper()
	leaf := filepath.Base(dir)
	w.write(filepath.Join(dir, "SKILL.md"), skillFile(leaf, "Do "+leaf+"."))
	w.host(w.proj, sidA, w.convo("t", sidA, w.proj).skill(name).loaded(dir, "Do "+leaf+".").say("a"))
	s := skillNamed(w.t, w.collect(w.project(), name), name)
	if s.Text == "" {
		w.t.Fatalf("%s: its text was not handed over", name)
	}
	return s.BoxMayWrite
}

func TestMarkALibraryCopyOfASkill(t *testing.T) {
	from := func(path string, known bool) func(bool, string) (string, bool) {
		return func(plugin bool, name string) (string, bool) {
			if plugin || name != "audit" {
				return "", false
			}
			return path, known
		}
	}
	for name, c := range map[string]struct {
		make func(w *world, kit string)
		want bool
	}{
		"linked into the box's folder": {func(w *world, kit string) {
			w.skill(filepath.Join(kit, "audit"), "audit")
			w.link(filepath.Join(kit, "audit"), filepath.Join(w.home, ".claude", "skills", "audit"))
			w.c.LibrarySource = from("~/.claude/skills/audit", true)
		}, true},
		"copied out of the box's folder": {func(w *world, kit string) {
			w.skill(filepath.Join(kit, "audit"), "audit")
			w.c.LibrarySource = from("~/repos/kit/audit", true)
		}, true},
		"the person's own": {func(w *world, kit string) {
			w.skill(filepath.Join(w.home, ".claude", "skills", "audit"), "audit")
			w.c.LibrarySource = from("~/.claude/skills/audit", true)
		}, false},
		"from elsewhere":   {func(w *world, kit string) { w.c.LibrarySource = from("", true) }, false},
		"not known":        {func(w *world, kit string) { w.c.LibrarySource = from("", false) }, true},
		"the source gone":  {func(w *world, kit string) { w.c.LibrarySource = from("~/.claude/skills/gone", true) }, true},
		"no path of home":  {func(w *world, kit string) { w.c.LibrarySource = from("audit", true) }, true},
		"no Library asked": {func(w *world, kit string) {}, true},
	} {
		t.Run(name, func(t *testing.T) {
			w, kit := copyRig(t)
			c.make(w, kit)
			dir := filepath.Join(w.data, "library-sessions", "b", "s", "plugins", "culibox-library", "skills", "audit")
			if got := w.copyMark("culibox-library:audit", dir); got != c.want {
				t.Errorf("marked %v, want %v", got, c.want)
			}
		})
	}
	t.Run("never boxed", func(t *testing.T) {
		w := newWorld(t)
		dir := filepath.Join(w.data, "library-sessions", "b", "s", "plugins", "culibox-library", "skills", "audit")
		if w.copyMark("culibox-library:audit", dir) {
			t.Error("marked, though no box ever worked here")
		}
	})
}

// marketplace writes the agent's record of the marketplaces under cfg.
func (w *world) marketplace(cfg string, source map[string]any) {
	w.t.Helper()
	b, err := json.Marshal(map[string]any{"market": map[string]any{"source": source}})
	if err != nil {
		w.t.Fatal(err)
	}
	w.write(filepath.Join(cfg, "plugins", "known_marketplaces.json"), string(b))
}

// marketFolder is a local marketplace in dir that lists the plugin kit.
func (w *world) marketFolder(dir string, plugin any) {
	w.t.Helper()
	b, err := json.Marshal(map[string]any{"name": "market", "plugins": []any{map[string]any{"name": "kit", "source": plugin}}})
	if err != nil {
		w.t.Fatal(err)
	}
	w.write(filepath.Join(dir, ".claude-plugin", "marketplace.json"), string(b))
	w.skill(filepath.Join(dir, "plugins", "kit", "skills", "plan"), "plan")
}

// marketCases are the ways a marketplace can be, each with the mark of a plugin
// installed from it. cfg is the agent's folder, clean a folder no box writes.
func marketCases() map[string]struct {
	make func(w *world, cfg, clean, kit string)
	want bool
} {
	dir := func(path string) map[string]any { return map[string]any{"source": "directory", "path": path} }
	local := func(plugin any, in func(clean, kit string) string) func(w *world, cfg, clean, kit string) {
		return func(w *world, cfg, clean, kit string) {
			w.marketFolder(in(clean, kit), plugin)
			w.marketplace(cfg, dir(in(clean, kit)))
		}
	}
	clean := func(clean, _ string) string { return clean }
	boxed := func(_, kit string) string { return filepath.Join(kit, "market") }
	source := func(s map[string]any) func(w *world, cfg, clean, kit string) {
		return func(w *world, cfg, _, _ string) { w.marketplace(cfg, s) }
	}
	return map[string]struct {
		make func(w *world, cfg, clean, kit string)
		want bool
	}{
		"from GitHub":   {source(map[string]any{"source": "github", "repo": "o/r"}), false},
		"by git":        {source(map[string]any{"source": "git", "url": "https://example.com/o/r.git"}), false},
		"by git, ssh":   {source(map[string]any{"source": "git", "url": "git@example.com:o/r.git"}), false},
		"by an address": {source(map[string]any{"source": "url", "url": "https://example.com/m.json"}), false},
		"by git, of the box's folder": {func(w *world, cfg, _, kit string) {
			w.marketFolder(filepath.Join(kit, "market"), "./plugins/kit")
			w.marketplace(cfg, map[string]any{"source": "git", "url": "file://" + filepath.Join(kit, "market")})
		}, true},
		"a folder":                        {local("./plugins/kit", clean), false},
		"the box's folder":                {local("./plugins/kit", boxed), true},
		"a plugin from GitHub":            {local(map[string]any{"source": "github", "repo": "o/r"}, clean), false},
		"a plugin of no kind":             {local(map[string]any{"source": "else"}, clean), true},
		"a plugin by GitHub's short form": {local(map[string]any{"source": "git-subdir", "url": "o/r"}, clean), false},
		"a plugin by a folder above":      {local(map[string]any{"source": "git", "url": "../kit2"}, clean), true},
		"a plugin by a folder beside":     {local(map[string]any{"source": "url", "url": "./kit2"}, clean), true},
		"a plugin that is gone":           {local("./plugins/other", clean), true},
		"a plugin linked into the box's folder": {func(w *world, cfg, clean, kit string) {
			w.skill(filepath.Join(kit, "plug", "skills", "plan"), "plan")
			local("./linked", func(c, _ string) string { return c })(w, cfg, clean, kit)
			w.link(filepath.Join(kit, "plug"), filepath.Join(clean, "linked"))
		}, true},
		"a file in the box's folder": {func(w *world, cfg, _, kit string) {
			w.marketFolder(filepath.Join(kit, "market"), "./plugins/kit")
			w.marketplace(cfg, map[string]any{"source": "file", "path": filepath.Join(kit, "market", ".claude-plugin", "marketplace.json")})
		}, true},
		"a folder with no list": {func(w *world, cfg, clean, _ string) { w.marketplace(cfg, dir(clean)) }, true},
		"no record":             {func(w *world, cfg, _, _ string) {}, true},
		"a record not read": {func(w *world, cfg, _, _ string) {
			w.write(filepath.Join(cfg, "plugins", "known_marketplaces.json"), "{")
		}, true},
		"a record of others": {func(w *world, cfg, _, _ string) {
			w.write(filepath.Join(cfg, "plugins", "known_marketplaces.json"), "{}")
		}, true},
		"a kind that is not read": {source(map[string]any{"source": "settings"}), true},
		"a record a box can write": {func(w *world, cfg, _, kit string) {
			w.marketplace(kit, map[string]any{"source": "github", "repo": "o/r"})
			w.link(filepath.Join(kit, "plugins", "known_marketplaces.json"), filepath.Join(cfg, "plugins", "known_marketplaces.json"))
		}, true},
	}
}

func TestMarkAPlugin(t *testing.T) {
	for name, c := range marketCases() {
		t.Run(name, func(t *testing.T) {
			w, kit := copyRig(t)
			cfg := filepath.Join(w.home, ".claude")
			c.make(w, cfg, filepath.Join(w.home, "markets", "m"), kit)
			dir := filepath.Join(cfg, "plugins", "cache", "market", "kit", "1.0.0", "skills", "plan")
			if got := w.copyMark("kit:plan", dir); got != c.want {
				t.Errorf("marked %v, want %v", got, c.want)
			}
		})
	}
	t.Run("an account's", func(t *testing.T) {
		w, kit := copyRig(t)
		cfg := filepath.Join(w.data, "accounts", "a", "claude")
		w.marketFolder(filepath.Join(kit, "market"), "./plugins/kit")
		w.marketplace(cfg, map[string]any{"source": "directory", "path": filepath.Join(kit, "market")})
		if !w.copyMark("kit:plan", filepath.Join(cfg, "plugins", "cache", "market", "kit", "1.0.0", "skills", "plan")) {
			t.Error("not marked")
		}
	})
	t.Run("never boxed", func(t *testing.T) {
		w := newWorld(t)
		if w.copyMark("kit:plan", filepath.Join(w.home, ".claude", "plugins", "cache", "market", "kit", "1.0.0", "skills", "plan")) {
			t.Error("marked, though no box ever worked here")
		}
	})
	t.Run("loaded where it lies", func(t *testing.T) {
		w, _ := copyRig(t)
		if w.copyMark("kit:plan", filepath.Join(w.home, "tools", "kit", "skills", "plan")) {
			t.Error("a plugin no box can write is marked")
		}
	})
}

func TestMarkALibraryCopyOfAPlugin(t *testing.T) {
	for name, c := range marketCases() {
		t.Run(name, func(t *testing.T) {
			w, kit := copyRig(t)
			cfg := filepath.Join(w.home, ".claude")
			c.make(w, cfg, filepath.Join(w.home, "markets", "m"), kit)
			// The cache the copy was made from may be gone since an update.
			os.RemoveAll(filepath.Join(cfg, "plugins", "cache"))
			w.c.LibrarySource = func(plugin bool, name string) (string, bool) {
				if !plugin || name != "kit" {
					return "", false
				}
				return "~/.claude/plugins/cache/market/kit/1.0.0", true
			}
			dir := filepath.Join(w.data, "library-sessions", "b", "s", "plugins", "kit", "skills", "plan")
			if got := w.copyMark("kit:plan", dir); got != c.want {
				t.Errorf("marked %v, want %v", got, c.want)
			}
		})
	}
	t.Run("from a repository", func(t *testing.T) {
		w, _ := copyRig(t)
		w.c.LibrarySource = func(bool, string) (string, bool) { return "", true }
		if w.copyMark("kit:plan", filepath.Join(w.data, "library-sessions", "b", "s", "plugins", "kit", "skills", "plan")) {
			t.Error("marked")
		}
	})
}

// The person's agent folder can lie in a repository that boxes copy (a
// dotfiles repository, the home as a repository): a box can commit made-up
// conversations there, which come home as the Host's.
func TestHostConversationsInARepositoryABoxCopies(t *testing.T) {
	const line = "The folder of Host conversations leads into a place a box can write"
	dotfiles := func(w *world) string {
		dir := filepath.Join(w.home, "dotfiles")
		w.mkdir(filepath.Join(dir, "claude"))
		w.link(filepath.Join(dir, "claude"), filepath.Join(w.home, ".claude"))
		return dir
	}
	for name, c := range map[string]struct {
		make func(w *world, p *Project)
		read bool
	}{
		"dotfiles a box copies":   {func(w *world, p *Project) { p.CopiedFrom = []string{dotfiles(w)} }, false},
		"dotfiles with a box ref": {func(w *world, p *Project) { w.repo(dotfiles(w), "box/fix") }, false},
		"the home a box copies":   {func(w *world, p *Project) { p.CopiedFrom = []string{w.home} }, false},
		"the projects folder itself": {func(w *world, p *Project) {
			w.repo(filepath.Join(w.home, ".claude", "projects"), "box/fix")
		}, false},
		"dotfiles no box touched": {func(w *world, p *Project) {
			w.repo(dotfiles(w), "main")
			w.boxedIn(filepath.Join(w.home, "other"))
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			p := w.project()
			c.make(w, &p)
			w.host(w.proj, sidA, w.run("h", sidA, w.proj, "z", "made up"))
			in := w.collect(p, "z")
			if c.read {
				wantSaid(t, in, TierHost, "made up")
				return
			}
			wantSaid(t, in, TierHost)
			wantLine(t, in, line)
		})
	}
	t.Run("an account's, in CuliBox's data a box copies", func(t *testing.T) {
		w := newWorld(t)
		w.repo(w.data, "box/fix")
		w.account("a", w.proj, sidA, w.run("h", sidA, w.proj, "z", "made up"))
		in := w.collect(w.project(), "z")
		wantSaid(t, in, TierHost)
		wantLine(t, in, "A folder of Host conversations is one a box can write")
	})
}

// A .git file a box can have written names a path the box chose, which may be
// on a mount that never answers: it is followed only to a listed folder or
// within the repository itself.
func TestAGitFileOfABoxIsNotFollowedOut(t *testing.T) {
	for name, c := range map[string]struct {
		make func(w *world, boxed, out string) string // the .git file's words
		sure bool
	}{
		"out of the box's folder": {func(w *world, boxed, out string) string { return out }, false},
		"out by ..":               {func(w *world, boxed, out string) string { return boxed + "/../../../out/git" }, false},
		"out by a link of the box's": {func(w *world, boxed, out string) string {
			w.link(out, filepath.Join(boxed, "a"))
			return filepath.Join(boxed, "a")
		}, false},
		"within the box's folder": {func(w *world, boxed, out string) string {
			w.write(filepath.Join(boxed, "git", "HEAD"), "ref: refs/heads/main\n")
			return "../git"
		}, true},
		"to the repository around it": {func(w *world, boxed, out string) string {
			w.repo(boxed, "main")
			return filepath.Join(boxed, ".git")
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			boxed := filepath.Join(w.home, "work")
			out := filepath.Join(w.root, "out", "git")
			w.write(filepath.Join(out, "HEAD"), "ref: refs/heads/main\n")
			sub := filepath.Join(boxed, "sub")
			w.mkdir(sub)
			w.boxedIn(boxed)
			w.write(filepath.Join(sub, ".git"), "gitdir: "+c.make(w, boxed, out)+"\n")
			r, err := w.c.newReading(t.Context(), w.project())
			if err != nil {
				t.Fatal(err)
			}
			if got := r.repository(sub); got.sure != c.sure {
				t.Errorf("%+v, want sure %v", got, c.sure)
			}
		})
	}
}

// A linked worktree boxed in place: what the box commits there is in the main
// one's repository, so that one counts as a box's too, though the worktree's
// .git file is not followed.
func TestMarkTheRepositoryOfABoxedWorktreeByName(t *testing.T) {
	w := newWorld(t)
	main, second := filepath.Join(w.home, "main"), filepath.Join(w.home, "second")
	w.repo(main, "main")
	gitdir := filepath.Join(main, ".git", "worktrees", "second")
	w.write(filepath.Join(gitdir, "HEAD"), "ref: refs/heads/other\n")
	w.write(filepath.Join(gitdir, "commondir"), "../..\n")
	w.write(filepath.Join(second, ".git"), "gitdir: ../main/.git/worktrees/second\n")
	w.boxedIn(second)
	w.skill(filepath.Join(main, "skills", "far"), "far")
	w.link(filepath.Join(main, "skills", "far"), filepath.Join(w.home, ".claude", "skills", "far"))
	wantMarks(t, w.marks(w.project(), "far"), map[string]bool{"far": true})
}
