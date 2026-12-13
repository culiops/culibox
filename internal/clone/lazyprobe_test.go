package clone

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
)

// The probe tells a git that ignores GIT_NO_LAZY_FETCH (oldGit, which sets it
// to 0 on every call) from this one, whose answer is measured independently on
// promisorFixture with the same environment.
func TestLazyFetchHonoured(t *testing.T) {
	t.Parallel()
	of, marker, missing := promisorFixture(t, false)
	g, _ := NewExecGit()
	ctx := context.Background()
	_, _ = g.Run(ctx, of, fileOnlyEnv(), "cat-file", "-e", missing)
	_, err := os.Stat(marker)
	want := err != nil
	os.Remove(marker)

	got, err := LazyFetchHonoured(ctx, g)
	if err != nil || got != want {
		t.Errorf("LazyFetchHonoured(this git) = %v, %v; want %v (measured on the fixture)", got, err, want)
	}
	got, err = LazyFetchHonoured(ctx, oldGit{g})
	if err != nil || got {
		t.Errorf("LazyFetchHonoured(a git that ignores the variable) = %v, %v; want false", got, err)
	}
}

// noFetchGit is a git whose lazy fetch never reaches the promisor's command,
// with the variable on or off: every transport is refused. It stands for any
// environment where the probe's marker cannot appear (a build that skips the
// fetch, a marker that cannot be written).
type noFetchGit struct{ g Git }

func (n noFetchGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	out := slices.Clone(env)
	for i, kv := range out {
		if strings.HasPrefix(kv, "GIT_ALLOW_PROTOCOL=") {
			out[i] = "GIT_ALLOW_PROTOCOL="
		}
	}
	return n.g.Run(ctx, dir, out, args...)
}

// A missing marker alone is not "honoured": the probe's control run, with lazy
// fetching on, must run the command, or the probe cannot tell and says so. A
// false "honoured" would be cached for a day and lift the old-git refusal.
func TestLazyFetchHonouredNeedsItsControl(t *testing.T) {
	t.Parallel()
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	got, err := LazyFetchHonoured(context.Background(), noFetchGit{g})
	if err == nil || got {
		t.Fatalf("LazyFetchHonoured where no fetch can run = %v, %v; want false and an error", got, err)
	}
	if !strings.Contains(err.Error(), "control") {
		t.Errorf("err = %v, want it to say the control run fetched nothing", err)
	}
}

// A probe cut short says so; it never reports a git as safe.
func TestLazyFetchHonouredCancelled(t *testing.T) {
	t.Parallel()
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := LazyFetchHonoured(ctx, g); err == nil || got {
		t.Errorf("LazyFetchHonoured with a cancelled context = %v, %v; want false and an error", got, err)
	}
}
