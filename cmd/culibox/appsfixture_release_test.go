//go:build !appsfixture

package main

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Task F7: the apps visual-check fixture is for UI checks only. No normal
// build carries it: the hook is nil, nothing outside the appsfixture-tagged
// files names the variable or the fixture catalog, and the release check
// (scripts/release/assert-no-uidemo.sh, run by build.sh on every release
// binary) fails on a binary built with the tag.
func TestNormalBuildHasNoAppsFixture(t *testing.T) {
	if appsFixture != nil {
		t.Fatal("appsFixture is set in a build without the appsfixture tag")
	}
}

func TestOnlyTaggedFilesNameTheAppsFixture(t *testing.T) {
	// Every Go file under cmd and internal, at any depth (a glob stopped at three levels).
	var files []string
	for _, root := range []string{"../../cmd", "../../internal"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && strings.HasSuffix(p, ".go") {
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(files) < 100 {
		t.Fatalf("only %d source files found: the glob is wrong", len(files))
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		tagged := strings.HasPrefix(src, "//go:build appsfixture")
		for _, name := range []string{"CULIBOX_APPS_FIXTURE", "FixtureCatalog"} {
			if strings.Contains(src, name) && !tagged {
				t.Errorf("%s names %s but has no appsfixture build tag", f, name)
			}
		}
	}
}

func TestReleaseAssertRejectsAnAppsFixtureBuild(t *testing.T) {
	if testing.Short() {
		t.Skip("builds two small programs")
	}
	gobin := filepath.Join(runtime.GOROOT(), "bin", "go")
	if _, err := os.Stat(gobin); err != nil {
		t.Skip("no go tool next to the test")
	}
	dir := t.TempDir()
	build := func(name string, tags ...string) string {
		out := filepath.Join(dir, name)
		args := []string{"build", "-o", out}
		if len(tags) > 0 {
			args = append(args, "-tags", strings.Join(tags, ","))
		}
		args = append(args, "../../tools/release-status")
		cmd := exec.Command(gobin, args...)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build %s: %v\n%s", name, err, b)
		}
		return out
	}
	plain, fixture := build("plain"), build("fixture", "appsfixture")
	both := build("both", "uidemo,appsfixture")
	script, err := filepath.Abs("../../scripts/release/assert-no-uidemo.sh")
	if err != nil {
		t.Fatal(err)
	}
	run := func(bins ...string) error {
		cmd := exec.Command("sh", append([]string{script}, bins...)...)
		cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(gobin)+string(os.PathListSeparator)+os.Getenv("PATH"))
		b, err := cmd.CombinedOutput()
		t.Logf("%v: %s", filepath.Base(bins[0]), b)
		return err
	}
	if err := run(plain); err != nil {
		t.Errorf("a normal build was refused: %v", err)
	}
	if err := run(fixture); err == nil {
		t.Error("an appsfixture build was accepted")
	}
	if err := run(plain, fixture); err == nil {
		t.Error("an appsfixture build among normal ones was accepted")
	}
	if err := run(both); err == nil {
		t.Error("a build with both tags was accepted")
	}
}
