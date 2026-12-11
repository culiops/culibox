package library

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
