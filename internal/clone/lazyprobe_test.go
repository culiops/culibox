package clone

import (
	"context"
	"os"
	"testing"
)

// The probe tells a git that ignores GIT_NO_LAZY_FETCH (oldGit, which sets it
// to 0 on every call) from this one, whose answer is measured independently on
// promisorFixture with the same environment.
func TestLazyFetchHonoured(t *testing.T) {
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

// A probe cut short says so; it never reports a git as safe.
func TestLazyFetchHonouredCancelled(t *testing.T) {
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
