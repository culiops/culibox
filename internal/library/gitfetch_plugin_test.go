package library

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/egress"
)

// pluginRepo is a repository whose top holds a marketplace of three plugins
// (two folders and one kept elsewhere) and 3 skills elsewhere in the tree.
func pluginRepo(t *testing.T) *fixture {
	t.Helper()
	fx := newFixture(t, "main")
	fx.write(".claude-plugin/marketplace.json", marketOf(
		`{"name":"x","source":"./plugins/x","description":"the x plugin"}`,
		`{"name":"y","source":"./plugins/y"}`,
		`{"name":"far","source":{"source":"github","repo":"o/far"}}`,
		`{"name":"far2","source":{"source":"url","url":"https://git.example.com/o/far2.git"}}`,
		`{"name":"far3","source":{"source":"url","url":"git@example.com:o/far3.git"}}`,
		`{"name":"parts","source":"./plugins/parts","strict":false}`,
		`{"name":"odd","source":"plugins/odd"}`,
		`{"name":"Bad Name","source":"./plugins/bad"}`,
		`{"name":"gone","source":"./plugins/gone"}`,
	), 0o644)
	fx.write("plugins/x/.claude-plugin/plugin.json", `{"name":"x","version":"1"}`, 0o644)
	fx.write("plugins/x/skills/a/SKILL.md", skillMD("a", "x"), 0o644)
	fx.write("plugins/x/hooks/hooks.json", `{"hooks":{}}`, 0o644)
	fx.write("plugins/x/bin/run.sh", "#!/bin/sh\n", 0o755)
	fx.write("plugins/y/README.md", "no manifest\n", 0o644)
	fx.write("plugins/parts/.claude-plugin/plugin.json", `{"name":"parts"}`, 0o644)
	fx.write("plugins/odd/.claude-plugin/plugin.json", `{"name":"odd"}`, 0o644)
	fx.write("plugins/bad/.claude-plugin/plugin.json", `{"name":"Bad Name"}`, 0o644)
	fx.write("elsewhere/s1/SKILL.md", skillMD("s1", "x"), 0o644)
	fx.write("elsewhere/s2/SKILL.md", skillMD("s2", "x"), 0o644)
	fx.write("README.md", "top\n", 0o644)
	fx.commit("one")
	return fx
}

// oneSkill is a Found with exactly one entry, the plugin, of that name and folder.
func oneSkill(f Found, name, dir string) bool {
	return len(f.Skills) == 1 && f.Skills[0].Name == name && f.Skills[0].Path == dir
}

func TestFetchPluginFromMarketplace(t *testing.T) {
	fx := pluginRepo(t)
	want := fx.git("rev-parse", "HEAD")
	f := newFetcher(t, fx)
	found, err := f.Plugin(context.Background(), plainAddr, "x")
	if err != nil {
		t.Fatal(err)
	}
	if found.Commit != want || found.Follows != (Follows{Kind: "branch", Name: "main"}) || found.Repo != plainAddr.Raw {
		t.Fatalf("found = %+v", found)
	}
	if !oneSkill(found, "x", "plugins/x") {
		t.Fatalf("Skills = %+v, want one entry x at plugins/x", found.Skills)
	}
	for rel, text := range map[string]string{
		"x/.claude-plugin/plugin.json": `{"name":"x","version":"1"}`,
		"x/skills/a/SKILL.md":          skillMD("a", "x"),
		"x/hooks/hooks.json":           `{"hooks":{}}`,
	} {
		if got := readFound(t, found, rel); got != text {
			t.Errorf("%s = %q, want %q", rel, got, text)
		}
	}
	st, err := os.Stat(filepath.Join(found.Dir, "x", "bin", "run.sh"))
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("run.sh: %v %v, want the executable bit kept (0700)", st, err)
	}
	// Only the plugin's own folder is staged: no other plugin, no marketplace.
	var all []string
	filepath.WalkDir(found.Dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(found.Dir, p)
			all = append(all, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(all)
	wantFiles := []string{"x/.claude-plugin/plugin.json", "x/bin/run.sh", "x/hooks/hooks.json", "x/skills/a/SKILL.md"}
	if !slices.Equal(all, wantFiles) {
		t.Fatalf("staged %v, want %v", all, wantFiles)
	}
	if left := tmpEntries(t, f.TmpRoot); len(left) != 1 || filepath.Join(f.TmpRoot, left[0]) != found.Dir {
		t.Fatalf("TmpRoot holds %v, want only Found.Dir", left)
	}

	// #453 review M3: the agent loads a plugin from --plugin-dir only by the
	// name in its plugin.json (measured on claude 2.1.325), so a listed plugin
	// with no plugin.json would be shown as loading and never load.
	t.Run("a plugin with no manifest", func(t *testing.T) {
		f := newFetcher(t, fx)
		_, err := f.Plugin(context.Background(), plainAddr, "y")
		wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(reasonPluginNoName))
	})

	t.Run("refusals of the marketplace's entries", func(t *testing.T) {
		for _, tc := range []struct {
			name, code, text string
		}{
			{"nobody", "no_plugin", fmt.Sprintf(NoPluginFormat, "nobody")},
			{"", "no_plugin", NoPluginAnyText},
			{"X", "no_plugin", fmt.Sprintf(NoPluginFormat, "X")},
			{"gone", "no_plugin", fmt.Sprintf(NoPluginFormat, "gone")},
			{"parts", "unsafe_content", unsafeText(reasonMarketParts)},
			{"odd", "unsafe_content", unsafeText(reasonPluginSource)},
			{"Bad Name", "unsafe_content", unsafeText(reasonPluginName)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFetcher(t, fx)
				_, err := f.Plugin(context.Background(), plainAddr, tc.name)
				wantFetchRefusal(t, f, err, tc.code, tc.text)
			})
		}
	})
}

func TestFetchPluginElsewhere(t *testing.T) {
	fx := pluginRepo(t)
	for name, text := range map[string]string{
		"far":  fmt.Sprintf(PluginElsewhereAddressFormat, "https://github.com/o/far"),
		"far2": fmt.Sprintf(PluginElsewhereAddressFormat, "https://git.example.com/o/far2"),
		"far3": PluginElsewhereText,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFetcher(t, fx)
			_, err := f.Plugin(context.Background(), plainAddr, name)
			wantFetchRefusal(t, f, err, "plugin_elsewhere", text)
		})
	}
	t.Run("the marketplace lists them with the address", func(t *testing.T) {
		f := newFetcher(t, fx)
		res, err := f.Marketplace(context.Background(), plainAddr)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]MarketPlugin{}
		for _, p := range res.Plugins {
			got[p.Name] = p
		}
		if got["far"].Elsewhere != "https://github.com/o/far" || got["far3"].Elsewhere != "" || got["far3"].Reason != PluginElsewhereText {
			t.Fatalf("rows = %+v", got)
		}
	})
	t.Run("nothing from the marketplace is ever fetched", func(t *testing.T) {
		// testURL names the one repository git may read; a recorder sees every
		// url a fetch command was given.
		rec := &recGit{real: execGit(t), fail: func(string) bool { return false }}
		f := newFetcher(t, fx)
		f.Git, f.testAnyGit = rec, true
		if _, err := f.Plugin(context.Background(), plainAddr, "far"); err == nil {
			t.Fatal("an elsewhere plugin was staged")
		}
		for _, c := range rec.calls {
			for _, a := range c.args {
				if strings.Contains(a, "far") || strings.Contains(a, "example.com") {
					t.Errorf("git was given %q", a)
				}
			}
		}
	})
}

func browseAddr(ref, folder string) Address {
	return Address{Raw: "https://github.com/o/r/tree/" + ref + "/" + folder, Host: "github.com",
		Repo: "https://github.com/o/r", Browse: true, Ref: ref, Path: folder}
}

func TestFetchPluginBrowseFolder(t *testing.T) {
	fx := pluginRepo(t)
	fx.write("plugins/noname/.claude-plugin/plugin.json", `{"version":"2"}`, 0o644)
	fx.write("plugins/noname/a.md", "a\n", 0o644)
	fx.write("plugins/emptyname/.claude-plugin/plugin.json", `{"name":""}`, 0o644)
	fx.write("plugins/Caps/.claude-plugin/plugin.json", `{"name":"Caps"}`, 0o644)
	fx.write("plugins/mismatch/.claude-plugin/plugin.json", `{"name":"other"}`, 0o644)
	fx.write("plugins/lib/.claude-plugin/plugin.json", `{"name":"culibox-library"}`, 0o644)
	fx.write("plugins/culibox-library/.claude-plugin/plugin.json", `{"name":"CuliBox-Library"}`, 0o644)
	fx.commit("two")

	t.Run("Marketplace says it is a plugin", func(t *testing.T) {
		f := newFetcher(t, fx)
		res, err := f.Marketplace(context.Background(), browseAddr("main", "plugins/x"))
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsPlugin || res.PluginDir != "plugins/x" || len(res.Plugins) != 0 || res.Follows != (Follows{Kind: "ref", Name: "main"}) {
			t.Fatalf("res = %+v", res)
		}
		if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
			t.Fatalf("TmpRoot holds %v", left)
		}
	})
	t.Run("the name comes from plugin.json", func(t *testing.T) {
		f := newFetcher(t, fx)
		found, err := f.Plugin(context.Background(), browseAddr("main", "plugins/x"), "")
		if err != nil {
			t.Fatal(err)
		}
		if !oneSkill(found, "x", "plugins/x") || readFound(t, found, "x/hooks/hooks.json") != `{"hooks":{}}` {
			t.Fatalf("found = %+v", found)
		}
	})
	// #453 review M3: a plugin.json with no name, or an empty one, does not
	// load from --plugin-dir (measured), so it is refused, not named after its
	// folder.
	t.Run("a manifest with no name is refused", func(t *testing.T) {
		for _, dir := range []string{"plugins/noname", "plugins/emptyname"} {
			f := newFetcher(t, fx)
			_, err := f.Plugin(context.Background(), browseAddr("main", dir), "")
			wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(reasonPluginNoName))
		}
	})
	t.Run("a name that is no Library name", func(t *testing.T) {
		f := newFetcher(t, fx)
		_, err := f.Plugin(context.Background(), browseAddr("main", "plugins/Caps"), "")
		wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(reasonPluginName))
	})
	// #453: culibox-library is the plugin a session's Library skills come in.
	t.Run("the skills plugin's name in plugin.json, in any letter case", func(t *testing.T) {
		for _, dir := range []string{"plugins/lib", "plugins/culibox-library"} {
			f := newFetcher(t, fx)
			_, err := f.Plugin(context.Background(), browseAddr("main", dir), "")
			wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(reasonPluginName))
		}
	})
	t.Run("a name that plugin.json contradicts", func(t *testing.T) {
		f := newFetcher(t, fx)
		_, err := f.Plugin(context.Background(), browseAddr("main", "plugins/mismatch"), "mismatch")
		wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(reasonPluginMismatch))
	})
	t.Run("a folder with no manifest is not a plugin", func(t *testing.T) {
		f := newFetcher(t, fx)
		_, err := f.Marketplace(context.Background(), browseAddr("main", "plugins/y"))
		if !errors.Is(err, ErrNotPlugin) {
			t.Fatalf("Marketplace = %v, want ErrNotPlugin", err)
		}
		_, err = f.Plugin(context.Background(), browseAddr("main", "plugins/y"), "")
		wantFetchRefusal(t, f, err, "no_plugin", NoPluginAnyText)
	})
	t.Run("a browse address names no marketplace entry", func(t *testing.T) {
		// The folder holds no manifest, so the marketplace at the top is not
		// consulted: the address names a folder.
		f := newFetcher(t, fx)
		_, err := f.Marketplace(context.Background(), browseAddr("main", "elsewhere"))
		if !errors.Is(err, ErrNotPlugin) {
			t.Fatalf("Marketplace = %v, want ErrNotPlugin", err)
		}
	})
}

// A plugin that is the whole repository: the top holds .claude-plugin/plugin.json
// and no marketplace (preflight ruling 6).
func TestFetchPluginRepoRoot(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write(".claude-plugin/plugin.json", `{"name":"rootp"}`, 0o644)
	fx.write("commands/c.md", "c\n", 0o644)
	fx.commit("one")
	f := newFetcher(t, fx)
	res, err := f.Marketplace(context.Background(), plainAddr)
	if err != nil || !res.IsPlugin || res.PluginDir != "" {
		t.Fatalf("Marketplace = %+v, %v", res, err)
	}
	found, err := f.Plugin(context.Background(), plainAddr, "")
	if err != nil {
		t.Fatal(err)
	}
	if !oneSkill(found, "rootp", "") || readFound(t, found, "rootp/commands/c.md") != "c\n" {
		t.Fatalf("found = %+v", found)
	}

	// #453 review M3: no name in the manifest is refused, not named after the
	// repository: the agent would not load it from --plugin-dir (measured).
	t.Run("no name in the manifest is refused", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.write(".claude-plugin/plugin.json", `{}`, 0o644)
		fx.commit("one")
		f := newFetcher(t, fx)
		_, err := f.Plugin(context.Background(), plainAddr, "")
		wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(reasonPluginNoName))
	})
	t.Run("a marketplace at the top wins over a manifest at the top", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.write(".claude-plugin/plugin.json", `{"name":"rootp"}`, 0o644)
		fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"a","source":"./a"}`), 0o644)
		fx.write("a/f.txt", "f", 0o644)
		fx.commit("one")
		f := newFetcher(t, fx)
		res, err := f.Marketplace(context.Background(), plainAddr)
		if err != nil || res.IsPlugin || len(res.Plugins) != 1 {
			t.Fatalf("Marketplace = %+v, %v", res, err)
		}
	})
}

func TestFetchMarketplaceCountsSkills(t *testing.T) {
	fx := newFixture(t, "main")
	fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":"./plugins/x"}`), 0o644)
	fx.write("plugins/x/.claude-plugin/plugin.json", `{"name":"x"}`, 0o644)
	fx.git("add", "-A")
	oid := fx.blob([]byte(skillMD("s", "x")))
	for i := range 25 { // more than one add may take: the row only counts
		fx.index("100644", oid, fmt.Sprintf("skills/s%02d/SKILL.md", i))
	}
	want := fx.commitIndex("one")
	f := newFetcher(t, fx)
	res, err := f.Marketplace(context.Background(), plainAddr)
	if err != nil {
		t.Fatal(err)
	}
	if res.Skills != 25 || res.Name != "market" || len(res.Plugins) != 1 || res.Plugins[0].Name != "x" || res.Plugins[0].Dir != "plugins/x" ||
		res.IsPlugin || res.Commit != want || res.Repo != plainAddr.Raw || res.Follows != (Follows{Kind: "branch", Name: "main"}) {
		t.Fatalf("res = %+v", res)
	}
	if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
		t.Fatalf("TmpRoot holds %v", left)
	}
}

func TestFetchNoMarketplaceIsNotPlugin(t *testing.T) {
	t.Run("skills only", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.write("skills/a/SKILL.md", skillMD("a", "x"), 0o644)
		fx.commit("one")
		f := newFetcher(t, fx)
		if _, err := f.Marketplace(context.Background(), plainAddr); !errors.Is(err, ErrNotPlugin) {
			t.Fatalf("Marketplace = %v, want ErrNotPlugin", err)
		}
		if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
			t.Fatalf("TmpRoot holds %v", left)
		}
		// The skill path is unchanged.
		if _, err := f.Skills(context.Background(), plainAddr); err != nil {
			t.Fatalf("Skills = %v", err)
		}
	})
	t.Run("a marketplace file below the top is not read", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.write("sub/.claude-plugin/marketplace.json", marketOf(`{"name":"a","source":"./a"}`), 0o644)
		fx.write("sub/.claude-plugin/plugin.json", `{"name":"a"}`, 0o644)
		fx.commit("one")
		f := newFetcher(t, fx)
		if _, err := f.Marketplace(context.Background(), plainAddr); !errors.Is(err, ErrNotPlugin) {
			t.Fatalf("Marketplace = %v, want ErrNotPlugin", err)
		}
		_, err := f.Plugin(context.Background(), plainAddr, "a")
		wantFetchRefusal(t, f, err, "no_plugin", fmt.Sprintf(NoPluginFormat, "a"))
	})
	t.Run("an empty repository", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.commit("empty")
		f := newFetcher(t, fx)
		if _, err := f.Marketplace(context.Background(), plainAddr); !errors.Is(err, ErrNotPlugin) {
			t.Fatalf("Marketplace = %v, want ErrNotPlugin", err)
		}
	})
}

func TestFetchMarketplaceRefusals(t *testing.T) {
	build := func(fn func(fx *fixture)) (*fixture, Fetcher) {
		fx := newFixture(t, "main")
		fx.write("README.md", "x", 0o644)
		fx.git("add", "-A")
		fn(fx)
		fx.commitIndex("one")
		return fx, newFetcher(t, fx)
	}
	cases := []struct {
		name, code, text string
		build            func(fx *fixture)
	}{
		{"a link", "unsafe_content", unsafeText(reasonSymlink), func(fx *fixture) {
			fx.index("120000", fx.blob([]byte("../elsewhere.json")), ".claude-plugin/marketplace.json")
		}},
		{"not JSON", "unsafe_content", unsafeText(reasonPluginJSON), func(fx *fixture) {
			fx.indexFile(".claude-plugin/marketplace.json", "plugins: []\n")
		}},
		{"a duplicate key", "unsafe_content", unsafeText(reasonPluginJSON), func(fx *fixture) {
			fx.indexFile(".claude-plugin/marketplace.json", `{"plugins":[],"plugins":[]}`)
		}},
		{"over 1 MiB", "too_large", MarketTooLargeText, func(fx *fixture) {
			fx.indexFile(".claude-plugin/marketplace.json", `{"plugins":[],"x":"`+strings.Repeat("x", 1<<20)+`"}`)
		}},
		{"501 plugins", "too_large", MarketTooLargeText, func(fx *fixture) {
			var items []string
			for i := range 501 {
				items = append(items, fmt.Sprintf(`{"name":"p%d","source":"./p%d"}`, i, i))
			}
			fx.indexFile(".claude-plugin/marketplace.json", marketOf(items...))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, f := build(tc.build)
			_, err := f.Marketplace(context.Background(), plainAddr)
			wantFetchRefusal(t, f, err, tc.code, tc.text)
			f.TmpRoot = filepath.Join(t.TempDir(), "tmp")
			_, err = f.Plugin(context.Background(), plainAddr, "p0")
			wantFetchRefusal(t, f, err, tc.code, tc.text)
		})
	}
	// The cap is 1 MiB (final review M3): a file the old 256 KiB cap refused is read.
	t.Run("a marketplace of 512 KiB is read", func(t *testing.T) {
		_, f := build(func(fx *fixture) {
			fx.indexFile(".claude-plugin/marketplace.json", `{"plugins":[{"name":"a","source":"./a"}],"x":"`+strings.Repeat("x", 512<<10)+`"}`)
		})
		if _, err := f.Marketplace(context.Background(), plainAddr); err != nil {
			t.Fatalf("a 512 KiB marketplace.json: %v", err)
		}
	})
	t.Run("a marketplace limit that is lowered", func(t *testing.T) {
		_, f := build(func(fx *fixture) {
			fx.indexFile(".claude-plugin/marketplace.json", marketOf(`{"name":"a","source":"./a"}`))
		})
		f.Limits = Limits{MarketBytes: 10}
		_, err := f.Marketplace(context.Background(), plainAddr)
		wantFetchRefusal(t, f, err, "too_large", MarketTooLargeText)
	})
}

func TestFetchPluginRefusesShapes(t *testing.T) {
	lim := DefaultLimits()
	fileText := fmt.Sprintf(TooLargeFormat, lim.PluginFiles, lim.FileBytes>>20)
	allText := fmt.Sprintf(TooLargeFormat, lim.PluginFiles, lim.PluginBytes>>20)
	cases := []struct {
		name  string
		build func(fx *fixture)
		code  string
		text  string
	}{
		{"symlink", func(fx *fixture) {
			fx.index("120000", fx.blob([]byte("../../../etc/passwd")), "plugins/x/creds")
		}, "unsafe_content", unsafeText(reasonSymlink)},
		{"symlink as the manifest", func(fx *fixture) {
			fx.index("120000", fx.blob([]byte("../../y.json")), "plugins/x/.claude-plugin/plugin.json")
		}, "unsafe_content", unsafeText(reasonSymlink)},
		{"gitlink", func(fx *fixture) { fx.index("160000", strings.Repeat("a", 40), "plugins/x/vendor") }, "unsafe_content", unsafeText(reasonGitlink)},
		{"gitattributes", func(fx *fixture) { fx.indexFile("plugins/x/sub/.gitattributes", "* filter=x\n") }, "unsafe_content", unsafeText(reasonAttributes)},
		{"gitattributes in another case", func(fx *fixture) { fx.indexFile("plugins/x/.GitAttributes", "x\n") }, "unsafe_content", unsafeText(reasonAttributes)},
		{"case clash", func(fx *fixture) {
			fx.indexFile("plugins/x/Docs/a.md", "a")
			fx.indexFile("plugins/x/docs/b.md", "b")
		}, "unsafe_content", unsafeText(reasonCaseClash)},
		{"case clash between files", func(fx *fixture) {
			fx.indexFile("plugins/x/A.md", "a")
			fx.indexFile("plugins/x/a.md", "b")
		}, "unsafe_content", unsafeText(reasonCaseClash)},
		{"non-ASCII path", func(fx *fixture) { fx.indexFile("plugins/x/café.md", "x") }, "unsafe_content", unsafeText(reasonCharacters)},
		{"backslash path", func(fx *fixture) { fx.indexFile(`plugins/x/a\b.md`, "x") }, "unsafe_content", unsafeText(reasonBackslash)},
		{"1001 files", func(fx *fixture) {
			oid := fx.blob([]byte("x"))
			for i := range 1000 { // plus plugin.json
				fx.index("100644", oid, fmt.Sprintf("plugins/x/f/%04d.txt", i))
			}
		}, "too_large", fmt.Sprintf(TooLargeFormat, lim.PluginFiles, lim.PluginBytes>>20)},
		{"a file of 1 MiB + 1", func(fx *fixture) {
			fx.index("100644", fx.blob(make([]byte, lim.FileBytes+1)), "plugins/x/big.bin")
		}, "too_large", fileText},
		{"16 MiB + 1 in all", func(fx *fixture) {
			oid := fx.blob(make([]byte, lim.FileBytes))
			for i := range 16 {
				fx.index("100644", oid, fmt.Sprintf("plugins/x/part%02d.bin", i))
			}
			// plugin.json and the plugin's other bytes make it one past 16 MiB.
		}, "too_large", allText},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newFixture(t, "main")
			fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":"./plugins/x"}`), 0o644)
			fx.write("plugins/x/.claude-plugin/plugin.json", `{"name":"x"}`, 0o644)
			fx.git("add", "-A")
			tc.build(fx)
			fx.commitIndex("one")
			f := newFetcher(t, fx)
			_, err := f.Plugin(context.Background(), plainAddr, "x")
			wantFetchRefusal(t, f, err, tc.code, tc.text)
		})
	}
	// git will not take a .git component into its index, so the tree is made
	// with mktree; the transfer's fsck refuses it, as for a skill.
	t.Run(".git component", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.write("README.md", "x", 0o644)
		fx.commit("seed")
		blob := func(s string) string { return fx.blob([]byte(s)) }
		tree := func(rows string) string { return runGitT(t, fx.dir, []byte(rows), "mktree") }
		mj := blob(marketOf(`{"name":"x","source":"./plugins/x"}`))
		pj := blob(`{"name":"x"}`)
		x := tree("100644 blob " + pj + "\tplugin.json\n")
		inner := tree("100644 blob " + pj + "\tconfig\n")
		xdir := tree("040000 tree " + x + "\t.claude-plugin\n040000 tree " + inner + "\t.GIT\n")
		plugins := tree("040000 tree " + xdir + "\tx\n")
		market := tree("100644 blob " + mj + "\tmarketplace.json\n")
		root := tree("040000 tree " + market + "\t.claude-plugin\n040000 tree " + plugins + "\tplugins\n")
		c := fx.git("commit-tree", "-m", "dotgit", root)
		fx.git("update-ref", "refs/heads/main", c)
		f := newFetcher(t, fx)
		_, err := f.Plugin(context.Background(), plainAddr, "x")
		wantFetchRefusal(t, f, err, "unsafe_content", unsafeText(reasonGitRefused))
	})
	t.Run("the shape rule on a .git component and a link as the top", func(t *testing.T) {
		for _, p := range []string{"plugins/x/.git/config", "plugins/x/.GIT/config", "plugins/x/sub/.Git. /config", "plugins/x/git~1/config"} {
			if got := treeShape("plugins/x", []treeEntry{{mode: "100644", typ: "blob", path: p, size: 1}}); got != reasonGitDir {
				t.Errorf("treeShape(%q) = %q", p, got)
			}
		}
		if got := treeShape("", []treeEntry{{mode: "120000", typ: "blob", path: "a", size: 1}}); got != reasonSymlink {
			t.Errorf("a link at the top: %q", got)
		}
		if got := treeShape("", []treeEntry{{mode: "100644", path: "a/B", size: 1}, {mode: "100644", path: "A/c", size: 1}}); got != reasonCaseClash {
			t.Errorf("a clash in folder names: %q", got)
		}
	})
	t.Run("a shape outside the plugin's folder is never read", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":"./plugins/x"}`), 0o644)
		fx.write("plugins/x/.claude-plugin/plugin.json", `{"name":"x"}`, 0o644)
		fx.symlink("plugins/y/link", "/etc/passwd")
		fx.write(".gitattributes", "* text\n", 0o644)
		fx.commit("one")
		f := newFetcher(t, fx)
		if _, err := f.Plugin(context.Background(), plainAddr, "x"); err != nil {
			t.Fatalf("Plugin = %v", err)
		}
	})
	t.Run("at the limits", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":"./plugins/x"}`), 0o644)
		fx.write("plugins/x/.claude-plugin/plugin.json", `{"name":"x"}`, 0o644)
		fx.git("add", "-A")
		small := fx.blob([]byte("x"))
		for i := range 998 {
			fx.index("100644", small, fmt.Sprintf("plugins/x/f/%04d.txt", i))
		}
		fx.index("100644", fx.blob(make([]byte, lim.FileBytes)), "plugins/x/one-mib.bin") // 1000 files in all
		fx.commitIndex("one")
		f := newFetcher(t, fx)
		found, err := f.Plugin(context.Background(), plainAddr, "x")
		if err != nil {
			t.Fatal(err)
		}
		if st, err := os.Stat(filepath.Join(found.Dir, "x", "one-mib.bin")); err != nil || st.Size() != lim.FileBytes {
			t.Fatalf("one-mib.bin: %v %v", st, err)
		}
	})
	t.Run("16 MiB exactly", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":"./plugins/x"}`), 0o644)
		// The plugin.json that names it (M3) is part of the 16 MiB: the last
		// part is that much shorter.
		const man = `{"name":"x"}`
		fx.git("add", "-A")
		fx.indexFile("plugins/x/.claude-plugin/plugin.json", man)
		oid := fx.blob(make([]byte, lim.FileBytes))
		for i := range 15 {
			fx.index("100644", oid, fmt.Sprintf("plugins/x/part%02d.bin", i))
		}
		fx.index("100644", fx.blob(make([]byte, lim.FileBytes-int64(len(man)))), "plugins/x/part15.bin")
		fx.commitIndex("one")
		f := newFetcher(t, fx)
		if _, err := f.Plugin(context.Background(), plainAddr, "x"); err != nil {
			t.Fatalf("Plugin = %v", err)
		}
	})
	t.Run("limits are the Limits fields", func(t *testing.T) {
		d := DefaultLimits()
		got := Limits{PluginFiles: 3}.withDefaults()
		want := d
		want.PluginFiles = 3
		if got != want {
			t.Fatalf("withDefaults = %+v, want %+v", got, want)
		}
		if d.PluginFiles != 1000 || d.PluginBytes != 16<<20 || d.MarketBytes != 1<<20 || d.FileBytes != 1<<20 {
			t.Fatalf("default plugin limits = %+v", d)
		}
	})
}

func TestFetchPluginNameMismatch(t *testing.T) {
	cases := []struct {
		name, manifest string
		code, text     string
	}{
		{"another name", `{"name":"other"}`, "unsafe_content", unsafeText(reasonPluginMismatch)},
		{"another case", `{"name":"X"}`, "unsafe_content", unsafeText(reasonPluginMismatch)},
		{"an empty name", `{"name":""}`, "unsafe_content", unsafeText(reasonPluginNoName)}, // M3: no name, not another one
		{"a name that is not a string", `{"name":7}`, "unsafe_content", unsafeText(reasonPluginJSON)},
		{"not JSON", `name: x`, "unsafe_content", unsafeText(reasonPluginJSON)},
		{"not an object", `["x"]`, "unsafe_content", unsafeText(reasonPluginJSON)},
		{"a duplicate key", `{"name":"x","name":"x"}`, "unsafe_content", unsafeText(reasonPluginJSON)},
		{"a BOM", "\xef\xbb\xbf" + `{"name":"x"}`, "unsafe_content", unsafeText(reasonPluginJSON)},
		{"over 256 KiB", `{"name":"x","pad":"` + strings.Repeat("p", 256<<10) + `"}`, "unsafe_content", unsafeText(reasonPluginJSON)},
		{"the same name", `{"name":"x"}`, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newFixture(t, "main")
			fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":"./plugins/x"}`), 0o644)
			fx.git("add", "-A")
			fx.indexFile("plugins/x/.claude-plugin/plugin.json", tc.manifest)
			fx.commitIndex("one")
			f := newFetcher(t, fx)
			_, err := f.Plugin(context.Background(), plainAddr, "x")
			if tc.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantFetchRefusal(t, f, err, tc.code, tc.text)
		})
	}
}

// The plugin fetch is 1a's: every git call of Marketplace and of Plugin runs
// with the same environment and flags, in the fetch's own repository.
func TestFetchPluginHardenedEnv(t *testing.T) {
	fx := pluginRepo(t)
	wantEnv := slices.Clone(wantFetchEnv)
	wantEnv[slices.Index(wantEnv, "GIT_ALLOW_PROTOCOL=https")] = "GIT_ALLOW_PROTOCOL=file"
	wantEnv = append(wantEnv, fileTransport[1:]...)
	for name, run := range map[string]func(f Fetcher) error{
		"Marketplace": func(f Fetcher) error { _, err := f.Marketplace(context.Background(), plainAddr); return err },
		"Plugin":      func(f Fetcher) error { _, err := f.Plugin(context.Background(), plainAddr, "x"); return err },
		"Plugin from a browse address": func(f Fetcher) error {
			_, err := f.Plugin(context.Background(), browseAddr("main", "plugins/x"), "")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			rec := &recGit{real: execGit(t), fail: func(string) bool { return false }}
			f := newFetcher(t, fx)
			f.Git, f.testAnyGit = rec, true
			if err := run(f); err != nil {
				t.Fatal(err)
			}
			var subs []string
			for _, c := range rec.calls {
				subs = append(subs, subcommand(c.args))
				if !slices.Equal(c.env, wantEnv) {
					t.Errorf("%s env =\n%q\nwant\n%q", subcommand(c.args), c.env, wantEnv)
				}
				flags := wantFetchFlags(proxyOf(t, c.args))
				if !slices.Equal(c.args[:len(flags)], flags) {
					t.Errorf("args = %q, want them to start with %q", c.args, flags)
				}
				if c.dir == "" || filepath.Dir(c.dir) != f.TmpRoot {
					t.Errorf("%s ran in %q, want a folder of TmpRoot", subcommand(c.args), c.dir)
				}
			}
			for _, s := range []string{"init", "ls-remote", "fetch", "rev-parse", "ls-tree", "cat-file"} {
				if !slices.Contains(subs, s) {
					t.Errorf("no %s call in %v", s, subs)
				}
			}
			// Exactly one fetch, shallow, as 1a makes it.
			if n := slices.Index(subs, "fetch"); n < 0 || slices.Index(subs[n+1:], "fetch") >= 0 {
				t.Errorf("calls = %v, want one fetch", subs)
			}
		})
	}
}

// A failed step of the plugin fetch leaves nothing behind in TmpRoot.
func TestFetchPluginTempIsRemoved(t *testing.T) {
	fx := pluginRepo(t)
	for _, sub := range []string{"ls-remote", "fetch", "ls-tree", "cat-file"} {
		t.Run(sub, func(t *testing.T) {
			rec := &recGit{real: execGit(t), fail: func(s string) bool { return s == sub }}
			f := newFetcher(t, fx)
			f.Git, f.testAnyGit = rec, true
			if _, err := f.Plugin(context.Background(), plainAddr, "x"); !errors.Is(err, errRecorded) {
				t.Fatalf("Plugin = %v, want the recorder's error", err)
			}
			if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
				t.Fatalf("TmpRoot holds %v after a failed fetch", left)
			}
		})
	}
	t.Run("a refusal after staging started", func(t *testing.T) {
		fx := newFixture(t, "main")
		fx.write(".claude-plugin/marketplace.json", marketOf(`{"name":"x","source":"./plugins/x"}`), 0o644)
		fx.write("plugins/x/.claude-plugin/plugin.json", `{"name":"x"}`, 0o644)
		fx.write("plugins/x/a.txt", "a", 0o644)
		fx.commit("one")
		f := newFetcher(t, fx)
		f.Git, f.testAnyGit = &failLaterBlobs{real: execGit(t)}, true
		if _, err := f.Plugin(context.Background(), plainAddr, "x"); err == nil {
			t.Fatal("a failed blob read passed")
		}
		if left := tmpEntries(t, f.TmpRoot); len(left) != 0 {
			t.Fatalf("TmpRoot holds %v", left)
		}
	})
}

// failLaterBlobs fails every cat-file after the first, so the one that reads
// plugin.json passes and a staged file's read fails.
type failLaterBlobs struct {
	real clone.Git
	mu   sync.Mutex
	cats int
}

func (g *failLaterBlobs) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	return g.real.Run(ctx, dir, env, args...)
}

func (g *failLaterBlobs) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	if subcommand(args) == "cat-file" {
		g.mu.Lock()
		g.cats++
		n := g.cats
		g.mu.Unlock()
		if n > 1 {
			return errRecorded
		}
	}
	return g.real.(clone.StreamGit).Stream(ctx, dir, env, stdin, stdout, args...)
}

// P38: an empty cleaned name has its own text, with no double space.
func TestFetchPluginEmptyNameText(t *testing.T) {
	if NoPluginAnyText != "There is no plugin with that name in this repository." {
		t.Fatalf("NoPluginAnyText = %q", NoPluginAnyText)
	}
	r := noPlugin("")
	if r.Code != "no_plugin" || r.Text != NoPluginAnyText {
		t.Fatalf("noPlugin(\"\") = %q %q", r.Code, r.Text)
	}
	for _, name := range []string{strings.Repeat("a", 101), "café", "a\nb"} {
		if r := noPlugin(name); r.Text != NoPluginAnyText {
			t.Errorf("noPlugin(%q) = %q, want the any-name text", name, r.Text)
		}
	}
	if r := noPlugin("x"); r.Text != fmt.Sprintf(NoPluginFormat, "x") {
		t.Errorf("a named refusal = %q", r.Text)
	}
}

// P39: a plugin fetch past a transfer or listing cap reports the plugin's own
// limits (1000 files, 16 MB), not the skill cap.
func TestFetchPluginOutputCapsNameThePluginLimits(t *testing.T) {
	lim := DefaultLimits()
	text := fmt.Sprintf(TooLargeFormat, lim.PluginFiles, lim.PluginBytes>>20)
	if text != "This is too large to add (limit: 1000 files, 16 MB)." {
		t.Fatalf("text = %q", text)
	}
	okRun := func(ctx context.Context, sub string) ([]byte, error) {
		if sub == "rev-parse" {
			return []byte(fakeSHA + "\n"), nil
		}
		return nil, nil
	}
	tag := fakeSHA + "\trefs/tags/v1.0.0\n"
	for name, stream := range map[string]func(ctx context.Context, sub string, w io.Writer) error{
		"ls-remote bytes": func(_ context.Context, sub string, w io.Writer) error {
			return floodLines(w, fakeSHA+"\trefs/tags/"+strings.Repeat("x", 148)+"\n", 6000)
		},
		"ls-remote lines": func(_ context.Context, sub string, w io.Writer) error {
			return floodLines(w, fakeSHA+"\trefs/tags/t1234567890\n", 10001)
		},
		"ls-tree bytes": func(_ context.Context, sub string, w io.Writer) error {
			if sub == "ls-remote" {
				_, err := io.WriteString(w, tag)
				return err
			}
			return floodLines(w, "100644 blob "+fakeSHA+"      1\tf/"+strings.Repeat("y", 200)+"\x00", 80000)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := Fetcher{Git: scriptGit{run: okRun, stream: stream}, TmpRoot: filepath.Join(t.TempDir(), "tmp"), testAnyGit: true,
				Dialer: noNetwork(), Limits: lim}
			_, err := f.Plugin(context.Background(), plainAddr, "x")
			wantFetchRefusal(t, f, err, "too_large", text)
		})
	}
}

// The same for the transfer cap counted by the fetch's own proxy.
func TestFetchPluginProxyCapNamesThePluginLimits(t *testing.T) {
	d := egress.PinnedDialer{
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
		},
		Dial: func(context.Context, netip.AddrPort) (net.Conn, error) {
			client, remote := net.Pipe()
			go func() {
				defer remote.Close()
				chunk := bytes.Repeat([]byte{0x16}, 64<<10)
				for {
					if _, err := remote.Write(chunk); err != nil {
						return
					}
				}
			}()
			return client, nil
		},
		HostAddrs: func() ([]netip.Addr, error) { return nil, nil },
	}
	f := Fetcher{Git: execGit(t), TmpRoot: filepath.Join(t.TempDir(), "tmp"), Dialer: d,
		Limits: Limits{FetchBytes: 16 << 10}}
	_, err := f.Plugin(context.Background(), plainAddr, "x")
	lim := f.Limits.withDefaults()
	wantFetchRefusal(t, f, err, "too_large", fmt.Sprintf(TooLargeFormat, lim.PluginFiles, lim.PluginBytes>>20))
}
