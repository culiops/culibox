package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
)

// The files of the host's own Claude setup the end-to-end test copies from.
// The server's host name is a test name, and nothing here looks like a secret.
const (
	hcSkill     = "host-notes"
	hcPlugin    = "host-tools"
	hcServer    = "host-docs"
	hcServerURL = "https://docs.example.com/mcp"
	hcClaudeMD  = "# Host rules\nAnswer briefly.\n"
)

var hcSkillFiles = map[string]string{
	"SKILL.md":       "---\nname: host-notes\ndescription: Takes notes\n---\nTake notes.\n",
	"scripts/run.sh": "#!/bin/sh\necho notes\n",
	"reference.md":   "Reference text.\n",
}

var hcPluginFiles = map[string]string{
	".claude-plugin/plugin.json": `{"name":"host-tools","description":"Host helpers","version":"1.0.0"}` + "\n",
	"commands/hello.md":          "---\ndescription: Say hello\n---\nSay hello to the user.\n",
	"skills/greet/SKILL.md":      "---\nname: greet\ndescription: Greets the user\n---\nGreet the user by name.\n",
	"bin/helper.sh":              "#!/bin/sh\necho helper\n",
}

// hcHost is a fake home with a Claude setup in it: CLAUDE.md, a settings file
// with kept and unkept keys, two skills (one is never ticked), a plugin, and an
// MCP file with a url server and a stdio one.
type hcHost struct {
	home, source, data string
	bm                 *bundle.Manager
}

func newHCHost(t *testing.T) *hcHost {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &hcHost{home: filepath.Join(base, "home")}
	h.source = filepath.Join(h.home, ".claude")
	h.data = filepath.Join(h.home, ".local", "share", "culibox")
	t.Setenv("HOME", h.home)
	put := func(rel, body string, mode os.FileMode) {
		t.Helper()
		p := filepath.Join(h.home, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	modeOf := func(rel string) os.FileMode {
		if strings.HasSuffix(rel, ".sh") {
			return 0o755
		}
		return 0o644
	}
	put(".claude/CLAUDE.md", hcClaudeMD, 0o644)
	put(".claude/settings.json", `{"model":"opus","effortLevel":"high","hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo bye"}]}]},"env":{"HOST_ONLY":"1"},"enabledPlugins":{"host-tools@mk":true}}`, 0o644)
	for rel, body := range hcSkillFiles {
		put(".claude/skills/"+hcSkill+"/"+rel, body, modeOf(rel))
	}
	put(".claude/skills/never-ticked/SKILL.md", "---\nname: never-ticked\ndescription: Nobody clicks this\n---\nIdle.\n", 0o644)
	for rel, body := range hcPluginFiles {
		put(".claude/plugins/cache/mk/"+hcPlugin+"/1.0/"+rel, body, modeOf(rel))
	}
	put(".claude/plugins/installed_plugins.json", `{"version":2,"plugins":{"host-tools@mk":[{"scope":"user","installPath":"/x/plugins/cache/mk/host-tools/1.0","version":"1"}]}}`, 0o644)
	put(".claude/plugins/known_marketplaces.json", `{"mk":{"source":{"source":"github","repo":"o/r"},"installLocation":"/x"}}`, 0o644)
	put(".claude.json", `{"mcpServers":{"`+hcServer+`":{"type":"http","url":"`+hcServerURL+`"},"local-prog":{"command":"npx","args":["-y","some-pkg"]}}}`, 0o644)
	if err := os.MkdirAll(h.data, 0o700); err != nil {
		t.Fatal(err)
	}
	h.bm, err = bundle.New(bundle.Options{Source: h.source, Root: filepath.Join(base, "bundles"), MCPFile: filepath.Join(h.home, ".claude.json"),
		HostHome: h.home, ImportDeny: []string{h.data}, Prober: everythingResolves{}})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// snapshot is every file and folder of the home outside the data folder:
// mode, size, modification time and content hash.
func (h *hcHost) snapshot(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(h.home, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == h.data || strings.HasPrefix(p, h.data+string(filepath.Separator)) {
			return nil
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		sum := ""
		if fi.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			s := sha256.Sum256(b)
			sum = string(s[:])
		}
		out[p] = fi.Mode().String() + "|" + strconv.FormatInt(fi.Size(), 10) + "|" + fi.ModTime().String() + "|" + sum
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// hcMCPClient answers as a url MCP server and as a host that has no git
// repository: the probe's two requests, and nothing else is ever sent.
type hcMCPClient struct {
	mu    sync.Mutex
	hosts []string
}

func (c *hcMCPClient) RoundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.hosts = append(c.hosts, r.URL.Host)
	c.mu.Unlock()
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
		r.Body.Close()
	}
	h := http.Header{}
	if r.Method == http.MethodPost {
		h.Set("Content-Type", "application/json")
		return &http.Response{StatusCode: 200, Header: h, Request: r,
			Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`))}, nil
	}
	return &http.Response{StatusCode: 404, Header: h, Request: r, Body: io.NopCloser(strings.NewReader("not here"))}, nil
}

// sameTree fails unless every file of want is in got, byte- and mode-equal and
// with nothing more in got.
func sameTree(t *testing.T, want, got, label string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(want, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(want, p)
		if err != nil {
			return err
		}
		wb, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		gb, err := os.ReadFile(filepath.Join(got, rel))
		if err != nil || !bytes.Equal(wb, gb) {
			t.Errorf("%s: %s copied as %q, %v; the version has %q", label, rel, gb, err, wb)
		}
		wi, _ := d.Info()
		gi, err := os.Stat(filepath.Join(got, rel))
		if err != nil {
			t.Errorf("%s: %s: %v", label, rel, err)
		} else if gi.Mode().Perm() != wi.Mode().Perm() {
			t.Errorf("%s: %s copied with mode %v, the version has %v", label, rel, gi.Mode().Perm(), wi.Mode().Perm())
		}
		n++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	have := 0
	_ = filepath.WalkDir(got, func(_ string, d fs.DirEntry, _ error) error {
		if d != nil && !d.IsDir() {
			have++
		}
		return nil
	})
	if have != n {
		t.Errorf("%s: the copy holds %d files, the version %d", label, have, n)
	}
	return n
}

// readDirTexts is every file under dir as path -> text, for "is not in there".
func readDirTexts(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[p] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Something from this machine, added by the user's own clicks (list, check,
// add), reaches a session of an account that does not bring personal config,
// pinned; a session of an account that does gets CLAUDE.md and the kept
// settings and none of the skills, servers and plugins. The url server is
// checked through the real service with a fake transport: the address rules
// refuse a local server, so a real listener cannot stand in for it.
func TestSpawnHostCopyEndToEnd(t *testing.T) {
	h := newHCHost(t)
	before := h.snapshot(t)
	ctx := context.Background()

	store, err := library.Open(h.data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	transport := &hcMCPClient{}
	svc := library.NewService(store, library.Fetcher{TmpRoot: filepath.Join(h.data, library.DirName, "tmp")},
		func(string) *http.Client { return &http.Client{Transport: transport} }, h.data, time.Now)
	svc.SetHost(h.bm.HostSetup)
	shipped := len(store.List())

	// The list is a read: it stages and keeps nothing.
	list, err := svc.HostList()
	if err != nil {
		t.Fatal(err)
	}
	has := func(rows []library.HostRow, name string) bool {
		return slices.ContainsFunc(rows, func(r library.HostRow) bool { return r.Name == name && r.Reason == "" && !r.Taken })
	}
	if !has(list.Skills, hcSkill) || !has(list.Skills, "never-ticked") ||
		!slices.ContainsFunc(list.Plugins, func(r library.HostPluginRow) bool { return r.Name == hcPlugin && r.Reason == "" }) ||
		!slices.ContainsFunc(list.MCP, func(r library.HostMCPRow) bool { return r.Name == hcServer && r.Reason == "" }) ||
		!slices.ContainsFunc(list.MCP, func(r library.HostMCPRow) bool { return r.Name == "local-prog" && r.Reason != "" && r.Program }) {
		t.Fatalf("list = %+v", list)
	}
	assertNothingCopied := func(when string, staged bool) {
		t.Helper()
		if n := len(store.List()); n != shipped {
			t.Fatalf("%s: the Library holds %d entries, %d were shipped", when, n, shipped)
		}
		subs := []string{filepath.Join("versions", "skill"), filepath.Join("versions", "plugin")}
		if !staged {
			subs = append(subs, "staging")
		}
		for _, sub := range subs {
			if ents, err := os.ReadDir(filepath.Join(h.data, library.DirName, sub)); err == nil && len(ents) > 0 {
				t.Fatalf("%s: %s holds %d entries", when, sub, len(ents))
			}
		}
	}
	assertNothingCopied("after the list", false)
	if len(transport.hosts) != 0 {
		t.Fatalf("the list reached %v", transport.hosts)
	}

	// Each ticked item: check, then add. A check stages; only Add keeps.
	skillCheck, err := svc.CheckHost(ctx, library.KindSkill, hcSkill)
	if err != nil {
		t.Fatal(err)
	}
	pluginCheck, err := svc.CheckHost(ctx, library.KindPlugin, hcPlugin)
	if err != nil {
		t.Fatal(err)
	}
	mcpCheck, err := svc.CheckHost(ctx, library.KindMCP, hcServer)
	if err != nil {
		t.Fatal(err)
	}
	// A check keeps its copy in staging for 15 minutes; only Add stores it.
	assertNothingCopied("after the checks", true)
	if skillCheck.Source != library.SourceHost || pluginCheck.Source != library.SourceHost || len(skillCheck.Commit) != 64 || len(pluginCheck.Commit) != 64 {
		t.Fatalf("checks: skill %+v plugin %+v", skillCheck, pluginCheck)
	}
	if len(transport.hosts) == 0 || slices.ContainsFunc(transport.hosts, func(h string) bool { return h != "docs.example.com" }) {
		t.Fatalf("the url check reached %v", transport.hosts)
	}
	if _, err := svc.Add(ctx, skillCheck.Check, library.AddPick{Skills: []string{hcSkill}}, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Add(ctx, pluginCheck.Check, library.AddPick{Plugin: hcPlugin}, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Add(ctx, mcpCheck.Check, library.AddPick{Name: hcServer}, "test"); err != nil {
		t.Fatal(err)
	}

	// Exactly the three ticked items are in the Library: the skill nobody
	// ticked and the stdio server are not.
	if n := len(store.List()); n != shipped+3 {
		t.Fatalf("the Library holds %d entries, want %d", n, shipped+3)
	}
	if _, ok := store.Get(library.KindSkill, "never-ticked"); ok {
		t.Fatal("a skill nobody ticked was copied")
	}
	if _, ok := store.Get(library.KindMCP, "local-prog"); ok {
		t.Fatal("a stdio server was copied")
	}
	skillEntry, ok1 := store.Get(library.KindSkill, hcSkill)
	pluginEntry, ok2 := store.Get(library.KindPlugin, hcPlugin)
	mcpEntry, ok3 := store.Get(library.KindMCP, hcServer)
	if !ok1 || !ok2 || !ok3 {
		t.Fatalf("entries: %v %v %v", ok1, ok2, ok3)
	}
	for _, e := range []library.Entry{skillEntry, pluginEntry} {
		if e.Source.Type != library.SourceHost || e.Version.Inventory == nil || len(e.Version.Commit) != 64 || e.Version.Commit != library.HostDigest(*e.Version.Inventory) {
			t.Fatalf("%s %s is not pinned by its digest: %+v", e.Kind, e.Name, e)
		}
	}
	if skillEntry.Version.Commit != skillCheck.Commit || pluginEntry.Version.Commit != pluginCheck.Commit {
		t.Fatal("what was added is not what was checked")
	}
	if mcpEntry.Source.Type != "url" || mcpEntry.Source.URL != hcServerURL {
		t.Fatalf("server entry = %+v", mcpEntry)
	}

	skillDir, err := store.VersionDir(library.KindSkill, hcSkill, skillEntry.Version.Commit)
	if err != nil {
		t.Fatal(err)
	}
	pluginDir, err := store.VersionDir(library.KindPlugin, hcPlugin, pluginEntry.Version.Commit)
	if err != nil {
		t.Fatal(err)
	}
	picks := []config.LibraryPick{pick("skill", hcSkill), pick("plugin", hcPlugin), pick("mcp", hcServer)}

	newRig := func(acct account.Resolved, picks []config.LibraryPick) libRig {
		r := libManager(t, "claude", acct, nil, picks)
		r.m.SetBundles(bundle.NewProvider(h.bm))
		r.m.SetLibrary(library.SpawnHooks{Store: store, Folders: r.lib.sessions})
		return r
	}
	waitGone := func(folder string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Lstat(folder); os.IsNotExist(err) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("the ended session's folder is still there")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	t.Run("non-inheriting account, project turns them on", func(t *testing.T) {
		r := newRig(workAccount(false), picks)
		s := r.spawn(t, "hello")
		argv := slices.Clone(r.boxes.lastArgv)
		folder := r.folder(s.ID)
		if len(s.BundleDrops) != 0 {
			t.Fatalf("drops = %+v", s.BundleDrops)
		}

		// The skill and the plugin are the pinned versions, byte- and mode-equal.
		if n := sameTree(t, skillDir, filepath.Join(folder, ".claude", "skills", hcSkill), "skill"); n != len(hcSkillFiles) {
			t.Errorf("the skill has %d files, the fixture %d", n, len(hcSkillFiles))
		}
		if n := sameTree(t, pluginDir, filepath.Join(folder, "plugins", hcPlugin), "plugin"); n != len(hcPluginFiles) {
			t.Errorf("the plugin has %d files, the fixture %d", n, len(hcPluginFiles))
		}
		// Tied back to the host's own files, not only to the version folder:
		// the same bytes, and a run bit exactly where the host file had one
		// (the 0755 scripts).
		hostSide := func(kind, base string, files map[string]string) {
			t.Helper()
			for rel, body := range files {
				p := filepath.Join(base, filepath.FromSlash(rel))
				if got := mustRead(t, p); string(got) != body {
					t.Errorf("%s %s = %q, the host's was %q", kind, rel, got, body)
				}
				fi, err := os.Stat(p)
				if err != nil {
					t.Fatal(err)
				}
				host, err := os.Stat(filepath.Join(hostDirOf(h, kind), filepath.FromSlash(rel)))
				if err != nil {
					t.Fatal(err)
				}
				if run, hostRun := fi.Mode()&0o111 != 0, host.Mode()&0o111 != 0; run != hostRun || hostRun != strings.HasSuffix(rel, ".sh") {
					t.Errorf("%s %s: run bit %v (%v), the host's %v (%v)", kind, rel, run, fi.Mode(), hostRun, host.Mode())
				}
			}
		}
		hostSide("skill", filepath.Join(folder, ".claude", "skills", hcSkill), hcSkillFiles)
		hostSide("plugin", filepath.Join(folder, "plugins", hcPlugin), hcPluginFiles)

		// The flags: the skills folder by --add-dir, the plugins folder by --plugin-dir.
		if argAfter(argv, "--plugin-dir") != libDir(s.ID)+"/plugins" || count(argv, "--plugin-dir") != 1 {
			t.Fatalf("argv = %q", argv)
		}
		if argAfter(argv, "--add-dir") != libDir(s.ID) {
			t.Fatalf("argv = %q", argv)
		}
		if end := slices.Index(argv, "--"); end < 0 || slices.Index(argv, "--plugin-dir") > end || slices.Index(argv, "--add-dir") > end {
			t.Fatalf("a Library flag is not before --: %q", argv)
		}

		// The url server is in the session's MCP doc, with its address.
		doc := r.readLibDoc(t, s.ID)
		if srv := doc[hcServer]; srv == nil || srv["url"] != hcServerURL {
			t.Fatalf("doc = %v", doc)
		}
		if doc["local-prog"] != nil {
			t.Fatalf("the stdio server is in the doc: %v", doc)
		}
		if count(argv, "--strict-mcp-config") != 1 || argAfter(argv, "--mcp-config") != libDir(s.ID)+"/mcp.json" {
			t.Fatalf("the MCP flags: %q", argv)
		}

		// No bundle of the host's setup is mounted for this account.
		for _, m := range r.boxes.lastRO {
			if m.Box == bundle.BoxBundleDir || strings.HasSuffix(m.Box, "/CLAUDE.md") {
				t.Fatalf("a non-inheriting box mounts %+v", m)
			}
		}

		// Nothing in the session folder is writable by group or others.
		_ = filepath.WalkDir(folder, func(p string, d fs.DirEntry, err error) error {
			if err == nil {
				if info, err := d.Info(); err == nil && info.Mode().Perm()&0o022 != 0 {
					t.Errorf("%s is %v", p, info.Mode())
				}
			}
			return nil
		})

		if err := r.m.Kill(s.ID); err != nil {
			t.Fatal(err)
		}
		waitGone(folder)
	})

	t.Run("inheriting account brings CLAUDE.md and the kept settings only", func(t *testing.T) {
		// No project pick: whatever of the host's skills, servers and plugins
		// a box gets would show.
		r := newRig(account.DefaultResolved(""), nil)
		s := r.spawn(t, "hello")
		argv := slices.Clone(r.boxes.lastArgv)

		var bdir string
		for _, m := range r.boxes.lastRO {
			if m.Box == bundle.BoxBundleDir {
				bdir = m.Host
			}
			for _, bad := range []string{"/skills", "/plugins"} {
				if strings.Contains(m.Box, bad) || strings.Contains(m.Host, "/.claude"+bad) {
					t.Errorf("a mount reaches %+v", m)
				}
			}
		}
		if bdir == "" {
			t.Fatalf("no bundle mounted: %+v", r.boxes.lastRO)
		}
		if got := string(mustRead(t, filepath.Join(bdir, "CLAUDE.md"))); got != hcClaudeMD {
			t.Fatalf("CLAUDE.md = %q", got)
		}
		var st map[string]any
		if err := json.Unmarshal(mustRead(t, filepath.Join(bdir, "settings.json")), &st); err != nil {
			t.Fatal(err)
		}
		if st["model"] != "opus" || st["effortLevel"] != "high" {
			t.Fatalf("the kept settings are missing: %v", st)
		}
		for _, k := range []string{"hooks", "env", "enabledPlugins"} {
			if _, ok := st[k]; ok {
				t.Errorf("settings.json carries %q", k)
			}
		}
		for _, name := range []string{"skills", "plugins"} {
			if _, err := os.Lstat(filepath.Join(bdir, name)); err == nil {
				t.Errorf("the bundle holds a %s folder", name)
			}
		}
		for p, text := range readDirTexts(t, bdir) {
			for _, leak := range []string{hcSkill, hcPlugin, hcServer, "docs.example.com", "local-prog", "never-ticked", "Takes notes", "some-pkg"} {
				if strings.Contains(text, leak) || strings.Contains(p, leak) {
					t.Errorf("%s mentions %q", p, leak)
				}
			}
		}
		for _, f := range []string{"--plugin-dir", "--add-dir"} {
			if count(argv, f) != 0 {
				t.Errorf("argv has %s: %q", f, argv)
			}
		}
		if ents, err := os.ReadDir(r.folder(s.ID)); err == nil {
			for _, e := range ents {
				t.Errorf("the session's Library folder holds %s", e.Name())
			}
		}
	})

	// The whole run read the host's files and wrote none of them.
	after := h.snapshot(t)
	if len(after) != len(before) {
		t.Fatalf("the host's files: %d before, %d after", len(before), len(after))
	}
	for p, v := range before {
		if after[p] != v {
			t.Errorf("%s changed on the host", p)
		}
	}
}

// hostDirOf is the folder on the fake host the skill or the plugin was copied
// from.
func hostDirOf(h *hcHost, kind string) string {
	if kind == "plugin" {
		return filepath.Join(h.source, "plugins", "cache", "mk", hcPlugin, "1.0")
	}
	return filepath.Join(h.source, "skills", hcSkill)
}
