package account

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/memhome"
)

func mustDir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o700); err != nil {
		t.Fatal(err)
	}
}

func mustFile(t *testing.T, p string) {
	t.Helper()
	mustDir(t, filepath.Dir(p))
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func defMem(s *Store, slug string) string {
	return filepath.Join(s.defaultDir, "projects", slug, "memory")
}

func acctMem(r Resolved, slug string) string {
	return filepath.Join(r.ConfigDir, "projects", slug, "memory")
}

func wantLink(t *testing.T, p, target string) {
	t.Helper()
	got, err := os.Readlink(p)
	if err != nil || got != target {
		t.Fatalf("Readlink(%s) = %q, %v; want %q", p, got, err, target)
	}
}

func TestInheritLinksEveryProjectMemory(t *testing.T) {
	s, _ := newStore(t)
	mustDir(t, defMem(s, "a"))
	mustDir(t, filepath.Join(s.defaultDir, "projects", "b"))
	r, err := s.Create(Account{Name: "work", Provider: ProviderClaude, InheritPersonal: true})
	if err != nil {
		t.Fatal(err)
	}
	wantLink(t, acctMem(r, "a"), defMem(s, "a"))
	if _, err := os.Lstat(acctMem(r, "b")); !os.IsNotExist(err) {
		t.Fatalf("b has no memory in the default, no link: %v", err)
	}
	// the manifest never records them
	if b, _ := os.ReadFile(filepath.Join(r.ConfigDir, manifestName)); len(b) > 0 {
		if strings.Contains(string(b), "projects") {
			t.Fatalf("manifest records memory links: %s", b)
		}
	}
}

func TestInheritLinkReplacesOnlyAnEmptyDir(t *testing.T) {
	s, _ := newStore(t)
	for _, n := range []string{"empty", "full", "ok", "else"} {
		mustDir(t, defMem(s, n))
	}
	r, err := s.Create(Account{Name: "work", Provider: ProviderClaude})
	if err != nil {
		t.Fatal(err)
	}
	mustDir(t, acctMem(r, "empty"))
	mustFile(t, filepath.Join(acctMem(r, "full"), "n.md"))
	mustDir(t, filepath.Dir(acctMem(r, "ok")))
	if err := os.Symlink(defMem(s, "ok"), acctMem(r, "ok")); err != nil {
		t.Fatal(err)
	}
	mustDir(t, filepath.Dir(acctMem(r, "else")))
	if err := os.Symlink("/elsewhere", acctMem(r, "else")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update("work", "", true); err != nil {
		t.Fatal(err)
	}
	wantLink(t, acctMem(r, "empty"), defMem(s, "empty"))
	if fi, err := os.Lstat(acctMem(r, "full")); err != nil || !fi.IsDir() {
		t.Fatalf("a dir with files is left: %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(acctMem(r, "full"), "n.md")); err != nil {
		t.Fatal(err)
	}
	wantLink(t, acctMem(r, "ok"), defMem(s, "ok"))
	wantLink(t, acctMem(r, "else"), "/elsewhere")
}

func TestInheritOffRemovesOnlyMatchingMemoryLinks(t *testing.T) {
	s, _ := newStore(t)
	for _, n := range []string{"mine", "other", "real"} {
		mustDir(t, defMem(s, n))
	}
	r, err := s.Create(Account{Name: "work", Provider: ProviderClaude, InheritPersonal: true})
	if err != nil {
		t.Fatal(err)
	}
	wantLink(t, acctMem(r, "mine"), defMem(s, "mine"))
	// a link by hand to the same slug's memory, one elsewhere, one to another slug, a real dir
	mustDir(t, filepath.Join(r.ConfigDir, "projects", "hand"))
	if err := os.Symlink(defMem(s, "hand"), acctMem(r, "hand")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(acctMem(r, "other")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/elsewhere", acctMem(r, "other")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(acctMem(r, "real")); err != nil {
		t.Fatal(err)
	}
	mustFile(t, filepath.Join(acctMem(r, "real"), "n.md"))
	mustDir(t, filepath.Join(r.ConfigDir, "projects", "cross"))
	if err := os.Symlink(defMem(s, "mine"), acctMem(r, "cross")); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Update("work", "", false); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"mine", "hand"} {
		if _, err := os.Lstat(acctMem(r, n)); !os.IsNotExist(err) {
			t.Fatalf("%s link should be gone: %v", n, err)
		}
		if fi, err := os.Lstat(filepath.Join(r.ConfigDir, "projects", n)); err != nil || !fi.IsDir() {
			t.Fatalf("projects/%s itself stays: %v", n, err)
		}
	}
	wantLink(t, acctMem(r, "other"), "/elsewhere")
	wantLink(t, acctMem(r, "cross"), defMem(s, "mine"))
	if fi, err := os.Lstat(acctMem(r, "real")); err != nil || !fi.IsDir() {
		t.Fatalf("real dir kept: %v", err)
	}
}

func TestLinkProjectMemoryAtHostSpawn(t *testing.T) {
	s, _ := newStore(t)
	r, err := s.Create(Account{Name: "work", Provider: ProviderClaude, InheritPersonal: true})
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	mustDir(t, filepath.Join(repo, ".git"))
	sub := filepath.Join(repo, "pkg", "x")
	mustDir(t, sub)
	if err := s.LinkProjectMemory("work", sub); err != nil {
		t.Fatal(err)
	}
	root := memhome.ClaudeProjectRoot(sub)
	slug := memhome.ClaudeProjectSlug(root)
	fi, err := os.Lstat(defMem(s, slug))
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("default memory dir: %v %v", fi, err)
	}
	wantLink(t, acctMem(r, slug), defMem(s, slug))
	// again: nothing changes, no error
	if err := s.LinkProjectMemory("work", sub); err != nil {
		t.Fatal(err)
	}
	wantLink(t, acctMem(r, slug), defMem(s, slug))

	// a worktree of the repo uses the main tree's slug
	wt := filepath.Join(t.TempDir(), "wt")
	mustDir(t, filepath.Join(repo, ".git", "worktrees", "wt"))
	mustFile(t, filepath.Join(repo, ".git", "worktrees", "wt", "commondir"))
	if err := os.WriteFile(filepath.Join(repo, ".git", "worktrees", "wt", "commondir"), []byte("../..\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustDir(t, wt)
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+filepath.Join(repo, ".git", "worktrees", "wt")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(acctMem(r, slug)); err != nil {
		t.Fatal(err)
	}
	if err := s.LinkProjectMemory("work", wt); err != nil {
		t.Fatal(err)
	}
	wantLink(t, acctMem(r, slug), defMem(s, slug))
	if got := memhome.ClaudeProjectSlug(memhome.ClaudeProjectRoot(wt)); got != slug {
		t.Fatalf("worktree slug %q != main %q", got, slug)
	}
}

func TestLinkProjectMemoryNoInheritNoop(t *testing.T) {
	s, _ := newStore(t)
	r, err := s.Create(Account{Name: "work", Provider: ProviderClaude})
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	if err := s.LinkProjectMemory("work", repo); err != nil {
		t.Fatal(err)
	}
	if err := s.LinkProjectMemory("", repo); err != nil {
		t.Fatal(err)
	}
	if err := s.LinkProjectMemory(Default, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(r.ConfigDir, "projects")); !os.IsNotExist(err) {
		t.Fatalf("no link, no projects dir: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(s.defaultDir, "projects")); !os.IsNotExist(err) {
		t.Fatalf("default dir untouched: %v", err)
	}
}

func TestLinkProjectMemoryUnknownAccount(t *testing.T) {
	s, _ := newStore(t)
	if err := s.LinkProjectMemory("ghost", t.TempDir()); err == nil {
		t.Fatal("unknown account: want an error")
	}
}

// A planted symlink at projects/<slug> on the account side is never followed.
func TestInheritLinkDoesNotFollowPlantedSlugDir(t *testing.T) {
	s, _ := newStore(t)
	mustDir(t, defMem(s, "a"))
	r, err := s.Create(Account{Name: "work", Provider: ProviderClaude})
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	mustDir(t, filepath.Join(r.ConfigDir, "projects"))
	if err := os.Symlink(out, filepath.Join(r.ConfigDir, "projects", "a")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update("work", "", true); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(out); len(ents) != 0 {
		t.Fatalf("wrote through a symlink: %v", ents)
	}
}

func TestInheritMemoryErrorKeepsOtherLinksTracked(t *testing.T) {
	s, _ := newStore(t)
	mustFile(t, filepath.Join(s.defaultDir, "CLAUDE.md"))
	// a default projects dir that is a dangling link: the memory pass fails
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), filepath.Join(s.defaultDir, "projects")); err != nil {
		t.Fatal(err)
	}
	r, err := s.Create(Account{Name: "work", Provider: ProviderClaude, InheritPersonal: true})
	if err != nil {
		t.Fatalf("Create must not fail on memory links: %v", err)
	}
	wantLink(t, filepath.Join(r.ConfigDir, "CLAUDE.md"), filepath.Join(s.defaultDir, "CLAUDE.md"))
	b, err := os.ReadFile(filepath.Join(r.ConfigDir, manifestName))
	if err != nil || !strings.Contains(string(b), "CLAUDE.md") {
		t.Fatalf("manifest must track the links: %s %v", b, err)
	}
	if _, err := s.Update("work", "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(r.ConfigDir, "CLAUDE.md")); !os.IsNotExist(err) {
		t.Fatalf("inherit off leaves a link: %v", err)
	}
}

// The default dir is the user's own: a symlinked projects dir or memory dir
// there is resolved and linked; the link target stays the unresolved path.
func TestInheritLinksThroughSymlinkedDefaultSide(t *testing.T) {
	s, _ := newStore(t)
	other := t.TempDir()
	mustDir(t, filepath.Join(other, "p", "a", "memory"))
	if err := os.Symlink(filepath.Join(other, "p"), filepath.Join(s.defaultDir, "projects")); err != nil {
		t.Fatal(err)
	}
	mem := t.TempDir()
	mustDir(t, filepath.Join(other, "p", "b"))
	if err := os.Symlink(mem, filepath.Join(other, "p", "b", "memory")); err != nil {
		t.Fatal(err)
	}
	r, err := s.Create(Account{Name: "work", Provider: ProviderClaude, InheritPersonal: true})
	if err != nil {
		t.Fatal(err)
	}
	wantLink(t, acctMem(r, "a"), defMem(s, "a"))
	wantLink(t, acctMem(r, "b"), defMem(s, "b"))

	// at spawn: a new repo creates its memory through the symlinked projects dir
	repo := t.TempDir()
	if err := s.LinkProjectMemory("work", repo); err != nil {
		t.Fatal(err)
	}
	slug := memhome.ClaudeProjectSlug(memhome.ClaudeProjectRoot(repo))
	wantLink(t, acctMem(r, slug), defMem(s, slug))
	if fi, err := os.Stat(filepath.Join(other, "p", slug, "memory")); err != nil || !fi.IsDir() {
		t.Fatalf("memory made behind the symlink: %v", err)
	}
}
