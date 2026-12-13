package clone

import (
	"context"
	"reflect"
	"testing"
)

// submoduleRepo makes a repo whose HEAD holds a real submodule at vendor/lib
// (added from a local repo), a tracked vendor/README and CLAUDE.md.
func submoduleRepo(t *testing.T) string {
	t.Helper()
	lib := trackedRepo(t, map[string]string{"lib.go": "package lib"})
	of := trackedRepo(t, map[string]string{"CLAUDE.md": "c", "vendor/README": "r", "docs/a.md": "a"})
	fixtureGit(t, of, "-c", "protocol.file.allow=always", "submodule", "add", "-q", lib, "vendor/lib")
	fixtureGit(t, of, "commit", "-q", "-m", "sub")
	return of
}

func TestTrackedSharesSubmoduleIsNotNamed(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := submoduleRepo(t)
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"vendor/lib", "vendor", "vendor/README", "CLAUDE.md", "docs"}, false)
	if err != nil {
		t.Fatal(err)
	}
	// vendor/lib is a gitlink; vendor holds one: the copy lacks both. A plain
	// file beside the submodule is still tracked.
	want := []TrackedShare{{"vendor/README", 1}, {"CLAUDE.md", 1}, {"docs", 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func writeAttrs(t *testing.T, of string) {
	t.Helper()
	writeTracked(t, of, ".gitattributes", "assets/** filter=lfs diff=lfs merge=lfs -text\n")
}

func lfsRepo(t *testing.T) string {
	t.Helper()
	of := trackedRepo(t, nil)
	writeAttrs(t, of)
	writeTracked(t, of, "assets/logo.png", "version https://git-lfs.github.com/spec/v1\n")
	writeTracked(t, of, "assets/img/b.png", "pointer")
	writeTracked(t, of, "CLAUDE.md", "c")
	writeTracked(t, of, "docs/a.md", "a")
	fixtureGit(t, of, "add", "-A")
	fixtureGit(t, of, "commit", "-q", "-m", "c")
	return of
}

func TestTrackedSharesLFSIsNotNamed(t *testing.T) {
	t.Parallel()
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	of := lfsRepo(t)
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"assets", "assets/img", "assets/logo.png", "CLAUDE.md", "docs"}, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []TrackedShare{{"CLAUDE.md", 1}, {"docs", 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// noStdinGit is a Git that cannot feed stdin.
type noStdinGit struct{ g Git }

func (r noStdinGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	return r.g.Run(ctx, dir, env, args...)
}

func TestTrackedSharesFilterCheckNeedsStdinGit(t *testing.T) {
	t.Parallel()
	// A runner that cannot feed stdin cannot check attributes: no share is
	// named rather than a possibly false one.
	g := newRec(t)
	of := lfsRepo(t)
	got, err := TrackedShares(context.Background(), noStdinGit{g}, of, testNoCopy, []string{"CLAUDE.md", "assets"}, false)
	if err != nil || got != nil {
		t.Errorf("got %v, %v; want nil, nil", got, err)
	}
}

func TestTrackedSharesNestedAttributesAndAnyFilter(t *testing.T) {
	t.Parallel()
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	of := trackedRepo(t, nil)
	writeTracked(t, of, ".gitattributes", "secret/** filter=git-crypt diff=git-crypt\n")
	writeTracked(t, of, "sub/.gitattributes", "*.bin filter=lfs diff=lfs merge=lfs -text\n")
	writeTracked(t, of, "sub/a.bin", "pointer")
	writeTracked(t, of, "sub/b.txt", "b")
	writeTracked(t, of, "secret/k", "enc")
	writeTracked(t, of, "plain/p", "p")
	writeTracked(t, of, "CLAUDE.md", "c")
	fixtureGit(t, of, "add", "-A")
	fixtureGit(t, of, "commit", "-q", "-m", "c")
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"sub", "sub/b.txt", "secret", "plain", "CLAUDE.md"}, false)
	if err != nil {
		t.Fatal(err)
	}
	// sub holds a nested-rule LFS file and secret a git-crypt one: neither is
	// named; sub/b.txt, beside the LFS file, has no filter.
	want := []TrackedShare{{"sub/b.txt", 1}, {"plain", 1}, {"CLAUDE.md", 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestTrackedSharesInfoAttributes(t *testing.T) {
	t.Parallel()
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	of := trackedRepo(t, map[string]string{"x/a": "a", "CLAUDE.md": "c"})
	writeTracked(t, of, ".git/info/attributes", "x/** filter=git-crypt\n")
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"x", "CLAUDE.md"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []TrackedShare{{"CLAUDE.md", 1}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestTrackedSharesNoAttributesNamesThem(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"CLAUDE.md": "c"})
	got, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"CLAUDE.md"}, false)
	if err != nil || !reflect.DeepEqual(got, []TrackedShare{{"CLAUDE.md", 1}}) {
		t.Errorf("got %v, %v", got, err)
	}
}

func TestTrackedSharesNoMatchRunsNoAttrCheck(t *testing.T) {
	t.Parallel()
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"CLAUDE.md": "c"})
	if _, err := TrackedShares(context.Background(), g, of, testNoCopy, []string{"missing"}, false); err != nil {
		t.Fatal(err)
	}
	for _, c := range g.calls {
		for _, a := range c.args {
			if a == "check-attr" {
				t.Errorf("check-attr ran with no matched path: %v", c.args)
			}
		}
	}
}
