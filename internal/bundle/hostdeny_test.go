package bundle

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// widenedDeny is every home path the host review (#435) added to the deny
// list, by class: cloud CLI credentials, package-registry tokens, secret
// stores and keyrings, agent transcripts, browser profiles. file marks the
// ones that are a file; the rest are folders.
var widenedDeny = []struct {
	rel  string
	file bool
}{
	{".config/gcloud", false},
	{".azure", false},
	{".terraform.d/credentials.tfrc.json", true},
	{".npmrc", true},
	{".pypirc", true},
	{".vault-token", true},
	{".password-store", false},
	{".local/share/keyrings", false},
	{".local/share/kwalletd", false},
	{"Library/Keychains", false},
	{".claude/projects", false},
	{".claude/history.jsonl", true},
	{".mozilla", false},
	{".config/mozilla", false},
	{"snap/firefox", false},
	{"snap/chromium", false},
	{".config/google-chrome", false},
	{".config/google-chrome-beta", false},
	{".config/google-chrome-unstable", false},
	{".config/chromium", false},
	{".config/BraveSoftware", false},
	{".config/microsoft-edge", false},
	{"Library/Application Support/Google", false},
	{"Library/Application Support/Chromium", false},
	{"Library/Application Support/BraveSoftware", false},
	{"Library/Application Support/Microsoft Edge", false},
	{"Library/Application Support/Firefox", false},
	{"Library/Safari", false},
	{"Library/Cookies", false},
	{"Library/Containers/com.apple.Safari", false},
	// Final review M1: the agent's session data beside its transcripts, the
	// Codex folder, more ops CLI credentials, and Flatpak app data.
	{".claude/file-history", false},
	{".claude/session-env", false},
	{".claude/sessions", false},
	{".claude/shell-snapshots", false},
	{".claude/backups", false},
	{".codex", false},
	{".config/op", false},
	{".oci", false},
	{".config/doctl", false},
	{".pgpass", true},
	{".cargo/credentials.toml", true},
	{".m2/settings.xml", true},
	{".gem/credentials", true},
	{".var/app", false},
	// Second host review of #452: more logins in a file of their own.
	{".local/share/opencode/auth.json", true},
	{".config/git/credentials", true},
	{".cargo/credentials", true},
	{".config/containers/auth.json", true},
}

// denyHome is a home with a config folder, a plugin cache, and every
// widenedDeny path made (a folder holds one file, f), and the guard a copy
// from this machine uses there, built the way the daemon builds it.
func denyHome(t *testing.T, source string) (home string, g *HostGuard) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(base, "home")
	if source == "" {
		source = ".claude"
	}
	src := filepath.Join(home, filepath.FromSlash(source))
	impWrite(t, filepath.Join(src, "skills", "ok", "SKILL.md"), "---\nname: ok\n---\n")
	impWrite(t, filepath.Join(src, "plugins", "cache", "mk", "p", "1.0", "README.md"), "p\n")
	for _, d := range widenedDeny {
		p := filepath.Join(home, filepath.FromSlash(d.rel))
		if d.file {
			impWrite(t, p, "x\n")
		} else {
			impWrite(t, filepath.Join(p, "f"), "x\n")
		}
	}
	t.Setenv("HOME", home)
	m, err := New(Options{Source: src, Root: filepath.Join(base, "bundles"), HostHome: home})
	if err != nil {
		t.Fatal(err)
	}
	return home, m.HostGuard()
}

// walkWithLink walks a fresh skill under home's config folder whose only
// extra file is a link, x, to target.
func walkWithLink(t *testing.T, home, name, target string, g *HostGuard) error {
	t.Helper()
	skill := filepath.Join(home, ".claude", "skills", name)
	impWrite(t, filepath.Join(skill, "SKILL.md"), "---\nname: s\n---\n")
	if err := os.Symlink(target, filepath.Join(skill, "x")); err != nil {
		t.Fatal(err)
	}
	_, err := g.Walk(skill, 1000, func(HostFile) error { return nil })
	return err
}

// #435 host blocking 1: a skill whose link leads into any widened entry (the
// entry itself, or a file in a folder entry) is refused with the deny reason;
// a link to the folder holding one is refused (the existing rule); a link to
// a sibling of one is followed.
func TestHostGuardRefusesTheWidenedDenyList(t *testing.T) {
	home, g := denyHome(t, "")
	for i, d := range widenedDeny {
		p := filepath.Join(home, filepath.FromSlash(d.rel))
		t.Run(d.rel, func(t *testing.T) {
			targets := []string{p}
			if !d.file {
				targets = append(targets, filepath.Join(p, "f"))
			}
			for j, target := range targets {
				err := walkWithLink(t, home, fmt.Sprintf("in%d-%d", i, j), target, g)
				var le *LinkError
				if !errors.As(err, &le) || !errors.Is(err, ErrLinkRefused) || le.Reason != ReasonImportDenied {
					t.Fatalf("link to %s: err = %v, want the deny reason", target, err)
				}
			}
			// A link to the home itself is refused by its own rule
			// (pathologicalTarget), with its own words.
			if up := filepath.Dir(p); up != home {
				err := walkWithLink(t, home, fmt.Sprintf("up%d", i), up, g)
				var le *LinkError
				if !errors.As(err, &le) || !errors.Is(err, ErrLinkRefused) || le.Reason != ReasonImportDenied {
					t.Fatalf("link to the folder holding it: err = %v, want the deny reason", err)
				}
			}
			sib := p + "-sibling"
			impWrite(t, filepath.Join(sib, "f"), "x\n")
			if err := walkWithLink(t, home, fmt.Sprintf("sib%d", i), sib, g); err != nil {
				t.Fatalf("link to a sibling: %v", err)
			}
		})
	}
}

// The widened list never stops what a copy reads on purpose: a skill under
// the config folder's skills and a plugin in its cache are still reachable.
// A link to the config folder itself is refused, as it already was (it holds
// the OAuth credentials file and the settings files), and so is one to the
// transcripts folder; with the config folder moved (a CLAUDE_CONFIG_DIR), the
// transcripts under it are refused as well as the default ones.
func TestHostGuardWidenedListKeepsSkillsAndPluginCache(t *testing.T) {
	for _, source := range []string{".claude", ".config/claude-alt"} {
		t.Run(source, func(t *testing.T) {
			home, g := denyHome(t, source)
			src := filepath.Join(home, filepath.FromSlash(source))
			for _, ok := range []string{
				filepath.Join(src, "skills", "ok"),
				filepath.Join(src, "skills"),
				filepath.Join(src, "plugins", "cache", "mk", "p", "1.0"),
			} {
				if reason, bad := g.ReachRefused(ok); bad {
					t.Errorf("%s refused: %s", ok, reason)
				}
			}
			impWrite(t, filepath.Join(src, "projects", "-w", "s.jsonl"), "{}\n")
			impWrite(t, filepath.Join(src, "history.jsonl"), "{}\n")
			bads := []string{
				src,
				filepath.Join(src, "projects"),
				filepath.Join(src, "projects", "-w", "s.jsonl"),
				filepath.Join(src, "history.jsonl"),
				filepath.Join(home, ".claude", "projects", "f"),
			}
			// Final review M1 and M2: the session data under the config
			// folder wherever it is, and a moved config folder's own
			// .claude.json (Claude Code keeps it inside a CLAUDE_CONFIG_DIR).
			for _, rel := range []string{"file-history", "session-env", "sessions", "shell-snapshots", "backups"} {
				impWrite(t, filepath.Join(src, rel, "f"), "{}\n")
				bads = append(bads, filepath.Join(src, rel), filepath.Join(src, rel, "f"))
			}
			impWrite(t, filepath.Join(src, ".claude.json"), "{}\n")
			bads = append(bads, filepath.Join(src, ".claude.json"))
			for _, bad := range bads {
				if reason, refused := g.LinkRefused(bad); !refused || reason != ReasonImportDenied {
					t.Errorf("%s: refused %v %q, want the deny reason", bad, refused, reason)
				}
			}
		})
	}
}

// On a volume that folds case (macOS), a link spelled .NPMRC or
// .CONFIG/GCLOUD reaches the credential itself and is refused by identity.
// On a case-sensitive one it names another file and the test has nothing to
// check.
func TestHostGuardWidenedListFoldsCase(t *testing.T) {
	home, g := denyHome(t, "")
	for i, rel := range []string{".NPMRC", ".CONFIG/GCLOUD/f", "library/keychains/f"} {
		p := filepath.Join(home, filepath.FromSlash(rel))
		if _, err := os.Stat(p); err != nil {
			t.Skip("case-sensitive file system: " + rel + " does not resolve")
		}
		err := walkWithLink(t, home, fmt.Sprintf("case%d", i), p, g)
		var le *LinkError
		if !errors.As(err, &le) || !errors.Is(err, ErrLinkRefused) || le.Reason != ReasonImportDenied {
			t.Fatalf("%s: err = %v, want the deny reason", rel, err)
		}
	}
}

// Final review M3: the folders above a deny path are known by identity from
// its resolved spelling too, so a credential folder that is a link (a dotfiles
// tool's) makes the folder its target lives in a folder holding one, whatever
// spelling a later path uses for it.
func TestHostGuardClimbsAboveTheResolvedDenyPath(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	impWrite(t, filepath.Join(home, "dotfiles", "deep", "aws", "credentials"), "x\n")
	if err := os.Symlink(filepath.Join(home, "dotfiles", "deep", "aws"), filepath.Join(home, ".aws")); err != nil {
		t.Fatal(err)
	}
	g := newHostGuard(filepath.Join(home, ".claude"), home, []string{filepath.Join(home, ".aws")})
	for _, up := range []string{filepath.Join(home, "dotfiles", "deep"), filepath.Join(home, "dotfiles")} {
		fi, err := os.Stat(up)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, a := range g.aboveIDs {
			found = found || os.SameFile(fi, a)
		}
		if !found {
			t.Errorf("%s holds the resolved deny path but is not known as a folder above it", up)
		}
	}
}
