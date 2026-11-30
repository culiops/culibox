package clone

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// plantedBundle makes a bundle of an unrelated repo and returns its path and
// the commit it carries: what a box-written fetch.bundleURI would point at.
func plantedBundle(t *testing.T) (path, sha string) {
	t.Helper()
	other := makeOf(t, true)
	path = filepath.Join(t.TempDir(), "planted.bundle")
	fixtureGit(t, other, "bundle", "create", path, "HEAD", "--all")
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	out, err := g.Run(context.Background(), other, CleanEnv(), "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return path, strings.TrimSpace(string(out))
}

func hasBundleRefs(t *testing.T, g Git, repo string) bool {
	t.Helper()
	out, _ := g.Run(context.Background(), repo, CleanEnv(), "for-each-ref", "--format=%(refname)", "refs/bundles/")
	return strings.TrimSpace(string(out)) != ""
}

func hasObject(g Git, repo, sha string) bool {
	_, err := g.Run(context.Background(), repo, CleanEnv(), "cat-file", "-e", sha+"^{commit}")
	return err == nil
}

// bundleURIHonoured is the control: does this git fetch a planted
// fetch.bundleURI at all (git 2.42+)? On an older git the planted key does
// nothing either way, so the test below proves nothing there.
func bundleURIHonoured(t *testing.T, bundle string) bool {
	t.Helper()
	g, err := NewExecGit()
	if err != nil {
		t.Skip("no git on PATH")
	}
	src := makeOf(t, true)
	dst := makeOf(t, true)
	fixtureGit(t, dst, "config", "fetch.bundleURI", bundle)
	_, _ = g.Run(context.Background(), dst, fileOnlyEnv(), "fetch", "--no-tags", src, "+HEAD:refs/heads/x")
	return hasBundleRefs(t, g, dst)
}

// A fetch-time bundle list configured in clone_of's own config is not a
// transport, so GIT_ALLOW_PROTOCOL does not cover it: the import must ignore
// it, or objects and refs/bundles/* arrive outside the quarantine ref and its
// checks (#372 host review, measured on git 2.43).
func TestFetchIgnoresAPlantedBundleURI(t *testing.T) {
	bundle, planted := plantedBundle(t)
	if !bundleURIHonoured(t, bundle) {
		t.Skip("this git ignores fetch.bundleURI (before 2.42); the host's git 2.43 runs this test")
	}
	x := newFetchFx(t)
	fixtureGit(t, x.of, "config", "fetch.bundleURI", bundle)
	if _, err := x.fetch(); err != nil {
		t.Fatal(err)
	}
	if hasBundleRefs(t, x.rec.g, x.of) {
		t.Error("the import wrote refs/bundles/* into clone_of from a planted fetch.bundleURI")
	}
	if hasObject(x.rec.g, x.of, planted) {
		t.Error("the import brought in the planted bundle's commit")
	}
}

// Every hardened host call carries the overrides, so no other call reads a
// planted bundle list either, whatever the git version.
func TestHardenFlagsNeutraliseBundleURIs(t *testing.T) {
	joined := strings.Join(hardenFlags, " ")
	for _, want := range []string{"-c fetch.bundleURI=", "-c transfer.bundleURI=false"} {
		if !strings.Contains(joined+" ", want+" ") {
			t.Errorf("hardenFlags lack %q: %v", want, hardenFlags)
		}
	}
}
