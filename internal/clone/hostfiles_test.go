package clone

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
)

var allKinds = []Kind{KindSubmodule, KindAgent, KindMCP, KindEnv, KindMise, KindHooks, KindPackage,
	KindEditor, KindGit, KindImport, KindNamed, KindLink, KindIgnored, KindTools}

func validKind(k Kind) bool { return slices.Contains(allKinds, k) }

// Every entry of the guard's tables names a kind, so a new entry without one
// fails here instead of reaching the list as an unlabelled row (#405).
func TestHostRulesKindTable(t *testing.T) {
	t.Parallel()
	if len(allKinds) != 14 {
		t.Fatalf("%d kinds, want 14", len(allKinds))
	}
	for _, n := range MergeDenyNames {
		if k := mergeNameKinds[n]; !validKind(k) {
			t.Errorf("MergeDenyNames %q has kind %q", n, k)
		}
		if k, ok := mergeDeniedKind("sub/"+n, nil); !ok || !validKind(k) || k != mergeNameKinds[n] {
			t.Errorf("mergeDeniedKind(sub/%s) = %q, %v, want %q", n, k, ok, mergeNameKinds[n])
		}
	}
	for _, n := range box.InPlaceGuardFiles() {
		if !slices.Contains(MergeDenyNames, n) || !validKind(mergeNameKinds[n]) {
			t.Errorf("InPlaceGuardFiles %q has no kind", n)
		}
	}
	for _, p := range MergeDenyPatterns {
		if k := mergePatternKinds[p]; !validKind(k) {
			t.Errorf("MergeDenyPatterns %q has kind %q", p, k)
		}
	}
	for _, d := range MergeDenyDirs {
		if k := mergeDirKinds[d]; !validKind(k) {
			t.Errorf("MergeDenyDirs %q has kind %q", d, k)
		}
		if k, ok := mergeDeniedKind("sub/"+d+"/x", nil); !ok || k != mergeDirKinds[d] {
			t.Errorf("mergeDeniedKind(sub/%s/x) = %q, %v", d, k, ok)
		}
	}
	for _, d := range MergeDenyTop {
		if k := mergeTopKinds[d]; !validKind(k) {
			t.Errorf("MergeDenyTop %q has kind %q", d, k)
		}
		if k, ok := mergeDeniedKind(d+"/x", nil); !ok || !validKind(k) {
			t.Errorf("mergeDeniedKind(%s/x) = %q, %v", d, k, ok)
		}
	}
	for _, p := range MergeDenyTopPaths {
		if k := mergeTopPathKinds[p]; !validKind(k) {
			t.Errorf("MergeDenyTopPaths %q has kind %q", p, k)
		}
		if k, ok := mergeDeniedKind(p+"/x", nil); !ok || k != mergeTopPathKinds[p] {
			t.Errorf("mergeDeniedKind(%s/x) = %q, %v", p, k, ok)
		}
	}
	if k, ok := mergeDeniedKind("tools/hk/x", []string{"tools/hk"}); !ok || k != KindHooks {
		t.Errorf("a core.hooksPath dir is %q, %v, want hooks", k, ok)
	}
	if _, ok := mergeDeniedKind("src/main.go", nil); ok {
		t.Error("src/main.go is denied")
	}
	// No table entry may change what the guard denies: the tables and the
	// predicate stay in step with mergeDenied.
	for _, p := range []string{".Claude/x", "miſe.toml", ".github/prompts/a.md", "sub/.envrc.d", "docs/claude.md"} {
		_, ok := mergeDeniedKind(p, nil)
		if ok != mergeDenied(p, nil) {
			t.Errorf("mergeDeniedKind and mergeDenied disagree on %q", p)
		}
	}
}

// isolateSystemConfig states that the test reads no system git config: TestMain
// points it at a file that does not exist (see noSystemConfig).
func isolateSystemConfig(t *testing.T) {
	t.Helper()
	if mergeSystemGitConfig != isoSystemGitConfig {
		t.Fatalf("the system git config is %q, want TestMain's %q", mergeSystemGitConfig, isoSystemGitConfig)
	}
}

func hostExec(t *testing.T) ExecGit {
	t.Helper()
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	return g
}

func rowsMap(hf HostFiles) map[string]Kind {
	m := map[string]Kind{}
	for _, r := range hf.Rows {
		m[r.Path] = r.Kind
	}
	return m
}

// boxHostFiles is x.box with `add -f` for the paths in force and gitlinks at the
// paths in links, so a commit can carry an ignored path or a submodule.
func (x *mergeFx) boxHostFiles(name string, files map[string]string, force []string, links []string) string {
	x.t.Helper()
	fixtureGit(x.t, x.of, "checkout", "-q", "-b", "side")
	x.commit("box", files)
	for _, p := range force {
		x.write(p, "x")
		fixtureGit(x.t, x.of, "add", "-f", "--", p)
	}
	for _, l := range links {
		fixtureGit(x.t, x.of, "update-index", "--add", "--cacheinfo", "160000,"+x.out("rev-parse", "HEAD")+","+l)
	}
	fixtureGit(x.t, x.of, "commit", "-q", "--allow-empty", "-m", "box more")
	sha := x.out("rev-parse", "HEAD")
	fixtureGit(x.t, x.of, "update-ref", "refs/heads/box/"+name, sha)
	fixtureGit(x.t, x.of, "checkout", "-q", x.br)
	fixtureGit(x.t, x.of, "branch", "-q", "-D", "side")
	return sha
}

func TestListHostFilesKinds(t *testing.T) {
	t.Parallel()
	isolateSystemConfig(t)
	x := newMergeFx(t, "main")
	x.commit("host", map[string]string{
		"CLAUDE.md":             "@docs/style.md\n",
		".claude/settings.json": hookSettings("./scripts/hook.sh"),
		"scripts/hook.sh":       "#!/bin/sh\n",
		"docs/style.md":         "style\n",
	})
	x.boxHostFiles("main", map[string]string{
		"CLAUDE.md":             "changed\n",
		".claude/settings.json": "{}",
		".mcp.json":             "{}",
		".envrc":                "use flake",
		".husky/pre-commit":     "x",
		".vscode/tasks.json":    "{}",
		".gitmodules":           "x",
		".npmrc":                "x",
		".gitignore":            "x",
		".config/mise.toml":     "x",
		".cursor/rules/a.mdc":   "x",
		".github/prompts/a.md":  "x",
		".cargo/config.toml":    "x",
		"docs/style.md":         "changed\n",
		"scripts/hook.sh":       "#!/bin/sh\necho hi\n",
		"src/main.go":           "package main\n",
	}, []string{".venv/lib/x.pth"}, []string{"lib"})
	// The ignore rules are the user's own, in the host repo.
	if err := os.WriteFile(filepath.Join(x.of, ".git", "info", "exclude"), []byte(".venv/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g := hostExec(t)
	hf := ListHostFiles(context.Background(), g, x.of, "", "refs/heads/main", "refs/heads/box/main", HostFileLimits{})
	if hf.Error != "" {
		t.Fatalf("Error = %q", hf.Error)
	}
	want := map[string]Kind{
		"CLAUDE.md":             KindAgent,
		".claude/settings.json": KindAgent,
		".mcp.json":             KindMCP,
		".envrc":                KindEnv,
		".husky/pre-commit":     KindHooks,
		".vscode/tasks.json":    KindEditor,
		".gitmodules":           KindSubmodule,
		".npmrc":                KindPackage,
		".gitignore":            KindGit,
		".config/mise.toml":     KindMise,
		".cursor/rules/a.mdc":   KindAgent,
		".github/prompts/a.md":  KindAgent,
		".cargo/config.toml":    KindPackage,
		"docs/style.md":         KindImport,
		"scripts/hook.sh":       KindNamed,
		"lib":                   KindSubmodule,
		".venv/lib/x.pth":       KindIgnored,
	}
	got := rowsMap(hf)
	for p, k := range want {
		if got[p] != k {
			t.Errorf("%s: kind %q, want %q", p, got[p], k)
		}
	}
	if _, ok := got["src/main.go"]; ok {
		t.Error("src/main.go is listed")
	}
	if len(got) != len(want) {
		t.Errorf("rows = %v, want exactly %v", got, want)
	}
	if hf.More != 0 || hf.Base != "refs/heads/main" || hf.Branch != "refs/heads/box/main" {
		t.Errorf("More/Base/Branch = %d %q %q", hf.More, hf.Base, hf.Branch)
	}
	// Sorted by kind (the enum's order), then path.
	rank := func(k Kind) int { return slices.Index(allKinds, k) }
	if !slices.IsSortedFunc(hf.Rows, func(a, b HostFile) int {
		if c := rank(a.Kind) - rank(b.Kind); c != 0 {
			return c
		}
		return strings.Compare(a.Path, b.Path)
	}) {
		t.Errorf("rows are not sorted by kind then path: %v", hf.Rows)
	}
}

// A file a protected name links to, and a hooks folder named by the repo's own
// config, are listed with their kind.
func TestListHostFilesLinkAndHooksPath(t *testing.T) {
	t.Parallel()
	isolateSystemConfig(t)
	x := newMergeFx(t, "main")
	fixtureGit(t, x.of, "config", "core.hooksPath", "ci/hk")
	if err := os.MkdirAll(filepath.Join(x.of, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	x.write("real/rules.md", "r")
	fixtureGit(t, x.of, "add", "--", "real/rules.md")
	if err := os.Symlink("real/rules.md", filepath.Join(x.of, "CLAUDE.md")); err != nil {
		t.Skip("no symlinks")
	}
	fixtureGit(t, x.of, "add", "--", "CLAUDE.md")
	fixtureGit(t, x.of, "commit", "-q", "-m", "link")
	x.box("main", map[string]string{"real/rules.md": "changed", "ci/hk/pre-push": "x", "src/main.go": "x"})
	hf := ListHostFiles(context.Background(), hostExec(t), x.of, "", "refs/heads/main", "refs/heads/box/main", HostFileLimits{})
	if hf.Error != "" {
		t.Fatalf("Error = %q", hf.Error)
	}
	got := rowsMap(hf)
	if got["ci/hk/pre-push"] != KindHooks {
		t.Errorf("ci/hk/pre-push: %q, want hooks (rows %v)", got["ci/hk/pre-push"], got)
	}
	if got["real/rules.md"] != KindLink {
		t.Errorf("real/rules.md: %q, want link (rows %v)", got["real/rules.md"], got)
	}
	if _, ok := got["src/main.go"]; ok {
		t.Error("src/main.go is listed")
	}
}

func TestListHostFilesCapAndMore(t *testing.T) {
	t.Parallel()
	isolateSystemConfig(t)
	x := newMergeFx(t, "main")
	files := map[string]string{"src/main.go": "x"}
	for i := 0; i < 12; i++ {
		files[fmt.Sprintf(".vscode/f%02d.json", i)] = "{}"
	}
	files[".mcp.json"] = "{}"
	x.box("main", files)
	hf := ListHostFiles(context.Background(), hostExec(t), x.of, "", "refs/heads/main", "refs/heads/box/main", HostFileLimits{MaxRows: 5})
	if hf.Error != "" {
		t.Fatalf("Error = %q", hf.Error)
	}
	if len(hf.Rows) != 5 || hf.More != 8 {
		t.Fatalf("rows %d more %d, want 5 and 8", len(hf.Rows), hf.More)
	}
	if hf.Rows[0] != (HostFile{Path: ".mcp.json", Kind: KindMCP}) {
		t.Errorf("first row = %v, want the mcp one (kind order)", hf.Rows[0])
	}
}

func TestListHostFilesNoChanges(t *testing.T) {
	t.Parallel()
	isolateSystemConfig(t)
	x := newMergeFx(t, "main")
	x.box("main") // box/main at the base tip: no commits
	for _, ref := range []string{"refs/heads/box/main"} {
		hf := ListHostFiles(context.Background(), hostExec(t), x.of, "", "refs/heads/main", ref, HostFileLimits{})
		if hf.Error != "" || len(hf.Rows) != 0 || hf.More != 0 {
			t.Fatalf("no changes: %+v", hf)
		}
	}
	// A box branch behind the base has nothing to bring either.
	x.commit("host moves", map[string]string{".envrc": "x"})
	hf := ListHostFiles(context.Background(), hostExec(t), x.of, "", "refs/heads/main", "refs/heads/box/main", HostFileLimits{})
	if hf.Error != "" || len(hf.Rows) != 0 {
		t.Fatalf("behind the base: %+v", hf)
	}
}

// What the host changed after the box branched is not the box's change.
func TestListHostFilesDivergedBase(t *testing.T) {
	t.Parallel()
	isolateSystemConfig(t)
	x := newMergeFx(t, "main")
	x.box("main", map[string]string{"src/main.go": "x", ".mcp.json": "{}"})
	x.commit("host moves", map[string]string{".envrc": "x"})
	hf := ListHostFiles(context.Background(), hostExec(t), x.of, "", "refs/heads/main", "refs/heads/box/main", HostFileLimits{})
	if hf.Error != "" {
		t.Fatalf("Error = %q", hf.Error)
	}
	if got := rowsMap(hf); len(got) != 1 || got[".mcp.json"] != KindMCP {
		t.Fatalf("rows = %v, want only .mcp.json", got)
	}
}

// A host config the list cannot read is a sentence, never an empty list.
func TestListHostFilesErrorIsNotEmpty(t *testing.T) {
	isolateSystemConfig(t)
	t.Run("a scan past its cap", func(t *testing.T) {
		old := mergeImportFiles
		mergeImportFiles = 2
		t.Cleanup(func() { mergeImportFiles = old })
		x := newMergeFx(t, "main")
		x.commit("host", map[string]string{"CLAUDE.md": "@a.md @b.md @c.md @d.md\n"})
		x.box("main", map[string]string{"src/main.go": "x"})
		hf := ListHostFiles(context.Background(), hostExec(t), x.of, "", "refs/heads/main", "refs/heads/box/main", HostFileLimits{})
		if hf.Error == "" || len(hf.Rows) != 0 {
			t.Fatalf("got %+v, want an error and no rows", hf)
		}
		if want := "cannot list the files host tools run: " + errScanCap.Error(); hf.Error != want {
			t.Fatalf("Error = %q, want %q (one prefix, not two)", hf.Error, want)
		}
	})
	t.Run("a timeout", func(t *testing.T) {
		x := newMergeFx(t, "main")
		x.box("main", map[string]string{".envrc": "x"})
		hf := ListHostFiles(context.Background(), hostExec(t), x.of, "", "refs/heads/main", "refs/heads/box/main", HostFileLimits{Timeout: time.Nanosecond})
		if hf.Error == "" || len(hf.Rows) != 0 {
			t.Fatalf("got %+v, want an error and no rows", hf)
		}
		if !strings.Contains(hf.Error, "took longer than 1ns") || strings.Contains(hf.Error, "cancelled") {
			t.Fatalf("Error = %q, want the deadline wording", hf.Error)
		}
	})
	t.Run("a cancelled request", func(t *testing.T) {
		x := newMergeFx(t, "main")
		x.box("main", map[string]string{".envrc": "x"})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		hf := ListHostFiles(ctx, hostExec(t), x.of, "", "refs/heads/main", "refs/heads/box/main", HostFileLimits{})
		if hf.Error == "" || len(hf.Rows) != 0 {
			t.Fatalf("got %+v, want an error and no rows", hf)
		}
		if !strings.Contains(hf.Error, "request was cancelled") || strings.Contains(hf.Error, "took longer") {
			t.Fatalf("Error = %q, want the cancelled wording and no 'took longer'", hf.Error)
		}
	})
	t.Run("a missing branch", func(t *testing.T) {
		x := newMergeFx(t, "main")
		hf := ListHostFiles(context.Background(), hostExec(t), x.of, "", "refs/heads/main", "refs/heads/box/none", HostFileLimits{})
		if hf.Error == "" || len(hf.Rows) != 0 {
			t.Fatalf("got %+v, want an error", hf)
		}
	})
	t.Run("git failing", func(t *testing.T) {
		x := newMergeFx(t, "main")
		x.box("main", map[string]string{".envrc": "x"})
		hf := ListHostFiles(context.Background(), failingGit{hostExec(t)}, x.of, "", "refs/heads/main", "refs/heads/box/main", HostFileLimits{})
		if hf.Error == "" || len(hf.Rows) != 0 {
			t.Fatalf("got %+v, want an error", hf)
		}
	})
	t.Run("a ref that looks like an option", func(t *testing.T) {
		x := newMergeFx(t, "main")
		hf := ListHostFiles(context.Background(), hostExec(t), x.of, "", "refs/heads/main", "--output=/tmp/x", HostFileLimits{})
		if hf.Error == "" {
			t.Fatalf("got %+v, want an error", hf)
		}
	})
}

// failingGit fails every call that reads the git config.
type failingGit struct{ g ExecGit }

func (f failingGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	if slices.Contains(args, "config") {
		return nil, errors.New("boom")
	}
	return f.g.Run(ctx, dir, env, args...)
}

// Listing never writes to the repo and does not need a clean work tree.
func TestListHostFilesDirtyTreeAndReadOnly(t *testing.T) {
	t.Parallel()
	isolateSystemConfig(t)
	x := newMergeFx(t, "main")
	x.box("main", map[string]string{".envrc": "x"})
	x.write("a.txt", "dirty")
	before := x.out("status", "--porcelain") + x.out("for-each-ref") + x.out("rev-parse", "HEAD")
	hf := ListHostFiles(context.Background(), hostExec(t), x.of, "", "refs/heads/main", "refs/heads/box/main", HostFileLimits{})
	if hf.Error != "" || rowsMap(hf)[".envrc"] != KindEnv {
		t.Fatalf("got %+v", hf)
	}
	if after := x.out("status", "--porcelain") + x.out("for-each-ref") + x.out("rev-parse", "HEAD"); after != before {
		t.Fatalf("the repo changed:\n%s\n%s", before, after)
	}
}

// The spellings TestMergeHomeDenyVariants refuses all have a kind, case folded.
func TestHostRulesKindVariants(t *testing.T) {
	t.Parallel()
	for p, want := range map[string]Kind{
		".Claude/settings.json": KindAgent, "sub/.claude/x": KindAgent, "docs/claude.md": KindAgent,
		"AGENTS.md": KindAgent, ".mcp.json": KindMCP, ".envrc.d": KindEnv, "sub/.env.production": KindEnv,
		"flake.lock": KindEnv, ".gitattributes": KindGit, ".gitmodules": KindSubmodule,
		"miſe.toml": KindMise, "miſe.ci.toml": KindMise, "Mise/tasks/build": KindMise, ".Config/x": KindMise,
		".husky/pre-commit": KindHooks, "sub/.pre-commit-hooks.yaml": KindHooks, "lefthook-local.yml": KindHooks,
		".vscode/tasks.json": KindEditor, "sub/My.Code-Workspace": KindEditor, ".Idea/x": KindEditor,
		"PNPM-Workspace.YAML": KindPackage, "sub/.npmrc": KindPackage, ".cargo/config.toml": KindPackage,
		".aider.chat.history.md": KindAgent, ".cursor/mcp.json": KindAgent, ".GitHub/Prompts/a.md": KindAgent,
	} {
		if got, ok := mergeDeniedKind(p, nil); !ok || got != want {
			t.Errorf("%s: kind %q (%v), want %q", p, got, ok, want)
		}
	}
	for _, p := range []string{"docs/env.md", ".environment", "sub/mise.toml.md", "package.json"} {
		if k, ok := mergeDeniedKind(p, nil); ok {
			t.Errorf("%s is denied as %q", p, k)
		}
	}
}
