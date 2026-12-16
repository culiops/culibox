package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// wantX is the plugin x of pluginRepo, as an entry wants it fetched again.
var wantX = []FoundSkill{{Name: "x", Path: "plugins/x", Plugin: true}}

// pluginVersionFixture is pluginRepo after change, committed and tagged
// v1.1.0, with the fetch wanting that tag.
func pluginVersionFixture(t *testing.T, change func(fx *fixture)) (Fetcher, FetchWant) {
	t.Helper()
	fx := pluginRepo(t)
	fx.git("tag", "v1.0.0")
	if change != nil {
		change(fx)
	}
	c := fx.commit("two")
	fx.git("tag", "v1.1.0")
	return newFetcher(t, fx), FetchWant{Ref: "refs/tags/v1.1.0", Object: c, Commit: c, Tag: "v1.1.0", Offer: c}
}

func TestVersionPluginStagesTheFolder(t *testing.T) {
	f, w := pluginVersionFixture(t, func(fx *fixture) {
		fx.write("plugins/x/NOTES.md", "new notes\n", 0o644)
		fx.write("plugins/y/NOTES.md", "another plugin\n", 0o644)
	})
	found, err := f.Version(context.Background(), plainAddr, w, wantX)
	if err != nil {
		t.Fatal(err)
	}
	defer f.dropFound(found.Dir)
	if found.Commit != w.Offer || found.Tag != "v1.1.0" || !oneSkill(found, "x", "plugins/x") {
		t.Fatalf("found = %+v", found)
	}
	if got := readFound(t, found, "x/NOTES.md"); got != "new notes\n" {
		t.Fatalf("NOTES.md = %q", got)
	}
	readFound(t, found, "x/.claude-plugin/plugin.json")
	if _, err := os.Stat(filepath.Join(found.Dir, "y")); !os.IsNotExist(err) {
		t.Fatalf("another plugin was staged: %v", err)
	}
	if _, err := os.Stat(filepath.Join(found.Dir, "x", "NOTES.md")); err != nil {
		t.Fatal(err)
	}
	// The staged folder is a plugin: its inventory reads.
	if _, err := BuildPluginInventory(filepath.Join(found.Dir, "x")); err != nil {
		t.Fatal(err)
	}
}

func TestVersionPluginMovedFolderBlocked(t *testing.T) {
	for name, change := range map[string]func(fx *fixture){
		"the folder is gone": func(fx *fixture) {
			fx.git("rm", "-q", "-r", "plugins/x")
			fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"y","source":"./plugins/y"}`), 0o644)
		},
		"the marketplace points at another folder": func(fx *fixture) {
			fx.git("mv", "plugins/x", "plugins/x2")
			fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":"./plugins/x2"}`), 0o644)
		},
		"the folder stays but the marketplace names another": func(fx *fixture) {
			fx.write("plugins/x2/.claude-plugin/plugin.json", `{"name":"x"}`, 0o644)
			fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":"./plugins/x2"}`), 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, w := pluginVersionFixture(t, change)
			_, err := f.Version(context.Background(), plainAddr, w, wantX)
			wantVersionRefusal(t, f, err, RefusalPluginMoved)
		})
	}
	t.Run("no marketplace and no manifest any more", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.write("p/.claude-plugin/plugin.json", `{"name":"x"}`, 0o644)
		fx.write("p/README.md", "a\n", 0o644)
		fx.commit("one")
		fx.git("tag", "v1.0.0")
		fx.git("rm", "-q", "p/.claude-plugin/plugin.json")
		c := fx.commit("two")
		fx.git("tag", "v1.1.0")
		f := newFetcher(t, fx)
		w := FetchWant{Ref: "refs/tags/v1.1.0", Object: c, Commit: c, Tag: "v1.1.0", Offer: c}
		_, err := f.Version(context.Background(), plainAddr, w, []FoundSkill{{Name: "x", Path: "p", Plugin: true}})
		wantVersionRefusal(t, f, err, RefusalPluginMoved)
	})
}

func TestVersionPluginRenamedBlocked(t *testing.T) {
	for name, change := range map[string]func(fx *fixture){
		"plugin.json names another plugin": func(fx *fixture) {
			fx.write("plugins/x/.claude-plugin/plugin.json", `{"name":"x2","version":"2"}`, 0o644)
		},
		"the marketplace lists the folder under another name": func(fx *fixture) {
			fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"renamed","source":"./plugins/x"}`), 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, w := pluginVersionFixture(t, change)
			_, err := f.Version(context.Background(), plainAddr, w, wantX)
			wantVersionRefusal(t, f, err, RefusalPluginRenamed)
		})
	}
}

// A marketplace that now lists the plugin with a reason (another repository,
// parts it adds, a source CuliBox cannot read) blocks the update with that
// reason, as the add would refuse it.
func TestVersionPluginMarketplaceNowRefuses(t *testing.T) {
	cases := map[string]struct {
		entry  string
		code   string
		reason string
	}{
		"another repository":      {`{"name":"x","source":{"source":"github","repo":"o/far"}}`, RefusalPluginElsewhere, ""},
		"parts":                   {`{"name":"x","source":"./plugins/x","strict":false}`, "unsafe_content", reasonMarketParts},
		"a source it cannot read": {`{"name":"x","source":"plugins/x"}`, "unsafe_content", reasonPluginSource},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f, w := pluginVersionFixture(t, func(fx *fixture) {
				fx.write(".claude-plugin/marketplace.json", marketOf(c.entry), 0o644)
			})
			_, err := f.Version(context.Background(), plainAddr, w, wantX)
			wantVersionRefusal(t, f, err, c.code)
			var r *Refusal
			errors.As(err, &r)
			if r.reason != c.reason {
				t.Fatalf("reason = %q, want %q", r.reason, c.reason)
			}
			if got := BlockedWords(blockedKeyOf(r)); got == RefusedWords || got == "" {
				t.Fatalf("blocked words = %q: the reason has no key of its own", got)
			}
		})
	}
}

// A marketplace that is gone, or that does not list the plugin at all, does not
// stop an update: the plugin's own folder is checked.
func TestVersionPluginMarketplaceGoneIsFine(t *testing.T) {
	for name, change := range map[string]func(fx *fixture){
		"no marketplace any more": func(fx *fixture) { fx.git("rm", "-q", ".claude-plugin/marketplace.json") },
		"the marketplace lists others only": func(fx *fixture) {
			fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"y","source":"./plugins/y"}`), 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, w := pluginVersionFixture(t, change)
			found, err := f.Version(context.Background(), plainAddr, w, wantX)
			if err != nil {
				t.Fatal(err)
			}
			f.dropFound(found.Dir)
		})
	}
}

// A version of a listed plugin whose own plugin.json is missing is refused
// (#453 review M3): the agent loads a plugin from --plugin-dir only by the name
// in it (measured on claude 2.1.325), so the update would never load.
func TestVersionPluginListedWithoutManifest(t *testing.T) {
	f, w := pluginVersionFixture(t, func(fx *fixture) {
		fx.write("plugins/y/NOTES.md", "n\n", 0o644)
	})
	_, err := f.Version(context.Background(), plainAddr, w, []FoundSkill{{Name: "y", Path: "plugins/y", Plugin: true}})
	wantVersionRefusal(t, f, err, "unsafe_content")
	var r *Refusal
	if errors.As(err, &r); r.reason != reasonPluginNoName {
		t.Fatalf("reason = %q", r.reason)
	}
}

func TestVersionPluginRefusesWhatAddRefuses(t *testing.T) {
	t.Run("a symlink", func(t *testing.T) {
		f, w := pluginVersionFixture(t, func(fx *fixture) { fx.symlink("plugins/x/link", "/etc/passwd") })
		_, err := f.Version(context.Background(), plainAddr, w, wantX)
		wantVersionRefusal(t, f, err, "unsafe_content")
		var r *Refusal
		errors.As(err, &r)
		if r.reason != reasonSymlink {
			t.Fatalf("reason = %q", r.reason)
		}
	})
	t.Run("a file over the limit", func(t *testing.T) {
		f, w := pluginVersionFixture(t, func(fx *fixture) {
			fx.write("plugins/x/big.bin", strings.Repeat("a", 1<<20+1), 0o644)
		})
		_, err := f.Version(context.Background(), plainAddr, w, wantX)
		wantVersionRefusal(t, f, err, "too_large")
	})
	t.Run("more files than a plugin may hold", func(t *testing.T) {
		f, w := pluginVersionFixture(t, func(fx *fixture) {
			for i := range 12 {
				fx.write("plugins/x/many/f"+string(rune('a'+i))+".md", "x\n", 0o644)
			}
		})
		f.Limits.PluginFiles = 10
		_, err := f.Version(context.Background(), plainAddr, w, wantX)
		wantVersionRefusal(t, f, err, "too_large")
	})
}

// The plugin check's own limits apply, not the skill's: a plugin of 300 files
// is under the plugin limit and over a skill's.
func TestVersionPluginUsesThePluginLimits(t *testing.T) {
	f, w := pluginVersionFixture(t, func(fx *fixture) {
		for i := range 300 {
			fx.write("plugins/x/many/"+strings.Repeat("d", 1)+string(rune('a'+i%26))+"/"+string(rune('a'+i/26))+".md", "x\n", 0o644)
		}
	})
	found, err := f.Version(context.Background(), plainAddr, w, wantX)
	if err != nil {
		t.Fatal(err)
	}
	f.dropFound(found.Dir)
}

func TestVersionRefusesAMixedWant(t *testing.T) {
	f, w := pluginVersionFixture(t, nil)
	_, err := f.Version(context.Background(), plainAddr, w, []FoundSkill{wantX[0], {Name: "a", Path: "elsewhere/s1"}})
	if err == nil {
		t.Fatal("a want of a plugin and a skill was fetched")
	}
	if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
}

// The shapes an add refuses are refused in the plugin branch too: a gitlink, a
// .gitattributes, a case clash and a path that is not ASCII, each with the
// reason the add gives.
func TestVersionPluginRefusesEachShapeAnAddRefuses(t *testing.T) {
	cases := []struct {
		name   string
		build  func(fx *fixture)
		reason string
		index  bool // the case adds to the index only: commit it as it is
	}{
		{"gitlink", func(fx *fixture) { fx.index("160000", fx.git("rev-parse", "HEAD"), "plugins/x/vendor") }, reasonGitlink, true},
		{"case clash", func(fx *fixture) {
			fx.indexFile("plugins/x/Read.md", "x")
			fx.indexFile("plugins/x/read.md", "y")
		}, reasonCaseClash, true},
		{".gitattributes", func(fx *fixture) { fx.write("plugins/x/.gitattributes", "*.md filter=lfs\n", 0o644) }, reasonAttributes, false},
		{"non-ASCII path", func(fx *fixture) { fx.write("plugins/x/café.md", "x", 0o644) }, reasonCharacters, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := pluginRepo(t)
			fx.git("tag", "v1.0.0")
			tc.build(fx)
			commit := fx.commit
			if tc.index {
				commit = fx.commitIndex
			}
			c := commit("bad")
			fx.git("tag", "v1.1.0")
			f := newFetcher(t, fx)
			w := FetchWant{Ref: "refs/tags/v1.1.0", Object: c, Commit: c, Tag: "v1.1.0", Offer: c}
			_, err := f.Version(context.Background(), plainAddr, w, wantX)
			wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(tc.reason))
			var r *Refusal
			errors.As(err, &r)
			if k := blockedKeyOf(r); BlockedWords(k) != tc.reason {
				t.Fatalf("blocked key %q has words %q, want %q", k, BlockedWords(k), tc.reason)
			}
		})
	}
}

// A marketplace that no longer lists the plugin, with no plugin.json in its
// folder to stand on, is its own reason, not a move.
func TestVersionPluginUnlistedIsNotMoved(t *testing.T) {
	f, w := pluginVersionFixture(t, func(fx *fixture) {
		fx.git("rm", "-q", "-r", "plugins/y")
		fx.write("plugins/y/README.md", "no manifest\n", 0o644)
		fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":"./plugins/x"}`), 0o644)
	})
	// y was listed without a manifest; the marketplace now lists x only.
	_, err := f.Version(context.Background(), plainAddr, w, []FoundSkill{{Name: "y", Path: "plugins/y", Plugin: true}})
	wantVersionRefusal(t, f, err, RefusalPluginUnlisted)
	var r *Refusal
	errors.As(err, &r)
	if got := BlockedWords(blockedKeyOf(r)); got != PluginUnlistedWords {
		t.Fatalf("words = %q", got)
	}
}
