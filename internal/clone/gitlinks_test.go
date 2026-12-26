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

	"github.com/culiops/culibox/internal/box"
)

// linkOut moves what is at rel in of's .git to a folder outside the repo and
// leaves a link there; a missing one becomes a link to a new empty folder, or
// file (file). It returns what the outside looks like now, to compare later.
func linkOut(t *testing.T, of, rel string, file bool) (outside func() string) {
	t.Helper()
	root := t.TempDir()
	at, to := filepath.Join(of, ".git", filepath.FromSlash(rel)), filepath.Join(root, "outside")
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	err := os.Rename(at, to)
	if errors.Is(err, fs.ErrNotExist) {
		if file {
			err = os.WriteFile(to, nil, 0o644)
		} else {
			err = os.Mkdir(to, 0o755)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, to, at)
	return func() string {
		var b strings.Builder
		if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			b.WriteString(strings.TrimPrefix(p, root) + "\n")
			if d.Type().IsRegular() {
				c, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				b.Write(c)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
}

// refPlaces is every place a write of refs/<rest> touches: the folders on the
// way and the ref, and the same under logs/.
func refPlaces(ref string) []string {
	var out []string
	parts := strings.Split(ref, "/")
	for i := range parts {
		p := strings.Join(parts[:i+1], "/")
		out = append(out, p, "logs/"+p)
	}
	return append(out, "logs", "packed-refs")
}

// #455: git writes through a link it finds in .git. A return refuses each one
// before any container runs, and leaves what is outside as it was.
func TestFetchRefusesALinkInGitDir(t *testing.T) {
	t.Parallel()
	const branch = "team/feat"
	hash := newFetchHash(t)
	places := append(refPlaces("refs/heads/box/"+branch), "objects", "objects/pack", "objects/info", "objects/ab", "shallow")
	places = append(places, refPlaces(quarantinePrefix+hash+"/"+branch)...)
	places = append(places, "logs/HEAD") // written too when HEAD names one of the two refs
	slices.Sort(places)
	for _, rel := range slices.Compact(places) {
		t.Run(strings.ReplaceAll(rel, "/", "."), func(t *testing.T) {
			t.Parallel()
			x := newFetchFx(t)
			x.inClone("branch", "-m", "feat", branch)
			x.req.Branch = branch
			real := strings.ReplaceAll(rel, hash, x.req.Clone.Hash())
			file := strings.HasSuffix(rel, branch) || rel == "packed-refs" || rel == "shallow" || rel == "logs/HEAD"
			outside := linkOut(t, x.of, real, file)
			was := outside()
			_, err := x.fetch()
			if rel == "objects" || rel == "objects/info" {
				// CheckOf refuses these first: the alternates file must be read inside .git.
				if !errors.Is(err, box.ErrUnboxableWorkspace) {
					t.Errorf("err = %v, want CheckOf's refusal", err)
				}
			} else if !errors.Is(err, ErrBoxRefsLinked) || !strings.Contains(err.Error(), ".git/"+real+" is a link") {
				t.Errorf("err = %v, want the refusal that names .git/%s", err, real)
			}
			if now := outside(); now != was {
				t.Errorf("the fetch wrote outside the repo:\n%s\nwas:\n%s", now, was)
			}
			if x.dock.calls != 0 {
				t.Error("a container ran before the refusal")
			}
			if left, _ := filepath.Glob(filepath.Join(x.req.TempDir, "*")); len(left) != 0 {
				t.Errorf("left in TempDir: %q", left)
			}
		})
	}
}

// newFetchHash is a stand-in for the clone's own hash in a quarantine ref: the
// table is built before any fixture is.
func newFetchHash(t *testing.T) string { t.Helper(); return "CLONEHASH" }

// onCall runs do once, right before the first git call whose subcommand is sub.
type onCall struct {
	*recGit
	sub  string
	do   func()
	done bool
}

func (o *onCall) before(args []string) {
	if !o.done && slices.Contains(args, o.sub) {
		o.done = true
		o.do()
	}
}

func (o *onCall) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	o.before(args)
	return o.recGit.Run(ctx, dir, env, args...)
}

// The places are looked at again right before each write: a link made while the
// container ran is refused too, by the import, the update of box/<branch> and
// the removal of the quarantine ref.
func TestFetchRefusesALinkMadeMeanwhile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, sub, rel string
		moved          bool // box/feat moved, only the clean-up was refused
	}{
		{"before the import", "bundle", "refs/agent-box", false},
		{"before the import (objects)", "bundle", "objects/pack", false},
		{"before box/feat moves", "list-heads", "logs/refs/heads/box", false},
		{"before the clean-up", "log", "logs/refs/agent-box", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			x := newFetchFx(t)
			var outside func() string
			var was string
			g := &onCall{recGit: x.rec, sub: tc.sub, do: func() { outside = linkOut(t, x.of, tc.rel, false); was = outside() }}
			res, err := Fetch(context.Background(), g, x.dock, x.req)
			if outside == nil {
				t.Fatalf("no %s call; err = %v", tc.sub, err)
			}
			if now := outside(); now != was {
				t.Errorf("the fetch wrote outside the repo:\n%s\nwas:\n%s", now, was)
			}
			if tc.moved {
				if err != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], ".git/"+tc.rel+" is a link") {
					t.Fatalf("res = %+v, err = %v, want a warning that names the link", res, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), ".git/"+tc.rel+" is a link") {
				t.Fatalf("err = %v, want the refusal", err)
			}
			if _, err := x.ofRev("refs/heads/box/feat"); err == nil {
				t.Error("box/feat was made")
			}
		})
	}
}

func TestDeleteRefusesALinkInGitDir(t *testing.T) {
	t.Parallel()
	const branch = "team/m"
	places := append(refPlaces("refs/heads/box/"+branch), refPlaces("refs/heads/main")...)
	places = append(places, "logs/HEAD") // HEAD is on main, which the transaction verifies
	slices.Sort(places)
	for _, rel := range slices.Compact(places) {
		t.Run(strings.ReplaceAll(rel, "/", "."), func(t *testing.T) {
			t.Parallel()
			of := makeOf(t, true)
			fixtureGit(t, of, "branch", "-M", "main")
			fixtureGit(t, of, "branch", "box/"+branch)
			want, base := wantOf(t, of, branch), baseOf(t, of)
			outside := linkOut(t, of, rel, strings.HasSuffix(rel, branch) || strings.HasSuffix(rel, "/main") || rel == "packed-refs" || rel == "logs/HEAD")
			was := outside()
			res, err := DeleteMergedBoxBranches(context.Background(), newRec(t), t.TempDir(), of, "main", base, want,
				func([]BoxBranch) error { t.Error("audited"); return nil })
			if !errors.Is(err, ErrBoxRefsLinked) || !strings.Contains(err.Error(), ".git/"+rel+" is a link") || len(res.Deleted) != 0 {
				t.Errorf("res = %+v, err = %v, want the refusal that names .git/%s", res, err, rel)
			}
			if now := outside(); now != was {
				t.Errorf("the delete wrote outside the repo:\n%s\nwas:\n%s", now, was)
			}
		})
	}
}

// The transaction itself looks again: the audit hook runs between the checks and
// the delete.
func TestDeleteRefusesALinkMadeMeanwhile(t *testing.T) {
	t.Parallel()
	of := deleteRepo(t)
	want, base := wantOf(t, of, "m"), baseOf(t, of)
	var outside func() string
	var was string
	res, err := DeleteMergedBoxBranches(context.Background(), newRec(t), t.TempDir(), of, "main", base, want, func([]BoxBranch) error {
		outside = linkOut(t, of, "logs/refs/heads/box", false)
		was = outside()
		return nil
	})
	if !errors.Is(err, ErrBoxRefsLinked) || errors.Is(err, ErrDeleteUnconfirmed) || len(res.Deleted) != 0 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if outside() != was || !refExists(t, of, "refs/heads/box/m") {
		t.Error("the refused delete changed something")
	}
}

// The reftable backend keeps refs/heads as a regular file: lstat of
// refs/heads/box is ENOTDIR, which is not a link and not an error. A link to refs
// itself (what git-new-workdir makes) is one: such a repo cannot be a clone_of,
// its config is a link too (CheckOf).
func TestRefuseLinksReftableAndSharedRefs(t *testing.T) {
	t.Parallel()
	w := gitWrites{refs: []string{"refs/heads/box/a/b"}}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "refs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "refs", "heads"), []byte("ref: refs/heads/.invalid\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (&hostRepo{gitDir: dir}).refuseLinks(w); err != nil {
		t.Fatalf("refs/heads as a file: %v", err)
	}
	wd := t.TempDir()
	mustSymlink(t, filepath.Join(dir, "refs"), filepath.Join(wd, "refs"))
	if err := (&hostRepo{gitDir: wd}).refuseLinks(w); !errors.Is(err, ErrBoxRefsLinked) {
		t.Fatalf("a linked refs: %v", err)
	}
	// .git itself, swapped for a link after the repo was opened.
	at := filepath.Join(t.TempDir(), ".git")
	mustSymlink(t, dir, at)
	if err := (&hostRepo{gitDir: at}).refuseLinks(w); !errors.Is(err, ErrBoxRefsLinked) || !strings.HasPrefix(err.Error(), ".git is a link") {
		t.Fatalf("a linked .git: %v", err)
	}
}

// checkCallEnv pins the environment of a recorded host call of a fetch or a
// delete. A call that writes in the repo runs on the config CuliBox wrote, made
// under tempDir, and nothing else added (#456, #457); the import alone gets the
// file transport (#372). Every other call has CleanEnv exactly (no replace refs or
// grafts, #422), plus the .git by name for the one that reads the config to copy.
func checkCallEnv(t *testing.T, of, tempDir string, c call) (writes bool) {
	t.Helper()
	if !slices.Equal(c.args[:len(hardenFlags)], hardenFlags) {
		t.Errorf("git %v is not hardened", c.args)
	}
	want := CleanEnv()
	switch sub := gitSubcommand(c.args); {
	case sub == "fetch":
		want, writes = append(fileOnlyEnv(), "GIT_REFLOG_ACTION=culibox clone fetch"), true
	case sub == "update-ref":
		writes = true
	case sub == "config" && slices.Contains(c.args, "--show-scope"):
		want = append(want, "GIT_DIR="+of+"/.git")
	}
	got := c.env
	if writes {
		want = append(want, "GIT_DIR="+of+"/.git")
		common := got[len(got)-1]
		if !strings.HasPrefix(common, "GIT_COMMON_DIR="+tempDir+"/git-") {
			t.Errorf("git %v writes with %q, want a common dir under %s", c.args, common, tempDir)
		}
		got = got[:len(got)-1]
	}
	if !slices.Equal(got, want) {
		t.Errorf("git %v: env = %v, want %v", c.args, got, want)
	}
	return writes
}

// A repo with no .git/logs gets one, and the reflog git would write.
func TestHostRepoMissingLogs(t *testing.T) {
	t.Parallel()
	x := newFetchFx(t)
	if err := os.RemoveAll(filepath.Join(x.of, ".git", "logs")); err != nil {
		t.Fatal(err)
	}
	if _, err := x.fetch(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(x.of, ".git", "logs", "refs", "heads", "box", "feat"))
	if err != nil || !strings.Contains(string(b), "CuliBox <culibox@localhost>") {
		t.Fatalf("reflog = %q, %v", b, err)
	}
}

// configHook puts a hook in the repo's config, one a newer git runs whatever
// core.hooksPath says, and returns the file it makes. It skips the test on a
// git that has no such hooks, after a hardened call on the repo's own config.
func configHook(t *testing.T, of string) (ran func() bool) {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "ran")
	for _, ev := range []string{"reference-transaction", "post-merge", "post-index-change"} {
		fixtureGit(t, of, "config", "hook."+ev+"-x.event", ev)
		fixtureGit(t, of, "config", "hook."+ev+"-x.command", "touch '"+marker+"' #")
	}
	ran = func() bool { _, err := os.Lstat(marker); return err == nil }
	if _, err := newRec(t).Run(context.Background(), of, CleanEnv(), hardened("update-ref", "refs/heads/probe", "HEAD")...); err != nil {
		t.Fatal(err)
	}
	if !ran() {
		t.Skip("this git runs no hook from a config")
	}
	fixtureGit(t, of, "-c", "hook.reference-transaction-x.command=true", "update-ref", "-d", "refs/heads/probe")
	os.Remove(marker)
	return ran
}

func TestFetchRunsNoConfigHook(t *testing.T) { // #457
	t.Parallel()
	x := newFetchFx(t)
	ran := configHook(t, x.of)
	for _, ff := range []bool{true, false} {
		x.req.FastForwardOnly = ff
		if _, err := x.fetch(); err != nil {
			t.Fatal(err)
		}
	}
	if ran() {
		t.Fatal("a hook from the repo's config ran during a return")
	}
}

func TestDeleteRunsNoConfigHook(t *testing.T) { // #457
	t.Parallel()
	of := deleteRepo(t)
	want, base := wantOf(t, of, "m"), baseOf(t, of)
	ran := configHook(t, of)
	res, err := DeleteMergedBoxBranches(context.Background(), newRec(t), t.TempDir(), of, "main", base, want, func([]BoxBranch) error { return nil })
	if err != nil || len(res.Deleted) != 1 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if ran() {
		t.Fatal("a hook from the repo's config ran during a delete")
	}
}

// writeGit writes a file of of's .git.
func writeGit(t *testing.T, of, rel, content string) {
	t.Helper()
	at := filepath.Join(of, ".git", filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The quarantine ref can hold the name of another ref, and git writes that one
// then: a branch of the user, or one whose folder or reflog is a link. A return
// drops such a ref first, and never follows it.
func TestFetchNeverFollowsASymbolicQuarantine(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ target, link string }{
		"the user's branch":                 {"refs/heads/main", ""},
		"no such branch":                    {"refs/heads/evil", ""},
		"a branch whose reflog is a link":   {"refs/heads/evil", "logs/refs/heads/evil"},
		"a branch in a folder that is one":  {"refs/heads/ext/main", "refs/heads/ext"},
		"HEAD on the user's branch":         {"HEAD", ""},
		"itself through HEAD (a log of it)": {"", "logs/HEAD"},
	} {
		for _, ff := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s ff=%v", name, ff), func(t *testing.T) {
				t.Parallel()
				x := newFetchFx(t)
				x.req.FastForwardOnly, x.req.RefuseCheckedOut = ff, ff
				quarantine := quarantinePrefix + x.req.Clone.Hash() + "/feat"
				main := x.hostTip("main")
				outside, was := func() string { return "" }, ""
				if tc.link != "" {
					outside = linkOut(t, x.of, tc.link, !strings.HasSuffix(tc.link, "/ext"))
					was = outside()
				}
				if tc.target != "" {
					writeGit(t, x.of, quarantine, "ref: "+tc.target+"\n")
				} else {
					writeGit(t, x.of, "HEAD", "ref: "+quarantine+"\n")
				}
				_, err := x.fetch()
				if refused := tc.target == ""; (err != nil) != refused {
					t.Errorf("err = %v, want refused = %v", err, refused)
				}
				if err == nil && x.hostTip("box/feat") != x.cloneTip() {
					t.Error("box/feat did not come home")
				}
				if got := x.hostTip("main"); got != main {
					t.Errorf("the user's main is now %s, was %s", got, main)
				}
				if refExists(t, x.of, "refs/heads/evil") {
					t.Error("the ref it named was made")
				}
				if now := outside(); now != was {
					t.Errorf("the fetch wrote outside the repo:\n%s\nwas:\n%s", now, was)
				}
				if tc.target != "" {
					if _, err := os.Lstat(filepath.Join(x.of, ".git", filepath.FromSlash(quarantine))); !errors.Is(err, fs.ErrNotExist) {
						t.Errorf("the quarantine ref is still there (%v)", err)
					}
				}
			})
		}
	}
}

// A missing logs folder gets the mode git would give it: refs' own, so a repo
// that a group shares stays writable for the group.
func TestMissingLogsFolderHasTheModeOfRefs(t *testing.T) {
	t.Parallel()
	for _, mode := range []fs.FileMode{0o755, 0o700, 0o775 | fs.ModeSetgid} {
		dir := t.TempDir()
		refs := filepath.Join(dir, "refs")
		if err := os.Mkdir(refs, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(refs, mode); err != nil {
			t.Fatal(err)
		}
		if err := (&hostRepo{gitDir: dir}).ready(gitWrites{}); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(filepath.Join(dir, "logs"))
		if err != nil || st.Mode()&^fs.ModeDir != mode {
			t.Errorf("logs is %v (%v), want %v", st.Mode(), err, mode)
		}
	}
}

// The mode goes to the folder that was just made, never through a link that took
// its place: that would change the mode of a folder outside the repo.
func TestLogsFolderModeNeverGoesThroughALink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "logs")); err != nil {
		t.Fatal(err)
	}
	if err := chmodFolder(filepath.Join(dir, "logs"), 0o777); err == nil {
		t.Error("the mode of a link was set")
	}
	if st, err := os.Stat(outside); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("the folder outside is %v (%v), want 0700", st.Mode(), err)
	}
}

// A git that was killed leaves packed-refs.lock, and then no ref can be deleted.
// Work still comes home, each time: a plain quarantine ref is written over, not
// deleted first. What stays is one warning about the ref left in the repo.
func TestFetchPastAPackedRefsLockLeftBehind(t *testing.T) {
	t.Parallel()
	x := newFetchFx(t)
	lock := filepath.Join(x.of, ".git", "packed-refs.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for i, file := range []string{"one.txt", "two.txt"} { // the second finds the first one's quarantine ref
		x.commitInClone(file, "1", "add "+file)
		res, err := x.fetch()
		if err != nil {
			t.Fatalf("fetch %d: %v", i, err)
		}
		if got, err := x.ofRev("refs/heads/box/feat"); err != nil || got != res.Tip {
			t.Errorf("fetch %d: box/feat = %q (%v), want %q", i, got, err, res.Tip)
		}
		if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "could not remove "+quarantinePrefix) {
			t.Errorf("fetch %d: warnings = %q, want the ref that stays", i, res.Warnings)
		}
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if res, err := x.fetch(); err != nil || len(res.Warnings) != 0 {
		t.Errorf("without the lock: warnings %q, err %v", res.Warnings, err)
	}
	if q := x.quarantineRefs(); q != "" {
		t.Errorf("quarantine refs left: %q", q)
	}
}

// A fetch that fails before the import made no ref, so it tells nobody to remove one.
func TestFailedFetchNamesNoRefThatIsNotThere(t *testing.T) {
	t.Parallel()
	x := newFetchFx(t)
	if err := os.WriteFile(filepath.Join(x.of, ".git", "packed-refs.lock"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	x.dock.stderr = "boom"
	if _, err := x.fetch(); err == nil || strings.Contains(err.Error(), "could not remove") {
		t.Errorf("err = %v, want the container's failure alone", err)
	}
}

// A quarantine ref that names another ref goes before the import, which would
// follow it and write that one, there already or not.
func TestFetchRemovesAQuarantineRefThatNamesAnother(t *testing.T) {
	t.Parallel()
	for _, victim := range []string{"refs/heads/victim", "refs/heads/not-there"} {
		x := newFetchFx(t)
		fixtureGit(t, x.of, "branch", "victim")
		before, _ := x.ofRev(victim)
		fixtureGit(t, x.of, "symbolic-ref", quarantinePrefix+x.req.Clone.Hash()+"/feat", victim)
		if _, err := x.fetch(); err != nil {
			t.Fatal(err)
		}
		if after, _ := x.ofRev(victim); after != before {
			t.Errorf("%s = %q, was %q", victim, after, before)
		}
		if q := x.quarantineRefs(); q != "" {
			t.Errorf("quarantine refs left: %q", q)
		}
	}
}

// A commondir file sends git's refs to the folder it names, whatever common dir
// CuliBox gives it. One made while the container ran is refused as a link is.
func TestFetchRefusesACommondirMadeMeanwhile(t *testing.T) {
	t.Parallel()
	for _, sub := range []string{"bundle", "list-heads"} { // before the import, before box/feat moves
		t.Run(sub, func(t *testing.T) {
			t.Parallel()
			x := newFetchFx(t)
			other := filepath.Join(t.TempDir(), "other")
			if err := os.CopyFS(other, os.DirFS(filepath.Join(x.of, ".git"))); err != nil {
				t.Fatal(err)
			}
			// The repo's own objects, so that nothing but the refusal stops the write.
			if err := os.RemoveAll(filepath.Join(other, "objects")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(x.of, ".git", "objects"), filepath.Join(other, "objects")); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(x.of, ".git", "commondir")
			g := &onCall{recGit: x.rec, sub: sub, do: func() {
				if err := os.WriteFile(file, []byte(other+"\n"), 0o644); err != nil {
					t.Error(err)
				}
			}}
			_, err := Fetch(context.Background(), g, x.dock, x.req)
			if err == nil || !strings.Contains(err.Error(), ".git/commondir") {
				t.Errorf("err = %v, want the refusal that names the file", err)
			}
			if _, err := os.Stat(filepath.Join(other, "refs", "heads", "box")); err == nil {
				t.Error("box/feat was written in the other folder")
			}
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			if _, err := x.ofRev("refs/heads/box/feat"); err == nil {
				t.Error("box/feat was made")
			}
		})
	}
}

// A quarantine ref that a power loss cut short is no ref to git's listing, but it
// is there and stops every fetch: the error has to name it.
func TestFetchNamesABrokenQuarantineRef(t *testing.T) {
	t.Parallel()
	x := newFetchFx(t)
	q := quarantinePrefix + x.req.Clone.Hash() + "/feat"
	p := filepath.Join(x.of, ".git", filepath.FromSlash(q))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := x.fetch(); err == nil || !strings.Contains(err.Error(), "could not remove "+q) {
		t.Errorf("err = %v, want one that names %s", err, q)
	}
}
