package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The import deny list covers the same directories protectedDirs does, so a
// CLAUDE.md cannot import agent-box's own config or profiles through a link.
func TestImportDenyDirsMirrorsProtectedDirs(t *testing.T) {
	tmp := t.TempDir()
	real := filepath.Join(tmp, "real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(tmp, "cfg", "config.json")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(real, "config.json"), cfg); err != nil {
		t.Fatal(err)
	}
	profiles := filepath.Join(tmp, "prof", "profiles.json")
	got := importDenyDirs(filepath.Join(tmp, "data"), filepath.Join(tmp, "state"), []string{cfg}, profiles)
	for _, want := range []string{filepath.Join(tmp, "data"), filepath.Join(tmp, "state"), filepath.Dir(cfg), real, filepath.Dir(profiles)} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %s in %v", want, got)
		}
	}
}

// For the copy of CLAUDE.md, agents and commands, a config or profiles file kept
// in a folder that is not CuliBox's own (a dotfiles repo) is denied by itself:
// the folder is right for a mount, but here it would take the repo's agents too.
func TestBundleDenyPathsNameALinkedFileNotItsFolder(t *testing.T) {
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "dotfiles")
	own := filepath.Join(tmp, ".config", "culibox")
	data, state, root := filepath.Join(tmp, "data"), filepath.Join(tmp, "state"), filepath.Join(tmp, "relocated")
	for _, d := range []string{repo, own} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"culibox.json", "profiles.json"} {
		if err := os.WriteFile(filepath.Join(repo, f), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	linked, rootCfg := filepath.Join(own, "config.json"), filepath.Join(root, "config.json")
	if err := os.Symlink(filepath.Join(repo, "culibox.json"), linked); err != nil {
		t.Fatal(err)
	}
	profiles := filepath.Join(repo, "profiles.json")
	direct := filepath.Join(repo, "culibox.json")
	for _, c := range []struct {
		name     string
		files    []string
		explicit bool
		want     []string
	}{
		{"default files", []string{rootCfg, linked}, false, []string{data, state, root, own, rootCfg, linked, profiles}},
		{"-config in the repo", []string{direct}, true, []string{data, state, direct, profiles}},
		{"-config in CuliBox's own folder", []string{linked}, true, []string{data, state, own, linked, profiles}},
	} {
		got := bundleDenyPaths(data, state, c.files, c.explicit, profiles)
		for _, w := range c.want {
			if !slices.Contains(got, w) {
				t.Errorf("%s: missing %s in %v", c.name, w, got)
			}
		}
		if slices.Contains(got, repo) {
			t.Errorf("%s: the whole repo is denied: %v", c.name, got)
		}
	}
}
