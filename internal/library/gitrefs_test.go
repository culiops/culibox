package library

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/clone"
)

// refsFixture is a repository with one commit on branch.
func refsFixture(t *testing.T, branch string) (*fixture, string) {
	t.Helper()
	fx := newFixture(t, branch)
	fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
	return fx, fx.commit("one")
}

func findRef(t *testing.T, refs []RemoteRef, name string) RemoteRef {
	t.Helper()
	for _, r := range refs {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no %q in %+v", name, refs)
	return RemoteRef{}
}

func TestRefsPeelsAnnotatedTags(t *testing.T) {
	fx, c1 := refsFixture(t, "main")
	fx.git("tag", "-a", "v1.2.0", "-m", "release")
	tagObj := fx.git("rev-parse", "refs/tags/v1.2.0")
	fx.write("skills/a/more.md", "more", 0o644)
	c2 := fx.commit("two")
	fx.git("tag", "v1.3.0")
	if tagObj == c1 {
		t.Fatal("fixture: the annotated tag names its commit directly")
	}
	f := newFetcher(t, fx)
	refs, err := f.Refs(context.Background(), plainAddr, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := findRef(t, refs.Tags, "v1.2.0"); got.Object != tagObj || got.Commit != c1 {
		t.Errorf("v1.2.0 = %+v, want object %s, commit %s", got, tagObj, c1)
	}
	// A lightweight tag prints no peeled line: what it names is the commit.
	if got := findRef(t, refs.Tags, "v1.3.0"); got.Object != c2 || got.Commit != c2 {
		t.Errorf("v1.3.0 = %+v, want object and commit %s", got, c2)
	}
	if len(refs.Tags) != 2 {
		t.Errorf("tags = %+v, want two (a peeled line is not a tag of its own)", refs.Tags)
	}
	if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
		t.Errorf("TmpRoot holds %v after Refs", left)
	}
}

func TestRefsNestedTagPeelsToCommit(t *testing.T) {
	fx, c1 := refsFixture(t, "main")
	fx.git("tag", "-a", "inner", "-m", "inner")
	fx.git("tag", "-a", "outer", "-m", "outer", "refs/tags/inner")
	outerObj := fx.git("rev-parse", "refs/tags/outer")
	innerObj := fx.git("rev-parse", "refs/tags/inner")
	if outerObj == innerObj || outerObj == c1 {
		t.Fatal("fixture: outer is not a tag of a tag")
	}
	refs, err := newFetcher(t, fx).Refs(context.Background(), plainAddr, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := findRef(t, refs.Tags, "outer"); got.Object != outerObj || got.Commit != c1 {
		t.Errorf("outer = %+v, want object %s, commit %s", got, outerObj, c1)
	}
}

// A lightweight tag naming a tree is listed with Commit equal to the tree id:
// Refs does not know object types. Task 6 refuses it, because the fetch's
// <ref>^{commit} fails.
func TestRefsTagOfATreeHasNoCommit(t *testing.T) {
	fx, _ := refsFixture(t, "main")
	tree := fx.git("rev-parse", "HEAD^{tree}")
	fx.git("tag", "treetag", tree)
	refs, err := newFetcher(t, fx).Refs(context.Background(), plainAddr, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := findRef(t, refs.Tags, "treetag"); got.Object != tree || got.Commit != tree {
		t.Errorf("treetag = %+v, want object and commit the tree %s", got, tree)
	}
}

func TestRefsHeadSymref(t *testing.T) {
	fx, c1 := refsFixture(t, "trunk")
	refs, err := newFetcher(t, fx).Refs(context.Background(), plainAddr, false)
	if err != nil {
		t.Fatal(err)
	}
	if refs.HeadBranch != "trunk" || refs.Head != c1 {
		t.Errorf("head = %q %q, want trunk %s", refs.HeadBranch, refs.Head, c1)
	}
	if refs.Heads != nil || refs.Tags != nil {
		t.Errorf("heads %+v, tags %+v: want none", refs.Heads, refs.Tags)
	}

	t.Run("empty repository", func(t *testing.T) {
		fx := newFixture(t, "main")
		refs, err := newFetcher(t, fx).Refs(context.Background(), plainAddr, true)
		if err != nil {
			t.Fatal(err)
		}
		if refs.Head != "" || len(refs.Heads) != 0 || len(refs.Tags) != 0 {
			t.Errorf("refs = %+v, want nothing", refs)
		}
	})
}

func TestRefsHeadsOnlyWhenAsked(t *testing.T) {
	fx, c1 := refsFixture(t, "main")
	fx.git("branch", "dev")
	fx.git("checkout", "-q", "-b", "feature/x")
	fx.write("skills/a/f.md", "f", 0o644)
	c2 := fx.commit("two")
	fx.git("checkout", "-q", "main")
	fx.git("tag", "v1.0.0")

	for _, want := range []bool{false, true} {
		t.Run(fmt.Sprint("wantHeads=", want), func(t *testing.T) {
			rec := &recGit{real: execGit(t), fail: func(string) bool { return false }}
			f := newFetcher(t, fx)
			f.Git, f.testAnyGit = rec, true
			refs, err := f.Refs(context.Background(), plainAddr, want)
			if err != nil {
				t.Fatal(err)
			}
			url := "file://" + fx.dir
			wantCalls := [][]string{
				{"init", "--bare", "-q"},
				{"ls-remote", "--symref", "--", url, "HEAD"},
				{"ls-remote", "--tags", "--", url},
			}
			if want {
				wantCalls = append(wantCalls, []string{"ls-remote", "--heads", "--", url})
			}
			if len(rec.calls) != len(wantCalls) {
				t.Fatalf("calls = %d, want %d", len(rec.calls), len(wantCalls))
			}
			for i, c := range rec.calls {
				got := c.args[len(wantFetchFlags(proxyOf(t, c.args))):]
				if i == 0 {
					got = got[:len(got)-1] // init's last argument is the temp folder
				}
				if !slices.Equal(got, wantCalls[i]) {
					t.Errorf("call %d = %q, want %q", i, got, wantCalls[i])
				}
			}
			if !want {
				if refs.Heads != nil {
					t.Errorf("heads = %+v, not asked for", refs.Heads)
				}
				return
			}
			if len(refs.Heads) != 3 {
				t.Fatalf("heads = %+v, want main, dev and feature/x", refs.Heads)
			}
			for name, sha := range map[string]string{"main": c1, "dev": c1, "feature/x": c2} {
				if got := findRef(t, refs.Heads, name); got.Object != sha || got.Commit != sha {
					t.Errorf("%s = %+v, want %s", name, got, sha)
				}
			}
			if got := findRef(t, refs.Tags, "v1.0.0"); got.Commit != c1 {
				t.Errorf("v1.0.0 = %+v", got)
			}
		})
	}
}

// refsScript is a fake git that answers every ls-remote with out(args).
func refsScript(out func(sub string) string) scriptGit {
	return scriptGit{
		run: func(context.Context, string) ([]byte, error) { return nil, nil },
		stream: func(_ context.Context, sub string, w io.Writer) error {
			_, err := io.WriteString(w, out(sub))
			return err
		},
	}
}

// fakeRefsFetcher is a Fetcher whose git is the fake g.
func fakeRefsFetcher(t *testing.T, g scriptGit) Fetcher {
	return Fetcher{Git: g, TmpRoot: filepath.Join(t.TempDir(), "tmp"), Dialer: noNetwork(),
		Limits: DefaultLimits(), testAnyGit: true}
}

// A peeled line counts only after its own tag was listed: one for a name
// that is not listed, a second one, or one before its tag is ignored, as is
// any line that is not exactly <40|64 hex>\t<valid ref>.
func TestRefsIgnoresOrphanPeeledLine(t *testing.T) {
	sha := func(c byte) string { return strings.Repeat(string(c), 40) }
	sha256 := strings.Repeat("e", 64)
	listing := strings.Join([]string{
		sha('a') + "\trefs/tags/orphan^{}",        // no such tag listed
		sha('b') + "\trefs/tags/late^{}",          // before its tag
		sha('c') + "\trefs/tags/late",             // the tag itself
		sha('d') + "\trefs/tags/v1.0.0",           // annotated
		sha('1') + "\trefs/tags/v1.0.0^{}",        // its peeled line
		sha('2') + "\trefs/tags/v1.0.0^{}",        // a second peeled line
		sha('3') + "\trefs/tags/v1.0.0",           // a second listing of the name
		sha256 + "\trefs/tags/sha256",             // a 64-hex object
		sha('4') + "\trefs/tags/bad..name",        // not a valid ref
		sha('5') + "\trefs/tags/bad..name^{}",     // its peeled line
		sha('6') + "\trefs/tags/x^{}^{}",          // two suffixes
		"ABCDEF" + sha('7')[6:] + "\trefs/tags/u", // upper-case hex
		sha('8') + "\trefs/heads/main",            // not a tag
		sha('9') + "\trefs/tags/sp ace",           // a space in the name
		sha('f')[:39] + "\trefs/tags/short",       // 39 hex
		sha('f') + "\trefs/tags/short^{}",         // a peeled line for a refused tag
		"",
	}, "\n")
	head := "ref: refs/heads/main\tHEAD\n" + sha('8') + "\tHEAD\n"
	f := fakeRefsFetcher(t, refsScript(func(string) string { return listing + head }))
	refs, err := f.Refs(context.Background(), plainAddr, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []RemoteRef{
		{Name: "late", Object: sha('c'), Commit: sha('c')},
		{Name: "v1.0.0", Object: sha('d'), Commit: sha('1')},
		{Name: "sha256", Object: sha256, Commit: sha256},
	}
	if !slices.Equal(refs.Tags, want) {
		t.Errorf("tags =\n%+v\nwant\n%+v", refs.Tags, want)
	}
	if refs.HeadBranch != "main" || refs.Head != sha('8') {
		t.Errorf("head = %q %q", refs.HeadBranch, refs.Head)
	}

	t.Run("a HEAD symref to a refused name", func(t *testing.T) {
		f := fakeRefsFetcher(t, refsScript(func(string) string {
			return "ref: refs/tags/v1\tHEAD\nref: refs/heads/a..b\tHEAD\n" + sha('8') + "\tHEAD\n"
		}))
		refs, err := f.Refs(context.Background(), plainAddr, false)
		if err != nil {
			t.Fatal(err)
		}
		if refs.HeadBranch != "" || refs.Head != sha('8') {
			t.Errorf("head = %q %q, want no branch", refs.HeadBranch, refs.Head)
		}
	})
}

// A peeled line counts only directly after the line that listed its own tag,
// and only with that line's hash length: git prints each annotated tag's
// peeled line right after the tag, so a peeled line anywhere else is not
// git's.
func TestRefsPeeledLineOnlyDirectlyAfterItsTag(t *testing.T) {
	sha := func(c byte) string { return strings.Repeat(string(c), 40) }
	long := func(c byte) string { return strings.Repeat(string(c), 64) }
	listing := strings.Join([]string{
		sha('a') + "\trefs/tags/t1",
		sha('b') + "\trefs/tags/t2",
		sha('1') + "\trefs/tags/t1^{}", // after another tag's line
		sha('c') + "\trefs/tags/t3",
		"not a listing line",
		sha('3') + "\trefs/tags/t3^{}", // after a line that does not count
		sha('d') + "\trefs/tags/t4",
		long('4') + "\trefs/tags/t4^{}", // a longer hash than its tag's
		long('e') + "\trefs/tags/t5",
		sha('5') + "\trefs/tags/t5^{}", // a shorter hash than its tag's
		sha('f') + "\trefs/tags/t6",
		sha('6') + "\trefs/tags/t6^{}", // git's own shape
		long('7') + "\trefs/tags/t7",
		long('8') + "\trefs/tags/t7^{}", // git's own shape, sha256
		sha('9') + "\trefs/tags/t6",     // a repeated listing of t6
		sha('0') + "\trefs/tags/t6^{}",  // after it: not the first listing's line
		"",
	}, "\n")
	head := "ref: refs/heads/main\tHEAD\n" + sha('8') + "\tHEAD\n"
	f := fakeRefsFetcher(t, refsScript(func(string) string { return listing + head }))
	refs, err := f.Refs(context.Background(), plainAddr, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []RemoteRef{
		{Name: "t1", Object: sha('a'), Commit: sha('a')},
		{Name: "t2", Object: sha('b'), Commit: sha('b')},
		{Name: "t3", Object: sha('c'), Commit: sha('c')},
		{Name: "t4", Object: sha('d'), Commit: sha('d')},
		{Name: "t5", Object: long('e'), Commit: long('e')},
		{Name: "t6", Object: sha('f'), Commit: sha('6')},
		{Name: "t7", Object: long('7'), Commit: long('8')},
	}
	if !slices.Equal(refs.Tags, want) {
		t.Errorf("tags =\n%+v\nwant\n%+v", refs.Tags, want)
	}
}

func TestRefsOverCapIsTooLarge(t *testing.T) {
	lim := DefaultLimits()
	text := fmt.Sprintf(TooLargeFormat, lim.AddSkills*lim.SkillFiles, lim.FetchBytes>>20)
	for name, flood := range map[string]func(w io.Writer) error{
		// 6,000 lines of 200 bytes: past 1 MiB, under 10,000 lines.
		"bytes": func(w io.Writer) error {
			return floodLines(w, fakeSHA+"\trefs/tags/"+strings.Repeat("x", 148)+"\n", 6000)
		},
		// 10,001 lines of 61 bytes: past 10,000 lines, under 1 MiB.
		"lines": func(w io.Writer) error {
			return floodLines(w, fakeSHA+"\trefs/tags/t1234567890\n", 10001)
		},
	} {
		for _, at := range []string{"head", "tags", "heads"} {
			t.Run(name+" "+at, func(t *testing.T) {
				n := 0
				g := scriptGit{
					run: func(context.Context, string) ([]byte, error) { return nil, nil },
					stream: func(_ context.Context, _ string, w io.Writer) error {
						n++
						if (at == "head" && n == 1) || (at == "tags" && n == 2) || (at == "heads" && n == 3) {
							return flood(w)
						}
						return nil
					},
				}
				f := fakeRefsFetcher(t, g)
				_, err := f.Refs(context.Background(), plainAddr, true)
				wantFetchRefusal(t, f, err, "too_large", text)
			})
		}
	}
}

// Every git call of Refs has the fetch's environment and flags verbatim, runs
// in the fetch's own new repository, and the folder is gone afterwards.
func TestRefsHardenedEnv(t *testing.T) {
	t.Run("production", func(t *testing.T) {
		rec := &recGit{real: execGit(t), fail: func(sub string) bool { return sub == "ls-remote" }}
		f := Fetcher{Git: rec, TmpRoot: filepath.Join(t.TempDir(), "tmp"), Dialer: noNetwork(),
			Limits: DefaultLimits(), testAnyGit: true}
		a, err := ParseAddress("https://gitlab.com/g/r")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Refs(context.Background(), a, true); err == nil {
			t.Fatal("Refs passed with a failing ls-remote")
		}
		if len(rec.calls) != 2 {
			t.Fatalf("calls = %d, want init and one ls-remote", len(rec.calls))
		}
		for _, c := range rec.calls {
			if !slices.Equal(c.env, wantFetchEnv) {
				t.Errorf("%s env =\n%q\nwant\n%q", subcommand(c.args), c.env, wantFetchEnv)
			}
			flags := wantFetchFlags(proxyOf(t, c.args))
			if len(c.args) < len(flags) || !slices.Equal(c.args[:len(flags)], flags) {
				t.Errorf("args = %q, want them to start with %q", c.args, flags)
			}
		}
		// The URL is built through GitURL: .git on gitlab.com.
		ls := rec.calls[1].args
		if got := ls[slices.Index(ls, "--")+1]; got != "https://gitlab.com/g/r.git" {
			t.Errorf("git read %q", got)
		}
		if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
			t.Errorf("TmpRoot holds %v after a failed Refs", left)
		}
	})
	t.Run("every call", func(t *testing.T) {
		fx, _ := refsFixture(t, "main")
		fx.git("tag", "-a", "v1.0.0", "-m", "r")
		rec := &recGit{real: execGit(t), fail: func(string) bool { return false }}
		f := newFetcher(t, fx)
		f.Git, f.testAnyGit = rec, true
		if _, err := f.Refs(context.Background(), plainAddr, true); err != nil {
			t.Fatal(err)
		}
		wantEnv := slices.Clone(wantFetchEnv)
		wantEnv[slices.Index(wantEnv, "GIT_ALLOW_PROTOCOL=https")] = "GIT_ALLOW_PROTOCOL=file"
		wantEnv = append(wantEnv, fileTransport[1:]...)
		if len(rec.calls) != 4 {
			t.Fatalf("calls = %d, want init and three ls-remote", len(rec.calls))
		}
		for _, c := range rec.calls {
			if !slices.Equal(c.env, wantEnv) {
				t.Errorf("%s env =\n%q\nwant\n%q", subcommand(c.args), c.env, wantEnv)
			}
			flags := wantFetchFlags(proxyOf(t, c.args))
			if !slices.Equal(c.args[:len(flags)], flags) {
				t.Errorf("args = %q, want them to start with %q", c.args, flags)
			}
			if c.dir == "" || filepath.Dir(c.dir) != f.TmpRoot {
				t.Errorf("%s ran in %q, want a folder of TmpRoot", subcommand(c.args), c.dir)
			}
		}
		if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
			t.Errorf("TmpRoot holds %v after Refs", left)
		}
	})
	t.Run("same refusals as Skills before any git", func(t *testing.T) {
		if _, err := (Fetcher{}).Refs(context.Background(), plainAddr, false); err != ErrFetchOff {
			t.Errorf("no git: err = %v, want ErrFetchOff", err)
		}
		f := Fetcher{Git: scriptGit{}, TmpRoot: t.TempDir(), Dialer: noNetwork()}
		if _, err := f.Refs(context.Background(), plainAddr, false); err != errNotGroupGit {
			t.Errorf("a wrapper git: err = %v, want errNotGroupGit", err)
		}
	})
}

// chain adds n commits on top of branch with fast-import (one git call, so a
// 600-commit history is quick) and returns their ids, oldest first. salt
// makes the commits of a rewritten history differ from the first ones; body
// sets skills/a/SKILL.md's body at the given positions (0-based).
func (fx *fixture) chain(branch string, n int, salt string, body map[int]string) []string {
	fx.t.Helper()
	parent := fx.git("rev-parse", "refs/heads/"+branch)
	var b strings.Builder
	for i := range n {
		msg := fmt.Sprintf("%s %d", salt, i)
		fmt.Fprintf(&b, "commit refs/heads/%s\ncommitter t <t@example.com> %d +0000\ndata %d\n%s\n", branch, 1700000000+i, len(msg), msg)
		if i == 0 {
			fmt.Fprintf(&b, "from %s\n", parent)
		}
		if s, ok := body[i]; ok {
			md := skillMD("a", s)
			fmt.Fprintf(&b, "M 100644 inline skills/a/SKILL.md\ndata %d\n%s\n", len(md), md)
		}
		b.WriteString("\n")
	}
	runGitT(fx.t, fx.dir, []byte(b.String()), "fast-import", "--quiet")
	ids := strings.Fields(fx.git("rev-list", "--reverse", parent+".."+"refs/heads/"+branch))
	if len(ids) != n {
		fx.t.Fatalf("chain made %d commits, want %d", len(ids), n)
	}
	return ids
}

// branchFixture is main with the skill a at skills/a and n commits in all;
// ids[i] is commit i+1.
func branchFixture(t *testing.T, n int, body map[int]string) (*fixture, []string) {
	t.Helper()
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "one"), 0o644)
	first := fx.commit("one")
	shifted := map[int]string{}
	for i, s := range body {
		shifted[i-1] = s
	}
	return fx, append([]string{first}, fx.chain("main", n-1, "c", shifted)...)
}

func branchWant(head, offer, pinned string) FetchWant {
	return FetchWant{Ref: "refs/heads/main", Object: head, Commit: head, Offer: offer, Ancestor: pinned}
}

var wantA = []FoundSkill{{Name: "a", Path: "skills/a"}}

// fetchCalls is the fetch calls rec saw, as their argument lists past the -c
// pairs.
func fetchCalls(rec *recGit) [][]string {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var out [][]string
	for _, c := range rec.calls {
		if subcommand(c.args) != "fetch" {
			continue
		}
		i := slices.Index(c.args, "fetch")
		out = append(out, c.args[i:])
	}
	return out
}

func TestVersionFetchesTheNamedRef(t *testing.T) {
	fx, c1 := refsFixture(t, "main")
	fx.git("tag", "v1.0.0")
	fx.write("skills/a/SKILL.md", skillMD("a", "two"), 0o644)
	c2 := fx.commit("two")
	fx.git("tag", "v1.1.0")
	fx.write("skills/a/SKILL.md", skillMD("a", "three"), 0o644)
	fx.commit("three")
	f := newFetcher(t, fx)
	rec := &recGit{real: execGit(t), fail: func(string) bool { return false }}
	f.Git, f.testAnyGit = rec, true
	w := FetchWant{Ref: "refs/tags/v1.1.0", Object: c2, Commit: c2, Tag: "v1.1.0", Offer: c2}
	found, err := f.Version(context.Background(), plainAddr, w, wantA)
	if err != nil {
		t.Fatal(err)
	}
	if found.Commit != c2 || found.Tag != "v1.1.0" || !reflect.DeepEqual(found.Skills, wantA) {
		t.Errorf("found = %+v", found)
	}
	if got := readFound(t, found, "a/SKILL.md"); got != skillMD("a", "two") {
		t.Errorf("staged SKILL.md = %q, want the tag's", got)
	}
	// One fetch, by name, shallow; no commit id is ever fetched.
	calls := fetchCalls(rec)
	want := []string{"fetch", "--depth=1", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules",
		"--", "file://" + fx.dir, "+refs/tags/v1.1.0:" + fetchedRef}
	if len(calls) != 1 || !slices.Equal(calls[0], want) {
		t.Errorf("fetch calls = %q, want %q", calls, want)
	}
	for _, c := range calls {
		for _, a := range c {
			if strings.Contains(a, c1) || strings.Contains(a, c2) {
				t.Errorf("a fetch named a commit id: %q", c)
			}
		}
	}
	if left := tmpEntries(t, f.TmpRoot); !slices.Equal(left, []string{filepath.Base(found.Dir)}) {
		t.Errorf("TmpRoot holds %v, want only the found folder", left)
	}
}

func TestVersionRefMovedRefused(t *testing.T) {
	t.Run("before the fetch", func(t *testing.T) {
		fx, ids := branchFixture(t, 3, nil)
		f := newFetcher(t, fx)
		moved := false
		f.Git = hookGit{ExecGit: execGit(t), before: func(dir string, args []string) {
			if subcommand(args) == "fetch" && !moved {
				moved = true
				fx.chain("main", 1, "moved", nil)
			}
		}}
		f.testAnyGit = true
		_, err := f.Version(context.Background(), plainAddr, branchWant(ids[2], ids[1], ids[0]), wantA)
		if !errors.Is(err, errRefMoved) {
			t.Fatalf("err = %v, want errRefMoved", err)
		}
		if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
			t.Errorf("TmpRoot holds %v", left)
		}
	})
	t.Run("during the walk", func(t *testing.T) {
		fx, ids := branchFixture(t, 3, nil)
		f := newFetcher(t, fx)
		fetches := 0
		f.Git = hookGit{ExecGit: execGit(t), before: func(dir string, args []string) {
			if subcommand(args) == "fetch" {
				if fetches++; fetches == 2 {
					fx.chain("main", 1, "moved", nil)
				}
			}
		}}
		f.testAnyGit = true
		_, err := f.Version(context.Background(), plainAddr, branchWant(ids[2], ids[1], ids[0]), wantA)
		if !errors.Is(err, errRefMoved) {
			t.Fatalf("err = %v, want errRefMoved (the walk must prove from the listed head only)", err)
		}
	})
	t.Run("the listed object is checked, not only the commit", func(t *testing.T) {
		fx, c1 := refsFixture(t, "main")
		fx.git("tag", "v1.0.0")
		f := newFetcher(t, fx)
		w := FetchWant{Ref: "refs/tags/v1.0.0", Object: strings.Repeat("e", 40), Commit: c1, Tag: "v1.0.0", Offer: c1}
		if _, err := f.Version(context.Background(), plainAddr, w, wantA); !errors.Is(err, errRefMoved) {
			t.Fatalf("err = %v, want errRefMoved", err)
		}
	})
}

func TestVersionAnnotatedTagPeeled(t *testing.T) {
	fx, c1 := refsFixture(t, "main")
	fx.git("tag", "-a", "v1.2.0", "-m", "release")
	tagObj := fx.git("rev-parse", "refs/tags/v1.2.0")
	if tagObj == c1 {
		t.Fatal("fixture: the annotated tag names its commit directly")
	}
	f := newFetcher(t, fx)
	// FetchWant.Object is the tag object (R6); Commit and Offer its commit.
	w := FetchWant{Ref: "refs/tags/v1.2.0", Object: tagObj, Commit: c1, Tag: "v1.2.0", Offer: c1}
	found, err := f.Version(context.Background(), plainAddr, w, wantA)
	if err != nil {
		t.Fatal(err)
	}
	if found.Commit != c1 {
		t.Errorf("Commit = %s, want the peeled %s", found.Commit, c1)
	}
	// The tag object given as the commit is refused: Commit is the peeled one.
	w.Commit, w.Offer = tagObj, tagObj
	if _, err := f.Version(context.Background(), plainAddr, w, wantA); !errors.Is(err, errRefMoved) {
		t.Errorf("err = %v, want errRefMoved", err)
	}
}

func TestVersionAncestorFound(t *testing.T) {
	// 30 commits; pinned at 5, offered head at 20, current head 30. The
	// offered head's SKILL.md differs from the head's, so the tree read is
	// the offer's.
	fx, ids := branchFixture(t, 30, map[int]string{19: "offered", 29: "head"})
	f := newFetcher(t, fx)
	rec := &recGit{real: execGit(t), fail: func(string) bool { return false }}
	f.Git, f.testAnyGit = rec, true
	found, err := f.Version(context.Background(), plainAddr, branchWant(ids[29], ids[19], ids[4]), wantA)
	if err != nil {
		t.Fatal(err)
	}
	if found.Commit != ids[19] || found.Tag != "" {
		t.Errorf("found = %+v, want the offered head %s", found, ids[19])
	}
	if got := readFound(t, found, "a/SKILL.md"); got != skillMD("a", "offered") {
		t.Errorf("staged SKILL.md = %q, want the offered head's", got)
	}
	// The walk stops as soon as both are proven: one deepen step.
	calls := fetchCalls(rec)
	if len(calls) != 2 || calls[1][1] != "--deepen=100" ||
		!slices.Equal(calls[1][len(calls[1])-3:], []string{"--", "file://" + fx.dir, "+refs/heads/main:" + fetchedRef}) {
		t.Errorf("fetch calls = %q, want the shallow fetch and one --deepen=100 of the same ref", calls)
	}

	// The head itself offered (it has not moved since it was sighted).
	if _, err := f.Version(context.Background(), plainAddr, branchWant(ids[29], ids[29], ids[4]), wantA); err != nil {
		t.Errorf("offer = head: %v", err)
	}
}

func TestVersionOfferGone(t *testing.T) {
	// Rewritten after commit 10: commit 20 left the branch, commit 5 is
	// still in it.
	fx, ids := branchFixture(t, 30, nil)
	fx.git("update-ref", "refs/heads/main", ids[9])
	head := fx.chain("main", 20, "rewritten", nil)[19]
	f := newFetcher(t, fx)
	_, err := f.Version(context.Background(), plainAddr, branchWant(head, ids[19], ids[4]), wantA)
	if !errors.Is(err, ErrOfferGone) {
		t.Fatalf("err = %v, want ErrOfferGone", err)
	}
	if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
		t.Errorf("TmpRoot holds %v", left)
	}
}

func TestVersionForcePushNotAncestor(t *testing.T) {
	// Rewritten after commit 4: the pinned commit 5 is gone, and the
	// offered head with it.
	fx, ids := branchFixture(t, 30, nil)
	fx.git("update-ref", "refs/heads/main", ids[3])
	newIDs := fx.chain("main", 26, "rewritten", nil)
	head := newIDs[25]
	f := newFetcher(t, fx)
	if _, err := f.Version(context.Background(), plainAddr, branchWant(head, ids[19], ids[4]), wantA); !errors.Is(err, ErrNotAncestor) {
		t.Fatalf("offer gone too: err = %v, want ErrNotAncestor", err)
	}
	// The offered head is a new commit, still in the branch: the pinned one
	// is not in its history.
	if _, err := f.Version(context.Background(), plainAddr, branchWant(head, newIDs[15], ids[4]), wantA); !errors.Is(err, ErrNotAncestor) {
		t.Fatalf("offer in the branch: err = %v, want ErrNotAncestor", err)
	}
	// The pinned commit is still in the branch but not in the offered
	// head's history: a head sighted on a side line merged later.
	side := newFixture(t, "main")
	side.write("skills/a/SKILL.md", skillMD("a", "one"), 0o644)
	side.commit("one")
	side.git("checkout", "-q", "-b", "side")
	side.write("skills/a/side.md", "side", 0o644)
	sideHead := side.commit("side")
	side.git("checkout", "-q", "main")
	side.write("skills/a/main.md", "main", 0o644)
	pinned := side.commit("main")
	side.git("merge", "-q", "--no-edit", "side")
	mergeHead := side.git("rev-parse", "HEAD")
	fside := newFetcher(t, side)
	if _, err := fside.Version(context.Background(), plainAddr, branchWant(mergeHead, sideHead, pinned), wantA); !errors.Is(err, ErrNotAncestor) {
		t.Fatalf("side line: err = %v, want ErrNotAncestor", err)
	}
}

// plantAfterFetch is real git that, once the first fetch has run, writes
// obj (a raw commit object) into the fetch's repository with no ref to it:
// a remote that sends an unreferenced copy of a commit.
type plantAfterFetch struct {
	clone.ExecGit
	t       *testing.T
	obj     []byte
	planted *bool
}

func (g plantAfterFetch) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	out, err := g.ExecGit.Run(ctx, dir, env, args...)
	if err == nil && subcommand(args) == "fetch" && !*g.planted {
		*g.planted = true
		runGitT(g.t, dir, g.obj, "hash-object", "-t", "commit", "-w", "--stdin")
	}
	return out, err
}

func (g plantAfterFetch) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	return g.ExecGit.Stream(ctx, dir, env, stdin, stdout, args...)
}

// A pinned commit that is in the fetch's repository but not in the head's
// history (the remote sent a copy of it outside the branch) is not there: a
// force push that dropped the pin stays ErrNotAncestor, never ErrOfferGone.
func TestVersionUnreferencedPinIsNotThere(t *testing.T) {
	fx, ids := branchFixture(t, 30, nil)
	raw, err := exec.Command("git", "-C", fx.dir, "cat-file", "commit", ids[4]).Output()
	if err != nil {
		t.Fatal(err)
	}
	fx.git("update-ref", "refs/heads/main", ids[3])
	head := fx.chain("main", 26, "rewritten", nil)[25]
	f := newFetcher(t, fx)
	planted := false
	f.Git, f.testAnyGit = plantAfterFetch{ExecGit: execGit(t), t: t, obj: raw, planted: &planted}, true
	if _, err := f.Version(context.Background(), plainAddr, branchWant(head, ids[19], ids[4]), wantA); !errors.Is(err, ErrNotAncestor) {
		t.Fatalf("err = %v, want ErrNotAncestor", err)
	}
	if !planted {
		t.Fatal("the pinned commit was never planted")
	}
}

// merge128Git is plantAfterFetch with every merge-base ending in status 128,
// as a newer git ends it ("Could not read <id>") on a commit whose parent is
// not in the repository, so the test does not depend on the git it runs on.
type merge128Git struct {
	plantAfterFetch
	revList128 bool // rev-list (a stream) ends with status 128 as well
}

func (g merge128Git) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	if g.revList128 && subcommand(args) == "rev-list" {
		return fmt.Errorf("git rev-list: %w", exec.Command("sh", "-c", "exit 128").Run())
	}
	return g.plantAfterFetch.Stream(ctx, dir, env, stdin, stdout, args...)
}

func (g merge128Git) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	if subcommand(args) == "merge-base" {
		err := exec.Command("sh", "-c", "echo 'error: Could not read x' >&2; exit 128").Run()
		return nil, fmt.Errorf("git merge-base: %w", err)
	}
	return g.plantAfterFetch.Run(ctx, dir, env, args...)
}

// The same unreferenced pin, on a git whose merge-base ends with status 128
// when it meets the planted commit's missing parent: still ErrNotAncestor,
// not a git error that the next check would only try again (#433).
func TestVersionUnreferencedPinIsNotThereWhenMergeBaseCannotRead(t *testing.T) {
	fx, ids := branchFixture(t, 30, nil)
	raw, err := exec.Command("git", "-C", fx.dir, "cat-file", "commit", ids[4]).Output()
	if err != nil {
		t.Fatal(err)
	}
	fx.git("update-ref", "refs/heads/main", ids[3])
	head := fx.chain("main", 26, "rewritten", nil)[25]
	f := newFetcher(t, fx)
	planted := false
	f.Git, f.testAnyGit = merge128Git{plantAfterFetch: plantAfterFetch{ExecGit: execGit(t), t: t, obj: raw, planted: &planted}}, true
	if _, err := f.Version(context.Background(), plainAddr, branchWant(head, ids[19], ids[4]), wantA); !errors.Is(err, ErrNotAncestor) {
		t.Fatalf("err = %v, want ErrNotAncestor", err)
	}
	if !planted {
		t.Fatal("the pinned commit was never planted")
	}
}

// When rev-list ends with status 128 too, nothing is cleared: the answer is
// the git error, never a verdict (ErrNotAncestor would mark the source as
// changed, ErrOfferGone would withdraw an offer, ErrNotProven would block it).
func TestVersionMergeBaseAndRevListBoth128IsAnError(t *testing.T) {
	fx, ids := branchFixture(t, 30, nil)
	raw, err := exec.Command("git", "-C", fx.dir, "cat-file", "commit", ids[4]).Output()
	if err != nil {
		t.Fatal(err)
	}
	fx.git("update-ref", "refs/heads/main", ids[3])
	head := fx.chain("main", 26, "rewritten", nil)[25]
	f := newFetcher(t, fx)
	planted := false
	f.Git, f.testAnyGit = merge128Git{plantAfterFetch: plantAfterFetch{ExecGit: execGit(t), t: t, obj: raw, planted: &planted}, revList128: true}, true
	_, err = f.Version(context.Background(), plainAddr, branchWant(head, ids[19], ids[4]), wantA)
	if err == nil {
		t.Fatal("err = nil")
	}
	for _, verdict := range []error{ErrNotAncestor, ErrOfferGone, ErrNotProven} {
		if errors.Is(err, verdict) {
			t.Fatalf("err = %v, a verdict", err)
		}
	}
	if exitCode(err) != 128 {
		t.Fatalf("err = %v, want the merge-base status 128", err)
	}
}

// lineFinder finds the line wherever the writes cut it.
func TestLineFinder(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef01234567"
	for name, chunks := range map[string][]string{
		"whole":      {"aaa\n" + id + "\nbbb\n"},
		"cut":        {"aaa\n0123456789abc", "def0123456789abcdef01234567\nbbb\n"},
		"bytewise":   strings.Split(id+"\n", ""),
		"first line": {id + "\n"},
	} {
		f := &lineFinder{want: id}
		var err error
		for _, c := range chunks {
			if _, err = f.Write([]byte(c)); err != nil {
				break
			}
		}
		if !errors.Is(err, errLineFound) {
			t.Errorf("%s: err = %v, want errLineFound", name, err)
		}
	}
	for name, chunks := range map[string][]string{
		"absent":         {"aaa\n", "bbb\n"},
		"longer line":    {id + "0\n"},
		"shorter prefix": {id[:39] + "\n"},
		"in a longer":    {"x" + id + "\n"},
	} {
		f := &lineFinder{want: id}
		for _, c := range chunks {
			if _, err := f.Write([]byte(c)); err != nil {
				t.Errorf("%s: err = %v", name, err)
			}
		}
		if f.lastIs() {
			t.Errorf("%s: found", name)
		}
	}
	f := &lineFinder{want: id}
	f.Write([]byte("aaa\n" + id))
	if !f.lastIs() {
		t.Error("a last line with no newline is not found")
	}
}

// The status 128 of merge-base is also cleared the other way: a commit that
// is in the head's history stays an ancestor (the rev-list listing of the head's history holds it), so the
// offer of a real update is not refused for a git that ends merge-base so.
func TestVersionAncestorWhenMergeBaseEndsWith128(t *testing.T) {
	fx, ids := branchFixture(t, 30, nil)
	f := newFetcher(t, fx)
	f.Git, f.testAnyGit = merge128Git{plantAfterFetch: plantAfterFetch{ExecGit: execGit(t), t: t, planted: new(bool)}}, true
	// The plant happens after the first fetch: an empty object would fail, so mark it done.
	*f.Git.(merge128Git).planted = true
	found, err := f.Version(context.Background(), plainAddr, branchWant(ids[29], ids[20], ids[4]), wantA)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if found.Commit != ids[20] {
		t.Errorf("Commit = %s", found.Commit)
	}
}

// An offer older than the pin, with the pin still in the head's history,
// gets one verdict whether the walk reads the whole history (50 commits)
// or proves early that nothing newer is missing (400 commits): ErrOfferGone.
func TestVersionOfferOlderThanPinSameVerdictAtAnyLength(t *testing.T) {
	for _, n := range []int{50, 400} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			fx, ids := branchFixture(t, n, nil)
			f := newFetcher(t, fx)
			if _, err := f.Version(context.Background(), plainAddr, branchWant(ids[n-1], ids[9], ids[n-11]), wantA); !errors.Is(err, ErrOfferGone) {
				t.Fatalf("err = %v, want ErrOfferGone", err)
			}
			if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
				t.Errorf("TmpRoot holds %v", left)
			}
		})
	}
}

func TestVersionAncestorDeepIsProven(t *testing.T) {
	// 800 commits, the pin 700 back: past the plan's old 500-commit bound,
	// proven by the growing steps 100, 200, 400 (depth 701).
	fx, ids := branchFixture(t, 800, nil)
	head := ids[799]
	f := newFetcher(t, fx)
	rec := &recGit{real: execGit(t), fail: func(string) bool { return false }}
	f.Git, f.testAnyGit = rec, true
	found, err := f.Version(context.Background(), plainAddr, branchWant(head, ids[790], ids[99]), wantA)
	if err != nil {
		t.Fatalf("pinned 700 back: %v", err)
	}
	if found.Commit != ids[790] {
		t.Errorf("Commit = %s", found.Commit)
	}
	var deepen []string
	for _, c := range fetchCalls(rec) {
		if strings.HasPrefix(c[1], "--deepen=") {
			deepen = append(deepen, c[1])
		}
	}
	if !slices.Equal(deepen, []string{"--deepen=100", "--deepen=200", "--deepen=400"}) {
		t.Errorf("deepen steps = %v", deepen)
	}
	for i, want := range []int{100, 200, 400, 800, 1600, 3200, 6400, 6400, 6400} {
		if got := deepenStep(i); got != want {
			t.Errorf("deepenStep(%d) = %d, want %d", i, got, want)
		}
	}
}

func TestVersionAncestorBeyondBoundNotProven(t *testing.T) {
	// The walk ends (here: after one step, standing for the transfer cap or
	// the time limit) still shallow, with a commit unproven: no verdict.
	fx, ids := branchFixture(t, 800, nil)
	head := ids[799]
	f := newFetcher(t, fx)
	f.testDeepens = 1
	for name, w := range map[string]FetchWant{
		"pin beyond":                     branchWant(head, ids[790], ids[99]),
		"pin and offer beyond":           branchWant(head, ids[100], ids[99]),
		"pin not proven yet, offer read": branchWant(head, ids[799], ids[600]),
	} {
		if _, err := f.Version(context.Background(), plainAddr, w, wantA); !errors.Is(err, ErrNotProven) {
			t.Errorf("%s: err = %v, want ErrNotProven", name, err)
		}
	}
	if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
		t.Errorf("TmpRoot holds %v", left)
	}
}

func TestVersionOfferGoneBeforeTheWholeHistory(t *testing.T) {
	// Rewritten after commit 750 of 800: the offer (771) left, the pin (741)
	// is read in the first step, and everything not read is older than the
	// pin, so the offer is known gone without reading the whole history.
	fx, ids := branchFixture(t, 800, nil)
	fx.git("update-ref", "refs/heads/main", ids[749])
	head := fx.chain("main", 50, "rewritten", nil)[49]
	f := newFetcher(t, fx)
	rec := &recGit{real: execGit(t), fail: func(string) bool { return false }}
	f.Git, f.testAnyGit = rec, true
	if _, err := f.Version(context.Background(), plainAddr, branchWant(head, ids[770], ids[740]), wantA); !errors.Is(err, ErrOfferGone) {
		t.Fatalf("err = %v, want ErrOfferGone", err)
	}
	if n := len(fetchCalls(rec)); n != 2 {
		t.Errorf("%d fetches, want 2", n)
	}
	// A pin not in the head's history is no such proof: read on.
	f.testDeepens = 1
	f.Git = execGit(t)
	if _, err := f.Version(context.Background(), plainAddr, branchWant(head, ids[770], ids[10]), wantA); !errors.Is(err, ErrNotProven) {
		t.Errorf("pin beyond: err = %v, want ErrNotProven", err)
	}
}

// deepenFails is real git whose --deepen fetches fail as fail says, after
// before runs.
type deepenFails struct {
	clone.ExecGit
	before func()
	fail   error
}

func (g deepenFails) deepen(args []string) bool {
	return subcommand(args) == "fetch" && slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--deepen=") })
}

func (g deepenFails) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	if g.deepen(args) {
		if g.before != nil {
			g.before()
		}
		if g.fail != nil {
			return nil, g.fail
		}
	}
	return g.ExecGit.Run(ctx, dir, env, args...)
}

func (g deepenFails) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	return g.ExecGit.Stream(ctx, dir, env, stdin, stdout, args...)
}

func TestVersionWalkEndedByCapsIsNotProven(t *testing.T) {
	fx, ids := branchFixture(t, 30, nil)
	w := branchWant(ids[29], ids[19], ids[4])
	t.Run("transfer cap", func(t *testing.T) {
		f := newFetcher(t, fx)
		f.Git = deepenFails{ExecGit: execGit(t), fail: errors.New("git fetch: fatal: attempting to allocate 70000000 over limit 67108864")}
		f.testAnyGit = true
		if _, err := f.Version(context.Background(), plainAddr, w, wantA); !errors.Is(err, ErrNotProven) {
			t.Errorf("err = %v, want ErrNotProven", err)
		}
	})
	t.Run("time limit", func(t *testing.T) {
		f := newFetcher(t, fx)
		f.Limits.FetchTime = 2 * time.Second
		f.Git = deepenFails{ExecGit: execGit(t), before: func() { time.Sleep(2500 * time.Millisecond) }}
		f.testAnyGit = true
		if _, err := f.Version(context.Background(), plainAddr, w, wantA); !errors.Is(err, ErrNotProven) {
			t.Errorf("err = %v, want ErrNotProven", err)
		}
	})
	t.Run("shutdown is no verdict", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f := newFetcher(t, fx)
		f.Git = deepenFails{ExecGit: execGit(t), before: cancel}
		f.testAnyGit = true
		_, err := f.Version(ctx, plainAddr, w, wantA)
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrNotProven) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	})
	t.Run("another failure is retried", func(t *testing.T) {
		f := newFetcher(t, fx)
		boom := errors.New("git fetch: the remote hung up")
		f.Git = deepenFails{ExecGit: execGit(t), fail: boom}
		f.testAnyGit = true
		if _, err := f.Version(context.Background(), plainAddr, w, wantA); !errors.Is(err, boom) {
			t.Errorf("err = %v, want the fetch's own error", err)
		}
	})
}

func TestVersionStopsAtTheWholeHistory(t *testing.T) {
	// A short branch is read whole by the first step: no more fetches.
	fx, ids := branchFixture(t, 5, nil)
	fx.git("update-ref", "refs/heads/main", ids[2])
	head := fx.chain("main", 3, "rewritten", nil)[2]
	f := newFetcher(t, fx)
	rec := &recGit{real: execGit(t), fail: func(string) bool { return false }}
	f.Git, f.testAnyGit = rec, true
	if _, err := f.Version(context.Background(), plainAddr, branchWant(head, ids[4], ids[0]), wantA); !errors.Is(err, ErrOfferGone) {
		t.Fatalf("err = %v, want ErrOfferGone", err)
	}
	if n := len(fetchCalls(rec)); n != 2 {
		t.Errorf("%d fetches, want 2: a repository read whole is not deepened again", n)
	}
}

func wantVersionRefusal(t *testing.T, f Fetcher, err error, code string) {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) || r.Code != code {
		t.Fatalf("err = %v, want a %s refusal", err, code)
	}
	if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
		t.Fatalf("a refused fetch left %v in TmpRoot", left)
	}
}

func TestVersionSkillMovedFolder(t *testing.T) {
	for name, build := range map[string]func(fx *fixture){
		"moved": func(fx *fixture) {
			fx.git("mv", "skills/a", "skills/b")
		},
		"deleted": func(fx *fixture) {
			fx.git("rm", "-q", "-r", "skills/a")
			fx.write("README.md", "x", 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx, _ := refsFixture(t, "main")
			build(fx)
			c := fx.commit("moved")
			fx.git("tag", "v1.1.0")
			f := newFetcher(t, fx)
			w := FetchWant{Ref: "refs/tags/v1.1.0", Object: c, Commit: c, Tag: "v1.1.0", Offer: c}
			_, err := f.Version(context.Background(), plainAddr, w, wantA)
			wantVersionRefusal(t, f, err, RefusalSkillMoved)
		})
	}
	t.Run("a skill below the folder now", func(t *testing.T) {
		fx, _ := refsFixture(t, "main")
		fx.git("mv", "skills/a/SKILL.md", "skills/a/inner.md")
		fx.write("skills/a/sub/SKILL.md", skillMD("a", "x"), 0o644)
		c := fx.commit("nested")
		fx.git("tag", "v1.1.0")
		f := newFetcher(t, fx)
		w := FetchWant{Ref: "refs/tags/v1.1.0", Object: c, Commit: c, Tag: "v1.1.0", Offer: c}
		_, err := f.Version(context.Background(), plainAddr, w, wantA)
		wantVersionRefusal(t, f, err, RefusalSkillMoved)
	})
}

func TestVersionSkillRenamed(t *testing.T) {
	for name, header := range map[string]string{
		"another name":   skillMD("b", "x"),
		"a name refused": skillMD("Not Valid", "x"),
	} {
		t.Run(name, func(t *testing.T) {
			fx, _ := refsFixture(t, "main")
			fx.write("skills/a/SKILL.md", header, 0o644)
			c := fx.commit("renamed")
			fx.git("tag", "v1.1.0")
			f := newFetcher(t, fx)
			w := FetchWant{Ref: "refs/tags/v1.1.0", Object: c, Commit: c, Tag: "v1.1.0", Offer: c}
			_, err := f.Version(context.Background(), plainAddr, w, wantA)
			wantVersionRefusal(t, f, err, RefusalSkillRenamed)
		})
	}
}

func TestVersionRefusesWhatAddRefuses(t *testing.T) {
	lim := DefaultLimits()
	cases := []struct {
		name       string
		build      func(fx *fixture)
		code, text string
		index      bool // the case adds to the index only: commit it as it is
	}{
		{"symlink", func(fx *fixture) { fx.symlink("skills/a/creds", "../../../etc/passwd") },
			"unsafe_content", unsafeText(reasonSymlink), false},
		{"gitlink", func(fx *fixture) {
			fx.index("160000", fx.git("rev-parse", "HEAD"), "skills/a/vendor")
		}, "unsafe_content", unsafeText(reasonGitlink), true},
		{"case clash", func(fx *fixture) {
			fx.write("skills/a/Read.md", "x", 0o644)
			fx.write("skills/a/read.md", "y", 0o644)
		}, "unsafe_content", unsafeText(reasonCaseClash), false},
		{".gitattributes", func(fx *fixture) { fx.write("skills/a/.gitattributes", "*.md filter=lfs\n", 0o644) },
			"unsafe_content", unsafeText(reasonAttributes), false},
		{"non-ASCII path", func(fx *fixture) { fx.write("skills/a/café.md", "x", 0o644) },
			"unsafe_content", unsafeText(reasonCharacters), false},
		{"oversize", func(fx *fixture) {
			fx.index("100644", fx.blob(make([]byte, lim.FileBytes+1)), "skills/a/big.bin")
		}, "too_large", fmt.Sprintf(TooLargeFormat, lim.SkillFiles, lim.FileBytes>>20), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, branch := range []bool{false, true} {
				fx, c1 := refsFixture(t, "main")
				fx.git("tag", "v1.0.0")
				tc.build(fx)
				commit := fx.commit
				if tc.index {
					commit = fx.commitIndex
				}
				c := commit("bad")
				fx.git("tag", "v1.1.0")
				w := FetchWant{Ref: "refs/tags/v1.1.0", Object: c, Commit: c, Tag: "v1.1.0", Offer: c}
				if branch {
					w = branchWant(c, c, c1)
				}
				f := newFetcher(t, fx)
				_, err := f.Version(context.Background(), plainAddr, w, wantA)
				wantFetchRefusal(t, f, err, tc.code, tc.text)
			}
		})
	}
}

func TestVersionRefusesABadWant(t *testing.T) {
	c, d := strings.Repeat("c", 40), strings.Repeat("d", 40)
	tag := FetchWant{Ref: "refs/tags/v1.1.0", Object: c, Commit: c, Tag: "v1.1.0", Offer: c}
	cases := map[string]struct {
		w      FetchWant
		skills []FoundSkill
	}{
		"no skills":                        {tag, nil},
		"a commit as the ref":              {FetchWant{Ref: c, Object: c, Commit: c, Offer: c}, wantA},
		"a ref outside heads/tags":         {FetchWant{Ref: "refs/pull/1/head", Object: c, Commit: c, Offer: c, Ancestor: d}, wantA},
		"an option as the ref":             {FetchWant{Ref: "--upload-pack=x", Object: c, Commit: c, Offer: c}, wantA},
		"a short commit":                   {FetchWant{Ref: "refs/tags/v1.1.0", Object: c, Commit: "cccc", Tag: "v1.1.0", Offer: "cccc"}, wantA},
		"an option as the offer":           {FetchWant{Ref: "refs/heads/main", Object: c, Commit: c, Offer: "--all", Ancestor: d}, wantA},
		"a tag that offers another commit": {FetchWant{Ref: "refs/tags/v1.1.0", Object: c, Commit: c, Tag: "v1.1.0", Offer: d}, wantA},
		"a tag named apart from its ref":   {FetchWant{Ref: "refs/tags/v1.1.0", Object: c, Commit: c, Tag: "v1.2.0", Offer: c}, wantA},
		"a branch with no pinned commit":   {FetchWant{Ref: "refs/heads/main", Object: c, Commit: c, Offer: c}, wantA},
		"a tag with a pinned commit":       {FetchWant{Ref: "refs/tags/v1.1.0", Object: c, Commit: c, Tag: "v1.1.0", Offer: c, Ancestor: d}, wantA},
		"a bad skill name":                 {tag, []FoundSkill{{Name: "../a", Path: "skills/a"}}},
		"a bad skill path":                 {tag, []FoundSkill{{Name: "a", Path: "skills/../a"}}},
		"a path with a slash at the end":   {tag, []FoundSkill{{Name: "a", Path: "skills/a/"}}},
		"one name twice":                   {tag, []FoundSkill{{Name: "a", Path: "skills/a"}, {Name: "a", Path: "skills/b"}}},
		"one path twice":                   {tag, []FoundSkill{{Name: "a", Path: "skills/a"}, {Name: "b", Path: "skills/a"}}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rec := &recGit{real: execGit(t)}
			f := Fetcher{Git: rec, TmpRoot: filepath.Join(t.TempDir(), "tmp"), Dialer: noNetwork(), testAnyGit: true}
			if _, err := f.Version(context.Background(), plainAddr, tc.w, tc.skills); err == nil {
				t.Fatal("accepted")
			}
			if len(rec.calls) != 0 {
				t.Errorf("git ran for a bad want: %d calls", len(rec.calls))
			}
		})
	}
}

func TestVersionManySkillsOfOneRepository(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
	fx.write("skills/b/SKILL.md", skillMD("b", "y"), 0o644)
	fx.write("SKILL.md", skillMD("top", "z"), 0o644)
	c := fx.commit("one")
	fx.git("tag", "v1.0.0")
	f := newFetcher(t, fx)
	w := FetchWant{Ref: "refs/tags/v1.0.0", Object: c, Commit: c, Tag: "v1.0.0", Offer: c}
	want := []FoundSkill{{Name: "a", Path: "skills/a"}, {Name: "b", Path: "skills/b"}}
	found, err := f.Version(context.Background(), plainAddr, w, want)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(found.Skills, want) || readFound(t, found, "b/SKILL.md") != skillMD("b", "y") {
		t.Errorf("found = %+v", found)
	}
	// The repository's top is a skill folder too.
	found, err = f.Version(context.Background(), plainAddr, w, []FoundSkill{{Name: "top", Path: ""}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(found.Dir, "top", "skills", "a", "SKILL.md")); err != nil {
		t.Errorf("the top skill's files: %v", err)
	}
}
