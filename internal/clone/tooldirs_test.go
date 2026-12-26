package clone

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
)

func TestToolRule(t *testing.T) {
	t.Parallel()
	base := resolvedDir(t.TempDir())
	of := filepath.Join(base, "work", "repo")
	for _, d := range []string{filepath.Join(of, "tools", "deep"), filepath.Join(base, "work", "other", "tools")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(filepath.Join(base, "work"), link); err != nil {
		t.Skip("no symlinks")
	}
	in := func(rel string) string { return filepath.Join(of, filepath.FromSlash(rel)) }
	for _, c := range []struct {
		name string
		of   string
		dirs []string
		deny []string
		pass []string
	}{
		{"no folders", of, nil, nil, []string{"tools/x", "a.txt"}},
		{"the repository", of, []string{of}, []string{"a.txt", "tools/x"}, nil},
		{"above the repository", of, []string{filepath.Join(base, "work")}, []string{"a.txt", "tools/x"}, nil},
		{"the root", of, []string{"/"}, []string{"a.txt"}, nil},
		{"a sub-folder", of, []string{in("tools")}, []string{"tools/x", "tools/deep/x", "tools"},
			[]string{"tools-x/a", "tools.md", "sub/tools/x", "a.txt"}},
		// A file or link in place of a parent sends the folder's path elsewhere.
		{"two levels down", of, []string{in("tools/deep")}, []string{"tools/deep/x", "tools/deep", "tools"},
			[]string{"tools/x", "tools/deeper/x"}},
		{"a case variant", of, []string{in("tools")}, []string{"Tools/x", "TOOLS/deep/x"}, nil},
		{"the repository in another case", of, []string{filepath.Join(base, "Work", "Repo", "tools")}, []string{"tools/x"}, []string{"a.txt"}},
		{"clone_of through a link", filepath.Join(link, "repo"), []string{in("tools")}, []string{"tools/x"}, []string{"a.txt"}},
		{"the folder through a link", of, []string{filepath.Join(link, "repo", "tools")}, []string{"tools/x"}, []string{"a.txt"}},
		// The branch checked out now may not have the folder: a merge would make it.
		{"a folder that is not there", filepath.Join(link, "repo"), []string{in("gone/bin")}, []string{"gone/bin/x"}, []string{"gone/x"}},
		{"another repository", of, []string{filepath.Join(base, "work", "other", "tools"), filepath.Join(base, "work", "repo2")}, nil, []string{"tools/x", "a.txt"}},
		{"several", of, []string{filepath.Join(base, "work", "other"), in("tools"), in("bin")}, []string{"tools/x", "bin/x"}, []string{"a.txt"}},
		{"not a path", of, []string{"", "tools"}, nil, []string{"tools/x", "a.txt"}},
	} {
		r := newToolRule(c.of, c.dirs)
		for _, p := range c.deny {
			if !r.denied(foldComps(p)) {
				t.Errorf("%s: %s passes, want denied", c.name, p)
			}
		}
		for _, p := range c.pass {
			if r.denied(foldComps(p)) {
				t.Errorf("%s: %s is denied, want it to pass", c.name, p)
			}
		}
	}
}

// The same directory under another path (a bind mount, macOS's
// /System/Volumes/Data): no string compare matches, its identity does.
func TestToolRuleSameDirectory(t *testing.T) {
	t.Parallel()
	base := resolvedDir(t.TempDir())
	of := filepath.Join(base, "work", "repo")
	if err := os.MkdirAll(filepath.Join(of, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	// /data<p> is p, as a second mount of the disk shows it.
	stat := func(p string) (fs.FileInfo, error) {
		if r, ok := strings.CutPrefix(p, "/data"); ok {
			p = r
		}
		return os.Stat(p)
	}
	r := toolRuleWith(of, []string{"/data" + of + "/tools", "/data" + of + "/gone/bin"}, stat, box.ToolReads)
	if !r.denied(foldComps("tools/x")) || !r.denied(foldComps("gone/bin/x")) || r.denied(foldComps("a.txt")) {
		t.Errorf("rule = %+v, want tools and gone/bin and nothing else", r)
	}
	if r := toolRuleWith(of, []string{"/data" + base + "/work"}, stat, box.ToolReads); !r.denied(foldComps("a.txt")) {
		t.Errorf("rule = %+v, want every path: the folder holds the repository", r)
	}
	if r := toolRuleWith(of, []string{"/data" + base + "/other"}, stat, box.ToolReads); r.denied(foldComps("a.txt")) {
		t.Errorf("rule = %+v, want nothing", r)
	}
}

func symlink(t *testing.T, target, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Skip("no symlinks")
	}
}

// A program of the folder that is a link to a file of the repository runs that
// file: what the direct entries lead to is held back too.
func TestToolRuleLinkedPrograms(t *testing.T) {
	t.Parallel()
	base := resolvedDir(t.TempDir())
	of, bin := filepath.Join(base, "repo"), filepath.Join(base, "bin")
	for _, d := range []string{filepath.Join(of, "src"), filepath.Join(of, "lib"), filepath.Join(bin, "deep")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	symlink(t, "../src/deploy.sh", filepath.Join(of, "tools", "deploy")) // not there yet: a merge would make it
	symlink(t, filepath.Join(of, "cur", "run"), filepath.Join(bin, "run"))
	symlink(t, "v1", filepath.Join(of, "cur")) // a link on the way
	symlink(t, "../repo/lib", filepath.Join(bin, "lib"))
	symlink(t, base, filepath.Join(bin, "above"))
	symlink(t, "../../repo/only-deep", filepath.Join(bin, "deep", "x"))

	r := newToolRule(of, []string{filepath.Join(of, "tools"), bin})
	if r.err != nil {
		t.Fatal(r.err)
	}
	for _, p := range []string{"src/deploy.sh", "src", "v1/run", "cur", "lib/x", "tools/deploy"} {
		if !r.denied(foldComps(p)) {
			t.Errorf("%s passes, want denied", p)
		}
	}
	// A folder's link to a place that holds the repository is not a program, and
	// deeper links are not followed.
	for _, p := range []string{"src/other.sh", "v1/other", "only-deep", "a.txt"} {
		if r.denied(foldComps(p)) {
			t.Errorf("%s is denied, want it to pass", p)
		}
	}
	if r := newToolRule(of, []string{bin}); r.denied(foldComps("src/deploy.sh")) {
		t.Error("src/deploy.sh is denied by a folder that has no link to it")
	}
}

// overfill puts one entry more in dir than a program folder is read for.
func overfill(t *testing.T, dir string) {
	t.Helper()
	for i := range toolEntriesMax + 1 {
		writeMode(t, filepath.Join(dir, fmt.Sprint(i)), "")
	}
}

func TestToolRuleUnreadableFolder(t *testing.T) {
	t.Parallel()
	base := resolvedDir(t.TempDir())
	of, bin := filepath.Join(base, "repo"), filepath.Join(base, "bin")
	for _, d := range []string{of, bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	overfill(t, bin)
	if err := os.Remove(filepath.Join(bin, "0")); err != nil {
		t.Fatal(err)
	}
	if r := newToolRule(of, []string{bin, filepath.Join(base, "gone")}); r.err != nil {
		t.Errorf("%d entries and a missing folder: %v, want no error", toolEntriesMax, r.err)
	}
	overfill(t, bin)
	if r := newToolRule(of, []string{bin}); r.err == nil || !strings.Contains(r.err.Error(), bin) {
		t.Errorf("past the cap: err = %v, want one that names the folder", r.err)
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	// A folder, and one a program's link runs through, that this user cannot read.
	locked := filepath.Join(base, "locked")
	if err := os.MkdirAll(filepath.Join(locked, "in"), 0o755); err != nil {
		t.Fatal(err)
	}
	symlink(t, "../locked/in/run", filepath.Join(base, "links", "run"))
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	for _, d := range []string{locked, filepath.Join(base, "links")} {
		if r := newToolRule(of, []string{d}); r.err == nil || !strings.Contains(r.err.Error(), d) {
			t.Errorf("%s: err = %v, want one that names the folder", d, r.err)
		}
	}
}

// A folder that is gone, with a file in its place or above it, and a link that
// leads nowhere stop nothing else: what is known is held back and the rule goes
// on to the next link and the next folder.
func TestToolRuleGoneFolderAndLostLinks(t *testing.T) {
	t.Parallel()
	base := resolvedDir(t.TempDir())
	of, bin := filepath.Join(base, "repo"), filepath.Join(base, "bin")
	for _, d := range []string{filepath.Join(of, "src"), bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{filepath.Join(of, "tools"), filepath.Join(of, "file")} {
		if err := os.WriteFile(f, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	symlink(t, "loop-b", filepath.Join(of, "loop-a"))
	symlink(t, "loop-a", filepath.Join(of, "loop-b"))
	symlink(t, "../repo/loop-a", filepath.Join(bin, "a-loop"))
	symlink(t, "../repo/file/run", filepath.Join(bin, "b-through-a-file"))
	symlink(t, "../repo/src/deploy.sh", filepath.Join(bin, "c-deploy"))

	gone := []string{filepath.Join(of, "tools"), filepath.Join(of, "tools", "deep")}
	r := newToolRule(of, append(gone, bin))
	if r.err != nil {
		t.Fatalf("err = %v, want none", r.err)
	}
	// A merge that makes a folder of the file puts its own program behind the
	// link, so the file and the path under it are held back too.
	for _, p := range []string{"tools", "tools/x", "tools/deep/x", "loop-a", "loop-b", "file", "file/run", "src/deploy.sh"} {
		if !r.denied(foldComps(p)) {
			t.Errorf("%s passes, want denied", p)
		}
	}
	for _, p := range []string{"src/other.sh", "file/other", "loop-c", "a.txt"} {
		if r.denied(foldComps(p)) {
			t.Errorf("%s is denied, want it to pass", p)
		}
	}
}

func TestDocsHomeSkipsToolFolder(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	writeMode(t, filepath.Join(f.of, ".gitignore"), "tools/data/\nnotes/\n")
	f.box("tools/data/hosts.csv", "h\n")
	f.box("notes/x.md", "n\n")
	f.toolDirs = []string{filepath.Join(f.of, "tools")}
	res := f.run()
	wantCounts(t, res, 1, 0, 0, 1)
	if res.HostLoadedWhere != "tools/" {
		t.Errorf("HostLoadedWhere = %q, want tools/", res.HostLoadedWhere)
	}
	if _, ok := f.read("tools/data/hosts.csv"); ok {
		t.Error("a box's file landed in a program folder")
	}
	if got, _ := f.read("notes/x.md"); got != "n\n" {
		t.Errorf("notes/x.md = %q, want it home", got)
	}
	wantCounts(t, f.run(), 0, 0, 0, 0) // said once
	// A doc that came home before its folder was added: a later version stays in the clone.
	f.toolDirs = append(f.toolDirs, filepath.Join(f.of, "notes"))
	f.box("notes/x.md", "changed by the box\n")
	wantCounts(t, f.run(), 0, 0, 0, 1)
	if got, _ := f.read("notes/x.md"); got != "n\n" {
		t.Errorf("notes/x.md = %q, want the copy left as it was", got)
	}
}

func TestDocsHomeToolFolderIsTheRepository(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.toolDirs = []string{f.of}
	f.box("docs/handover/x.md", "x\n")
	f.box("out/y.csv", "y\n")
	wantCounts(t, f.run(), 0, 0, 0, 2)
	for _, p := range []string{"docs/handover/x.md", "out/y.csv"} {
		if _, ok := f.read(p); ok {
			t.Errorf("%s came home", p)
		}
	}
}

// A doc a program folder links to, and a folder that cannot be read.
func TestDocsHomeToolFolderLinks(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	bin := filepath.Join(filepath.Dir(f.of), "bin")
	symlink(t, filepath.Join(f.of, "out", "hosts.csv"), filepath.Join(bin, "hosts"))
	f.toolDirs = []string{bin}
	f.box("out/hosts.csv", "h\n")
	f.box("out/x.md", "x\n")
	wantCounts(t, f.run(), 1, 0, 0, 1)
	if _, ok := f.read("out/hosts.csv"); ok {
		t.Error("a file a program folder links to came home")
	}

	symlink(t, "loop", filepath.Join(bin, "loop"))
	f.box("out/z.md", "z\n")
	wantCounts(t, f.run(), 1, 0, 0, 0) // a link that loops stops nothing

	overfill(t, bin)
	f.box("out/y.md", "y\n")
	res := DocsHome(context.Background(), f.rec, DocsRequest{Of: f.of, Dir: f.dir, DataDir: f.data, Home: f.home, ToolDirs: f.toolDirs})
	if !strings.Contains(res.Error, bin) || res.Copied != 0 {
		t.Errorf("result = %+v, want an error that names the folder and nothing copied", res)
	}
	if _, ok := f.read("out/y.md"); ok {
		t.Error("a doc came home though the folder could not be read")
	}
}

// The second name docs home tries when the first is taken is asked too.
func TestDocsHomeAltNameToolFolder(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("out/x.md", "from a\n")
	wantCounts(t, f.run(), 1, 0, 0, 0)
	other := filepath.Join(filepath.Dir(f.dir), "box-b")
	writeMode(t, filepath.Join(other, "out", "x.md"), "from b\n")
	f.toolDirs = []string{filepath.Join(f.of, "out", "x.box-b.md")}
	wantCounts(t, f.runDir(other), 0, 1, 0, 0)
	if _, ok := f.read("out/x.box-b.md"); ok {
		t.Error("the second name landed at a program folder's path")
	}
}

// commitRunnable commits rel with mode 0755 on the checked-out branch.
func (x *mergeFx) commitRunnable(rel, body string) {
	x.t.Helper()
	x.write(rel, body)
	if err := os.Chmod(filepath.Join(x.of, filepath.FromSlash(rel)), 0o755); err != nil {
		x.t.Fatal(err)
	}
	fixtureGit(x.t, x.of, "add", "--", rel)
	fixtureGit(x.t, x.of, "commit", "-q", "-m", rel)
}

// boxRunnable is commitRunnable on box/<br>, from the host branch.
func (x *mergeFx) boxRunnable(rel, body string) {
	x.t.Helper()
	fixtureGit(x.t, x.of, "checkout", "-q", "-b", "side")
	x.commitRunnable(rel, body)
	fixtureGit(x.t, x.of, "update-ref", "refs/heads/box/"+x.br, x.out("rev-parse", "HEAD"))
	fixtureGit(x.t, x.of, "checkout", "-q", x.br)
	fixtureGit(x.t, x.of, "branch", "-q", "-D", "side")
}

func (x *mergeFx) runTools(a *auditRec, dirs ...string) *MergeResult {
	x.t.Helper()
	return MergeHome(context.Background(), newRec(x.t), MergeRequest{Of: x.of, TempDir: x.t.TempDir(), Audit: a.fn, CloneTips: x.tips(), ToolDirs: dirs})
}

// The sentence a person reads, typed here. The page shows it with the paths
// after it.
func TestMergeToolsWords(t *testing.T) {
	const want = "the commits touch a program folder of your Library, or a file a link there leads to; merge by hand"
	if mergeToolsDetail != want {
		t.Errorf("mergeToolsDetail = %q, want %q", mergeToolsDetail, want)
	}
}

func TestMergeHomeRefusesToolFolder(t *testing.T) {
	t.Parallel()
	// The box changes a program the folder has. The hand-back inspection does
	// not flag an edit, so this rule is all that holds it.
	x := newMergeFx(t, "main")
	x.commitRunnable("tools/deploy", "#!/bin/sh\necho host\n")
	x.boxRunnable("tools/deploy", "#!/bin/sh\necho box\n")
	before := x.tip()
	for _, dir := range []string{filepath.Join(x.of, "tools"), x.of, filepath.Dir(x.of)} {
		a := &auditRec{}
		got := x.runTools(a, dir)
		wantMergeReason(t, got, MergeGuarded)
		if got.Rule != MergeRuleTools || got.Detail != mergeToolsDetail {
			t.Errorf("%s: Rule = %q, Detail = %q, want the tools rule and its sentence", dir, got.Rule, got.Detail)
		}
		if !slices.Equal(got.Paths, []string{"tools/deploy"}) {
			t.Errorf("%s: Paths = %v, want tools/deploy", dir, got.Paths)
		}
		if len(a.calls) != 0 {
			t.Errorf("%s: audit rows %v for a refused merge", dir, a.calls)
		}
		if x.tip() != before || x.read("tools/deploy") != "#!/bin/sh\necho host\n" {
			t.Fatalf("%s: the host branch or its work tree moved", dir)
		}
	}
	// The same commit merges when the folder is not in the Library.
	wantMerged(t, x.runTools(&auditRec{}, filepath.Join(filepath.Dir(x.of), "elsewhere")))

	// A new runnable file: the inspection flags it in any folder, and in a
	// program folder it never gets that far.
	x = newMergeFx(t, "main")
	x.boxRunnable("tools/deploy", "#!/bin/sh\n")
	wantMergeReason(t, x.runTools(&auditRec{}, filepath.Join(x.of, "tools")), MergeGuarded)
	if _, err := os.Lstat(filepath.Join(x.of, "tools")); !os.IsNotExist(err) {
		t.Fatalf("tools is in the work tree (%v)", err)
	}
	wantMergeReason(t, x.runTools(&auditRec{}), MergeFlagged)
}

// Every other way a range changes what is in a program folder.
func TestMergeHomeRefusesToolFolderChanges(t *testing.T) {
	t.Parallel()
	side := func(x *mergeFx, start string, f func()) {
		fixtureGit(t, x.of, "checkout", "-q", "-b", "side", start)
		f()
		fixtureGit(t, x.of, "update-ref", "refs/heads/box/main", x.out("rev-parse", "HEAD"))
		fixtureGit(t, x.of, "checkout", "-q", "-f", "main")
		fixtureGit(t, x.of, "branch", "-q", "-D", "side")
	}
	commit := func(x *mergeFx) { fixtureGit(t, x.of, "commit", "-q", "-m", "box") }
	for _, c := range []struct {
		name string
		path string // the one named
		box  func(x *mergeFx)
	}{
		{"edit", "tools/bin/run", func(x *mergeFx) { x.box("main", map[string]string{"tools/bin/run": "changed"}) }},
		{"delete", "tools/bin/run", func(x *mergeFx) { x.box("main", map[string]string{"tools/bin/run": ""}) }},
		{"add then delete", "tools/bin/new", func(x *mergeFx) {
			x.box("main", map[string]string{"tools/bin/new": "n"}, map[string]string{"tools/bin/new": ""})
		}},
		{"rename in", "tools/bin/a", func(x *mergeFx) {
			side(x, "main", func() { fixtureGit(t, x.of, "mv", "a.txt", "tools/bin/a"); commit(x) })
		}},
		{"rename out", "tools/bin/run", func(x *mergeFx) {
			side(x, "main", func() { fixtureGit(t, x.of, "mv", "tools/bin/run", "run"); commit(x) })
		}},
		{"mode only", "tools/bin/run", func(x *mergeFx) {
			side(x, "main", func() { fixtureGit(t, x.of, "update-index", "--chmod=+x", "tools/bin/run"); commit(x) })
		}},
		{"another case", "Tools/BIN/new", func(x *mergeFx) { x.boxPlumb("main", map[string]string{"Tools/BIN/new": "n"}) }},
		{"a link in place of the parent", "tools", func(x *mergeFx) {
			side(x, "main~1", func() {
				symlink(t, "evil", filepath.Join(x.of, "tools"))
				fixtureGit(t, x.of, "add", "--", "tools")
				commit(x)
				fixtureGit(t, x.of, "merge", "-q", "-s", "ours", "-m", "m", "main")
			})
		}},
		// The first-parent log does not list what comes back this way.
		{"an old version through a merge commit", "tools/bin/run", func(x *mergeFx) {
			old := x.tip()
			x.commit("newer", map[string]string{"tools/bin/run": "newer"})
			tree := x.out("rev-parse", old+"^{tree}")
			fixtureGit(t, x.of, "update-ref", "refs/heads/box/main", x.out("commit-tree", tree, "-p", old, "-p", x.tip(), "-m", "m"))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newMergeFx(t, "main")
			x.commit("tools", map[string]string{"tools/bin/run": "r"})
			c.box(x)
			before := x.tip()
			got := x.runTools(&auditRec{}, filepath.Join(x.of, "tools", "bin"))
			wantMergeReason(t, got, MergeGuarded)
			if !slices.Contains(got.Paths, c.path) || !strings.Contains(got.Detail, box.ToolFolderKind) || x.tip() != before {
				t.Errorf("result = %+v (main moved: %v), want %s named for the program folder", got, x.tip() != before, c.path)
			}
		})
	}

	// A submodule there is refused as one, as anywhere.
	x := newMergeFx(t, "main")
	x.commit("tools", map[string]string{"tools/bin/run": "r"})
	side(x, "main", func() {
		fixtureGit(t, x.of, "rm", "-q", "-r", "tools")
		fixtureGit(t, x.of, "update-index", "--add", "--cacheinfo", "160000,"+x.out("rev-parse", "HEAD")+",tools")
		commit(x)
	})
	got := x.runTools(&auditRec{}, filepath.Join(x.of, "tools", "bin"))
	wantMergeReason(t, got, MergeGuarded)
	if !slices.Equal(got.Paths, []string{"tools"}) {
		t.Errorf("Paths = %v, want the submodule", got.Paths)
	}

	// clone_of spelled through a link.
	x = newMergeFx(t, "main")
	x.box("main", map[string]string{"tools/bin/run": "r"})
	link := filepath.Join(t.TempDir(), "link")
	symlink(t, x.of, link)
	req := MergeRequest{Of: link, TempDir: t.TempDir(), Audit: (&auditRec{}).fn, CloneTips: x.tips(), ToolDirs: []string{filepath.Join(resolvedDir(x.of), "tools")}}
	wantMergeReason(t, MergeHome(context.Background(), newRec(t), req), MergeGuarded)
	req.ToolDirs = nil
	wantMerged(t, MergeHome(context.Background(), newRec(t), req))
}

// tools/deploy is a link to src/deploy.sh: a box that changes the script
// changes the program, and nothing else would say so.
func TestMergeHomeRefusesToolFolderLinkTarget(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.commitRunnable("src/deploy.sh", "#!/bin/sh\necho host\n")
	symlink(t, "../src/deploy.sh", filepath.Join(x.of, "tools", "deploy"))
	fixtureGit(t, x.of, "add", "--", "tools/deploy")
	fixtureGit(t, x.of, "commit", "-q", "-m", "link")
	x.boxRunnable("src/deploy.sh", "#!/bin/sh\necho box\n")
	tools := filepath.Join(x.of, "tools")
	got := x.runTools(&auditRec{}, tools)
	wantMergeReason(t, got, MergeGuarded)
	if !slices.Equal(got.Paths, []string{"src/deploy.sh"}) || !strings.Contains(got.Detail, box.ToolFolderKind) {
		t.Errorf("result = %+v, want src/deploy.sh named for the program folder", got)
	}
	hf := ListHostFiles(context.Background(), hostExec(t), x.of, "", "refs/heads/main", "refs/heads/box/main", HostFileLimits{ToolDirs: []string{tools}})
	if got := rowsMap(hf); hf.Error != "" || len(got) != 1 || got["src/deploy.sh"] != KindTools {
		t.Errorf("list = %+v, want src/deploy.sh (tools)", hf)
	}

	// A folder that cannot be read: refused, and the list says why instead of "none".
	bad := filepath.Join(t.TempDir(), "bad")
	overfill(t, bad)
	got = x.runTools(&auditRec{}, bad)
	wantMergeReason(t, got, MergeFailed)
	if got.Attempted || !strings.Contains(got.Detail, box.ToolFolderKind) {
		t.Errorf("result = %+v, want a failed check that names the program folder", got)
	}
	hf = ListHostFiles(context.Background(), hostExec(t), x.of, "", "refs/heads/main", "refs/heads/box/main", HostFileLimits{ToolDirs: []string{bad}})
	if hf.Error == "" || len(hf.Rows) != 0 {
		t.Errorf("list = %+v, want an error and no rows", hf)
	}
	wantMerged(t, x.runTools(&auditRec{}))
}

// An older reason keeps its name, in the merge's answer and in the list.
func TestToolFolderKeepsOlderReasons(t *testing.T) {
	t.Parallel()
	list := func(x *mergeFx, dir string) map[string]Kind {
		t.Helper()
		hf := ListHostFiles(context.Background(), hostExec(t), x.of, "", "refs/heads/main", "refs/heads/box/main", HostFileLimits{ToolDirs: []string{dir}})
		if hf.Error != "" {
			t.Fatal(hf.Error)
		}
		return rowsMap(hf)
	}

	// The target of a protected name's link.
	x := newMergeFx(t, "main")
	x.write("tools/notes.md", "n")
	symlink(t, "tools/notes.md", filepath.Join(x.of, "CLAUDE.md"))
	fixtureGit(t, x.of, "add", "--", "tools/notes.md", "CLAUDE.md")
	fixtureGit(t, x.of, "commit", "-q", "-m", "link")
	x.box("main", map[string]string{"tools/notes.md": "box", "tools/deploy": "d"})
	tools := filepath.Join(x.of, "tools")
	if got := list(x, tools); len(got) != 2 || got["tools/notes.md"] != KindLink || got["tools/deploy"] != KindTools {
		t.Errorf("link: rows = %v, want notes.md (link) and deploy (tools)", got)
	}
	got := x.runTools(&auditRec{}, tools)
	wantMergeReason(t, got, MergeGuarded)
	if !slices.Equal(got.Paths, []string{"tools/notes.md"}) || got.Rule != "" || strings.Contains(got.Detail, box.ToolFolderKind) {
		t.Errorf("link: result = %+v, want the link's own reason", got)
	}

	// A path the ignore rules match.
	x = newMergeFx(t, "main")
	x.commit("ignore", map[string]string{".gitignore": ".venv/\n"})
	fixtureGit(t, x.of, "checkout", "-q", "-b", "side")
	x.write("tools/.venv/a.pth", "a")
	x.write("tools/deploy", "d")
	fixtureGit(t, x.of, "add", "-f", "--", "tools")
	fixtureGit(t, x.of, "commit", "-q", "-m", "box")
	fixtureGit(t, x.of, "update-ref", "refs/heads/box/main", x.out("rev-parse", "HEAD"))
	fixtureGit(t, x.of, "checkout", "-q", "main")
	tools = filepath.Join(x.of, "tools")
	if got := list(x, tools); len(got) != 2 || got["tools/.venv/a.pth"] != KindIgnored || got["tools/deploy"] != KindTools {
		t.Errorf("ignored: rows = %v, want a.pth (ignored) and deploy (tools)", got)
	}
	got = x.runTools(&auditRec{}, tools)
	wantMergeReason(t, got, MergeGuarded)
	if !slices.Equal(got.Paths, []string{"tools/.venv/a.pth"}) || got.Rule != "" {
		t.Errorf("ignored: result = %+v, want the ignore rules' own reason", got)
	}

	// A git filter.
	x = newMergeFx(t, "main")
	x.commit("attrs", map[string]string{".gitattributes": "*.bin filter=lfs\n", "tools/a.bin": "one"})
	x.box("main", map[string]string{"tools/a.bin": "two"})
	wantMergeReason(t, x.runTools(&auditRec{}, filepath.Join(x.of, "tools")), MergeFilter)

	// The folder is the repository: the three examples go to the older reason.
	x = newMergeFx(t, "main")
	x.box("main", map[string]string{"a/1": "1", "a/2": "2", "a/3": "3", "z/.envrc": "e"})
	got = x.runTools(&auditRec{}, x.of)
	wantMergeReason(t, got, MergeGuarded)
	if !slices.Equal(got.Paths, []string{"z/.envrc"}) {
		t.Errorf("the repository: Paths = %v, want z/.envrc", got.Paths)
	}
}

func TestReturnMergeRefusesToolFolder(t *testing.T) {
	t.Parallel()
	x := newReturnFx(t)
	before := x.hostTip("main")
	r := x.mergeReq(ReturnAuto, &auditRec{})
	r.ToolDirs = []string{r.Clone.Of}
	res := Return(context.Background(), x.rec, x.dock, r)
	if res.Error != "" || res.Merge == nil || res.Merge.Reason != MergeGuarded {
		t.Fatalf("Error = %q, Merge = %+v, want guarded", res.Error, res.Merge)
	}
	if x.hostTip("main") != before {
		t.Fatal("the host branch moved")
	}
}

func TestListHostFilesToolFolder(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("main", map[string]string{"tools/deploy": "d", "tools/.envrc": "e", "src/main.go": "m"})
	list := func(dirs ...string) map[string]Kind {
		t.Helper()
		hf := ListHostFiles(context.Background(), hostExec(t), x.of, "", "refs/heads/main", "refs/heads/box/main", HostFileLimits{ToolDirs: dirs})
		if hf.Error != "" {
			t.Fatal(hf.Error)
		}
		return rowsMap(hf)
	}
	got := list(filepath.Join(x.of, "tools"))
	// An older reason keeps its name.
	if len(got) != 2 || got["tools/deploy"] != KindTools || got["tools/.envrc"] != KindEnv {
		t.Errorf("rows = %v, want tools/deploy (tools) and tools/.envrc (env)", got)
	}
	if got := list(); len(got) != 1 || got["tools/.envrc"] != KindEnv {
		t.Errorf("rows with no program folder = %v, want tools/.envrc alone", got)
	}
}

// The list of the folders could not be read: "/" says that every path is held
// back, and the cause is the reason, never a folder nobody has.
func TestToolDirsErrIsTheReason(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.boxRunnable("src/deploy.sh", "x\n")
	cause := errors.New("library.json is cut")
	merge := func(dirs ...string) *MergeResult {
		return MergeHome(context.Background(), newRec(t), MergeRequest{Of: x.of, TempDir: t.TempDir(), Audit: (&auditRec{}).fn, CloneTips: x.tips(), ToolDirs: dirs, ToolDirsErr: cause})
	}
	for _, dirs := range [][]string{{"/"}, nil} {
		got := merge(dirs...)
		wantMergeReason(t, got, MergeFailed)
		if got.Attempted || !strings.Contains(got.Detail, cause.Error()) || strings.Contains(got.Detail, "touch") {
			t.Errorf("dirs %v: result = %+v, want the cause", dirs, got)
		}
	}
	// A folder that is known is still the reason for its own files.
	got := merge("/", filepath.Join(x.of, "src"))
	wantMergeReason(t, got, MergeGuarded)
	if !slices.Equal(got.Paths, []string{"src/deploy.sh"}) {
		t.Errorf("result = %+v, want src/deploy.sh", got)
	}
	hf := ListHostFiles(context.Background(), hostExec(t), x.of, "", "refs/heads/main", "refs/heads/box/main", HostFileLimits{ToolDirs: []string{"/"}, ToolDirsErr: cause})
	if len(hf.Rows) != 0 || !strings.Contains(hf.Error, cause.Error()) {
		t.Errorf("list = %+v, want the cause and no rows", hf)
	}

	f := newDocsFx(t)
	f.box("out/x.md", "x\n")
	res := DocsHome(context.Background(), f.rec, DocsRequest{Of: f.of, Dir: f.dir, DataDir: f.data, Home: f.home, ToolDirs: []string{"/"}, ToolDirsErr: cause})
	if res.Copied != 0 || res.HostLoaded != 0 || !strings.Contains(res.Error, cause.Error()) {
		t.Errorf("docs = %+v, want the cause and nothing copied", res)
	}
	wantCounts(t, f.run(), 1, 0, 0, 0) // the list is back: the doc comes home

	y := newReturnFx(t)
	r := y.mergeReq(ReturnAuto, &auditRec{})
	r.ToolDirs, r.ToolDirsErr = []string{"/"}, cause
	if res := Return(context.Background(), y.rec, y.dock, r); res.Merge == nil || res.Merge.Reason != MergeFailed || !strings.Contains(res.Merge.Detail, cause.Error()) {
		t.Errorf("the merge of a return = %+v, want the cause", res.Merge)
	}
}

// A folder whose disk does not answer: the rule is made in time and holds the
// reason, and what the paths alone say still counts.
func TestToolRuleHungFolder(t *testing.T) {
	t.Parallel()
	base := resolvedDir(t.TempDir())
	of := filepath.Join(base, "repo")
	if err := os.MkdirAll(filepath.Join(of, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	gone := make(chan struct{})
	defer close(gone)
	hung := filepath.Join(base, "net")
	under := func(p, dir string) bool { return foldPrefix(absComps(dir), absComps(p)) }
	reads := &box.FolderReads{Answer: 200 * time.Millisecond, Check: 200 * time.Millisecond, Look: func(p string) error {
		if under(p, hung) || under(p, of) {
			<-gone
		}
		return nil
	}}
	start := time.Now()
	r := toolRuleWith(of, []string{filepath.Join(hung, "a"), filepath.Join(hung, "b"), filepath.Join(of, "tools")}, os.Stat, reads)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("it took %v", d)
	}
	if !errors.Is(r.err, box.ErrFolderNoAnswer) || !strings.Contains(r.err.Error(), box.ToolFolderKind) {
		t.Errorf("err = %v, want one that says the folder does not answer", r.err)
	}
	if !r.denied(foldComps("tools/x")) || r.denied(foldComps("src/x")) {
		t.Error("the paths the rule knows are not the ones held back")
	}
	if r := toolRuleWith(of, []string{base}, os.Stat, &box.FolderReads{Look: func(string) error { <-gone; return nil }}); !r.all {
		t.Error("a folder that holds the repository by its path does not hold back every path")
	}
}
