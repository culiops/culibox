package bundle

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// #452: the bundle's own walk (CLAUDE.md, agents/ and commands/) follows links
// almost anywhere, because sharing them between repos by link is normal. These
// tests hold it to the deny list a copy from this machine uses, and pin the
// honest setups that must keep working.

// linkSource is a home with every widenedDeny path in it, a socket folder
// (~/.ssh), CuliBox's own data folder, a config folder with one agent and one
// command, and a Manager on it. Each secret file holds the word "sekret".
func linkSource(t *testing.T) (home, src string, m *Manager) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(base, "home")
	src = filepath.Join(home, ".claude")
	impWrite(t, filepath.Join(src, "CLAUDE.md"), "# rules\n")
	impWrite(t, filepath.Join(src, "agents", "own.md"), "own agent\n")
	impWrite(t, filepath.Join(src, "commands", "own.md"), "own command\n")
	for _, d := range widenedDeny {
		p := filepath.Join(home, filepath.FromSlash(d.rel))
		if !d.file {
			p = filepath.Join(p, "f")
		}
		impWrite(t, p, "sekret\n")
	}
	for _, p := range []string{".ssh/id", ".docker/config.json", ".aws/credentials", ".claude/.credentials.json",
		".claude/settings.local.json", ".local/share/culibox/broker.secret"} {
		impWrite(t, filepath.Join(home, filepath.FromSlash(p)), "sekret\n")
	}
	t.Setenv("HOME", home)
	m, err = New(Options{Source: src, Root: filepath.Join(base, "bundles"), HostHome: home,
		ImportDeny: []string{filepath.Join(home, ".local", "share", "culibox")}})
	if err != nil {
		t.Fatal(err)
	}
	return home, src, m
}

func symlink(t *testing.T, target, at string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, at); err != nil {
		t.Fatal(err)
	}
}

func ensure(t *testing.T, m *Manager) *Built {
	t.Helper()
	b, err := m.Ensure()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// dropReason is the reason of b's drop of name, "" when nothing says it.
func dropReason(b *Built, name string) string {
	for _, d := range b.Lock.Dropped {
		if d.Kind == "symlink" && d.Name == name {
			return d.Reason
		}
	}
	return ""
}

// noSecret fails when any file of the bundle holds the secret word.
func noSecret(t *testing.T, b *Built) {
	t.Helper()
	err := filepath.WalkDir(b.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := os.ReadFile(p)
		if err == nil && strings.Contains(string(body), "sekret") {
			t.Errorf("the bundle holds a secret in %s", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func wantFile(t *testing.T, b *Built, rel, body string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(b.Dir, filepath.FromSlash(rel)))
	if err != nil || string(got) != body {
		t.Errorf("%s = %q, %v; want %q", rel, got, err, body)
	}
}

// Every place of the list, as the place itself, as what is in it, and as the
// folder that holds it.
func TestBundleLinkIntoTheDenyListIsLeftOut(t *testing.T) {
	home, src, m := linkSource(t)
	targets := map[string]string{ // name of the link -> where it leads
		"ssh": ".ssh", "ssh-file": ".ssh/id", "docker": ".docker/config.json", "aws": ".aws", "aws-file": ".aws/credentials",
		"oauth": ".claude/.credentials.json", "settings": ".claude/settings.local.json", "config-folder": ".claude",
		"culibox": ".local/share/culibox", "culibox-file": ".local/share/culibox/broker.secret", "above-culibox": ".local/share",
	}
	for i, d := range widenedDeny {
		targets[fmt.Sprintf("d%d", i)] = d.rel
		if !d.file {
			targets[fmt.Sprintf("d%d-in", i)] = d.rel + "/f"
		}
		if up := filepath.Dir(d.rel); up != "." {
			targets[fmt.Sprintf("d%d-up", i)] = up
		}
	}
	for name, rel := range targets {
		at := filepath.Join(src, "commands", name, "x")
		symlink(t, filepath.Join(home, filepath.FromSlash(rel)), at)
		b := ensure(t, m)
		if err := os.Remove(at); err != nil {
			t.Fatal(err)
		}
		want := ReasonLinkDenied
		if strings.HasPrefix(rel, codexFolder) {
			want = ReasonLinkOtherAgent
		}
		if got := dropReason(b, "commands/"+name+"/x"); got != want {
			t.Errorf("link to ~/%s: reason %q, want %q", rel, got, want)
		}
		noSecret(t, b)
		wantFile(t, b, "commands/own.md", "own command\n")
		wantFile(t, b, "agents/own.md", "own agent\n")
	}
}

// Every way to spell or chain the link: the walk ends at the same place.
func TestBundleLinkSpellingsAndChains(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T, home, src string) string{
		"relative": func(t *testing.T, home, src string) string {
			symlink(t, "../../.aws/credentials", filepath.Join(src, "commands", "x.md"))
			return "commands/x.md"
		},
		"dotdot-after-a-link": func(t *testing.T, home, src string) string {
			impWrite(t, filepath.Join(home, "code", "deep", "a.md"), "a\n")
			symlink(t, filepath.Join(home, "code", "deep"), filepath.Join(home, "short"))
			symlink(t, home+"/short/../../.aws/credentials", filepath.Join(src, "agents", "x.md"))
			return "agents/x.md"
		},
		"chain-of-links": func(t *testing.T, home, src string) string {
			symlink(t, filepath.Join(home, ".aws"), filepath.Join(home, "l3"))
			symlink(t, "l3", filepath.Join(home, "l2"))
			symlink(t, "l2/credentials", filepath.Join(home, "l1"))
			symlink(t, filepath.Join(home, "l1"), filepath.Join(src, "agents", "x.md"))
			return "agents/x.md"
		},
		"in-a-linked-repo": func(t *testing.T, home, src string) string {
			repo := filepath.Join(home, "code", "shared")
			impWrite(t, filepath.Join(repo, "ok.md"), "ok\n")
			symlink(t, filepath.Join(home, ".aws"), filepath.Join(repo, "deep", "er", "aws"))
			symlink(t, repo, filepath.Join(src, "agents", "shared"))
			return "agents/shared/deep/er/aws"
		},
		"the-whole-folder": func(t *testing.T, home, src string) string {
			if err := os.RemoveAll(filepath.Join(src, "commands")); err != nil {
				t.Fatal(err)
			}
			symlink(t, filepath.Join(home, ".aws"), filepath.Join(src, "commands"))
			return "commands"
		},
		"CLAUDE.md": func(t *testing.T, home, src string) string {
			if err := os.Remove(filepath.Join(src, "CLAUDE.md")); err != nil {
				t.Fatal(err)
			}
			symlink(t, filepath.Join(home, ".aws", "credentials"), filepath.Join(src, "CLAUDE.md"))
			return "CLAUDE.md"
		},
		// ~/.kube is itself a link (a dotfiles tool's), so the file is reached
		// under a name no entry of the list spells.
		"deny-folder-is-a-link": func(t *testing.T, home, src string) string {
			real := filepath.Join(home, "dotfiles", "kube")
			impWrite(t, filepath.Join(real, "config"), "sekret\n")
			symlink(t, real, filepath.Join(home, ".kube"))
			symlink(t, filepath.Join(real, "config"), filepath.Join(src, "commands", "x.md"))
			return "commands/x.md"
		},
		"through-proc": func(t *testing.T, home, src string) string {
			if _, err := os.Stat("/proc/self/root"); err != nil {
				t.Skip("no /proc here")
			}
			symlink(t, "/proc/self/root"+filepath.Join(home, ".aws", "credentials"), filepath.Join(src, "commands", "x.md"))
			return "commands/x.md"
		},
	} {
		t.Run(name, func(t *testing.T) {
			home, src, m := linkSource(t)
			rel := plant(t, home, src)
			b := ensure(t, m)
			if got := dropReason(b, rel); got != ReasonLinkDenied {
				t.Errorf("reason of %s = %q, want %q; drops %+v", rel, got, ReasonLinkDenied, b.Lock.Dropped)
			}
			if _, err := os.Lstat(filepath.Join(b.Dir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
				t.Errorf("%s is in the bundle: %v", rel, err)
			}
			noSecret(t, b)
			wantFile(t, b, "agents/own.md", "own agent\n")
			if name == "in-a-linked-repo" {
				wantFile(t, b, "agents/shared/ok.md", "ok\n")
			}
		})
	}
}

// A link into /proc reads a running program: /proc/self/environ is CuliBox's
// own environment, tokens included. The home rule keeps the host copy out of
// it; the bundle has no home rule, so it has this one.
func TestBundleLinkIntoProcIsLeftOut(t *testing.T) {
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("no /proc here")
	}
	_, src, m := linkSource(t)
	symlink(t, "/proc/self/environ", filepath.Join(src, "commands", "env.md"))
	symlink(t, "/proc/self", filepath.Join(src, "agents", "me"))
	b := ensure(t, m)
	for _, n := range []string{"commands/env.md", "agents/me"} {
		if got := dropReason(b, n); got != ReasonLinkSystem {
			t.Errorf("%s: reason %q, want %q", n, got, ReasonLinkSystem)
		}
		if _, err := os.Lstat(filepath.Join(b.Dir, filepath.FromSlash(n))); !os.IsNotExist(err) {
			t.Errorf("%s is in the bundle: %v", n, err)
		}
	}
	if b2 := ensure(t, m); !b2.Reused {
		t.Error("an unchanged source built a second bundle")
	}
}

// What people really do with links, all of which must keep working.
func TestBundleHonestLinksStillWork(t *testing.T) {
	t.Run("dotfiles-repo-as-the-whole-folder", func(t *testing.T) {
		home, src, m := linkSource(t)
		repo := filepath.Join(home, "dotfiles")
		impWrite(t, filepath.Join(repo, "claude", "agents", "a.md"), "a\n")
		impWrite(t, filepath.Join(repo, "claude", "agents", "team", "b.md"), "b\n")
		impWrite(t, filepath.Join(repo, "claude-commands", "c.md"), "c\n")
		// A repo of commands linked at its top holds a .git: no command is in
		// it, and its config can hold a remote address with a token.
		impWrite(t, filepath.Join(repo, "claude-commands", ".git", "config"), "sekret\n")
		for _, d := range []string{"agents", "commands"} {
			if err := os.RemoveAll(filepath.Join(src, d)); err != nil {
				t.Fatal(err)
			}
		}
		symlink(t, filepath.Join(repo, "claude", "agents"), filepath.Join(src, "agents"))
		symlink(t, "../dotfiles/claude-commands", filepath.Join(src, "commands"))
		b := ensure(t, m)
		wantFile(t, b, "agents/a.md", "a\n")
		wantFile(t, b, "agents/team/b.md", "b\n")
		wantFile(t, b, "commands/c.md", "c\n")
		noSecret(t, b)
		wantNoLinkDrops(t, b)
	})
	// The config folder itself, and its settings.json, kept in a dotfiles repo.
	t.Run("config-folder-is-a-link", func(t *testing.T) {
		home, src, m := linkSource(t)
		real := filepath.Join(home, "dotfiles", "claude")
		if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(src, real); err != nil {
			t.Fatal(err)
		}
		symlink(t, real, src)
		impWrite(t, filepath.Join(real, "shared", "s.md"), "s\n")
		impWrite(t, filepath.Join(real, "settings.json"), "{}")
		symlink(t, "../shared/s.md", filepath.Join(real, "agents", "s.md"))
		b := ensure(t, m)
		wantFile(t, b, "CLAUDE.md", "# rules\n")
		wantFile(t, b, "agents/own.md", "own agent\n")
		wantFile(t, b, "agents/s.md", "s\n")
		wantNoLinkDrops(t, b)
	})
	t.Run("sibling-repo-single-file-and-chain", func(t *testing.T) {
		home, src, m := linkSource(t)
		impWrite(t, filepath.Join(home, "code", "team", "agents", "a.md"), "a\n")
		impWrite(t, filepath.Join(home, "notes", "deploy.md"), "deploy\n")
		impWrite(t, filepath.Join(home, "rules.md"), "rules\n")
		symlink(t, filepath.Join(home, "code", "team", "agents"), filepath.Join(src, "agents", "team"))
		symlink(t, filepath.Join(home, "notes", "deploy.md"), filepath.Join(src, "commands", "deploy.md"))
		symlink(t, "deploy.md", filepath.Join(home, "notes", "again.md"))
		symlink(t, filepath.Join(home, "notes", "again.md"), filepath.Join(src, "agents", "again.md"))
		symlink(t, "own.md", filepath.Join(src, "agents", "alias.md"))
		if err := os.Remove(filepath.Join(src, "CLAUDE.md")); err != nil {
			t.Fatal(err)
		}
		symlink(t, "../rules.md", filepath.Join(src, "CLAUDE.md"))
		b := ensure(t, m)
		wantFile(t, b, "agents/team/a.md", "a\n")
		wantFile(t, b, "commands/deploy.md", "deploy\n")
		wantFile(t, b, "agents/again.md", "deploy\n")
		wantFile(t, b, "agents/alias.md", "own agent\n")
		wantFile(t, b, "CLAUDE.md", "rules\n")
		wantNoLinkDrops(t, b)
	})
	// A link per file (what stow makes) is more links than the 20 a copy from
	// this machine takes.
	t.Run("a-link-per-file", func(t *testing.T) {
		home, src, m := linkSource(t)
		for i := 0; i < 2*MaxLinksOut; i++ {
			n := fmt.Sprintf("n%d.md", i)
			impWrite(t, filepath.Join(home, "dotfiles", n), n)
			symlink(t, "../../dotfiles/"+n, filepath.Join(src, "commands", n))
		}
		b := ensure(t, m)
		for i := 0; i < 2*MaxLinksOut; i++ {
			n := fmt.Sprintf("n%d.md", i)
			wantFile(t, b, "commands/"+n, n)
		}
		wantNoLinkDrops(t, b)
	})
	// A repo on another disk, or a package store: outside the home.
	t.Run("outside-the-home", func(t *testing.T) {
		home, src, m := linkSource(t)
		disk := filepath.Join(filepath.Dir(home), "disk", "repo")
		impWrite(t, filepath.Join(disk, "a.md"), "a\n")
		symlink(t, disk, filepath.Join(src, "agents", "disk"))
		symlink(t, filepath.Join(disk, "a.md"), filepath.Join(src, "commands", "a.md"))
		b := ensure(t, m)
		wantFile(t, b, "agents/disk/a.md", "a\n")
		wantFile(t, b, "commands/a.md", "a\n")
		wantNoLinkDrops(t, b)
	})
	// A config folder that is itself in a place of the list (CuliBox's data
	// folder, say): the user named it, so its own files still come along. A
	// link from it is held to the list like any other.
	t.Run("config-folder-in-a-denied-place", func(t *testing.T) {
		home, _, _ := linkSource(t)
		src := filepath.Join(home, ".local", "share", "culibox", "cfg")
		impWrite(t, filepath.Join(src, "CLAUDE.md"), "# r\n")
		impWrite(t, filepath.Join(src, "agents", "sub", "a.md"), "a\n")
		symlink(t, filepath.Join(home, ".local", "share", "culibox", "broker.secret"), filepath.Join(src, "agents", "x.md"))
		m, err := New(Options{Source: src, Root: filepath.Join(filepath.Dir(home), "bundles2"), HostHome: home,
			ImportDeny: []string{filepath.Join(home, ".local", "share", "culibox")}})
		if err != nil {
			t.Fatal(err)
		}
		b := ensure(t, m)
		wantFile(t, b, "CLAUDE.md", "# r\n")
		wantFile(t, b, "agents/sub/a.md", "a\n")
		noSecret(t, b)
		if got := dropReason(b, "agents/x.md"); got != ReasonLinkDenied {
			t.Errorf("reason = %q", got)
		}
	})
}

func wantNoLinkDrops(t *testing.T, b *Built) {
	t.Helper()
	for _, d := range b.Lock.Dropped {
		if d.Kind == "symlink" {
			t.Errorf("unexpected drop %+v", d)
		}
	}
}

// The reuse of a cached bundle must not hide a drop: a link added since is not
// in any file the hash sees.
func TestBundleNewDropReachesACachedBundle(t *testing.T) {
	home, src, m := linkSource(t)
	a := ensure(t, m)
	symlink(t, filepath.Join(home, ".aws"), filepath.Join(src, "commands", "aws"))
	b := ensure(t, m)
	if b.Hash == a.Hash || dropReason(b, "commands/aws") == "" {
		t.Fatalf("the new link's drop is not in the bundle: hash %s -> %s, drops %+v", a.Hash, b.Hash, b.Lock.Dropped)
	}
	g, err := NewProvider(m).For("claude", true)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range g.Drops {
		found = found || d.Kind == "symlink" && d.Name == "commands/aws" && d.Reason == ReasonLinkDenied
	}
	if !found {
		t.Errorf("the session's grant does not carry the drop: %+v", g.Drops)
	}
	if err := os.Remove(filepath.Join(src, "commands", "aws")); err != nil {
		t.Fatal(err)
	}
	if c := ensure(t, m); c.Hash != a.Hash || !c.Reused {
		t.Errorf("without the link the first bundle must be used again: %s -> %s", a.Hash, c.Hash)
	}
}

// A hard link has its own spelling, so only what the file is can tell.
func TestBundleHardLinks(t *testing.T) {
	home, src, m := linkSource(t)
	link := func(from, to string) {
		t.Helper()
		if err := os.Link(from, to); err != nil {
			t.Skipf("no hard links here: %v", err)
		}
	}
	link(filepath.Join(home, ".npmrc"), filepath.Join(src, "commands", "npm.md"))            // a file of the list
	link(filepath.Join(home, ".aws", "credentials"), filepath.Join(src, "agents", "aws.md")) // a file in a folder of it
	link(filepath.Join(src, "CLAUDE.md"), filepath.Join(home, "AGENTS.md"))
	b := ensure(t, m)
	if got := dropReason(b, "commands/npm.md"); got != ReasonLinkDenied {
		t.Errorf("hard link to a deny file: %q", got)
	}
	if got := dropReason(b, "agents/aws.md"); got != ReasonHardLinked {
		t.Errorf("hard link into a deny folder: %q", got)
	}
	noSecret(t, b)
	wantFile(t, b, "agents/own.md", "own agent\n")
	// CLAUDE.md kept under a second name for another agent is still CLAUDE.md.
	wantFile(t, b, "CLAUDE.md", "# rules\n")
	if got := dropReason(b, "CLAUDE.md"); got != "" {
		t.Errorf("CLAUDE.md left out: %q", got)
	}
}

// But not when its other name is a credential file of the list.
func TestBundleHardLinkedCLAUDEmdToADenyFile(t *testing.T) {
	home, src, m := linkSource(t)
	if err := os.Remove(filepath.Join(src, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(home, ".npmrc"), filepath.Join(src, "CLAUDE.md")); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	b := ensure(t, m)
	noSecret(t, b)
	if got := dropReason(b, "CLAUDE.md"); got != ReasonLinkDenied {
		t.Errorf("reason %q", got)
	}
}

// A package store (Nix, Guix) keeps equal files as one file with many names,
// owned by someone else. Such a file is not a credential the user's tools
// wrote, so it still comes along.
func TestOwnHardLinkIsTheUsersOnly(t *testing.T) {
	dir := t.TempDir()
	one, two := filepath.Join(dir, "one"), filepath.Join(dir, "two")
	impWrite(t, one, "x")
	stat := func() fs.FileInfo {
		fi, err := os.Lstat(one)
		if err != nil {
			t.Fatal(err)
		}
		return fi
	}
	me := uint32(os.Geteuid())
	if ownHardLink(stat(), me) {
		t.Error("a file with one name is not a hard link")
	}
	if err := os.Link(one, two); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	if !ownHardLink(stat(), me) {
		t.Error("the user's own file with two names must be told")
	}
	if ownHardLink(stat(), me+1) {
		t.Error("another user's file with two names must pass")
	}
}

// A named pipe where a command is expected made the build wait for a writer
// that never comes: a box can plant one in a repo the commands are linked from.
func TestBundleNeverWaitsOnAPipe(t *testing.T) {
	home, src, m := linkSource(t)
	repo := filepath.Join(home, "code", "r")
	impWrite(t, filepath.Join(repo, "a.md"), "a\n")
	pipe := filepath.Join(repo, "p.md")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skipf("no named pipes here: %v", err)
	}
	symlink(t, repo, filepath.Join(src, "commands", "r"))
	done := make(chan *Built, 1)
	go func() {
		b, _ := m.Ensure()
		done <- b
	}()
	select {
	case b := <-done:
		if b == nil {
			t.Fatal("no bundle")
		}
		wantFile(t, b, "commands/r/a.md", "a\n")
		if got := dropReason(b, "commands/r/p.md"); got != ReasonImportNotRegular {
			t.Errorf("reason %q, want %q", got, ReasonImportNotRegular)
		}
	case <-time.After(10 * time.Second):
		if f, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
		t.Fatal("the build waits on a named pipe")
	}
}

// A folder swapped for a link to a credential folder while the bundle is
// built: the walk reads on in the folder it holds open, so the bundle gets the
// repo's own file, never the credential of the same name.
func TestBundleWalkHoldsFoldersOpen(t *testing.T) {
	home, src, m := linkSource(t)
	repo := filepath.Join(home, "code", "r")
	impWrite(t, filepath.Join(repo, "sub", "a.md"), "a\n")
	impWrite(t, filepath.Join(repo, "sub", "credentials"), "mine\n")
	symlink(t, repo, filepath.Join(src, "agents", "r"))
	got := map[string]string{}
	err := m.walkAllowed(m.bundleGuard(), "agents", func(rel string, f HostFile) error {
		in, err := f.Open()
		if err != nil {
			return err
		}
		defer in.Close()
		b, err := io.ReadAll(in)
		if err != nil {
			return err
		}
		got[rel] = string(b)
		if rel == "agents/r/sub/a.md" {
			sub := filepath.Join(repo, "sub")
			if err := os.Rename(sub, sub+".old"); err != nil {
				return err
			}
			return os.Symlink(filepath.Join(home, ".aws"), sub)
		}
		return nil
	}, func(d Drop) { t.Errorf("drop %+v", d) })
	if err != nil {
		t.Fatal(err)
	}
	if got["agents/r/sub/credentials"] != "mine\n" {
		t.Fatalf("read %q", got)
	}
}

// Links into one repo share the folders the walk keeps open. One replaced
// between two of them is not used again: the second link is followed as it
// leads now, into the new folder, or left out when that is a credential folder.
func TestBundleKeptFolderIsCheckedAgain(t *testing.T) {
	for name, c := range map[string]struct {
		plant  func(home, sub string) error
		body   string // of commands/b.md
		reason string // why it is left out
	}{
		"another-folder": {func(home, sub string) error {
			if err := os.Mkdir(sub, 0o755); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(sub, "credentials"), []byte("new\n"), 0o644)
		}, "new\n", ""},
		"link-to-credentials": {func(home, sub string) error {
			return os.Symlink(filepath.Join(home, ".aws"), sub)
		}, "", ReasonLinkDenied},
	} {
		t.Run(name, func(t *testing.T) {
			home, src, m := linkSource(t)
			sub := filepath.Join(home, "code", "r", "sub")
			impWrite(t, filepath.Join(sub, "a.md"), "a\n")
			impWrite(t, filepath.Join(sub, "credentials"), "old\n")
			symlink(t, filepath.Join(sub, "a.md"), filepath.Join(src, "commands", "a.md"))
			symlink(t, filepath.Join(sub, "credentials"), filepath.Join(src, "commands", "b.md"))
			got := map[string]string{}
			reason := ""
			err := m.walkAllowed(m.bundleGuard(), "commands", func(rel string, f HostFile) error {
				in, err := f.Open()
				if err != nil {
					return err
				}
				defer in.Close()
				b, err := io.ReadAll(in)
				got[rel] = string(b)
				if err != nil || rel != "commands/a.md" {
					return err
				}
				if err := os.Rename(sub, sub+".old"); err != nil {
					return err
				}
				return c.plant(home, sub)
			}, func(d Drop) { reason += d.Name + " " + d.Reason })
			if err != nil {
				t.Fatal(err)
			}
			want := ""
			if c.reason != "" {
				want = "commands/b.md " + c.reason
			}
			if got["commands/a.md"] != "a\n" || got["commands/b.md"] != c.body || reason != want {
				t.Errorf("read %q, left out %q; want b.md %q, left out %q", got, reason, c.body, want)
			}
		})
	}
}

// No agents folder, a link to nothing, and a config folder that is not there
// are nothing left out.
func TestBundleAbsentEntriesAreNoDrops(t *testing.T) {
	home, src, m := linkSource(t)
	if err := os.RemoveAll(filepath.Join(src, "agents")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(src, "commands")); err != nil {
		t.Fatal(err)
	}
	symlink(t, filepath.Join(home, "gone"), filepath.Join(src, "commands"))
	for _, source := range []string{src, filepath.Join(home, "no", "such")} {
		m.opts.Source = source
		for _, e := range allowlist {
			if err := m.walkAllowed(m.bundleGuard(), e.rel, func(string, HostFile) error { return nil },
				func(d Drop) { t.Errorf("%s: drop %+v", source, d) }); err != nil {
				t.Errorf("%s: %s: %v", source, e.rel, err)
			}
		}
	}
}

// A file swapped for a hard link to a credential between the look and the open
// is told from what was opened.
func TestBundleOpenChecksWhatItOpened(t *testing.T) {
	home, src, m := linkSource(t)
	at := filepath.Join(src, "agents", "own.md")
	seen := false
	var drops []Drop
	err := m.walkAllowed(m.bundleGuard(), "agents", func(rel string, f HostFile) error {
		seen = true
		if err := os.Remove(at); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(filepath.Join(home, ".aws", "credentials"), at); err != nil {
			t.Skipf("no hard links here: %v", err)
		}
		in, err := f.Open()
		if err == nil {
			in.Close()
			t.Error("the swapped file opened")
		}
		return err
	}, func(d Drop) { drops = append(drops, d) })
	if err != nil || !seen {
		t.Fatalf("err %v, visited %v", err, seen)
	}
	if len(drops) != 1 || drops[0].Name != "agents/own.md" || drops[0].Reason != ReasonHardLinked {
		t.Fatalf("drops = %+v", drops)
	}
}

// A folder above the target that may be entered but not listed (/home at mode
// 0711 on a shared machine) is no reason to lose the agents, as long as it is
// one only somebody else can change. The user's own is one a box could have
// made, and could swap what is in it.
func TestBundleFolderThatCannotBeListed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root lists every folder")
	}
	home, src, m := linkSource(t)
	locked := filepath.Join(home, "locked")
	impWrite(t, filepath.Join(locked, "repo", "a.md"), "a\n")
	symlink(t, filepath.Join(locked, "repo"), filepath.Join(src, "agents", "r"))
	if err := os.Chmod(locked, 0o111); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	if got := dropReason(ensure(t, m), "agents/r"); got != ReasonLinkUnresolved {
		t.Errorf("the user's own: reason %q, want %q", got, ReasonLinkUnresolved)
	}

	old := othersOnly
	othersOnly = func([]fs.FileInfo) bool { return true }
	defer func() { othersOnly = old }()
	b := ensure(t, m)
	wantFile(t, b, "agents/r/a.md", "a\n")
	wantNoLinkDrops(t, b)
}

func TestOthersOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root owns the folders this tells apart")
	}
	stat := func(p string) fs.FileInfo {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return fi
	}
	root, own := stat("/"), stat(t.TempDir())
	if root.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid()) {
		t.Skip("/ is this user's own here")
	}
	if !othersOnly([]fs.FileInfo{root}) {
		t.Error("/ is somebody else's")
	}
	if othersOnly([]fs.FileInfo{root, own}) || othersOnly([]fs.FileInfo{own, root}) {
		t.Error("a folder of the user's own anywhere above must tell")
	}
	if othersOnly([]fs.FileInfo{root, stat("/tmp")}) {
		t.Error("a folder everybody can write must tell")
	}
	if othersOnly(nil) {
		t.Error("nothing known is not somebody else's")
	}
}

// A repo a box can write could hold any number of links: the lines about them
// are bounded, and the last one says so.
func TestBundleDropsAreBounded(t *testing.T) {
	home, src, m := linkSource(t)
	repo := filepath.Join(home, "code", "r")
	for i := 0; i < maxWalkDrops+30; i++ {
		symlink(t, filepath.Join(home, ".aws"), filepath.Join(repo, fmt.Sprintf("l%03d", i)))
	}
	impWrite(t, filepath.Join(repo, "z.md"), "z\n")
	symlink(t, repo, filepath.Join(src, "commands", "r"))
	b := ensure(t, m)
	n := 0
	for _, d := range b.Lock.Dropped {
		if d.Kind == "symlink" {
			n++
		}
	}
	if n != maxWalkDrops+1 || dropReason(b, "commands") != ReasonMoreLeftOut {
		t.Errorf("%d lines, last reason %q", n, dropReason(b, "commands"))
	}
	wantFile(t, b, "commands/r/z.md", "z\n")
}

// With no home known there is no list, so no link is followed; the files of
// the config folder itself still come along.
func TestBundleLinksWithNoHomeKnown(t *testing.T) {
	home, src, m := linkSource(t)
	symlink(t, filepath.Join(home, ".aws", "credentials"), filepath.Join(src, "commands", "x.md"))
	m.opts.HostHome = ""
	t.Setenv("HOME", "")
	b := ensure(t, m)
	noSecret(t, b)
	wantFile(t, b, "commands/own.md", "own command\n")
	if got := dropReason(b, "commands/x.md"); got != ReasonLinkUnresolved {
		t.Errorf("reason %q", got)
	}
}

// O_NOFOLLOW alone does not stop it: an os.Root follows a link at the last step
// that stays inside the folder it holds. What opened must be what was looked at.
func TestBundleOpenRefusesAFileSwappedSinceTheLook(t *testing.T) {
	for name, plant := range map[string]func(dir, at string) error{
		"for-a-link-inside": func(dir, at string) error { return os.Symlink("other.md", at) },
		"for-another-file":  func(dir, at string) error { return os.Rename(filepath.Join(dir, "other.md"), at) },
	} {
		t.Run(name, func(t *testing.T) {
			_, src, m := linkSource(t)
			dir := filepath.Join(src, "agents")
			at := filepath.Join(dir, "own.md")
			impWrite(t, filepath.Join(dir, "other.md"), "other\n")
			var drops []Drop
			err := m.walkAllowed(m.bundleGuard(), "agents", func(rel string, f HostFile) error {
				if rel != "agents/own.md" {
					return nil
				}
				if err := os.Remove(at); err != nil {
					return err
				}
				if err := plant(dir, at); err != nil {
					return err
				}
				in, err := f.Open()
				if err == nil {
					in.Close()
					t.Error("the swapped file opened")
				}
				return err
			}, func(d Drop) { drops = append(drops, d) })
			if err != nil {
				t.Fatal(err)
			}
			if len(drops) != 1 || drops[0].Name != "agents/own.md" || drops[0].Reason != ReasonImportChanged {
				t.Errorf("drops = %+v", drops)
			}
		})
	}
}

// Another home (another user's, a Windows one, a backup disk) keeps its
// credentials under the same names, and no rule about this home sees them.
func TestBundleLinkIntoAnotherHome(t *testing.T) {
	home, src, m := linkSource(t)
	other := filepath.Join(filepath.Dir(home), "disk", "Users", "me")
	secret := []string{".aws/credentials", ".ssh/id", ".config/gh/hosts.yml", ".npmrc", ".claude/projects/p/s.jsonl",
		".claude/.credentials.json", ".local/share/culibox/broker.secret", "Library/Keychains/k", ".AWS2/../.Kube/config"}
	for _, p := range secret {
		impWrite(t, filepath.Join(other, filepath.FromSlash(p)), "sekret\n")
	}
	impWrite(t, filepath.Join(other, "notes", "n.md"), "n\n")
	want := map[string]string{}
	for i, p := range []string{".aws", ".aws/credentials", ".ssh/id", ".config/gh", ".config/gh/hosts.yml", ".npmrc",
		".claude/projects/p", ".claude/.credentials.json", ".local/share/culibox/broker.secret", "Library/Keychains", ".Kube/config"} {
		n := fmt.Sprintf("l%d", i)
		symlink(t, filepath.Join(other, filepath.FromSlash(p)), filepath.Join(src, "commands", n))
		want["commands/"+n] = p
	}
	// The home itself, and a folder above a place: the walk gets to the place
	// through ordinary folders.
	symlink(t, other, filepath.Join(src, "agents", "all"))
	symlink(t, filepath.Join(other, ".config"), filepath.Join(src, "commands", "conf"))
	for _, p := range []string{".aws", ".ssh", ".npmrc", ".claude/projects", ".claude/.credentials.json", ".config/gh", ".Kube"} {
		want["agents/all/"+p] = p
	}
	want["commands/conf/gh"] = ".config/gh"
	b := ensure(t, m)
	noSecret(t, b)
	for name, p := range want {
		if got := dropReason(b, name); got != ReasonLinkDenied {
			t.Errorf("%s (%s of another home): reason %q", name, p, got)
		}
	}
	wantFile(t, b, "agents/all/notes/n.md", "n\n")
}

// What a repo outside the home may hold: its own .claude, folders whose names
// are only words of the list, and names CuliBox's user chose for a data folder.
func TestBundleHonestRepoOutsideTheHome(t *testing.T) {
	home, src, m := linkSource(t)
	repo := filepath.Join(filepath.Dir(home), "disk", "data", "dotfiles")
	m.opts.ImportDeny = append(m.opts.ImportDeny, filepath.Join(home, "data"))
	for _, p := range []string{".claude/agents/a.md", ".claude/commands/projects/c.md", ".claude/CLAUDE.md", ".config/claude/x.md", "aws/y.md", "gh/z.md"} {
		impWrite(t, filepath.Join(repo, filepath.FromSlash(p)), p)
	}
	for _, d := range []string{"agents", "commands", "CLAUDE.md"} {
		if err := os.RemoveAll(filepath.Join(src, d)); err != nil {
			t.Fatal(err)
		}
	}
	impWrite(t, filepath.Join(src, "commands", "k.md"), "k")
	symlink(t, filepath.Join(repo, ".claude", "agents"), filepath.Join(src, "agents"))
	symlink(t, filepath.Join(repo, ".claude", "CLAUDE.md"), filepath.Join(src, "CLAUDE.md"))
	symlink(t, filepath.Join(repo, ".claude", "commands"), filepath.Join(src, "commands", "team"))
	symlink(t, filepath.Join(repo, ".config", "claude"), filepath.Join(src, "commands", "conf"))
	symlink(t, filepath.Join(repo, "aws"), filepath.Join(src, "commands", "aws"))
	symlink(t, filepath.Join(repo, "gh"), filepath.Join(src, "commands", "gh"))
	b := ensure(t, m)
	wantFile(t, b, "agents/a.md", ".claude/agents/a.md")
	wantFile(t, b, "CLAUDE.md", ".claude/CLAUDE.md")
	wantFile(t, b, "commands/team/projects/c.md", ".claude/commands/projects/c.md")
	wantFile(t, b, "commands/conf/x.md", ".config/claude/x.md")
	wantFile(t, b, "commands/aws/y.md", "aws/y.md")
	wantFile(t, b, "commands/gh/z.md", "gh/z.md")
	wantNoLinkDrops(t, b)
}

func TestSystemPlace(t *testing.T) {
	for p, want := range map[string]bool{
		"/": true, "/proc": true, "/proc/self/environ": true, "/dev": true, "/dev/fd/7": true, "/DEV/fd/7": true, "/Dev/FD": true,
		"/run": true, "/run/user": true, "/run/user/1000/keyring": true, "/run/secrets/token": true, "/run/credentials/x.service/k": true,
		"/run/media/me/disk/repo": false, "/run/users": false, "/process/a": false, "/dev/shm/repo": false, "/srv/run/user/a": false,
	} {
		if got := systemPlace(p); got != want {
			t.Errorf("systemPlace(%q) = %v, want %v", p, got, want)
		}
	}
}

// CuliBox's config.json kept in a dotfiles repo: the file is denied, the repo's
// agents, commands and CLAUDE.md are not. What Imports and a copy from this
// machine refuse stays as it was (ImportDeny).
func TestBundleConfigFileInADotfilesRepo(t *testing.T) {
	home, src, m := linkSource(t)
	repo := filepath.Join(home, "dotfiles")
	cfg := filepath.Join(home, ".config", "culibox", "config.json")
	impWrite(t, filepath.Join(repo, "culibox.json"), "sekret\n")
	symlink(t, filepath.Join(repo, "culibox.json"), cfg)
	impWrite(t, filepath.Join(filepath.Dir(cfg), "other.json"), "sekret\n")
	impWrite(t, filepath.Join(repo, "agents", "a.md"), "a\n")
	symlink(t, filepath.Join(repo, "agents"), filepath.Join(src, "agents", "repo"))
	symlink(t, filepath.Join(repo, "culibox.json"), filepath.Join(src, "commands", "c1"))
	symlink(t, cfg, filepath.Join(src, "commands", "c2"))
	symlink(t, filepath.Join(filepath.Dir(cfg), "other.json"), filepath.Join(src, "commands", "c3"))
	m.opts.ImportDeny = append(m.opts.ImportDeny, filepath.Dir(cfg), repo)
	m.opts.BundleDeny = []string{filepath.Join(home, ".local", "share", "culibox"), filepath.Dir(cfg), cfg}
	b := ensure(t, m)
	wantFile(t, b, "agents/repo/a.md", "a\n")
	noSecret(t, b)
	for _, n := range []string{"commands/c1", "commands/c2", "commands/c3"} {
		if got := dropReason(b, n); got != ReasonLinkDenied {
			t.Errorf("%s: reason %q", n, got)
		}
	}
	if reason, bad := m.HostGuard().LinkRefused(filepath.Join(repo, "agents")); !bad || reason != ReasonImportDenied {
		t.Errorf("a copy from this machine: %v %q, want it refused as before", bad, reason)
	}
}

// Codex's AGENTS.md and prompts hold no login, so a CLAUDE.md or commands shared
// with Codex come along (founder, 2026-12-26). They may be links themselves.
func TestBundleCodexSharedFilesComeAlong(t *testing.T) {
	for name, move := range map[string]func(t *testing.T, home, codex string){
		"plain": func(*testing.T, string, string) {},
		"the-folder-is-a-link": func(t *testing.T, home, codex string) {
			real := filepath.Join(home, "dotfiles", "codex")
			if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(codex, real); err != nil {
				t.Fatal(err)
			}
			symlink(t, real, codex)
		},
		"both-are-links": func(t *testing.T, home, codex string) {
			for _, n := range []string{"AGENTS.md", "prompts"} {
				real := filepath.Join(home, "dotfiles", n)
				if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(filepath.Join(codex, n), real); err != nil {
					t.Fatal(err)
				}
				symlink(t, real, filepath.Join(codex, n))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			home, src, m := linkSource(t)
			codex := filepath.Join(home, ".codex")
			impWrite(t, filepath.Join(codex, "AGENTS.md"), "rules\n")
			impWrite(t, filepath.Join(codex, "prompts", "p.md"), "p\n")
			impWrite(t, filepath.Join(codex, "prompts", "sub", "q.md"), "q\n")
			move(t, home, codex)
			if err := os.Remove(filepath.Join(src, "CLAUDE.md")); err != nil {
				t.Fatal(err)
			}
			symlink(t, "../.codex/AGENTS.md", filepath.Join(src, "CLAUDE.md"))
			symlink(t, filepath.Join(codex, "prompts"), filepath.Join(src, "commands", "codex"))
			symlink(t, filepath.Join(codex, "prompts", "sub", "q.md"), filepath.Join(src, "commands", "q.md"))
			b := ensure(t, m)
			wantFile(t, b, "CLAUDE.md", "rules\n")
			wantFile(t, b, "commands/codex/p.md", "p\n")
			wantFile(t, b, "commands/codex/sub/q.md", "q\n")
			wantFile(t, b, "commands/q.md", "q\n")
			wantNoLinkDrops(t, b)
		})
	}
}

// The rest of the Codex folder stays out, whatever the way in: named, through
// one of the two shared names, or by a name that only looks like one.
func TestBundleRestOfTheCodexFolderStaysOut(t *testing.T) {
	home, src, m := linkSource(t)
	codex := filepath.Join(home, ".codex")
	for _, p := range []string{"auth.json", "config.toml", "sessions/s.jsonl", "AGENTS.md.bak", "prompts2/p.md", "sessions/AGENTS.md"} {
		impWrite(t, filepath.Join(codex, filepath.FromSlash(p)), "sekret\n")
	}
	impWrite(t, filepath.Join(codex, "prompts", "p.md"), "p\n")
	symlink(t, "../auth.json", filepath.Join(codex, "prompts", "in.md"))
	symlink(t, "auth.json", filepath.Join(codex, "AGENTS.md"))
	symlink(t, codex, filepath.Join(home, "alias"))
	other := filepath.Join(filepath.Dir(home), "disk", "me", ".codex")
	impWrite(t, filepath.Join(other, "AGENTS.md"), "sekret\n")
	want := map[string]string{"commands/all/in.md": "a link in prompts to the login"}
	for i, p := range []string{".codex", ".codex/auth.json", ".codex/config.toml", ".codex/sessions", ".codex/sessions/AGENTS.md", ".codex/AGENTS.md",
		".codex/AGENTS.md.bak", ".codex/prompts2", ".codex/prompts/in.md", ".codex/prompts/../auth.json", "alias/auth.json", "../disk/me/.codex/AGENTS.md"} {
		n := fmt.Sprintf("commands/c%d", i)
		symlink(t, home+"/"+p, filepath.Join(src, filepath.FromSlash(n)))
		want[n] = p
	}
	symlink(t, filepath.Join(codex, "prompts"), filepath.Join(src, "commands", "all"))
	b := ensure(t, m)
	noSecret(t, b)
	wantFile(t, b, "commands/all/p.md", "p\n")
	for n, p := range want {
		if got := dropReason(b, n); got != ReasonLinkOtherAgent {
			t.Errorf("%s (%s): reason %q", n, p, got)
		}
	}
}

// deniedLinks are links to a file (or a folder) in a place of the list that is
// itself a link to an ordinary place, as a dotfiles manager that links single
// files makes them: what is there is still the credential.
func deniedLinks(t *testing.T, home string) map[string]string {
	t.Helper()
	disk := filepath.Join(filepath.Dir(home), "disk", "me")
	out := map[string]string{} // where a link leads -> the reason expected
	for i, p := range []string{".aws/config", ".ssh/key", ".docker/daemon.json", ".config/gh/hosts.yml", ".gnupg/k", ".claude/projects/p/s.jsonl",
		".local/share/culibox/x.secret", ".mozilla/p/cookies", ".config/gcloud/deep/er/c.json", ".npmrc2/../.kube/config"} {
		real := filepath.Join(home, "dotfiles", fmt.Sprintf("s%d", i))
		impWrite(t, real, "sekret\n")
		symlink(t, real, filepath.Join(home, filepath.FromSlash(p)))
		out[filepath.Join(home, filepath.FromSlash(p))] = ReasonLinkDenied
	}
	// A folder in a place, linked elsewhere; a link in that place's own words.
	impWrite(t, filepath.Join(home, "dotfiles", "sso", "t.json"), "sekret\n")
	symlink(t, "../dotfiles/sso", filepath.Join(home, ".aws", "sso"))
	out[filepath.Join(home, ".aws", "sso")] = ReasonLinkDenied
	out[filepath.Join(home, ".aws", "sso", "t.json")] = ReasonLinkDenied
	// Two links in a row out of the place.
	symlink(t, filepath.Join(home, ".aws", "config"), filepath.Join(home, "short"))
	out[filepath.Join(home, "short")] = ReasonLinkDenied
	// Another agent's.
	symlink(t, "../dotfiles/s0", filepath.Join(home, ".codex", "auth.json"))
	out[filepath.Join(home, ".codex", "auth.json")] = ReasonLinkOtherAgent
	// Another home's: a file in a folder, a place that is a file, and one that is a folder.
	impWrite(t, filepath.Join(disk, "dot", "aws", "credentials"), "sekret\n")
	symlink(t, "../dot/aws/credentials", filepath.Join(disk, ".ssh", "id"))
	symlink(t, "dot/aws/credentials", filepath.Join(disk, ".npmrc"))
	symlink(t, "dot/aws", filepath.Join(disk, ".aws"))
	for _, p := range []string{".ssh/id", ".npmrc", ".aws", ".aws/credentials"} {
		out[filepath.Join(disk, filepath.FromSlash(p))] = ReasonLinkDenied
	}
	return out
}

func TestBundleDeniedFileThatIsALinkIsLeftOut(t *testing.T) {
	home, src, m := linkSource(t)
	places := deniedLinks(t, home)
	if _, err := os.Stat("/proc/self/cwd"); err == nil {
		// An ordinary file, named through what a program holds.
		places["/proc/self/cwd/hostwalk.go"] = ReasonLinkSystem
	}
	want, i := map[string]string{}, 0
	for p, reason := range places {
		n := fmt.Sprintf("commands/l%d", i)
		i++
		symlink(t, p, filepath.Join(src, filepath.FromSlash(n)))
		want[n] = p + "\x00" + reason
	}
	b := ensure(t, m)
	noSecret(t, b)
	for n, w := range want {
		p, reason, _ := strings.Cut(w, "\x00")
		if got := dropReason(b, n); got != reason {
			t.Errorf("link to %s: reason %q, want %q", p, got, reason)
		}
	}
	wantFile(t, b, "commands/own.md", "own command\n")
}

// Another home taken in whole, with places in it that are links themselves: the
// walk comes to the link by its own name, not through one of yours.
func TestBundlePlaceThatIsALinkInAnotherHome(t *testing.T) {
	home, src, m := linkSource(t)
	other := filepath.Join(filepath.Dir(home), "disk", "me")
	impWrite(t, filepath.Join(other, "dot", "n.md"), "n\n")
	impWrite(t, filepath.Join(filepath.Dir(home), "store", "f"), "sekret\n")
	symlink(t, "../../store/f", filepath.Join(other, ".npmrc"))
	symlink(t, "../../store", filepath.Join(other, ".aws"))
	symlink(t, "../../../store/f", filepath.Join(other, ".config", "gh"))
	symlink(t, other, filepath.Join(src, "agents", "all"))
	b := ensure(t, m)
	noSecret(t, b)
	wantFile(t, b, "agents/all/dot/n.md", "n\n")
	for _, p := range []string{".npmrc", ".aws", ".config/gh"} {
		if got := dropReason(b, "agents/all/"+p); got != ReasonLinkDenied {
			t.Errorf("%s: reason %q", p, got)
		}
	}
}

// A place that is a link, or lies under a folder that is one, is known by the
// name it is asked for, not only by where it ends.
func TestBundlePlaceIsToldByItsNameToo(t *testing.T) {
	home, src, m := linkSource(t)
	base := filepath.Dir(home)
	other := filepath.Join(base, "disk", "me")
	impWrite(t, filepath.Join(other, "dot", "claude", ".credentials.json"), "sekret\n")
	impWrite(t, filepath.Join(other, "dot", "claude", "projects", "p", "s.jsonl"), "sekret\n")
	impWrite(t, filepath.Join(other, "dot", "claude", "agents", "a.md"), "a\n")
	impWrite(t, filepath.Join(other, "dot", "cfg", "gh", "hosts.yml"), "sekret\n")
	symlink(t, "projects/p/s.jsonl", filepath.Join(other, "dot", "claude", "last"))
	symlink(t, "dot/claude", filepath.Join(other, ".claude"))
	symlink(t, "dot/cfg", filepath.Join(other, ".config"))
	symlink(t, "me", filepath.Join(base, "disk", "again"))
	run := filepath.Join(base, "run")
	impWrite(t, filepath.Join(run, "secrets.d", "1", "db"), "sekret\n")
	symlink(t, "secrets.d/1", filepath.Join(run, "secrets"))
	impWrite(t, filepath.Join(run, "ok.md"), "ok\n")
	old := systemPlaces
	systemPlaces = []string{filepath.Join(run, "secrets")}
	defer func() { systemPlaces = old }()

	want := map[string]string{}
	for i, p := range []string{".claude/.credentials.json", ".claude/projects", ".claude/projects/p/s.jsonl", ".claude/last", ".config/gh", ".config/gh/hosts.yml",
		"../again/.claude/projects/p"} {
		n := fmt.Sprintf("commands/n%d", i)
		symlink(t, other+"/"+p, filepath.Join(src, filepath.FromSlash(n)))
		want[n] = ReasonLinkDenied
	}
	symlink(t, filepath.Join(run, "secrets"), filepath.Join(src, "commands", "dir"))
	symlink(t, filepath.Join(run, "secrets", "db"), filepath.Join(src, "commands", "db"))
	want["commands/dir"], want["commands/db"] = ReasonLinkSystem, ReasonLinkSystem
	symlink(t, run, filepath.Join(src, "commands", "run"))
	want["commands/run"] = ReasonLinkSystem
	symlink(t, filepath.Join(run, "ok.md"), filepath.Join(src, "commands", "ok.md"))
	symlink(t, filepath.Join(other, ".claude", "agents"), filepath.Join(src, "agents", "theirs"))
	symlink(t, filepath.Join(other, ".claude"), filepath.Join(src, "agents", "all"))
	for _, n := range []string{".credentials.json", "projects", "last"} {
		want["agents/all/"+n] = ReasonLinkDenied
	}
	b := ensure(t, m)
	noSecret(t, b)
	for n, reason := range want {
		if got := dropReason(b, n); got != reason {
			t.Errorf("%s: reason %q, want %q", n, got, reason)
		}
	}
	wantFile(t, b, "agents/theirs/a.md", "a\n")
	wantFile(t, b, "commands/ok.md", "ok\n")
}

func TestSystemPlacesOfSecretManagers(t *testing.T) {
	for _, p := range []string{"/run/secrets.d/1/db", "/run/agenix", "/run/agenix/key", "/run/agenix.d/3/key"} {
		if !systemPlace(p) {
			t.Errorf("%s is no system place", p)
		}
	}
}

// Codex's shared entries kept by a tool that has a .codex folder of its own
// outside the home: home-manager's store, a stow repo.
func TestBundleCodexSharedFilesFromAnotherCodexFolder(t *testing.T) {
	home, src, m := linkSource(t)
	repo := filepath.Join(filepath.Dir(home), "store", "files", ".codex")
	impWrite(t, filepath.Join(filepath.Dir(home), "store", "x-AGENTS.md"), "rules\n")
	symlink(t, "../../x-AGENTS.md", filepath.Join(repo, "AGENTS.md"))
	impWrite(t, filepath.Join(repo, "prompts", "p.md"), "p\n")
	impWrite(t, filepath.Join(repo, "auth.json"), "sekret\n")
	codex := filepath.Join(home, ".codex")
	symlink(t, filepath.Join(repo, "AGENTS.md"), filepath.Join(codex, "AGENTS.md"))
	symlink(t, filepath.Join(repo, "prompts"), filepath.Join(codex, "prompts"))
	symlink(t, filepath.Join(repo, "auth.json"), filepath.Join(codex, "auth.json"))
	if err := os.Remove(filepath.Join(src, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	symlink(t, "../.codex/AGENTS.md", filepath.Join(src, "CLAUDE.md"))
	symlink(t, filepath.Join(codex, "prompts"), filepath.Join(src, "commands", "codex"))
	symlink(t, filepath.Join(codex, "auth.json"), filepath.Join(src, "commands", "auth"))
	b := ensure(t, m)
	noSecret(t, b)
	wantFile(t, b, "CLAUDE.md", "rules\n")
	wantFile(t, b, "commands/codex/p.md", "p\n")
	if got := dropReason(b, "commands/auth"); got != ReasonLinkOtherAgent {
		t.Errorf("the login: %q", got)
	}
}

func TestBundleCodexLoginUnderASharedName(t *testing.T) {
	home, src, m := linkSource(t)
	codex := filepath.Join(home, ".codex")
	impWrite(t, filepath.Join(codex, "auth.json"), "sekret\n")
	if err := os.Link(filepath.Join(codex, "auth.json"), filepath.Join(codex, "AGENTS.md")); err != nil {
		t.Skip(err)
	}
	if err := os.Remove(filepath.Join(src, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	symlink(t, "../.codex/AGENTS.md", filepath.Join(src, "CLAUDE.md"))
	b := ensure(t, m)
	noSecret(t, b)
	if dropReason(b, "CLAUDE.md") == "" {
		t.Error("nothing says CLAUDE.md is left out")
	}
}

// The folders a link itself lies in are not a way it takes: a config folder in
// a listed place can link out of it by a relative path too.
func TestBundleRelativeLinkOutOfAConfigFolderInAListedPlace(t *testing.T) {
	home, _, _ := linkSource(t)
	src := filepath.Join(home, ".var", "app", "x", "cfg")
	impWrite(t, filepath.Join(src, "CLAUDE.md"), "# r\n")
	impWrite(t, filepath.Join(home, "dotfiles", "n.md"), "n\n")
	symlink(t, "../../../../../dotfiles/n.md", filepath.Join(src, "agents", "rel.md"))
	symlink(t, "../../../f", filepath.Join(src, "agents", "in.md"))
	m, err := New(Options{Source: src, Root: filepath.Join(filepath.Dir(home), "bundles2"), HostHome: home})
	if err != nil {
		t.Fatal(err)
	}
	b := ensure(t, m)
	noSecret(t, b)
	wantFile(t, b, "agents/rel.md", "n\n")
	if got := dropReason(b, "agents/in.md"); got != ReasonLinkDenied {
		t.Errorf("a link into the place: %q", got)
	}
}

// A .git folder that is a link, or one named on the way.
func TestBundleLinkThroughGitIsLeftOut(t *testing.T) {
	home, src, m := linkSource(t)
	impWrite(t, filepath.Join(home, "gitdirs", "r", "config"), "sekret\n")
	symlink(t, "../../gitdirs/r", filepath.Join(home, "code", "r", ".git"))
	symlink(t, filepath.Join(home, "code", "r", ".git"), filepath.Join(src, "commands", "g"))
	symlink(t, filepath.Join(home, "code", "r", ".git", "config"), filepath.Join(src, "commands", "c"))
	b := ensure(t, m)
	noSecret(t, b)
	for _, n := range []string{"commands/g", "commands/c"} {
		if got := dropReason(b, n); got != ReasonLinkIntoGit {
			t.Errorf("%s: %q", n, got)
		}
	}
	if err := walkWithLink(t, home, "git", filepath.Join(home, "code", "r", ".git", "config"), m.HostGuard()); !errors.Is(err, ErrLinkRefused) {
		t.Errorf("a copy from this machine: %v", err)
	}
}

// The list of this machine's skills says what the copy will refuse.
func TestHostSkillThroughAListedPlaceIsRefusedInTheList(t *testing.T) {
	home, src, m := linkSource(t)
	impWrite(t, filepath.Join(home, "dotfiles", "sk", "SKILL.md"), "---\nname: sk\n---\n")
	symlink(t, filepath.Join(home, "dotfiles", "sk"), filepath.Join(home, ".codex", "skills", "sk"))
	symlink(t, filepath.Join(home, ".codex", "skills", "sk"), filepath.Join(src, "skills", "sk"))
	symlink(t, filepath.Join(home, "dotfiles", "sk"), filepath.Join(src, "skills", "ok"))
	got := map[string]string{}
	for _, s := range m.HostSetup().Skills {
		got[s.Name] = s.Refused
	}
	if got["sk"] == "" || got["ok"] != "" || len(got) != 2 {
		t.Errorf("refused = %q", got)
	}
}

// Codex's prompts linked file by file into a store or a repo with a .codex
// folder of its own: each link in the folder is as good as the folder.
func TestBundleCodexPromptsLinkedFileByFile(t *testing.T) {
	home, src, m := linkSource(t)
	repo := filepath.Join(filepath.Dir(home), "store", ".codex")
	impWrite(t, filepath.Join(repo, "prompts", "p.md"), "p\n")
	impWrite(t, filepath.Join(repo, "prompts", "sub", "q.md"), "q\n")
	impWrite(t, filepath.Join(repo, "auth.json"), "sekret\n")
	codex := filepath.Join(home, ".codex", "prompts")
	symlink(t, filepath.Join(repo, "prompts", "p.md"), filepath.Join(codex, "p.md"))
	symlink(t, "../../../../store/.codex/prompts/sub/q.md", filepath.Join(codex, "sub", "q.md"))
	symlink(t, filepath.Join(repo, "auth.json"), filepath.Join(codex, "bad.md"))
	symlink(t, codex, filepath.Join(src, "commands", "codex"))
	b := ensure(t, m)
	noSecret(t, b)
	wantFile(t, b, "commands/codex/p.md", "p\n")
	wantFile(t, b, "commands/codex/sub/q.md", "q\n")
	if got := dropReason(b, "commands/codex/bad.md"); got != ReasonLinkOtherAgent {
		t.Errorf("the login: %q", got)
	}
}

// A config folder deep in a listed place: a link of it still does not go
// through that place, only out of it.
func TestBundleRelativeLinkThroughTheListedPlaceItLiesIn(t *testing.T) {
	home, _, _ := linkSource(t)
	src := filepath.Join(home, ".var", "app", "x", "y", ".claude")
	impWrite(t, filepath.Join(src, "CLAUDE.md"), "# r\n")
	impWrite(t, filepath.Join(home, "dotfiles", "tok"), "sekret\n")
	impWrite(t, filepath.Join(home, "dotfiles", "n.md"), "n\n")
	symlink(t, "../../../dotfiles/tok", filepath.Join(home, ".var", "app", "x", "hop"))
	symlink(t, "../../../hop", filepath.Join(src, "agents", "hop.md"))
	symlink(t, "../../../../../../dotfiles/n.md", filepath.Join(src, "agents", "n.md"))
	m, err := New(Options{Source: src, Root: filepath.Join(filepath.Dir(home), "bundles2"), HostHome: home})
	if err != nil {
		t.Fatal(err)
	}
	b := ensure(t, m)
	noSecret(t, b)
	wantFile(t, b, "agents/n.md", "n\n")
	if got := dropReason(b, "agents/hop.md"); got != ReasonLinkDenied {
		t.Errorf("reason %q", got)
	}
}

// The folders above the one a link lies in keep the names they were reached by.
func TestBundleNamesAreKeptOnTheWayUp(t *testing.T) {
	home, src, m := linkSource(t)
	other := filepath.Join(filepath.Dir(home), "disk", "me")
	real := filepath.Join(other, "dot", "claude")
	impWrite(t, filepath.Join(real, ".credentials.json"), "sekret\n")
	impWrite(t, filepath.Join(real, "projects", "p.jsonl"), "sekret\n")
	impWrite(t, filepath.Join(real, "agents", "a.md"), "a\n")
	impWrite(t, filepath.Join(real, "shared", "s.md"), "s\n")
	symlink(t, "../.credentials.json", filepath.Join(real, "agents", "up.md"))
	symlink(t, "../projects", filepath.Join(real, "agents", "pr"))
	symlink(t, "../shared/s.md", filepath.Join(real, "agents", "s.md"))
	symlink(t, "dot/claude", filepath.Join(other, ".claude"))
	symlink(t, filepath.Join(other, ".claude", "agents"), filepath.Join(src, "agents", "team"))
	b := ensure(t, m)
	noSecret(t, b)
	wantFile(t, b, "agents/team/a.md", "a\n")
	wantFile(t, b, "agents/team/s.md", "s\n")
	for _, n := range []string{"agents/team/up.md", "agents/team/pr"} {
		if got := dropReason(b, n); got != ReasonLinkDenied {
			t.Errorf("%s: %q", n, got)
		}
	}
}

// Whether a name is one of this home or of another is asked of the name, not of
// where the folder really is.
func TestBundleWhoseHomeANameIsIn(t *testing.T) {
	home, src, m := linkSource(t)
	base := filepath.Dir(home)
	other := filepath.Join(base, "disk", "me")
	impWrite(t, filepath.Join(base, "data", "notes", "n.md"), "n\n")
	symlink(t, filepath.Join(base, "data", "notes"), filepath.Join(home, "code", "p", ".codex"))
	symlink(t, home, filepath.Join(base, "h"))
	symlink(t, filepath.Join(home, "code", "p", ".codex", "n.md"), filepath.Join(src, "commands", "n.md"))
	symlink(t, filepath.Join(base, "h", "code", "p", ".codex"), filepath.Join(src, "commands", "n"))
	impWrite(t, filepath.Join(home, "cfg", "gh", "hosts.yml"), "sekret\n")
	symlink(t, filepath.Join(home, "cfg"), filepath.Join(other, ".config"))
	symlink(t, filepath.Join(other, ".config", "gh", "hosts.yml"), filepath.Join(src, "commands", "gh"))
	b := ensure(t, m)
	noSecret(t, b)
	wantFile(t, b, "commands/n.md", "n\n")
	wantFile(t, b, "commands/n/n.md", "n\n")
	if got := dropReason(b, "commands/gh"); got != ReasonLinkDenied {
		t.Errorf("another home's: %q", got)
	}
}

func TestBundleSystemPlaceBehindALinkedFolder(t *testing.T) {
	home, src, m := linkSource(t)
	base := filepath.Dir(home)
	impWrite(t, filepath.Join(base, "var", "run", "secrets", "db"), "sekret\n")
	symlink(t, "var/run", filepath.Join(base, "run"))
	old := systemPlaces
	systemPlaces = []string{filepath.Join(base, "run", "secrets")}
	defer func() { systemPlaces = old }()
	symlink(t, filepath.Join(base, "run", "secrets", "db"), filepath.Join(src, "commands", "db"))
	symlink(t, filepath.Join(base, "run"), filepath.Join(src, "commands", "run"))
	b := ensure(t, m)
	noSecret(t, b)
	for _, n := range []string{"commands/db", "commands/run/secrets"} {
		if got := dropReason(b, n); got != ReasonLinkSystem {
			t.Errorf("%s: %q", n, got)
		}
	}
}

// Links in links do not run out of names: only what can tell a place counts.
func TestBundleManyNestedFolderLinks(t *testing.T) {
	home, src, m := linkSource(t)
	at := filepath.Join(home, "v")
	const n = 12
	p := at
	for i := 0; i < n; i++ {
		symlink(t, fmt.Sprintf("r%d", i), filepath.Join(p, "cur"))
		p = filepath.Join(p, fmt.Sprintf("r%d", i))
	}
	impWrite(t, filepath.Join(p, "f.md"), "f\n")
	symlink(t, filepath.Join(at, strings.Repeat("cur/", n), "f.md"), filepath.Join(src, "commands", "f.md"))
	b := ensure(t, m)
	wantFile(t, b, "commands/f.md", "f\n")
	wantNoLinkDrops(t, b)
}

// A name outside this home for a folder in it does not make what is there
// another home's.
func TestBundleLinkByAnotherNameOfAFolderInThisHome(t *testing.T) {
	home, src, m := linkSource(t)
	base := filepath.Dir(home)
	impWrite(t, filepath.Join(home, "code", "p", ".codex", "prompts", "x.md"), "x\n")
	impWrite(t, filepath.Join(home, "code", "p", ".codex", "AGENTS.md"), "a\n")
	symlink(t, filepath.Join(home, "code"), filepath.Join(base, "workspace"))
	symlink(t, filepath.Join(base, "workspace", "p", ".codex", "prompts"), filepath.Join(src, "commands", "alias"))
	symlink(t, filepath.Join(base, "workspace", "p", ".codex", "AGENTS.md"), filepath.Join(src, "commands", "a.md"))
	b := ensure(t, m)
	wantFile(t, b, "commands/alias/x.md", "x\n")
	wantFile(t, b, "commands/a.md", "a\n")
	wantNoLinkDrops(t, b)
}

// A place of another home that is a link to this home is still that place.
func TestBundleAnotherHomesPlaceThatIsThisHome(t *testing.T) {
	home, src, m := linkSource(t)
	other := filepath.Join(filepath.Dir(home), "disk", "me")
	impWrite(t, filepath.Join(home, "gh", "hosts.yml"), "sekret\n")
	symlink(t, home, filepath.Join(other, ".config"))
	symlink(t, filepath.Join(other, ".config", "gh", "hosts.yml"), filepath.Join(src, "commands", "gh"))
	b := ensure(t, m)
	noSecret(t, b)
	if got := dropReason(b, "commands/gh"); got != ReasonLinkDenied {
		t.Errorf("reason %q", got)
	}
}

// What the folders above the home are called says nothing about what is in it.
func TestBundleHomeUnderAListedName(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "me", ".var", "app", "ide")
	src := filepath.Join(home, ".claude")
	impWrite(t, filepath.Join(src, "commands", "own.md"), "o\n")
	symlink(t, "own.md", filepath.Join(src, "commands", "same.md"))
	impWrite(t, filepath.Join(home, ".aws", "credentials"), "sekret\n")
	symlink(t, "../../.aws/credentials", filepath.Join(src, "commands", "aws.md"))
	t.Setenv("HOME", home)
	m, err := New(Options{Source: src, Root: filepath.Join(base, "b"), HostHome: home})
	if err != nil {
		t.Fatal(err)
	}
	b := ensure(t, m)
	noSecret(t, b)
	wantFile(t, b, "commands/same.md", "o\n")
	if got := dropReason(b, "commands/aws.md"); got == "" {
		t.Error("the credential is not left out")
	}
}

// A copy from this machine follows links by the same steps.
func TestHostGuardDeniedFileThatIsALinkIsRefused(t *testing.T) {
	home, _, m := linkSource(t)
	i := 0
	for p := range deniedLinks(t, home) {
		i++
		if err := walkWithLink(t, home, fmt.Sprintf("s%d", i), p, m.HostGuard()); !errors.Is(err, ErrLinkRefused) {
			t.Errorf("link to %s: %v", p, err)
		}
	}
	real := filepath.Join(home, "code", "ok.md")
	impWrite(t, real, "ok\n")
	symlink(t, real, filepath.Join(home, "code", "again.md"))
	if err := walkWithLink(t, home, "fine", filepath.Join(home, "code", "again.md"), m.HostGuard()); err != nil {
		t.Errorf("an ordinary chain: %v", err)
	}
}

// An ordinary folder among the agents that is itself a place of the list, as a
// bind mount of one is: simulated by a list entry that is a link to it.
func TestBundleOrdinaryFolderThatIsADeniedPlace(t *testing.T) {
	home, src, m := linkSource(t)
	impWrite(t, filepath.Join(src, "agents", "mounted", "f"), "sekret\n")
	symlink(t, filepath.Join(src, "agents", "mounted"), filepath.Join(home, "keys"))
	m.opts.ImportDeny = append(m.opts.ImportDeny, filepath.Join(home, "keys"))
	b := ensure(t, m)
	noSecret(t, b)
	wantFile(t, b, "agents/own.md", "own agent\n")
	if got := dropReason(b, "agents/mounted"); got != ReasonLinkDenied {
		t.Errorf("reason %q", got)
	}
}

func TestBundleOrdinaryFolderThatIsASystemPlace(t *testing.T) {
	_, src, m := linkSource(t)
	impWrite(t, filepath.Join(src, "agents", "sys", "f"), "sekret\n")
	old := systemPlaces
	systemPlaces = []string{filepath.Join(src, "agents", "sys")}
	defer func() { systemPlaces = old }()
	b := ensure(t, m)
	noSecret(t, b)
	wantFile(t, b, "agents/own.md", "own agent\n")
	if got := dropReason(b, "agents/sys"); got != ReasonLinkSystem {
		t.Errorf("reason %q", got)
	}
}

func TestBundleLinkIntoGitIsLeftOut(t *testing.T) {
	home, src, m := linkSource(t)
	git := filepath.Join(home, "code", "r", ".git")
	impWrite(t, filepath.Join(git, "config"), "sekret\n")
	symlink(t, git, filepath.Join(src, "agents", "g"))
	symlink(t, filepath.Join(git, "config"), filepath.Join(src, "commands", "g.md"))
	b := ensure(t, m)
	noSecret(t, b)
	for _, n := range []string{"agents/g", "commands/g.md"} {
		if got := dropReason(b, n); got != ReasonLinkIntoGit {
			t.Errorf("%s: reason %q", n, got)
		}
	}
}

func TestBundleDepthLimit(t *testing.T) {
	_, src, m := linkSource(t)
	at := func(n int) string { return "agents/" + strings.Repeat("d/", n-1) + "f.md" }
	for _, n := range []int{maxLinkDepth, maxLinkDepth + 1} {
		impWrite(t, filepath.Join(src, filepath.FromSlash(at(n))), "x")
	}
	b := ensure(t, m)
	wantFile(t, b, at(maxLinkDepth), "x")
	if _, err := os.Lstat(filepath.Join(b.Dir, filepath.FromSlash(at(maxLinkDepth+1)))); !os.IsNotExist(err) {
		t.Errorf("a file past the limit is in the bundle: %v", err)
	}
}

// A second spelling of a denied place (a bind mount, a macOS firmlink) is known
// by what it is: simulated by a guard that knows no spelling of the list.
func TestBundleLinkIsToldByIdentity(t *testing.T) {
	home, src, m := linkSource(t)
	impWrite(t, filepath.Join(home, "vault", "keys", "k"), "sekret\n")
	m.opts.ImportDeny = append(m.opts.ImportDeny, filepath.Join(home, "vault", "keys"))
	symlink(t, filepath.Join(home, "vault", "keys"), filepath.Join(src, "commands", "is"))
	symlink(t, filepath.Join(home, "vault", "keys", "k"), filepath.Join(src, "commands", "in"))
	symlink(t, filepath.Join(home, "vault"), filepath.Join(src, "commands", "above"))
	g := m.bundleGuard()
	g.deny = nil
	got := map[string]string{}
	err := m.walkAllowed(g, "commands", func(rel string, f HostFile) error {
		got[rel] = "visited"
		return nil
	}, func(d Drop) { got[d.Name] = d.Reason })
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"is", "in", "above"} {
		if got["commands/"+n] != ReasonLinkDenied {
			t.Errorf("%s: %q", n, got["commands/"+n])
		}
	}
	if len(got) != 4 || got["commands/own.md"] != "visited" {
		t.Errorf("walk = %v", got)
	}
}
