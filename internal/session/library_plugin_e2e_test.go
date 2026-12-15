package session

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
)

// e2ePluginName and the files below are the plugin the end-to-end test adds: a
// manifest, a command, a skill, a hook and one stdio MCP server whose program
// is in the plugin's own folder, so no image probe is needed.
const e2ePluginName = "acme-tools"

var e2ePluginFiles = map[string]string{
	".claude-plugin/plugin.json": `{"name":"acme-tools","description":"Acme helpers","version":"1.0.0"}` + "\n",
	"commands/hello.md":          "---\ndescription: Say hello\n---\nSay hello to the user.\n",
	"skills/greet/SKILL.md":      "---\nname: greet\ndescription: Greets the user\n---\nGreet the user by name.\n",
	"hooks/hooks.json":           `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"${CLAUDE_PLUGIN_ROOT}/hooks/start.sh"}]}]}}` + "\n",
	"hooks/start.sh":             "#!/bin/sh\necho started\n",
	".mcp.json":                  `{"mcpServers":{"tools":{"command":"${CLAUDE_PLUGIN_ROOT}/server.js","args":["--stdio"]}}}` + "\n",
	"server.js":                  "#!/usr/bin/env node\nprocess.stdin.resume();\n",
}

// e2eStore is a real store under t.TempDir() holding the plugin, added from a
// staged folder with the inventory the check builds (BuildPluginInventory), as
// Service.Add does. The fetch itself is covered in package library, whose
// Fetcher reads file:// only through an unexported test hook.
func e2eStore(t *testing.T) *library.Store {
	t.Helper()
	data := t.TempDir()
	store, err := library.Open(data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(data, library.DirName, "staging", "x", e2ePluginName)
	for p, body := range e2ePluginFiles {
		full := filepath.Join(staged, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o600)
		if strings.HasSuffix(p, ".sh") || strings.HasSuffix(p, ".js") {
			mode = 0o700
		}
		if err := os.WriteFile(full, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	inv, err := library.BuildPluginInventory(staged)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(library.Entry{Name: e2ePluginName, Kind: library.KindPlugin,
		Source:  library.Source{Type: "git", Repo: "https://github.com/o/r", Path: "plugins/" + e2ePluginName},
		Version: library.Version{Commit: strings.Repeat("c", 40), Inventory: &inv}}, staged, "test"); err != nil {
		t.Fatal(err)
	}
	return store
}

// keepE2E copies a session's folder and its argv to dir when CULIBOX_E2E_KEEP
// names one, for a run of the real agent over the same flags (never by default).
func keepE2E(t *testing.T, folder, tag string, argv []string) {
	t.Helper()
	keep := os.Getenv("CULIBOX_E2E_KEEP")
	if keep == "" {
		return
	}
	if !filepath.IsAbs(keep) {
		t.Fatalf("CULIBOX_E2E_KEEP must be an absolute path, got %q", keep)
	}
	dst := filepath.Join(keep, tag)
	err := filepath.WalkDir(folder, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(folder, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(argv)
	if err := os.WriteFile(filepath.Join(keep, tag+".argv.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A plugin from the store to a session's folder and the agent's flags, for an
// account that inherits the user's own config and one that does not.
func TestSpawnPluginEndToEnd(t *testing.T) {
	for _, c := range []struct {
		name string
		acct account.Resolved
	}{
		{"non-inheriting", workAccount(false)},
		{"inheriting", workAccount(true)},
	} {
		t.Run(c.name, func(t *testing.T) {
			store := e2eStore(t)
			r := libManager(t, "claude", c.acct, libBundles(), []config.LibraryPick{pick("plugin", e2ePluginName)})
			r.m.SetLibrary(library.SpawnHooks{Store: store, Folders: r.lib.sessions})
			s := r.spawn(t, "hello")
			argv := slices.Clone(r.boxes.lastArgv)
			folder := r.folder(s.ID)
			if len(s.BundleDrops) != 0 {
				t.Fatalf("drops = %+v", s.BundleDrops)
			}

			// The copy is byte-equal to the version folder, file for file.
			vdir, err := store.VersionDir(library.KindPlugin, e2ePluginName, strings.Repeat("c", 40))
			if err != nil {
				t.Fatal(err)
			}
			copyRoot := filepath.Join(folder, "plugins", e2ePluginName)
			n := 0
			if err := filepath.WalkDir(vdir, func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				rel, err := filepath.Rel(vdir, p)
				if err != nil {
					return err
				}
				want, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				if fix, ok := e2ePluginFiles[filepath.ToSlash(rel)]; !ok || string(want) != fix {
					t.Errorf("%s in the version folder is %q, fixture %q (known %v)", rel, want, fix, ok)
				}
				got, err := os.ReadFile(filepath.Join(copyRoot, rel))
				if err != nil || !bytes.Equal(got, want) || string(got) != e2ePluginFiles[filepath.ToSlash(rel)] {
					t.Errorf("%s copied as %q, %v", rel, got, err)
				}
				vi, err := d.Info()
				if err != nil {
					return err
				}
				ci, err := os.Stat(filepath.Join(copyRoot, rel))
				if err != nil {
					t.Errorf("%s: %v", rel, err)
				} else if ci.Mode().Perm() != vi.Mode().Perm() {
					t.Errorf("%s copied with mode %v, the version has %v", rel, ci.Mode().Perm(), vi.Mode().Perm())
				}
				n++
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if n != len(e2ePluginFiles) {
				t.Fatalf("version folder holds %d files, fixture has %d", n, len(e2ePluginFiles))
			}
			copied := 0
			_ = filepath.WalkDir(copyRoot, func(_ string, d fs.DirEntry, _ error) error {
				if d != nil && !d.IsDir() {
					copied++
				}
				return nil
			})
			if copied != n {
				t.Fatalf("the copy holds %d files, the version %d", copied, n)
			}

			// argv: --plugin-dir at the session's plugins folder before "--",
			// and the MCP flags stay strict.
			if count(argv, "--plugin-dir") != 1 || argAfter(argv, "--plugin-dir") != libDir(s.ID)+"/plugins" {
				t.Fatalf("argv = %q", argv)
			}
			if end := slices.Index(argv, "--"); end < 0 || slices.Index(argv, "--plugin-dir") > end {
				t.Fatalf("--plugin-dir is not before --: %q", argv)
			}
			if count(argv, "--strict-mcp-config") != 1 || argAfter(argv, "--mcp-config") != libDir(s.ID)+"/mcp.json" {
				t.Fatalf("the MCP flags: %q", argv)
			}

			// The MCP doc: the plugin's server under its own name, run from the
			// session's copy, with no pending folder anywhere.
			doc := r.readLibDoc(t, s.ID)
			root := libDir(s.ID) + "/plugins/" + e2ePluginName
			srv := doc["plugin_"+e2ePluginName+"_tools"]
			if srv == nil || srv["command"] != root+"/server.js" {
				t.Fatalf("doc = %v", doc)
			}
			if env, _ := srv["env"].(map[string]any); env["CLAUDE_PLUGIN_ROOT"] != root {
				t.Fatalf("env = %v", srv["env"])
			}
			raw := string(mustRead(t, filepath.Join(folder, "mcp.json")))
			if strings.Contains(raw, ".pending-") {
				t.Fatalf("the pending folder is in the config: %s", raw)
			}
			for _, a := range argv {
				if strings.Contains(a, ".pending-") {
					t.Fatalf("the pending folder is in argv: %q", argv)
				}
			}
			if (c.acct.InheritPersonal) != (doc["mine"] != nil) {
				t.Fatalf("inherit %v but the user's own server is %v", c.acct.InheritPersonal, doc["mine"])
			}

			// The start note names the plugin.
			if note := noteOf(t, argv); !strings.Contains(note, "plugin "+e2ePluginName+". "+libraryAskSentence) {
				t.Fatalf("note = %q", note)
			}

			// Nothing under the session folder is writable by group or others.
			if err := filepath.WalkDir(folder, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				info, err := d.Info()
				if err != nil {
					return err
				}
				if info.Mode().Perm()&0o022 != 0 {
					t.Errorf("%s is %v", p, info.Mode())
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			keepE2E(t, folder, c.name, argv)

			// Ending the session removes the folder.
			if err := r.m.Kill(s.ID); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				if _, err := os.Lstat(folder); os.IsNotExist(err) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the ended session's folder is still there")
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}
