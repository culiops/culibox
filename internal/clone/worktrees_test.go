package clone

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

// stubOut answers every host git call with fixed output.
type stubOut struct {
	out []byte
	err error
}

func (s stubOut) Run(context.Context, string, []string, ...string) ([]byte, error) {
	return s.out, s.err
}

func TestCheckedOutRefsPorcelainShapes(t *testing.T) {
	t.Parallel()
	out := "worktree /r\nHEAD aaaa\nbranch refs/heads/main\n\n" +
		"worktree /d\nHEAD bbbb\ndetached\n\n" +
		"worktree /b\nbare\n\n" +
		"worktree /l\nHEAD cccc\nbranch refs/heads/box/a\nlocked reason here\n\n" +
		"worktree /gone\nHEAD dddd\ndetached\nprunable gitdir file points to non-existent location\n\n" +
		"worktree /tmp/branch refs/heads/box/z\nHEAD eeee\ndetached\n\n"
	got, err := CheckedOutRefs(context.Background(), stubOut{out: []byte(out)}, "/r")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"refs/heads/main": true, "refs/heads/box/a": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestCheckedOutRefsGitFailureIsAnError(t *testing.T) {
	t.Parallel()
	if _, err := CheckedOutRefs(context.Background(), stubOut{err: errors.New("boom")}, "/r"); err == nil {
		t.Fatal("want an error")
	}
}

func TestCheckedOutRefsRealLinkedWorktree(t *testing.T) {
	t.Parallel()
	of := makeOf(t, true)
	fixtureGit(t, of, "branch", "-M", "main")
	fixtureGit(t, of, "branch", "box/x")
	wt := filepath.Join(t.TempDir(), "wt")
	fixtureGit(t, of, "worktree", "add", "-q", wt, "box/x")
	g := newRec(t)
	got, err := CheckedOutRefs(context.Background(), g, of)
	if err != nil {
		t.Fatal(err)
	}
	if !got["refs/heads/box/x"] || !got["refs/heads/main"] || len(got) != 2 {
		t.Fatalf("got %v", got)
	}
}
