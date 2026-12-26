package clone

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// cfgList is `config -z --show-origin --show-scope --list` output for entries
// of "scope key=value" (or "scope key" for a key with no value).
func cfgList(entries ...string) []byte {
	var b strings.Builder
	for _, e := range entries {
		scope, kv, _ := strings.Cut(e, " ")
		b.WriteString(scope + "\x00file:x\x00" + strings.Replace(kv, "=", "\n", 1) + "\x00")
	}
	return []byte(b.String())
}

// ownKeys reads a config file ownConfig wrote with the real git.
func ownKeys(t *testing.T, data []byte) []string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(f, data, 0o600); err != nil {
		t.Fatal(err)
	}
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	out, err := g.Run(context.Background(), "", CleanEnv(), "config", "--file", f, "-z", "--no-includes", "--list")
	if err != nil {
		t.Fatalf("git does not read what ownConfig wrote: %v\n%s", err, data)
	}
	if len(out) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

func TestOwnConfigKeepsOnlyInertKeys(t *testing.T) {
	t.Parallel()
	keep := []string{
		"core.repositoryformatversion=1", "core.bare=false", "core.filemode=false", "core.symlinks=false", "core.ignorecase=true",
		"core.precomposeunicode=true", "core.protecthfs=true", "core.protectntfs=true", "core.trustctime=false", "core.checkstat=minimal",
		"core.autocrlf=input", "core.eol=lf", "core.safecrlf=false", "core.checkroundtripencoding=x", "core.bigfilethreshold=1m",
		"core.sparsecheckout=true", "core.sparsecheckoutcone=true", "core.logallrefupdates=always", "core.sharedrepository=group",
		"core.attributesfile=/x/attrs", "core.excludesfile=/x/ignore",
		"extensions.objectformat=sha256", "extensions.refstorage=reftable", "extensions.partialclone=origin",
		"remote.origin.promisor=true", "remote.origin.partialclonefilter=blob:none",
	}
	drop := []string{
		"filter.e.clean=x", "filter.e.smudge=x", "filter.e.process=x", "hook.h.command=x", "hook.h.event=post-merge",
		"include.path=/x", "includeif.gitdir:/x.path=/y", "core.hookspath=/x", "core.worktree=/x", "core.fsmonitor=/x",
		"core.sshcommand=x", "core.pager=x", "core.alternaterefscommand=x", "core.gitproxy=x", "extensions.worktreeconfig=true",
		"remote.origin.url=/x", "remote.origin.uploadpack=x", "merge.d.driver=x", "diff.d.command=x", "gpg.program=x",
		"credential.helper=x", "user.name=box", "user.email=box@x", "branch.main.mergeoptions=--no-ff", "submodule.s.update=!x",
		"fetch.writecommitgraph=true", "alias.merge=!x", "corex.bare=true", "remote.promisor=true",
	}
	var in, want []string
	for i, k := range keep {
		scope := "local"
		if i%2 == 1 {
			scope = "worktree"
		}
		in = append(in, scope+" "+k)
		want = append(want, strings.Replace(k, "=", "\n", 1))
	}
	for _, k := range drop {
		in = append(in, "local "+k)
	}
	// What hardenFlags put on the command line, and anything from outside the repo.
	in = append(in, "command core.eol=crlf", "global core.eol=crlf", "system core.eol=crlf")
	got, err := ownConfig(cfgList(in...))
	if err != nil {
		t.Fatal(err)
	}
	if keys := ownKeys(t, got); !slices.Equal(keys, want) {
		t.Fatalf("kept %q\nwant %q", keys, want)
	}
}

// A value means the same after the copy, whatever characters it has, and a key
// with no value stays one (git reads it as true, an empty one as false).
func TestOwnConfigRoundTrip(t *testing.T) {
	t.Parallel()
	entries := []string{
		`core.attributesfile=/x y/"q"/#a;b\c` + "\ttab\nline ", `core.excludesfile= lead`, `core.eol=`,
		`remote.a "b\c].d.promisor=true`, `remote.UPPER.promisor=true`,
	}
	in, want := []string{"local core.symlinks"}, []string{"core.symlinks"}
	for _, e := range entries {
		in = append(in, "local "+e)
		want = append(want, strings.Replace(e, "=", "\n", 1))
	}
	got, err := ownConfig(cfgList(in...))
	if err != nil {
		t.Fatal(err)
	}
	if keys := ownKeys(t, got); !slices.Equal(keys, want) {
		t.Fatalf("read back %q\nwant %q", keys, want)
	}
}

// A newer git takes a place for the refs or the objects in the storage
// extensions (refStorage = files:///elsewhere), which would send CuliBox's
// writes there.
func TestOwnConfigRefusesAPathInAnExtension(t *testing.T) {
	t.Parallel()
	for _, e := range []string{
		"extensions.refstorage=files:///elsewhere", "extensions.refstorage=reftable://../x", "extensions.objectstorage=files:///x",
		"extensions.somethingnew=/x", "extensions.somethingnew=a:b", `extensions.refstorage=a\b`,
	} {
		if out, err := ownConfig(cfgList("local " + e)); err == nil {
			t.Errorf("%s accepted: %q", e, out)
		}
	}
	if _, err := ownConfig(cfgList("local extensions.partialclone=team/fork")); err != nil {
		t.Errorf("a partial clone from a remote whose name has a slash: %v", err)
	}
	if _, err := ownConfig([]byte("local\x00file:x\x00core.eol\nlf")); err == nil {
		t.Error("a cut-off list was accepted")
	}
}

// openHostRepo's folder holds a config and links only, in tempDir, private to
// the user, and Close leaves nothing there and nothing gone from the repo.
func TestHostRepoFolder(t *testing.T) {
	t.Parallel()
	of, tmp := makeOf(t, true), filepath.Join(t.TempDir(), "made")
	r, err := openHostRepo(context.Background(), newRec(t), of, tmp)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(r.own) != tmp {
		t.Errorf("the folder is %s, want one in %s", r.own, tmp)
	}
	if st, err := os.Stat(r.own); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("mode %v, %v", st.Mode(), err)
	}
	env := r.env(CleanEnv())
	if !slices.Contains(env, "GIT_DIR="+filepath.Join(of, ".git")) || !slices.Contains(env, "GIT_COMMON_DIR="+r.own) {
		t.Errorf("env = %v", env)
	}
	r.Close()
	if ents, err := os.ReadDir(tmp); err != nil || len(ents) != 0 {
		t.Errorf("left in the temp folder: %v, %v", ents, err)
	}
	for _, p := range []string{"refs/heads", "objects", "config"} {
		if _, err := os.Stat(filepath.Join(of, ".git", p)); err != nil {
			t.Errorf("%s after Close: %v", p, err)
		}
	}
}

func TestHostRepoRefuses(t *testing.T) {
	t.Parallel()
	open := func(of, tmp string) error {
		r, err := openHostRepo(context.Background(), newRec(t), of, tmp)
		if err == nil {
			r.Close()
		}
		return err
	}
	of := makeOf(t, true)
	if err := open(of, ""); err == nil {
		t.Error("no temp folder: accepted")
	}
	if err := open("relative", t.TempDir()); err == nil {
		t.Error("a relative repo path: accepted")
	}
	wt := filepath.Join(t.TempDir(), "wt")
	fixtureGit(t, of, "worktree", "add", "-q", wt, "-b", "other")
	if err := open(wt, t.TempDir()); err == nil {
		t.Error("a .git file (a linked worktree): accepted")
	}
	linked := t.TempDir()
	if err := os.Symlink(filepath.Join(of, ".git"), filepath.Join(linked, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := open(linked, t.TempDir()); err == nil {
		t.Error("a .git that is a link: accepted")
	}
	if err := os.WriteFile(filepath.Join(of, ".git", "commondir"), []byte("../elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := open(of, t.TempDir()); err == nil {
		t.Error("a .git with a commondir file: accepted")
	}
}

// A data folder that cannot take the config or the links (a full disk; here a
// umask that lets nothing be written) is an error, not a panic, and leaves
// nothing behind.
func TestOpenHostRepoThatCannotWriteItsFolder(t *testing.T) {
	// Not parallel: the umask is the process's.
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	of, tmp := makeOf(t, true), t.TempDir()
	old := syscall.Umask(0o300)
	r, err := openHostRepo(context.Background(), newRec(t), of, tmp)
	syscall.Umask(old)
	if err == nil || r != nil {
		t.Fatalf("r = %v, err = %v, want an error", r, err)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}
