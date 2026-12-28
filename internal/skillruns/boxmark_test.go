package skillruns

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repo makes dir a git repository as far as its files tell, with these branches
// as loose refs.
func (w *world) repo(dir string, branches ...string) string {
	w.t.Helper()
	w.write(filepath.Join(dir, ".git", "HEAD"), "ref: refs/heads/main\n")
	w.mkdir(filepath.Join(dir, ".git", "refs", "heads"))
	for _, b := range branches {
		w.write(filepath.Join(dir, ".git", "refs", "heads", filepath.FromSlash(b)), strings.Repeat("a", 40)+"\n")
	}
	return dir
}

// packed writes dir's packed-refs with these branches.
func (w *world) packed(dir string, branches ...string) {
	w.t.Helper()
	b := "# pack-refs with: peeled fully-peeled sorted\n"
	for _, name := range branches {
		b += strings.Repeat("b", 40) + " refs/heads/" + name + "\n"
	}
	w.write(filepath.Join(dir, ".git", "packed-refs"), b)
}

// skill puts a skill's file in folder/skills-folder/name.
func (w *world) skill(dir, name string) {
	w.t.Helper()
	w.write(filepath.Join(dir, "SKILL.md"), skillFile(name, "Do "+name+"."))
}

// marks is the mark of each text that was handed over, a skill's by its name and
// a rules file's by its own.
func (w *world) marks(p Project, skills ...string) map[string]bool {
	w.t.Helper()
	in := w.collect(p, skills...)
	got := map[string]bool{}
	for _, s := range in.Skills {
		if s.Text != "" {
			got[s.Name] = s.BoxMayWrite
		}
	}
	for _, r := range in.Rules {
		got[r.Name] = r.BoxMayWrite
	}
	return got
}

func wantMarks(t *testing.T, got, want map[string]bool) {
	t.Helper()
	for name, mark := range want {
		if m, ok := got[name]; !ok || m != mark {
			t.Errorf("%s: handed over %v, marked %v; want marked %v (%v)", name, ok, m, mark, got)
		}
	}
}

// ownProject has x, which .claude links to .agents, the real y in .claude, and
// the two rules files, CLAUDE.md a link to a file beside them.
func (w *world) ownProject() {
	w.t.Helper()
	w.skill(filepath.Join(w.proj, ".agents", "skills", "x"), "x")
	w.link("../../.agents/skills/x", filepath.Join(w.proj, ".claude", "skills", "x"))
	w.skill(filepath.Join(w.proj, ".claude", "skills", "y"), "y")
	w.write(filepath.Join(w.proj, "AGENTS.md"), "Ask first.\n")
	w.write(filepath.Join(w.proj, "docs", "rules.md"), "Be short.\n")
	w.link("docs/rules.md", filepath.Join(w.proj, "CLAUDE.md"))
}

// A box of an in-place project writes the folder, but what its guards keep it
// from: .claude, and no rules file, which it may have made where there was none.
func TestMarkInPlaceBoxed(t *testing.T) {
	w := newWorld(t)
	w.ownProject()
	p := w.project()
	wantMarks(t, w.marks(p, "x", "y"), map[string]bool{"x": false, "y": false, "AGENTS.md": false, "CLAUDE.md": false})
	w.boxedIn(w.proj)
	wantMarks(t, w.marks(p, "x", "y"), map[string]bool{"x": true, "y": false, "AGENTS.md": true, "CLAUDE.md": true})

	// A folder below the one a box works in: its .claude is not the guarded one.
	w.boxedIn(w.home)
	wantMarks(t, w.marks(p, "y"), map[string]bool{"y": true})
}

// A repository a project copies, or once copied: a box's work comes home into it
// by a merge, which holds back .claude and the rules files at the top.
func TestMarkCopiedRepository(t *testing.T) {
	want := map[string]bool{"x": true, "y": false, "AGENTS.md": false, "CLAUDE.md": true}
	never := map[string]bool{"x": false, "y": false, "AGENTS.md": false, "CLAUDE.md": false}
	for name, c := range map[string]struct {
		make func(w *world) []string // the folders copied now
		want map[string]bool
	}{
		"copied now":         {func(w *world) []string { return []string{w.proj} }, want},
		"a loose ref":        {func(w *world) []string { w.repo(w.proj, "main", "box/fix"); return nil }, want},
		"a ref further down": {func(w *world) []string { w.repo(w.proj, "box/a/b/fix"); return nil }, want},
		"a packed ref":       {func(w *world) []string { w.repo(w.proj); w.packed(w.proj, "main", "box/fix"); return nil }, want},
		"never copied":       {func(w *world) []string { w.repo(w.proj, "main", "boxes/x"); w.packed(w.proj, "boxy"); return nil }, never},
		"no box ref is left": {func(w *world) []string {
			w.repo(w.proj)
			w.mkdir(filepath.Join(w.proj, ".git", "refs", "heads", "box"))
			return nil
		}, never},
		"a branch named box":  {func(w *world) []string { w.repo(w.proj, "box"); return nil }, never},
		"a repository around": {func(w *world) []string { w.repo(w.home, "box/fix"); return nil }, map[string]bool{"x": true, "y": true, "AGENTS.md": true, "CLAUDE.md": true}},
		"another is copied":   {func(w *world) []string { return []string{filepath.Join(w.home, "other")} }, never},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.ownProject()
			p := w.project()
			p.CopiedFrom = c.make(w)
			wantMarks(t, w.marks(p, "x", "y"), c.want)
		})
	}
}

// A worktree's .git is a file: the refs of its repository count.
func TestMarkWorktree(t *testing.T) {
	for name, c := range map[string]struct {
		branches []string
		want     bool
	}{"with a box ref": {[]string{"box/fix"}, true}, "without": {[]string{"main"}, false}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			main := w.repo(filepath.Join(w.home, "main"), c.branches...)
			gitdir := filepath.Join(main, ".git", "worktrees", "proj")
			w.write(filepath.Join(gitdir, "HEAD"), "ref: refs/heads/other\n")
			w.write(filepath.Join(gitdir, "commondir"), "../..\n")
			w.write(filepath.Join(w.proj, ".git"), "gitdir: "+gitdir+"\n")
			w.write(filepath.Join(w.proj, "docs", "SKILL.md"), skillFile("z", "Do z."))
			w.link("../../docs", filepath.Join(w.proj, ".claude", "skills", "z"))
			wantMarks(t, w.marks(w.project(), "z"), map[string]bool{"z": c.want})
		})
	}
}

// A person's own skill that is a link into some repository.
func TestMarkPersonsLinkedSkill(t *testing.T) {
	for name, c := range map[string]struct {
		make func(w *world, repo string, p *Project)
		want bool
	}{
		"no box ever touched it": {func(w *world, repo string, p *Project) { w.repo(repo, "main") }, false},
		"not a repository":       {func(w *world, repo string, p *Project) {}, false},
		"box refs":               {func(w *world, repo string, p *Project) { w.repo(repo, "box/fix") }, true},
		"copied by a project":    {func(w *world, repo string, p *Project) { p.CopiedFrom = []string{repo} }, true},
		"copied, by a link": {func(w *world, repo string, p *Project) {
			w.link(repo, filepath.Join(w.home, "alias"))
			p.CopiedFrom = []string{filepath.Join(w.home, "alias")}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			repo := filepath.Join(w.home, "repos", "kit")
			w.skill(filepath.Join(repo, "skills", "far"), "far")
			w.link(filepath.Join(repo, "skills", "far"), filepath.Join(w.home, ".claude", "skills", "far"))
			w.skill(filepath.Join(w.home, ".claude", "skills", "own"), "own")
			p := w.project()
			c.make(w, repo, &p)
			wantMarks(t, w.marks(p, "far", "own"), map[string]bool{"far": c.want, "own": false})
		})
	}
}

// What cannot be told is marked.
func TestMarkWhenItCannotBeTold(t *testing.T) {
	git := func(w *world, repo string, elem ...string) string {
		return filepath.Join(append([]string{repo, ".git"}, elem...)...)
	}
	for name, make := range map[string]func(t *testing.T, w *world, repo string){
		"packed-refs is a folder": func(t *testing.T, w *world, repo string) { w.repo(repo); w.mkdir(git(w, repo, "packed-refs")) },
		"packed-refs is too long": func(t *testing.T, w *world, repo string) {
			w.repo(repo)
			w.packed(repo, "main", "other")
			lower(t, &maxPackedRefs, 20)
		},
		"refs/heads/box is a link": func(t *testing.T, w *world, repo string) {
			w.repo(repo)
			w.link(w.home, git(w, repo, "refs", "heads", "box"))
		},
		"too many ref folders": func(t *testing.T, w *world, repo string) {
			w.repo(repo)
			for _, d := range []string{"a", "b", "c"} {
				w.mkdir(git(w, repo, "refs", "heads", "box", d))
			}
			lower(t, &maxRefFolders, 2)
		},
		"too many in a ref folder": func(t *testing.T, w *world, repo string) {
			w.repo(repo)
			for _, d := range []string{"a", "b", "c"} {
				w.mkdir(git(w, repo, "refs", "heads", "box", d))
			}
			lower(t, &maxRefEntries, 2)
		},
		"a reftable": func(t *testing.T, w *world, repo string) { w.repo(repo); w.mkdir(git(w, repo, "reftable")) },
		".git is a link": func(t *testing.T, w *world, repo string) {
			w.link(w.repo(filepath.Join(w.home, "g"))+"/.git", git(w, repo))
		},
		"a gitfile to nothing":       func(t *testing.T, w *world, repo string) { w.write(git(w, repo), "gitdir: /nowhere/at/all\n") },
		"a gitfile with other words": func(t *testing.T, w *world, repo string) { w.write(git(w, repo), "hello\n") },
		"a gitfile to no git folder": func(t *testing.T, w *world, repo string) { w.write(git(w, repo), "gitdir: "+w.home+"\n") },
		"a commondir to nothing": func(t *testing.T, w *world, repo string) {
			w.repo(repo)
			w.write(git(w, repo, "commondir"), "nowhere\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			repo := filepath.Join(w.home, "repos", "kit")
			w.skill(filepath.Join(repo, "skills", "far"), "far")
			w.link(filepath.Join(repo, "skills", "far"), filepath.Join(w.home, ".claude", "skills", "far"))
			make(t, w, repo)
			wantMarks(t, w.marks(w.project(), "far"), map[string]bool{"far": true})
		})
	}
}

// With one of the two lists of CuliBox unread a linked skill is refused; a
// file that is still read is marked.
func TestMarkWithAListUnread(t *testing.T) {
	for name, spoil := range map[string]func(w *world){
		"the copies": func(w *world) { w.mkdir(filepath.Join(w.data, "clone-dirs")) },
		"the boxed":  func(w *world) { w.write(filepath.Join(w.data, "boxed-workspaces.json"), "{") },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.skill(filepath.Join(w.home, ".claude", "skills", "own"), "own")
			spoil(w)
			wantMarks(t, w.marks(w.project(), "own"), map[string]bool{"own": true})
		})
	}
}

// lower puts a limit down for one test.
func lower(t *testing.T, limit *int, to int) {
	old := *limit
	*limit = to
	t.Cleanup(func() { *limit = old })
}

// A Mac's disk takes the two Unicode forms of a name, and both cases, for one
// folder: a list that spells it the other way still names it.
func TestMarkFolderSpelledAnotherWay(t *testing.T) {
	const composed, parts = "caf\u00e9", "cafe\u0301"
	for name, c := range map[string]struct{ disk, listed string }{
		"the disk in one form":  {composed, parts},
		"the disk in the other": {parts, composed},
		"another case":          {composed, "CAF\u00c9"},
	} {
		for _, list := range []string{"boxed", "copied"} {
			t.Run(name+", "+list, func(t *testing.T) {
				w := newWorld(t)
				repo := filepath.Join(w.home, "repos", c.disk)
				w.skill(filepath.Join(repo, "skills", "far"), "far")
				w.link(filepath.Join(repo, "skills", "far"), filepath.Join(w.home, ".claude", "skills", "far"))
				listed := filepath.Join(w.home, "repos", c.listed)
				p := w.project()
				if list == "boxed" {
					// It is read all the same: the project's own folder.
					if err := os.Rename(repo, filepath.Join(w.proj, c.disk)); err != nil {
						t.Fatal(err)
					}
					w.skill(filepath.Join(w.proj, c.disk), "z")
					w.link("../../"+c.disk, filepath.Join(w.proj, ".claude", "skills", "z"))
					w.boxedIn(filepath.Join(w.proj, c.listed))
					wantMarks(t, w.marks(p, "z"), map[string]bool{"z": true})
					return
				}
				p.CopiedFrom = []string{listed}
				wantMarks(t, w.marks(p, "far"), map[string]bool{"far": true})
			})
		}
	}
}

// A box that can write a link on the way chooses what is read, though not one
// byte of the file it leads to.
func TestMarkALinkABoxCanTurn(t *testing.T) {
	w := newWorld(t)
	away := filepath.Join(w.home, "repos", "kit", "skills")
	for _, name := range []string{"x", "z"} {
		w.skill(filepath.Join(away, name), name)
	}
	// .claude links to .agents, and .agents, which the box writes, leads away.
	w.link(filepath.Join(away, "x"), filepath.Join(w.proj, ".agents", "skills", "x"))
	w.link("../../.agents/skills/x", filepath.Join(w.proj, ".claude", "skills", "x"))
	// This one only .claude names.
	w.link(filepath.Join(away, "z"), filepath.Join(w.proj, ".claude", "skills", "z"))
	p := w.project()
	wantMarks(t, w.marks(p, "x", "z"), map[string]bool{"x": false, "z": false})
	w.boxedIn(w.proj)
	wantMarks(t, w.marks(p, "x", "z"), map[string]bool{"x": true, "z": false})
}

// Rules files go the same way: the link at the top is held back by the merge,
// the one below it is not.
func TestMarkARulesFileByItsLinks(t *testing.T) {
	w := newWorld(t)
	w.write(filepath.Join(w.proj, ".claude", "rules.md"), "Be short.\n")
	w.link("../.claude/rules.md", filepath.Join(w.proj, "docs", "r.md"))
	w.link("docs/r.md", filepath.Join(w.proj, "CLAUDE.md"))
	p := w.project()
	wantMarks(t, w.marks(p, "none"), map[string]bool{"CLAUDE.md": false})
	p.CopiedFrom = []string{w.proj}
	wantMarks(t, w.marks(p, "none"), map[string]bool{"CLAUDE.md": true})
}

// The folder a project names can be reached through a link a box can write.
func TestMarkAFolderNamedThroughABoxesLink(t *testing.T) {
	w := newWorld(t)
	w.write(filepath.Join(w.proj, "AGENTS.md"), "Ask first.\n")
	other := filepath.Join(w.home, "other")
	w.link(w.proj, filepath.Join(other, "alias"))
	p := w.project()
	p.Folder, p.CopiedFrom = filepath.Join(other, "alias"), []string{w.proj}
	wantMarks(t, w.marks(p, "none"), map[string]bool{"AGENTS.md": false})
	p.CopiedFrom = append(p.CopiedFrom, other)
	wantMarks(t, w.marks(p, "none"), map[string]bool{"AGENTS.md": true})
}

// A person's own skills folder that is a link, and a link in it, where no box
// works; then where one does, or has.
func TestMarkThePersonsLinks(t *testing.T) {
	for name, c := range map[string]struct {
		make func(w *world, dots string, p *Project)
		want bool
	}{
		"no box ever":             {func(w *world, dots string, p *Project) { w.repo(dots, "main") }, false},
		"the folder had box work": {func(w *world, dots string, p *Project) { w.repo(dots, "box/fix") }, true},
		"the folder is copied":    {func(w *world, dots string, p *Project) { p.CopiedFrom = []string{dots} }, true},
		"the folder is boxed":     {func(w *world, dots string, p *Project) { w.boxedIn(dots) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			dots, kit := filepath.Join(w.home, "dots"), filepath.Join(w.home, "repos", "kit", "far")
			w.skill(kit, "far")
			w.repo(filepath.Dir(kit), "main")
			w.link(kit, filepath.Join(dots, "skills", "far"))
			w.link(filepath.Join(dots, "skills"), filepath.Join(w.home, ".claude", "skills"))
			p := w.project()
			c.make(w, dots, &p)
			wantMarks(t, w.marks(p, "far"), map[string]bool{"far": c.want})
		})
	}
}

// A link that lies in a copy a box works on.
func TestMarkALinkInACopy(t *testing.T) {
	w := newWorld(t)
	copyDir, kit := filepath.Join(w.home, "copies", "other"), filepath.Join(w.home, "repos", "kit", "far")
	w.skill(kit, "far")
	w.link(kit, filepath.Join(copyDir, "far"))
	w.link(filepath.Join(copyDir, "far"), filepath.Join(w.home, ".claude", "skills", "far"))
	w.write(filepath.Join(w.data, "clone-dirs"), copyDir+"\n")
	wantMarks(t, w.marks(w.project(), "far"), map[string]bool{"far": true})
}

// chain makes path a link to target through n links in all.
func (w *world) chain(path, target string, n int) {
	w.t.Helper()
	for i := n - 1; i > 0; i-- {
		hop := filepath.Join(w.home, "hops", fmt.Sprint(i))
		w.link(target, hop)
		target = hop
	}
	w.link(target, path)
}

// A chain too long to judge is marked, and one that loops is not read.
func TestMarkALongChainAndALoop(t *testing.T) {
	for n, want := range map[int]bool{maxLinks: false, maxLinks + 1: true} {
		w := newWorld(t)
		kit := filepath.Join(w.home, "repos", "far")
		w.skill(kit, "far")
		w.chain(filepath.Join(w.home, ".claude", "skills", "far"), kit, n)
		wantMarks(t, w.marks(w.project(), "far"), map[string]bool{"far": want})
	}
	w := newWorld(t)
	w.link("loop", filepath.Join(w.home, ".claude", "skills", "loop"))
	w.link("AGENTS.md", filepath.Join(w.proj, "AGENTS.md"))
	in := w.collect(w.project(), "loop")
	if s := skillNamed(t, in, "loop"); s.Text != "" || s.SHA != "" || len(in.Rules) != 0 {
		t.Errorf("a loop was read: %+v, rules %+v", s, in.Rules)
	}
}

// A way that no longer ends where the file was read from was changed in between.
func TestMarkAWayThatMoved(t *testing.T) {
	w := newWorld(t)
	file := w.write(filepath.Join(w.home, "a", "SKILL.md"), "x")
	other := w.write(filepath.Join(w.home, "b", "SKILL.md"), "y")
	r, err := w.c.newReading(context.Background(), w.project())
	if err != nil {
		t.Fatal(err)
	}
	if r.boxMayTurn(file, file) {
		t.Error("a plain file with no link is marked")
	}
	if !r.boxMayTurn(file, other) || !r.boxMayTurn(filepath.Join(w.home, "gone"), file) {
		t.Error("a way that moved, or is gone, is not marked")
	}
}
