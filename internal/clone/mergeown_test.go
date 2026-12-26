package clone

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// #456: the filter drivers were turned off by the names read before the call, so
// a config that names another one in between still ran it. The merge and the
// status before it now read no config of the repo at all.
func TestMergeRunsNoProgramFromAConfigThatChanges(t *testing.T) {
	// Not parallel: it runs scripts it has just written (see TestMain).
	for _, sub := range []string{"status", "merge"} {
		for _, where := range []string{"config", "included file"} {
			t.Run(sub+" "+where, func(t *testing.T) {
				x := newMergeFx(t, "main")
				x.box("main", map[string]string{"b.txt": "b\n"})
				marker := filepath.Join(t.TempDir(), "ran")
				inc := filepath.Join(t.TempDir(), "inc")
				if err := os.WriteFile(inc, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				fixtureGit(t, x.of, "config", "include.path", inc)
				plant := func() {
					to := inc
					if where == "config" {
						to = filepath.Join(x.of, ".git", "config")
					}
					cfg, err := os.ReadFile(to)
					if err != nil {
						t.Fatal(err)
					}
					cmd := fmt.Sprintf("touch '%s'; cat", marker)
					cfg = append(cfg, fmt.Sprintf("[filter \"late\"]\n\tclean = \"%s\"\n\tsmudge = \"%s\"\n", cmd, cmd)...)
					if err := os.WriteFile(to, cfg, 0o600); err != nil {
						t.Fatal(err)
					}
					info := filepath.Join(x.of, ".git", "info")
					if err := os.MkdirAll(info, 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(info, "attributes"), []byte("* filter=late\n"), 0o644); err != nil {
						t.Fatal(err)
					}
					// A file whose times changed: status reads it through the clean filter.
					if err := os.Chtimes(filepath.Join(x.of, "a.txt"), timeAgo(), timeAgo()); err != nil {
						t.Fatal(err)
					}
				}
				g := &onCall{recGit: newRec(t), sub: sub, do: plant}
				res := x.run(g, &auditRec{})
				if !g.done || res == nil {
					t.Fatalf("result = %+v, planted = %v", res, g.done)
				}
				if _, err := os.Lstat(marker); err == nil {
					t.Fatalf("a program named after the check ran on the host; result = %+v", res)
				}
				if sub == "merge" && (!res.Merged || x.read("b.txt") != "b\n") {
					t.Fatalf("result = %+v, want merged", res)
				}
				// The control: git on the repo's own config runs it.
				if err := os.Chtimes(filepath.Join(x.of, "a.txt"), timeAgo(), timeAgo().Add(1e9)); err != nil {
					t.Fatal(err)
				}
				fixtureGit(t, x.of, "status", "--porcelain")
				if _, err := os.Lstat(marker); err != nil {
					t.Fatal("the planted filter does not run at all; the test proves nothing")
				}
			})
		}
	}
}

func TestMergeRunsNoConfigHook(t *testing.T) { // #457
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("main", map[string]string{"b.txt": "b\n"})
	ran := configHook(t, x.of)
	wantMerged(t, x.run(newRec(t), &auditRec{}))
	if ran() {
		t.Fatal("a hook from the repo's config ran during the merge")
	}
}

// mergePlaces is every place in .git the merge of a branch writes.
func mergePlaces(br string) []string {
	out := append(refPlaces("refs/heads/"+br), "index", "ORIG_HEAD", "logs/HEAD", "logs/ORIG_HEAD")
	slices.Sort(out)
	return slices.Compact(out)
}

func isFilePlace(rel, br string) bool {
	return strings.HasSuffix(rel, "/"+br) || slices.Contains([]string{"packed-refs", "index", "ORIG_HEAD", "logs/HEAD", "logs/ORIG_HEAD"}, rel)
}

// #455: a link at any of them is refused before the audit row, and nothing
// outside the repo changes.
func TestMergeRefusesALinkInGitDir(t *testing.T) {
	t.Parallel()
	const br = "team/x"
	for _, rel := range mergePlaces(br) {
		t.Run(strings.ReplaceAll(rel, "/", "."), func(t *testing.T) {
			t.Parallel()
			x := newMergeFx(t, br)
			x.box(br, map[string]string{"b.txt": "b\n"})
			from := x.tip()
			outside := linkOut(t, x.of, rel, isFilePlace(rel, br))
			was := outside()
			a := &auditRec{}
			res := x.run(newRec(t), a)
			wantMergeReason(t, res, MergeFailed)
			if !strings.Contains(res.Detail, ".git/"+rel+" is a link") || res.Attempted || len(a.calls) != 0 {
				t.Errorf("result = %+v, audited %q; want the refusal that names .git/%s", res, a.calls, rel)
			}
			if now := outside(); now != was {
				t.Errorf("the merge wrote outside the repo:\n%s\nwas:\n%s", now, was)
			}
			if _, err := os.Lstat(filepath.Join(x.of, "b.txt")); err == nil || x.tip() != from {
				t.Error("the refused merge changed the work tree or the branch")
			}
		})
	}
}

// #455: a merge also writes refs it is not told about: each one HEAD goes through
// to the branch, the one ORIG_HEAD names, and refs/stash for an autostash that an
// earlier merge left (which it applies). Each is refused before the audit row.
func TestMergeRefusesRefsThatLeadElsewhere(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		files map[string]string
		link  string
		want  string
	}{
		"HEAD through another ref": {map[string]string{"HEAD": "ref: refs/heads/via\n", "refs/heads/via": "ref: refs/heads/main\n"},
			"logs/refs/heads/via", ".git/HEAD"},
		"ORIG_HEAD names a ref":       {map[string]string{"ORIG_HEAD": "ref: refs/heads/evil\n"}, "logs/refs/heads/evil", ".git/ORIG_HEAD"},
		"ORIG_HEAD names a new ref":   {map[string]string{"ORIG_HEAD": "ref:refs/heads/evil"}, "", ".git/ORIG_HEAD"},
		"an autostash is left":        {map[string]string{"MERGE_AUTOSTASH": "TIP\n"}, "logs/refs/stash", ".git/MERGE_AUTOSTASH"},
		"an autostash that names one": {map[string]string{"MERGE_AUTOSTASH": "ref: refs/heads/main\n"}, "", ".git/MERGE_AUTOSTASH"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newMergeFx(t, "main")
			x.box("main", map[string]string{"b.txt": "b\n"})
			from := x.tip()
			for rel, c := range tc.files {
				writeGit(t, x.of, rel, strings.ReplaceAll(c, "TIP", from))
			}
			outside, was := func() string { return "" }, ""
			if tc.link != "" {
				outside = linkOut(t, x.of, tc.link, true)
				was = outside()
			}
			a := &auditRec{}
			res := x.run(newRec(t), a)
			wantMergeReason(t, res, MergeFailed)
			if !strings.Contains(res.Detail, tc.want+" ") || res.Attempted || len(a.calls) != 0 {
				t.Errorf("result = %+v, audited %q; want the refusal that names %s", res, a.calls, tc.want)
			}
			if now := outside(); now != was {
				t.Errorf("the merge wrote outside the repo:\n%s\nwas:\n%s", now, was)
			}
			if x.tip() != from || refExists(t, x.of, "refs/heads/evil") || refExists(t, x.of, "refs/stash") {
				t.Error("the refused merge changed a ref")
			}
		})
	}
}

// An old git, and core.preferSymlinkRefs, make HEAD a link to the branch. A merge
// does not write HEAD, so that is no reason to refuse.
func TestMergeWithHEADAsALink(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("main", map[string]string{"b.txt": "b\n"})
	head := filepath.Join(x.of, ".git", "HEAD")
	if err := os.Remove(head); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, "refs/heads/main", head)
	if res := x.run(newRec(t), &auditRec{}); res == nil || !res.Merged {
		t.Fatalf("result = %+v, want merged", res)
	}
}

// The merge looks again itself: a link made after the check, here while the
// audit row is written, is refused, and the audit log says the merge failed.
func TestMergeRefusesALinkMadeMeanwhile(t *testing.T) {
	t.Parallel()
	x := newMergeFx(t, "main")
	x.box("main", map[string]string{"b.txt": "b\n"})
	var outside func() string
	var was string
	var acts []string
	res := MergeHome(t.Context(), newRec(t), MergeRequest{Of: x.of, TempDir: t.TempDir(), CloneTips: x.tips(), Audit: func(action, _ string) error {
		if acts = append(acts, action); len(acts) == 1 {
			outside = linkOut(t, x.of, "logs/HEAD", true)
			was = outside()
		}
		return nil
	}})
	wantMergeReason(t, res, MergeFailed)
	if !strings.Contains(res.Detail, ".git/logs/HEAD is a link") || res.Attempted || !slices.Equal(acts, []string{"clone_merge_home", "clone_merge_home_failed"}) {
		t.Errorf("result = %+v, audited %q", res, acts)
	}
	if outside() != was {
		t.Error("the merge wrote outside the repo")
	}
}

// treeOf is every file of a work tree and its content (a link: its target).
func treeOf(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" {
			return fs.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		c, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s %v %q\n", strings.TrimPrefix(p, dir), st.Mode(), c)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// An honest repo gets what a plain `git merge --ff-only` on its own config would
// give it, whatever its format and its settings for files: the same bytes in the
// same files, the same index, refs and status.
func TestMergeLikePlainGit(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		init  []string
		setup func(x *mergeFx)
		check func(t *testing.T, x *mergeFx) // that the kind is really exercised
	}{
		"plain": {},
		"autocrlf": {setup: func(x *mergeFx) { fixtureGit(x.t, x.of, "config", "core.autocrlf", "true") },
			check: func(t *testing.T, x *mergeFx) {
				if x.read("in/b.txt") != "b\r\nb\r\n" {
					t.Errorf("in/b.txt = %q, want CRLF", x.read("in/b.txt"))
				}
			}},
		"info/attributes": {setup: func(x *mergeFx) {
			if err := os.MkdirAll(filepath.Join(x.of, ".git", "info"), 0o755); err != nil {
				x.t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(x.of, ".git", "info", "attributes"), []byte("in/*.txt text eol=crlf\n"), 0o644); err != nil {
				x.t.Fatal(err)
			}
		}, check: func(t *testing.T, x *mergeFx) {
			if x.read("in/b.txt") != "b\r\nb\r\n" {
				t.Errorf("in/b.txt = %q, want CRLF", x.read("in/b.txt"))
			}
		}},
		"sparse":       {setup: func(x *mergeFx) { fixtureGit(x.t, x.of, "sparse-checkout", "set", "--cone", "in") }, check: outIsAbsent},
		"sparse index": {setup: func(x *mergeFx) { fixtureGit(x.t, x.of, "sparse-checkout", "set", "--cone", "--sparse-index", "in") }, check: outIsAbsent},
		"split index":  {setup: func(x *mergeFx) { fixtureGit(x.t, x.of, "update-index", "--split-index") }},
		"worktree config": {setup: func(x *mergeFx) {
			fixtureGit(x.t, x.of, "config", "extensions.worktreeConfig", "true")
			fixtureGit(x.t, x.of, "config", "--worktree", "core.autocrlf", "true")
		}, check: func(t *testing.T, x *mergeFx) {
			if x.read("in/b.txt") != "b\r\nb\r\n" {
				t.Errorf("in/b.txt = %q, want CRLF", x.read("in/b.txt"))
			}
		}},
		"packed refs": {setup: func(x *mergeFx) { fixtureGit(x.t, x.of, "pack-refs", "--all") }},
		"no logs":     {setup: func(x *mergeFx) { os.RemoveAll(filepath.Join(x.of, ".git", "logs")) }},
		"no reflogs":  {setup: func(x *mergeFx) { fixtureGit(x.t, x.of, "config", "core.logAllRefUpdates", "false") }},
		"sha256":      {init: []string{"--object-format=sha256"}},
		"reftable":    {init: []string{"--ref-format=reftable"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newMergeFxInit(t, "main", tc.init...)
			x.commit("base", map[string]string{"in/a.txt": "a\n", "out/a.txt": "a\n"})
			x.box("main", map[string]string{"in/b.txt": "b\nb\n", "in/a.txt": "a2\n", "out/b.txt": "b\n"})
			if tc.setup != nil {
				tc.setup(x)
			}
			plain := &mergeFx{t: t, of: filepath.Join(t.TempDir(), "plain"), br: "main"}
			copyRepo(t, plain.of, x.of)
			fixtureGit(t, plain.of, "status") // the copy's files are new to its index
			fixtureGit(t, plain.of, "merge", "-q", "--ff-only", "box/main")

			wantMerged(t, x.run(newRec(t), &auditRec{}))
			look := func(y *mergeFx) string {
				return strings.Join([]string{treeOf(t, y.of), y.out("rev-parse", "HEAD", "refs/heads/main", "ORIG_HEAD"),
					y.out("for-each-ref"), y.out("ls-files", "-s", "-t"), "status:" + y.out("status", "--porcelain=v2"),
					y.out("symbolic-ref", "HEAD")}, "\n--\n")
			}
			if got, want := look(x), look(plain); got != want {
				t.Errorf("after CuliBox's merge:\n%s\nafter plain git:\n%s", got, want)
			}
			if tc.check != nil {
				tc.check(t, x)
			}
			log, err := os.ReadFile(filepath.Join(x.of, ".git", "logs", "HEAD"))
			if name == "plain" && (err != nil || !strings.Contains(string(log), "CuliBox <culibox@localhost>") || !strings.Contains(string(log), "culibox auto-merge")) {
				t.Errorf("HEAD's reflog = %q, %v", log, err)
			}
		})
	}
}

// copyRepo copies the repository src to dst with the permissions its files have:
// os.CopyFS alone makes them under the umask, so 0644 becomes 0664 where that is 002.
func copyRepo(t *testing.T, dst, src string) {
	t.Helper()
	if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	if err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		return os.Chmod(filepath.Join(dst, strings.TrimPrefix(p, src)), fi.Mode().Perm())
	}); err != nil {
		t.Fatal(err)
	}
}

func outIsAbsent(t *testing.T, x *mergeFx) {
	if _, err := os.Lstat(filepath.Join(x.of, "out")); err == nil {
		t.Error("a folder outside the sparse checkout appeared")
	}
}
