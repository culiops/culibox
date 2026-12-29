package skillruns

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/culiops/culibox/internal/clone"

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

	// A repository of its own, boxed in place: still nothing else writes .claude.
	w.repo(w.proj, "main")
	wantMarks(t, w.marks(p, "x", "y"), map[string]bool{"x": true, "y": false})

	// A folder below the one a box works in: its .claude is not the guarded one.
	w.boxedIn(w.home)
	wantMarks(t, w.marks(p, "y"), map[string]bool{"y": true})
}

// A repository a project copies, or once copied: a box's work comes home into it,
// by CuliBox's merge or by the person's own, so nothing in it is out of reach.
func TestMarkCopiedRepository(t *testing.T) {
	want := map[string]bool{"x": true, "y": true, "AGENTS.md": true, "CLAUDE.md": true}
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
		"a repository around": {func(w *world) []string { w.repo(w.home, "box/fix"); return nil }, want},
		"copied and in place": {func(w *world) []string { w.boxedIn(w.proj); return []string{w.proj} }, want},
		"in place, a box ref": {func(w *world) []string { w.boxedIn(w.proj); w.repo(w.proj, "box/fix"); return nil }, want},
		// What the host wrote when work came home stays, with the branches and
		// the project gone.
		"a record of a return": {func(w *world) []string { w.repo(w.proj, "main"); w.imported(w.proj); return nil }, want},
		"a record, no .git":    {func(w *world) []string { w.imported(w.proj); return nil }, want},
		"another one's record": {func(w *world) []string { w.imported(filepath.Join(w.home, "other")); return nil }, never},
		// With no record to be told from, a link is bounded by its repository.
		"the records not read": {func(w *world) []string {
			w.repo(w.proj, "main")
			w.write(filepath.Join(w.data, "clone-imports"), "x")
			return nil
		}, want},
		"another is copied": {func(w *world) []string { return []string{filepath.Join(w.home, "other")} }, never},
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
			w.write(filepath.Join(gitdir, "gitdir"), filepath.Join(w.proj, ".git")+"\n")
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
		"boxed in place":         {func(w *world, repo string, p *Project) { w.boxedIn(repo) }, true},
		"a record of a return":   {func(w *world, repo string, p *Project) { w.imported(repo) }, true},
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

// boxedOnce is each trace that says a box worked on this machine, none of them
// near the file that is read.
var boxedOnce = map[string]func(w *world, p *Project){
	"a folder boxed":           func(w *world, p *Project) { w.boxedIn(filepath.Join(w.home, "elsewhere")) },
	"a repository copied":      func(w *world, p *Project) { p.CopiedFrom = []string{filepath.Join(w.home, "elsewhere")} },
	"a copy made":              func(w *world, p *Project) { w.write(filepath.Join(w.data, "clone-dirs"), w.home+"/copies/a\n") },
	"a record of a return":     func(w *world, p *Project) { w.imported(filepath.Join(w.home, "elsewhere")) },
	"the records not readable": func(w *world, p *Project) { w.write(filepath.Join(w.data, "clone-imports"), "x") },
	// No list names it, but a box's folder is there, or may be.
	"a box's home":            func(w *world, p *Project) { w.mkdir(filepath.Join(w.data, "boxstate", "ab-box-proj")) },
	"a box's conversations":   func(w *world, p *Project) { w.mkdir(w.boxDir(keyB)) },
	"the boxes not readable":  func(w *world, p *Project) { w.write(filepath.Join(w.data, "boxstate"), "x") },
	"the boxes' disk is gone": func(w *world, p *Project) { w.link(filepath.Join(w.root, "gone"), filepath.Join(w.data, "boxstate")) },
}

// What cannot be told is marked, but for a person who never boxed anything.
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
			wantMarks(t, w.marks(w.project(), "far"), map[string]bool{"far": false})
			for trace, leave := range boxedOnce {
				if trace == "the records not readable" {
					continue // the link is refused then: TestMarkAHardLink has it
				}
				t.Run(trace, func(t *testing.T) {
					w := newWorld(t)
					repo := filepath.Join(w.home, "repos", "kit")
					w.skill(filepath.Join(repo, "skills", "far"), "far")
					w.link(filepath.Join(repo, "skills", "far"), filepath.Join(w.home, ".claude", "skills", "far"))
					make(t, w, repo)
					p := w.project()
					leave(w, &p)
					wantMarks(t, w.marks(p, "far"), map[string]bool{"far": true})
				})
			}
		})
	}
}

// A branch of a box that can be read marks, whatever else of the repository
// cannot be, also where no box ever worked by CuliBox's own lists.
func TestMarkARefBesideWhatCannotBeRead(t *testing.T) {
	for name, spoil := range map[string]func(w *world, repo string){
		"a reftable":               func(w *world, repo string) { w.mkdir(filepath.Join(repo, ".git", "reftable")) },
		"refs/heads/box is a link": func(w *world, repo string) { w.link(w.home, filepath.Join(repo, ".git", "refs", "heads", "box")) },
		"a worktree that is gone": func(w *world, repo string) {
			w.write(filepath.Join(repo, ".git", "worktrees", "old", "gitdir"), "/nowhere/at/all/.git\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.skill(filepath.Join(w.proj, ".claude", "skills", "x"), "x")
			w.repo(w.proj, "main")
			spoil(w, w.proj)
			wantMarks(t, w.marks(w.project(), "x"), map[string]bool{"x": false})
			w.packed(w.proj, "main", "box/fix")
			wantMarks(t, w.marks(w.project(), "x"), map[string]bool{"x": true})
		})
	}
}

// With one of the two lists of CuliBox unread a linked skill is refused; a
// file that is still read is marked.
func TestMarkWithAListUnread(t *testing.T) {
	for name, spoil := range map[string]func(w *world){
		"the copies": func(w *world) { w.mkdir(filepath.Join(w.data, "clone-dirs")) },
		"the boxed":  func(w *world) { w.write(filepath.Join(w.data, "boxed-workspaces.json"), "{") },
		// No list, but it tells of boxes too.
		"the records": func(w *world) { w.write(filepath.Join(w.data, "clone-imports"), "x") },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.skill(filepath.Join(w.home, ".claude", "skills", "own"), "own")
			spoil(w)
			wantMarks(t, w.marks(w.project(), "own"), map[string]bool{"own": true})
		})
	}
}

// imported writes what the host writes when a box's work comes home into dir.
func (w *world) imported(dir string) {
	w.t.Helper()
	w.mkdir(dir)
	if err := clone.AppendImported(w.data, dir, []string{strings.Repeat("c", 40)}); err != nil {
		w.t.Fatal(err)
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

// private is a SKILL.md of the person's that nobody links to; its words must not
// get into anything.
const privateWords = "made-up-private-words"

func (w *world) private() string {
	w.t.Helper()
	return w.write(filepath.Join(w.home, "private", "SKILL.md"), skillFile("x", privateWords))
}

// wantRefused says the skill was found and not read, and that no word of the
// private file got anywhere.
func wantRefused(t *testing.T, in Input, name string) {
	t.Helper()
	if s := skillNamed(t, in, name); s.Text != "" || s.SHA != "" || s.Place != "" {
		t.Errorf("%s: %+v, want it refused", name, s)
	}
	wantLine(t, in, name, "not read")
	if b, err := json.Marshal(in); err != nil || strings.Contains(string(b), privateWords) {
		t.Errorf("the private words are in the input: %s %v", b, err)
	}
}

// A box that can write a link would choose which file of the disk is read and
// put into a prompt: it may only lead inside what that box works in.
func TestABoxesLinkIsNotFollowedOut(t *testing.T) {
	for name, c := range map[string]struct {
		make func(w *world, private string, p *Project)
	}{
		"in place, straight": {func(w *world, private string, p *Project) {
			w.boxedIn(w.proj)
			w.link(private, filepath.Join(w.proj, ".agents", "skills", "x", "SKILL.md"))
		}},
		"in place, two links": {func(w *world, private string, p *Project) {
			w.boxedIn(w.proj)
			hop := filepath.Join(w.proj, "hop")
			w.link(private, hop)
			w.link(hop, filepath.Join(w.proj, ".agents", "skills", "x", "SKILL.md"))
		}},
		"a copied repository": {func(w *world, private string, p *Project) {
			p.CopiedFrom = []string{w.proj}
			w.link(filepath.Dir(private), filepath.Join(w.proj, ".agents", "skills", "x"))
		}},
		// The home folder is a repository; a project below it that is none
		// stays the bound.
		"the home is a repository": {func(w *world, private string, p *Project) {
			w.repo(w.home, "main")
			w.boxedIn(w.proj)
			w.link(private, filepath.Join(w.proj, ".agents", "skills", "x", "SKILL.md"))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			p := w.project()
			c.make(w, w.private(), &p)
			w.link("../../.agents/skills/x", filepath.Join(w.proj, ".claude", "skills", "x"))
			wantRefused(t, w.collect(p, "x"), "x")
		})
	}
}

// Inside the folder the box works in, or its repository, the link is followed
// and the file marked; a link no box can write leads where it likes.
func TestABoxesLinkInside(t *testing.T) {
	w := newWorld(t)
	w.skill(filepath.Join(w.proj, ".agents", "skills", "x"), "x")
	w.link("../../.agents/skills/x", filepath.Join(w.proj, ".claude", "skills", "x"))
	// The person's own choice: .claude is read-only to an in-place box.
	w.link(filepath.Dir(w.private()), filepath.Join(w.proj, ".claude", "skills", "z"))
	p := w.project()
	wantMarks(t, w.marks(p, "x", "z"), map[string]bool{"x": false, "z": false})
	w.boxedIn(w.proj)
	wantMarks(t, w.marks(p, "x", "z"), map[string]bool{"x": true, "z": false})

	// A box working in a folder of a repository has that folder alone.
	sub := filepath.Join(w.proj, "sub")
	w.repo(w.proj, "main")
	w.write(filepath.Join(w.proj, "docs", "far", "SKILL.md"), skillFile("far", privateWords))
	w.link(filepath.Join(w.proj, "docs", "far"), filepath.Join(sub, "far"))
	w.link(filepath.Join(sub, "far"), filepath.Join(w.home, ".claude", "skills", "far"))
	w.boxedIn(sub)
	wantRefused(t, w.collect(p, "far"), "far")
}

// A link a box can write is bounded by the folder that box works in, and by the
// nearest repository when that is less, never by the home folder or one above
// it. A file inside the bound is read, and nothing takes its mark away.
func TestABoxesLinkIsBounded(t *testing.T) {
	for name, c := range map[string]struct {
		folder string // of the project, below the home
		make   func(w *world, folder string, p *Project)
	}{
		"a boxed folder of a repository": {"mono/sub", func(w *world, folder string, p *Project) {
			w.repo(filepath.Dir(folder), "main")
			w.boxedIn(folder)
		}},
		"a boxed folder of a copied repository": {"mono/sub", func(w *world, folder string, p *Project) {
			p.CopiedFrom = []string{w.repo(filepath.Dir(folder), "box/fix")}
			w.boxedIn(folder)
		}},
		"a repository in a boxed folder": {"work/clienta", func(w *world, folder string, p *Project) {
			w.repo(folder, "box/fix")
			w.boxedIn(filepath.Dir(folder))
		}},
		"a repository in a copied one": {"work/clienta", func(w *world, folder string, p *Project) {
			w.repo(folder, "box/fix")
			p.CopiedFrom = []string{w.repo(filepath.Dir(folder), "main")}
		}},
		"a repository in one with a box ref": {"work/clienta", func(w *world, folder string, p *Project) {
			w.repo(folder, "main")
			w.repo(filepath.Dir(folder), "box/fix")
		}},
		// A box may have made it: it bounds its own links and is marked as before.
		"a .git file in a boxed folder": {"work/clienta", func(w *world, folder string, p *Project) {
			w.write(filepath.Join(folder, ".git"), "gitdir: /nowhere\n")
			w.boxedIn(filepath.Dir(folder))
		}},
		"the home is boxed":      {"proj", func(w *world, folder string, p *Project) { w.boxedIn(w.home) }},
		"the folder above it is": {"proj", func(w *world, folder string, p *Project) { w.boxedIn(filepath.Dir(w.home)) }},
		"the home is copied":     {"proj", func(w *world, folder string, p *Project) { p.CopiedFrom = []string{w.home} }},
		"the home has a box ref": {"proj", func(w *world, folder string, p *Project) { w.repo(w.home, "box/fix") }},
		"the home has a record":  {"proj", func(w *world, folder string, p *Project) { w.imported(w.home) }},
		"the home's .git leads away": {"proj", func(w *world, folder string, p *Project) {
			w.write(filepath.Join(w.home, ".git"), "x")
			w.imported(w.proj)
		}},
		"a repository in a boxed home": {"proj", func(w *world, folder string, p *Project) { w.repo(folder, "main"); w.boxedIn(w.home) }},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			folder := filepath.Join(w.home, filepath.FromSlash(c.folder))
			w.write(filepath.Join(filepath.Dir(folder), "private", "SKILL.md"), skillFile("out", privateWords))
			w.link("../../../private", filepath.Join(folder, ".agents", "skills", "out"))
			w.skill(filepath.Join(folder, "docs"), "in")
			w.link("../../docs", filepath.Join(folder, ".agents", "skills", "in"))
			for _, n := range []string{"in", "out"} {
				w.link("../../.agents/skills/"+n, filepath.Join(folder, ".claude", "skills", n))
			}
			w.write(filepath.Join(folder, "AGENTS.md"), "Ask first.\n") // no link on the way
			p := w.project()
			p.Folder = folder
			c.make(w, folder, &p)
			wantMarks(t, w.marks(p, "in"), map[string]bool{"in": true, "AGENTS.md": true})
			wantRefused(t, w.collect(p, "out"), "out")
		})
	}
}

// A link lying in the home folder itself has nothing below the home to be
// bounded by.
func TestALinkInABoxedHomeIsNotFollowed(t *testing.T) {
	w := newWorld(t)
	w.link(filepath.Dir(w.private()), filepath.Join(w.home, "x"))
	w.link(filepath.Join(w.home, "x"), filepath.Join(w.proj, ".claude", "skills", "x"))
	w.repo(w.proj, "main")
	p := w.project()
	wantMarks(t, w.marks(p, "x"), map[string]bool{"x": false})
	w.repo(w.home, "box/fix")
	wantRefused(t, w.collect(p, "x"), "x")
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

// A rules file that is a link a box can write stays inside what that box works
// in.
func TestABoxesRulesLinkIsNotFollowedOut(t *testing.T) {
	w := newWorld(t)
	sub := filepath.Join(w.proj, "sub")
	w.write(filepath.Join(w.proj, "notes.md"), privateWords+"\n")
	w.link("../notes.md", filepath.Join(sub, "r.md"))
	w.link("sub/r.md", filepath.Join(w.proj, "CLAUDE.md"))
	w.boxedIn(sub)
	in := w.collect(w.project(), "none")
	if len(in.Rules) != 0 || strings.Contains(fmt.Sprint(in), privateWords) {
		t.Errorf("rules %+v", in.Rules)
	}
	wantLine(t, in, "CLAUDE.md", "not read")
}

func TestMarkAFolderNamedThroughABoxesLink(t *testing.T) {
	w := newWorld(t)
	w.write(filepath.Join(w.proj, "AGENTS.md"), "Ask first.\n")
	other := filepath.Join(w.home, "other")
	w.link(w.proj, filepath.Join(other, "alias"))
	p := w.project()
	p.Folder, p.CopiedFrom = filepath.Join(other, "alias"), []string{w.proj}
	wantMarks(t, w.marks(p, "none"), map[string]bool{"AGENTS.md": true})
	p.CopiedFrom = nil
	wantMarks(t, w.marks(p, "none"), map[string]bool{"AGENTS.md": false})
	// A box in other can point the alias at any folder.
	p.CopiedFrom = []string{other}
	in := w.collect(p, "none")
	if len(in.Rules) != 0 {
		t.Errorf("rules %+v", in.Rules)
	}
	wantLine(t, in, "AGENTS.md", "not read")
}

func TestMarkThePersonsLinks(t *testing.T) {
	for name, c := range map[string]struct {
		make func(w *world, dots string, p *Project)
		read bool // else refused: the link a box can write leads out of dots
	}{
		"no box ever":             {func(w *world, dots string, p *Project) { w.repo(dots, "main") }, true},
		"the folder had box work": {func(w *world, dots string, p *Project) { w.repo(dots, "box/fix") }, false},
		"the folder is copied":    {func(w *world, dots string, p *Project) { p.CopiedFrom = []string{dots} }, false},
		"the folder is boxed":     {func(w *world, dots string, p *Project) { w.boxedIn(dots) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			dots, kit := filepath.Join(w.home, "dots"), filepath.Join(w.home, "repos", "kit", "far")
			w.write(filepath.Join(kit, "SKILL.md"), skillFile("far", privateWords))
			w.repo(filepath.Dir(kit), "main")
			w.link(kit, filepath.Join(dots, "skills", "far"))
			w.link(filepath.Join(dots, "skills"), filepath.Join(w.home, ".claude", "skills"))
			p := w.project()
			c.make(w, dots, &p)
			if c.read {
				wantMarks(t, w.marks(p, "far"), map[string]bool{"far": false})
				return
			}
			wantRefused(t, w.collect(p, "far"), "far")
		})
	}
}

func TestMarkALinkInACopy(t *testing.T) {
	w := newWorld(t)
	copyDir, kit := filepath.Join(w.home, "copies", "other"), filepath.Join(w.home, "repos", "kit", "far")
	w.write(filepath.Join(kit, "SKILL.md"), skillFile("far", privateWords))
	w.link(kit, filepath.Join(copyDir, "far"))
	w.link(filepath.Join(copyDir, "far"), filepath.Join(w.home, ".claude", "skills", "far"))
	w.write(filepath.Join(w.data, "clone-dirs"), copyDir+"\n")
	wantRefused(t, w.collect(w.project(), "far"), "far")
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

// A chain too long to judge, or one that loops, is not read.
func TestMarkALongChainAndALoop(t *testing.T) {
	for n, read := range map[int]bool{maxLinks: true, maxLinks + 1: false} {
		w := newWorld(t)
		kit := filepath.Join(w.home, "repos", "far")
		w.write(filepath.Join(kit, "SKILL.md"), skillFile("far", privateWords))
		w.chain(filepath.Join(w.home, ".claude", "skills", "far"), kit, n)
		if read {
			wantMarks(t, w.marks(w.project(), "far"), map[string]bool{"far": false})
			continue
		}
		wantRefused(t, w.collect(w.project(), "far"), "far")
	}
	w := newWorld(t)
	w.link("loop", filepath.Join(w.home, ".claude", "skills", "loop"))
	w.link("AGENTS.md", filepath.Join(w.proj, "AGENTS.md"))
	in := w.collect(w.project(), "loop")
	if s := skillNamed(t, in, "loop"); s.Text != "" || s.SHA != "" || len(in.Rules) != 0 {
		t.Errorf("a loop was read: %+v, rules %+v", s, in.Rules)
	}
}

func TestMarkAWayThatMoved(t *testing.T) {
	w := newWorld(t)
	file := w.write(filepath.Join(w.home, "a", "SKILL.md"), "x")
	other := w.write(filepath.Join(w.home, "b", "SKILL.md"), "y")
	r, err := w.c.newReading(context.Background(), w.project())
	if err != nil {
		t.Fatal(err)
	}
	if turned, ok := r.boxTurn(file, file); turned || !ok {
		t.Error("a plain file with no link is judged turned")
	}
	for name, got := range map[string][2]string{"moved": {file, other}, "gone": {filepath.Join(w.home, "gone"), file}} {
		if turned, ok := r.boxTurn(got[0], got[1]); !turned || ok {
			t.Errorf("%s: turned %v, ok %v", name, turned, ok)
		}
	}
}

// With the time gone nothing is called safe: a file is marked, and a link is not
// followed.
func TestMarkWithNoTimeLeft(t *testing.T) {
	w := newWorld(t)
	file := w.write(filepath.Join(w.home, "a", "SKILL.md"), "x")
	link := filepath.Join(w.home, "l")
	w.link(file, link)
	r, err := w.c.newReading(context.Background(), w.project())
	if err != nil {
		t.Fatal(err)
	}
	if r.boxMayWrite(file) {
		t.Error("marked with time left")
	}
	r.deadline = r.now.Add(-time.Second)
	if _, ok := r.boxTurn(link, file); ok || !r.boxMayWrite(file) {
		t.Errorf("a link followed %v, or a file unmarked, with no time left", ok)
	}
}

// A second name of the same file can be anywhere a box writes, where one ever
// did.
func TestMarkAHardLink(t *testing.T) {
	linked := func(t *testing.T) *world {
		w := newWorld(t)
		file := filepath.Join(w.home, ".claude", "skills", "own", "SKILL.md")
		w.skill(filepath.Dir(file), "own")
		if err := os.Link(file, filepath.Join(w.home, "second-name")); err != nil {
			t.Fatal(err)
		}
		return w
	}
	w := linked(t)
	wantMarks(t, w.marks(w.project(), "own"), map[string]bool{"own": false})
	unread := map[string]func(w *world, p *Project){
		"the copies not readable": func(w *world, p *Project) { w.mkdir(filepath.Join(w.data, "clone-dirs")) },
		"the boxed not readable":  func(w *world, p *Project) { w.write(filepath.Join(w.data, "boxed-workspaces.json"), "{") },
	}
	for _, traces := range []map[string]func(w *world, p *Project){boxedOnce, unread} {
		for name, leave := range traces {
			t.Run(name, func(t *testing.T) {
				w := linked(t)
				p := w.project()
				leave(w, &p)
				wantMarks(t, w.marks(p, "own"), map[string]bool{"own": true})
			})
		}
	}
}

// A second worktree shares the repository: what counts for one counts for all.
func TestMarkByAnotherWorktree(t *testing.T) {
	for name, c := range map[string]struct {
		make func(w *world, main, second string, p *Project)
		read string // the worktree the skill is in: "main" or "second"
		want bool
	}{
		"nothing":                {func(w *world, main, second string, p *Project) {}, "second", false},
		"the main one is copied": {func(w *world, main, second string, p *Project) { p.CopiedFrom = []string{main} }, "second", true},
		"the second is copied":   {func(w *world, main, second string, p *Project) { p.CopiedFrom = []string{second} }, "main", true},
		"a record of the main":   {func(w *world, main, second string, p *Project) { w.imported(main) }, "second", true},
		"a record of the second": {func(w *world, main, second string, p *Project) { w.imported(second) }, "main", true},
		"the main one is boxed":  {func(w *world, main, second string, p *Project) { w.boxedIn(main) }, "second", true},
		"the second is boxed":    {func(w *world, main, second string, p *Project) { w.boxedIn(second) }, "main", true},
		// A box in a folder of the main one writes that folder alone.
		"a folder of the main is boxed": {func(w *world, main, second string, p *Project) {
			w.mkdir(filepath.Join(main, "sub"))
			w.boxedIn(filepath.Join(main, "sub"))
		}, "second", false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			main, second := filepath.Join(w.home, "main"), filepath.Join(w.home, "second")
			w.repo(main, "main")
			gitdir := filepath.Join(main, ".git", "worktrees", "second")
			w.write(filepath.Join(gitdir, "HEAD"), "ref: refs/heads/other\n")
			w.write(filepath.Join(gitdir, "commondir"), "../..\n")
			w.write(filepath.Join(gitdir, "gitdir"), filepath.Join(second, ".git")+"\n")
			w.write(filepath.Join(second, ".git"), "gitdir: "+gitdir+"\n")
			dir := map[string]string{"main": main, "second": second}[c.read]
			w.skill(filepath.Join(dir, "skills", "far"), "far")
			w.link(filepath.Join(dir, "skills", "far"), filepath.Join(w.home, ".claude", "skills", "far"))
			p := w.project()
			c.make(w, main, second, &p)
			wantMarks(t, w.marks(p, "far"), map[string]bool{"far": c.want})
		})
	}
}

// What the lists say needs no look at any repository.
func TestMarkByTheListsReadsNoRefs(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.proj, ".agents", "skills", "x")
	w.skill(dir, "x")
	w.repo(dir)
	w.packed(dir, "main")
	w.link("../../.agents/skills/x", filepath.Join(w.proj, ".claude", "skills", "x"))
	w.boxedIn(w.proj)
	r, err := w.c.newReading(context.Background(), w.project())
	if err != nil {
		t.Fatal(err)
	}
	if !r.boxMayWrite(filepath.Join(dir, "SKILL.md")) || r.refBytes != 0 {
		t.Errorf("marked by the lists, yet %d bytes of packed-refs were read", r.refBytes)
	}
}

// However many repositories lie on the way, a bounded amount of them is read.
func TestMarkRefsReadInAllAreBounded(t *testing.T) {
	w := newWorld(t)
	var dirs []string
	for _, n := range []string{"a", "b", "c"} {
		dir := filepath.Join(w.home, n)
		w.repo(dir)
		w.packed(dir, "main")
		dirs = append(dirs, filepath.Join(dir, "SKILL.md"))
		w.write(dirs[len(dirs)-1], "x")
	}
	w.boxedIn(filepath.Join(w.home, "elsewhere"))
	lower(t, &maxRefBytes, 250)
	r, err := w.c.newReading(context.Background(), w.project())
	if err != nil {
		t.Fatal(err)
	}
	got := []bool{r.boxMayWrite(dirs[0]), r.boxMayWrite(dirs[1]), r.boxMayWrite(dirs[2]), r.boxMayWrite(dirs[0])}
	if !slices.Equal(got, []bool{false, false, true, false}) || r.refBytes > 250 {
		t.Errorf("marks %v after %d bytes", got, r.refBytes)
	}
}

// A repository with a great many worktrees does not hold up a reading whose time
// is over.
func TestMarkManyWorktreesStopInTime(t *testing.T) {
	w := newWorld(t)
	w.repo(w.proj, "main")
	const many = 200
	for i := range many {
		n := fmt.Sprint("w", i)
		w.write(filepath.Join(w.proj, ".git", "worktrees", n, "gitdir"), filepath.Join(w.home, n, ".git")+"\n")
	}
	w.boxedIn(filepath.Join(w.home, "elsewhere"))
	r, err := w.c.newReading(context.Background(), w.project())
	if err != nil {
		t.Fatal(err)
	}
	// The time runs out at the tenth look at the clock, then at each later one.
	for _, left := range []int{10, many + 20} {
		r.records, r.repos = map[string]gitRepo{}, map[string]gitRepo{}
		looks := 0
		r.c.Now = func() time.Time {
			if looks++; looks > left {
				return r.deadline.Add(time.Second)
			}
			return r.now
		}
		marked := r.boxMayWrite(filepath.Join(w.proj, "SKILL.md"))
		if !marked || len(r.records) > 50 || looks > left+5 {
			t.Errorf("time for %d looks: marked %v, %d looks at the clock, %d records looked up", left, marked, looks, len(r.records))
		}
	}
}

// An app's step boxes work in folders of their own and none of the person's: a
// person whose only boxes were those never boxed anything.
func TestMarkAStepBoxIsNoBoxOfThePersons(t *testing.T) {
	w := newWorld(t)
	w.mkdir(filepath.Join(w.data, "boxstate", ".appsteps", "0123456789abcdef"))
	w.mkdir(filepath.Join(w.data, "boxstate", ".conversations"))
	w.repo(w.proj, "main")
	w.mkdir(filepath.Join(w.proj, ".git", "reftable"))
	w.skill(filepath.Join(w.proj, ".claude", "skills", "x"), "x")
	wantMarks(t, w.marks(w.project(), "x"), map[string]bool{"x": false})
}
