package library

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// noAttributes fails when any file under dir is a .gitattributes (any case).
func noAttributes(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.EqualFold(d.Name(), ".gitattributes") {
			t.Errorf("%s was copied", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A .gitattributes is left out of a skill fetched from git, not refused
// (founder report 2026-12-17: obra/superpowers holds one at its top).
func TestFetchLeavesOutGitattributes(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
	fx.write("skills/a/.gitattributes", "*.md filter=lfs\n", 0o644)
	fx.write("skills/a/sub/.GitAttributes", "* text\n", 0o644)
	fx.write("skills/a/sub/notes.md", "n\n", 0o644)
	fx.commit("one")
	f := newFetcher(t, fx)
	found, err := f.Skills(context.Background(), plainAddr)
	if err != nil {
		t.Fatalf("Skills = %v", err)
	}
	noAttributes(t, found.Dir)
	for _, rel := range []string{"a/SKILL.md", "a/sub/notes.md"} {
		if _, err := os.Stat(filepath.Join(found.Dir, filepath.FromSlash(rel))); err != nil {
			t.Errorf("%s: %v", rel, err)
		}
	}
}

func TestFetchPluginLeavesOutGitattributes(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":"./plugins/x"}`), 0o644)
	fx.write("plugins/x/.claude-plugin/plugin.json", `{"name":"x"}`, 0o644)
	fx.write("plugins/x/.gitattributes", "* text eol=lf\n", 0o644)
	fx.write("plugins/x/sub/.GITATTRIBUTES", "* filter=x\n", 0o644)
	fx.write("plugins/x/skills/s/SKILL.md", skillMD("s", "x"), 0o644)
	fx.commit("one")
	f := newFetcher(t, fx)
	found, err := f.Plugin(context.Background(), plainAddr, "x")
	if err != nil {
		t.Fatalf("Plugin = %v", err)
	}
	noAttributes(t, found.Dir)
	if _, err := os.Stat(filepath.Join(found.Dir, "x", "skills", "s", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultPluginFilesIsTheInventoryCap(t *testing.T) {
	if got := DefaultLimits().PluginFiles; got != 4000 || inventoryMaxFiles != 4000 {
		t.Fatalf("PluginFiles = %d, want 4000 (inventoryMaxFiles %d)", got, inventoryMaxFiles)
	}
}

// An update (Version) takes a .gitattributes the same way an add does.
func TestVersionLeavesOutGitattributes(t *testing.T) {
	t.Run("skill", func(t *testing.T) {
		fx, _ := refsFixture(t, "main")
		fx.git("tag", "v1.0.0")
		fx.write("skills/a/.gitattributes", "*.md filter=lfs\n", 0o644)
		c := fx.commit("two")
		fx.git("tag", "v1.1.0")
		f := newFetcher(t, fx)
		w := FetchWant{Ref: "refs/tags/v1.1.0", Object: c, Commit: c, Tag: "v1.1.0", Offer: c}
		found, err := f.Version(context.Background(), plainAddr, w, wantA)
		if err != nil {
			t.Fatalf("Version = %v", err)
		}
		noAttributes(t, found.Dir)
	})
	t.Run("plugin", func(t *testing.T) {
		fx := pluginRepo(t)
		fx.git("tag", "v1.0.0")
		fx.write("plugins/x/.gitattributes", "*.md filter=lfs\n", 0o644)
		c := fx.commit("two")
		fx.git("tag", "v1.1.0")
		f := newFetcher(t, fx)
		w := FetchWant{Ref: "refs/tags/v1.1.0", Object: c, Commit: c, Tag: "v1.1.0", Offer: c}
		found, err := f.Version(context.Background(), plainAddr, w, wantX)
		if err != nil {
			t.Fatalf("Version = %v", err)
		}
		noAttributes(t, found.Dir)
	})
}

// Add from this machine leaves a .gitattributes out of a skill and a plugin.
func TestCopyHostLeavesOutGitattributes(t *testing.T) {
	e := newHostEnv(t)
	e.write(t, ".claude/skills/foo/SKILL.md", hostSkillMD)
	e.write(t, ".claude/skills/foo/.gitattributes", "* text\n")
	dst := stageFor(t)
	if _, err := CopyFromHost(e.skillItem("foo"), dst, DefaultLimits()); err != nil {
		t.Fatalf("skill: %v", err)
	}
	if got := fmt.Sprint(stagedFiles(t, dst)); got != "map[SKILL.md:f]" {
		t.Fatalf("skill staged = %s", got)
	}

	e.plugins(t, installed(map[string]string{
		"plug@mk": filepath.Join(e.source, "plugins", "cache", "mk", "plug", "1.0"),
	}), knownClean)
	pd := ".claude/plugins/cache/mk/plug/1.0/"
	e.write(t, pd+".claude-plugin/plugin.json", `{"name":"plug"}`)
	e.write(t, pd+".gitattributes", "* text eol=lf\n")
	e.write(t, pd+"skills/s/SKILL.md", "---\nname: s\ndescription: d\n---\n")
	e.write(t, pd+"skills/s/.GitAttributes", "* filter=x\n")
	dst = stageFor(t)
	if _, err := CopyFromHost(e.pluginItem(t, "plug"), dst, DefaultLimits()); err != nil {
		t.Fatalf("plugin: %v", err)
	}
	want := map[string]string{".claude-plugin/plugin.json": "f", "skills/s/SKILL.md": "f"}
	if got := stagedFiles(t, dst); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("plugin staged = %v, want %v", got, want)
	}
}

// Add from this machine takes a plugin of culiops-skills' size.
func TestCopyHostPluginTakesARealSizedRepo(t *testing.T) {
	e := newHostEnv(t)
	e.plugins(t, installed(map[string]string{
		"plug@mk": filepath.Join(e.source, "plugins", "cache", "mk", "plug", "1.0"),
	}), knownClean)
	pd := ".claude/plugins/cache/mk/plug/1.0/"
	e.write(t, pd+".claude-plugin/plugin.json", `{"name":"plug"}`)
	for i := range 2900 {
		e.write(t, fmt.Sprintf("%stests/fixtures/%02d/%04d.txt", pd, i%40, i), "x")
	}
	dst := stageFor(t)
	if _, err := CopyFromHost(e.pluginItem(t, "plug"), dst, DefaultLimits()); err != nil {
		t.Fatalf("plugin: %v", err)
	}
}
