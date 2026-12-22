package clone

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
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
			if !r.denied(p) {
				t.Errorf("%s: %s passes, want denied", c.name, p)
			}
		}
		for _, p := range c.pass {
			if r.denied(p) {
				t.Errorf("%s: %s is denied, want it to pass", c.name, p)
			}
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
	return MergeHome(context.Background(), newRec(x.t), MergeRequest{Of: x.of, Audit: a.fn, CloneTips: x.tips(), ToolDirs: dirs})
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

// Every other change in a program folder: a data file, a deletion, a file no
// longer there at the tip, and a link that takes the place of a folder on its path.
func TestMergeHomeRefusesToolFolderChanges(t *testing.T) {
	t.Parallel()
	for name, commit := range map[string]func(x *mergeFx){
		"edit":   func(x *mergeFx) { x.box("main", map[string]string{"tools/bin/run": "changed"}) },
		"delete": func(x *mergeFx) { x.box("main", map[string]string{"tools/bin/run": ""}) },
		"add then delete": func(x *mergeFx) {
			x.box("main", map[string]string{"tools/bin/new": "n"}, map[string]string{"tools/bin/new": ""})
		},
	} {
		x := newMergeFx(t, "main")
		x.commit("tools", map[string]string{"tools/bin/run": "r"})
		commit(x)
		if got := x.runTools(&auditRec{}, filepath.Join(x.of, "tools", "bin")); got == nil || got.Reason != MergeGuarded {
			t.Errorf("%s: %+v, want guarded", name, got)
		}
	}

	x := newMergeFx(t, "main")
	fixtureGit(t, x.of, "checkout", "-q", "-b", "side")
	if err := os.Symlink("evil", filepath.Join(x.of, "tools")); err != nil {
		t.Skip("no symlinks")
	}
	fixtureGit(t, x.of, "add", "--", "tools")
	fixtureGit(t, x.of, "commit", "-q", "-m", "link")
	fixtureGit(t, x.of, "update-ref", "refs/heads/box/main", x.out("rev-parse", "HEAD"))
	fixtureGit(t, x.of, "checkout", "-q", "main")
	wantMergeReason(t, x.runTools(&auditRec{}, filepath.Join(x.of, "tools", "bin")), MergeGuarded)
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
