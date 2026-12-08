package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseBuild(t *testing.T) {
	oldChannel, oldVersion := channel, version
	t.Cleanup(func() { channel, version = oldChannel, oldVersion })
	cases := []struct {
		channel, version string
		want             bool
	}{
		{"release", "v0.61.0", true},
		{"", "v0.61.0", false},
		{"release", "v0.61.0-2-gabc", false},
		{"release", "", false},
	}
	for _, c := range cases {
		channel, version = c.channel, c.version
		if got := releaseBuild(); got != c.want {
			t.Errorf("channel=%q version=%q: releaseBuild() = %v, want %v", c.channel, c.version, got, c.want)
		}
	}
}

// Only the release build script stamps main.channel. deploy-prod.sh and
// setup.sh --from-source stamp a version too, so a version alone does not
// prove a release build; the channel marker must not leak into those paths.
// build_test.sh names the flag only to assert build.sh passes it.
func TestChannelOnlyInReleaseBuild(t *testing.T) {
	allowed := map[string]bool{
		filepath.Join("scripts", "release", "build.sh"):      true,
		filepath.Join("scripts", "release", "build_test.sh"): true,
	}
	root := filepath.Join("..", "..", "scripts")
	seen := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil // directories, and symlinks (one in scripts/ dangles in some checkouts)
		}
		rel, err := filepath.Rel(filepath.Join("..", ".."), path)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		seen++
		if strings.Contains(string(b), "main.channel") && !allowed[rel] {
			t.Errorf("%s names main.channel; only scripts/release/build.sh may stamp it", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("walked no files under scripts/")
	}
}
