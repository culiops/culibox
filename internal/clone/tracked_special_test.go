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
	g := newRec(t)
	of := submoduleRepo(t)
	got, err := TrackedShares(context.Background(), g, of, []string{"vendor/lib", "vendor", "vendor/README", "CLAUDE.md", "docs"}, false)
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
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	of := lfsRepo(t)
	got, err := TrackedShares(context.Background(), g, of, []string{"assets", "assets/img", "assets/logo.png", "CLAUDE.md", "docs"}, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []TrackedShare{{"CLAUDE.md", 1}, {"docs", 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestTrackedSharesLFSNeedsStdinGit(t *testing.T) {
	// A runner that cannot feed stdin cannot check attributes: no share is
	// named in an LFS repo rather than a possibly false one.
	g := newRec(t)
	of := lfsRepo(t)
	got, err := TrackedShares(context.Background(), runOnlyGit{g}, of, []string{"CLAUDE.md", "assets"}, false)
	if err != nil || got != nil {
		t.Errorf("got %v, %v; want nil, nil", got, err)
	}
}

func TestTrackedSharesNoLFSRunsNoAttrCheck(t *testing.T) {
	g := newRec(t)
	of := trackedRepo(t, map[string]string{"CLAUDE.md": "c", ".gitattributes": "*.sh text eol=lf\n"})
	if _, err := TrackedShares(context.Background(), g, of, []string{"CLAUDE.md"}, false); err != nil {
		t.Fatal(err)
	}
	for _, c := range g.calls {
		for _, a := range c.args {
			if a == "check-attr" {
				t.Errorf("check-attr ran in a repo without LFS: %v", c.args)
			}
		}
	}
}
