package library

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/bundle"
)

// hostEnv is a fake home with a Claude setup in it: the config folder, the
// MCP file beside it and a CuliBox data folder, and a bundle Manager over
// them the way the daemon builds one (ImportDeny holds the data folder).
type hostEnv struct {
	home, source, data, mcp string
	m                       *bundle.Manager
}

func newHostEnv(t *testing.T) *hostEnv {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &hostEnv{home: filepath.Join(base, "home")}
	e.source = filepath.Join(e.home, ".claude")
	e.data = filepath.Join(e.home, ".local", "share", "culibox")
	e.mcp = filepath.Join(e.home, ".claude.json")
	for _, d := range []string{e.source, filepath.Join(e.source, "skills"), e.data} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", e.home)
	e.m, err = bundle.New(bundle.Options{Source: e.source, Root: filepath.Join(base, "bundles"), MCPFile: e.mcp,
		HostHome: e.home, ImportDeny: []string{e.data}})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// write writes a file under the home (rel is slash, below home).
func (e *hostEnv) write(t *testing.T, rel, body string) string {
	t.Helper()
	p := filepath.Join(e.home, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// link makes the link rel (below home) pointing at target.
func (e *hostEnv) link(t *testing.T, rel, target string) {
	t.Helper()
	p := filepath.Join(e.home, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
}

func (e *hostEnv) skillItem(name string) HostItem {
	return HostItem{Kind: KindSkill, Name: name, Dir: filepath.Join(e.source, "skills", name),
		Path: "~/.claude/skills/" + name, Source: e.source, Guard: e.m.HostGuard()}
}

// stage is a staging folder that does not exist yet, as B3 passes one.
func stageFor(t *testing.T) string {
	return filepath.Join(t.TempDir(), "staging", "0123456789abcdef", "item")
}

const hostSkillMD = "---\nname: foo\ndescription: a skill\n---\nbody\n"

// stagedFiles is every path under dir with what it is: "f" a regular file,
// "x" an executable one, "l" a link, "o" anything else.
func stagedFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			out[filepath.ToSlash(rel)] = "l"
		case fi.Mode().IsRegular() && fi.Mode()&0o111 != 0:
			out[filepath.ToSlash(rel)] = "x"
		case fi.Mode().IsRegular():
			out[filepath.ToSlash(rel)] = "f"
		default:
			out[filepath.ToSlash(rel)] = "o"
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func invPaths(inv Inventory) []string {
	out := []string{}
	for _, f := range inv.Files {
		out = append(out, f.Path)
	}
	return out
}

// wantHostRefusal asserts err is a Refusal with code (and, for unsafe_content, the
// reason), and that nothing was staged.
func wantHostRefusal(t *testing.T, err error, code, reason, stageDir string) {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) {
		t.Fatalf("err = %v, want a %s refusal", err, code)
	}
	if r.Code != code || (reason != "" && r.reason != reason) {
		t.Fatalf("refusal = %s/%q (%s), want %s/%q", r.Code, r.reason, r.Text, code, reason)
	}
	if _, err := os.Lstat(stageDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a refused copy staged %s (%v)", stageDir, err)
	}
}

func TestCopyHostSkillFollowsLinkWithinCaps(t *testing.T) {
	e := newHostEnv(t)
	e.write(t, "code/shared/a.md", "shared text\n")
	if p := e.write(t, "code/shared/sub/b.sh", "#!/bin/sh\necho hi\n"); os.Chmod(p, 0o755) != nil {
		t.Fatal("chmod")
	}
	e.write(t, "notes/one.md", "one\n")
	e.write(t, ".claude/skills/foo/SKILL.md", hostSkillMD)
	e.link(t, ".claude/skills/foo/ref", filepath.Join(e.home, "code", "shared"))
	e.link(t, ".claude/skills/foo/one.md", "../../../notes/one.md")
	e.write(t, ".claude/skills/foo/.git/config", "[remote \"origin\"]\n\turl = https://example.com/r.git\n")
	e.write(t, "code/bar/SKILL.md", "---\nname: bar\ndescription: d\n---\n")
	e.link(t, ".claude/skills/bar", filepath.Join(e.home, "code", "bar"))

	dst := stageFor(t)
	inv, err := CopyFromHost(e.skillItem("foo"), dst, DefaultLimits())
	if err != nil {
		t.Fatalf("CopyFromHost: %v", err)
	}
	want := map[string]string{"SKILL.md": "f", "one.md": "f", "ref/a.md": "f", "ref/sub/b.sh": "x"}
	if got := stagedFiles(t, dst); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("staged = %v, want %v (contents, never links, never .git)", got, want)
	}
	if got := invPaths(inv); strings.Join(got, ",") != "SKILL.md,one.md,ref/a.md,ref/sub/b.sh" {
		t.Fatalf("inventory files = %v", got)
	}
	if strings.Join(inv.Scripts, ",") != "ref/sub/b.sh" {
		t.Fatalf("scripts = %v", inv.Scripts)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "one.md")); string(b) != "one\n" {
		t.Fatalf("one.md = %q, want the link target's contents", b)
	}

	// A skill folder that is itself a link inside the home is listed and copied.
	setup := e.m.HostSetup()
	var bar *bundle.HostSkill
	for i := range setup.Skills {
		if setup.Skills[i].Name == "bar" {
			bar = &setup.Skills[i]
		}
	}
	if bar == nil || !bar.Link || bar.Refused != "" || bar.Path != "~/.claude/skills/bar" {
		t.Fatalf("bar listed as %+v, want a copyable link", bar)
	}
	if _, err := CopyFromHost(e.skillItem("bar"), stageFor(t), DefaultLimits()); err != nil {
		t.Fatalf("CopyFromHost(bar): %v", err)
	}

	// The caps: files per skill, bytes per file, and the walk's depth.
	lim := DefaultLimits()
	lim.SkillFiles = 3
	dst = stageFor(t)
	_, err = CopyFromHost(e.skillItem("foo"), dst, lim)
	wantHostRefusal(t, err, "too_large", "", dst)
	lim = DefaultLimits()
	lim.FileBytes = 8
	dst = stageFor(t)
	_, err = CopyFromHost(e.skillItem("foo"), dst, lim)
	wantHostRefusal(t, err, "too_large", "", dst)
	lim = DefaultLimits()
	lim.SkillBytes = 20
	dst = stageFor(t)
	_, err = CopyFromHost(e.skillItem("foo"), dst, lim)
	wantHostRefusal(t, err, "too_large", "", dst)

	e.write(t, ".claude/skills/deep/SKILL.md", hostSkillMD)
	e.write(t, ".claude/skills/deep/1/2/3/4/5/6/7/8/9/x.md", "deep\n")
	dst = stageFor(t)
	if _, err := CopyFromHost(e.skillItem("deep"), dst, DefaultLimits()); !errors.Is(err, ErrHostTooDeep) {
		t.Fatalf("a tree past the depth cap: err = %v, want ErrHostTooDeep", err)
	}

	// A folder with no SKILL.md is no skill.
	e.write(t, ".claude/skills/none/README.md", "x\n")
	dst = stageFor(t)
	_, err = CopyFromHost(e.skillItem("none"), dst, DefaultLimits())
	wantHostRefusal(t, err, "no_skill", "", dst)
	for _, s := range e.m.HostSetup().Skills {
		if s.Name == "none" {
			t.Fatal("a folder with no SKILL.md is listed as a skill")
		}
	}
}

func TestCopyHostSkillRefusesHomeLink(t *testing.T) {
	e := newHostEnv(t)
	for name, target := range map[string]string{
		"home":   e.home,
		"config": e.source,
		"root":   "/",
	} {
		t.Run(name, func(t *testing.T) {
			sk := "s-" + name
			e.write(t, ".claude/skills/"+sk+"/SKILL.md", hostSkillMD)
			e.link(t, ".claude/skills/"+sk+"/all", target)
			dst := stageFor(t)
			_, err := CopyFromHost(e.skillItem(sk), dst, DefaultLimits())
			wantHostRefusal(t, err, "unsafe_content", reasonSymlink, dst)
		})
	}
}

func TestCopyHostSkillRefusesCredentialLink(t *testing.T) {
	e := newHostEnv(t)
	e.write(t, ".aws/credentials", "[default]\n")
	e.write(t, ".ssh/id_x", "key\n")
	e.write(t, ".config/gh/hosts.yml", "x\n")
	e.write(t, ".config/other/ok.md", "x\n")
	e.write(t, ".local/share/culibox/state.json", "{}\n")
	e.write(t, ".claude/settings.json", "{}\n")
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "x.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"aws-folder":       filepath.Join(e.home, ".aws"),
		"aws-file":         filepath.Join(e.home, ".aws", "credentials"),
		"ssh":              filepath.Join(e.home, ".ssh", "id_x"),
		"holds-gh":         filepath.Join(e.home, ".config"),
		"gh":               filepath.Join(e.home, ".config", "gh"),
		"data-dir":         e.data,
		"data-file":        filepath.Join(e.data, "state.json"),
		"holds-data-dir":   filepath.Join(e.home, ".local"),
		"settings":         filepath.Join(e.source, "settings.json"),
		"outside-home":     outside,
		"outside-home-doc": filepath.Join(outside, "x.md"),
	}
	for name, target := range cases {
		t.Run(name, func(t *testing.T) {
			sk := "n-" + name
			e.write(t, ".claude/skills/"+sk+"/SKILL.md", hostSkillMD)
			e.link(t, ".claude/skills/"+sk+"/x", target)
			dst := stageFor(t)
			_, err := CopyFromHost(e.skillItem(sk), dst, DefaultLimits())
			wantHostRefusal(t, err, "unsafe_content", reasonSymlink, dst)
		})
	}

	// A link one level deeper is held to the same rule.
	e.write(t, "code/mid/SKILL.md", hostSkillMD)
	e.link(t, "code/mid/creds", filepath.Join(e.home, ".aws"))
	e.link(t, ".claude/skills/mid", filepath.Join(e.home, "code", "mid"))
	dst := stageFor(t)
	_, err := CopyFromHost(e.skillItem("mid"), dst, DefaultLimits())
	wantHostRefusal(t, err, "unsafe_content", reasonSymlink, dst)

	// A link a sibling folder in the home may take is fine.
	e.write(t, ".claude/skills/fine/SKILL.md", hostSkillMD)
	e.link(t, ".claude/skills/fine/x", filepath.Join(e.home, ".config", "other"))
	if _, err := CopyFromHost(e.skillItem("fine"), stageFor(t), DefaultLimits()); err != nil {
		t.Fatalf("a link to an ordinary home folder: %v", err)
	}

	// A skill folder that is itself such a link is listed refused, nothing
	// under it read, and the copy refuses it too.
	e.write(t, ".aws/sk/SKILL.md", hostSkillMD)
	e.link(t, ".claude/skills/top", filepath.Join(e.home, ".aws", "sk"))
	e.write(t, "elsewhere/SKILL.md", hostSkillMD)
	e.link(t, ".claude/skills/away", outside)
	if err := os.WriteFile(filepath.Join(outside, "SKILL.md"), []byte(hostSkillMD), 0o644); err != nil {
		t.Fatal(err)
	}
	listed := map[string]bundle.HostSkill{}
	for _, s := range e.m.HostSetup().Skills {
		listed[s.Name] = s
	}
	for _, n := range []string{"top", "away"} {
		if s, ok := listed[n]; !ok || s.Refused == "" || !s.Link {
			t.Fatalf("%s listed as %+v (%v), want a refused link", n, s, ok)
		}
		dst := stageFor(t)
		_, err := CopyFromHost(e.skillItem(n), dst, DefaultLimits())
		// The copy refuses it with the reason the list shows for the row.
		if !errors.Is(err, ErrHostRefusedPlace) || !strings.HasSuffix(err.Error(), listed[n].Refused) {
			t.Fatalf("%s: err = %v, want ErrHostRefusedPlace ending in %q", n, err, listed[n].Refused)
		}
		if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s: staged %s", n, dst)
		}
	}
	if s := listed["fine"]; s.Refused != "" || s.Link {
		t.Fatalf("fine listed as %+v", s)
	}

	// A guard-less item copies nothing.
	it := e.skillItem("fine")
	it.Guard = nil
	dst = stageFor(t)
	_, err = CopyFromHost(it, dst, DefaultLimits())
	wantHostRefusal(t, err, "unsafe_content", reasonSymlink, dst)
}

// plugins writes installed_plugins.json and known_marketplaces.json.
func (e *hostEnv) plugins(t *testing.T, installed, known string) {
	t.Helper()
	e.write(t, ".claude/plugins/installed_plugins.json", installed)
	e.write(t, ".claude/plugins/known_marketplaces.json", known)
	if err := os.MkdirAll(filepath.Join(e.source, "plugins", "cache"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func installed(entries map[string]string) string {
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf(`%q:[{"scope":"user","installPath":%q,"version":"1"}]`, k, entries[k]))
	}
	return `{"version":2,"plugins":{` + strings.Join(parts, ",") + `}}`
}

const knownClean = `{"mk":{"source":{"source":"github","repo":"o/r"},"installLocation":"/x"}}`

func (e *hostEnv) pluginItem(t *testing.T, name string) HostItem {
	t.Helper()
	for _, p := range e.m.HostSetup().Plugins {
		if p.Name == name {
			if p.Refused != "" {
				t.Fatalf("plugin %s refused: %s", name, p.Refused)
			}
			return HostItem{Kind: KindPlugin, Name: p.Name, Dir: p.Dir, Path: p.Path, Source: e.source, Market: p.Market, Guard: e.m.HostGuard()}
		}
	}
	t.Fatalf("plugin %s not listed", name)
	return HostItem{}
}

func TestCopyHostPluginDropsGit(t *testing.T) {
	e := newHostEnv(t)
	// Recorded under another account's config folder: rebased onto ours.
	e.plugins(t, installed(map[string]string{
		"plug@mk": "/elsewhere/accounts/a/claude/plugins/cache/mk/plug/1.0",
		"leak@mk": filepath.Join(e.source, "plugins", "cache", "mk", "leak", "1.0"),
	}), knownClean)
	pd := ".claude/plugins/cache/mk/plug/1.0/"
	e.write(t, pd+".claude-plugin/plugin.json", `{"name":"plug","description":"A plugin"}`)
	e.write(t, pd+"skills/s/SKILL.md", "---\nname: s\ndescription: d\n---\n")
	e.write(t, pd+"README.md", "read me\n")
	e.link(t, pd+"AGENTS.md", "README.md")
	e.write(t, pd+".git/config", "[remote \"origin\"]\n\turl = https://example.com/r.git\n")
	e.write(t, pd+"skills/s/.git", "gitdir: ../../.git/modules/s\n")
	e.write(t, pd+"sub/.GIT/HEAD", "ref: refs/heads/main\n")

	it := e.pluginItem(t, "plug")
	if it.Market != "mk" || it.Path != "~/.claude/plugins/cache/mk/plug/1.0" {
		t.Fatalf("plug listed as %+v", it)
	}
	dst := stageFor(t)
	inv, err := CopyFromHost(it, dst, DefaultLimits())
	if err != nil {
		t.Fatalf("CopyFromHost: %v", err)
	}
	want := map[string]string{".claude-plugin/plugin.json": "f", "AGENTS.md": "f", "README.md": "f", "skills/s/SKILL.md": "f"}
	if got := stagedFiles(t, dst); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("staged = %v, want %v (no .git, links as contents)", got, want)
	}
	if inv.Plugin == nil || len(inv.Plugin.Skills) != 1 {
		t.Fatalf("plugin inventory = %+v", inv.Plugin)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "AGENTS.md")); string(b) != "read me\n" {
		t.Fatalf("AGENTS.md = %q", b)
	}

	// A link that leaves the plugin refuses the whole plugin.
	ld := ".claude/plugins/cache/mk/leak/1.0/"
	e.write(t, ld+"README.md", "x\n")
	e.write(t, ".claude/plugins/cache/mk/leak/0.9/secret.md", "old\n")
	e.link(t, ld+"old", "../0.9/secret.md")
	dst = stageFor(t)
	_, err = CopyFromHost(e.pluginItem(t, "leak"), dst, DefaultLimits())
	wantHostRefusal(t, err, "unsafe_content", reasonSymlink, dst)

	// The plugin caps.
	lim := DefaultLimits()
	lim.PluginFiles = 2
	dst = stageFor(t)
	_, err = CopyFromHost(it, dst, lim)
	wantHostRefusal(t, err, "too_large", "", dst)
}

func TestCopyHostPluginRefusesCredentialURL(t *testing.T) {
	e := newHostEnv(t)
	cred := "https://" + "user:" + "s3cr" + "et@git.example.com/o/r.git"
	e.plugins(t, installed(map[string]string{
		"inmcp@mk":   "/x/plugins/cache/mk/inmcp/1",
		"clean@mk":   "/x/plugins/cache/mk/clean/1",
		"viamkt@bad": "/x/plugins/cache/bad/viamkt/1",
	}), `{"mk":{"source":{"source":"git","url":"https://git.example.com/o/r.git"}},
	      "bad":{"source":{"source":"git","url":"`+cred+`"}}}`)
	e.write(t, ".claude/plugins/cache/mk/inmcp/1/.claude-plugin/plugin.json", `{"name":"inmcp"}`)
	e.write(t, ".claude/plugins/cache/mk/inmcp/1/deep/x.json", `{"remote":"`+cred+`"}`)
	e.write(t, ".claude/plugins/cache/mk/clean/1/.claude-plugin/plugin.json", `{"name":"clean"}`)
	e.write(t, ".claude/plugins/cache/bad/viamkt/1/.claude-plugin/plugin.json", `{"name":"viamkt"}`)

	for _, n := range []string{"inmcp", "viamkt"} {
		dst := stageFor(t)
		if _, err := CopyFromHost(e.pluginItem(t, n), dst, DefaultLimits()); !errors.Is(err, ErrHostCredentialURL) {
			t.Fatalf("%s: err = %v, want ErrHostCredentialURL", n, err)
		}
		if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s: a refused copy staged %s", n, dst)
		}
	}
	// Another marketplace's credentialed row does not refuse this plugin.
	if _, err := CopyFromHost(e.pluginItem(t, "clean"), stageFor(t), DefaultLimits()); err != nil {
		t.Fatalf("clean: %v", err)
	}
	// An escaped spelling is still found.
	e.write(t, ".claude/plugins/cache/mk/clean/1/x.json", `{"u":"https:\/\/tok@h.example.com"}`)
	if _, err := CopyFromHost(e.pluginItem(t, "clean"), stageFor(t), DefaultLimits()); !errors.Is(err, ErrHostCredentialURL) {
		t.Fatalf("escaped url: err = %v, want ErrHostCredentialURL", err)
	}
}

func TestCopyHostPluginRefusesInstallPathOutsideCache(t *testing.T) {
	e := newHostEnv(t)
	e.write(t, "elsewhere/p/.claude-plugin/plugin.json", `{"name":"b"}`)
	e.plugins(t, installed(map[string]string{
		"a@mk": "/opt/plugins/a",
		"b@mk": "/x/plugins/cache/mk/b/1",
		"c@mk": "/x/plugins/cache/mk/.git/c",
		"d@mk": "/x/plugins/cache/mk/d/1",
		"e@mk": "plugins/cache/mk/d/1",
		"f@mk": "/x/plugins/cache/",
	}), knownClean)
	e.link(t, ".claude/plugins/cache/mk/b/1", filepath.Join(e.home, "elsewhere", "p"))
	e.write(t, ".claude/plugins/cache/mk/d/1/.claude-plugin/plugin.json", `{"name":"d"}`)

	got := map[string]bundle.HostPlugin{}
	for _, p := range e.m.HostSetup().Plugins {
		got[p.Name] = p
	}
	for _, n := range []string{"a", "b", "c", "e", "f"} {
		if p, ok := got[n]; !ok || p.Refused != bundle.ReasonHostPluginPath || p.Dir != "" {
			t.Fatalf("%s listed as %+v (%v), want refused", n, p, ok)
		}
	}
	if p := got["d"]; p.Refused != "" || p.Dir != filepath.Join(e.source, "plugins", "cache", "mk", "d", "1") {
		t.Fatalf("d listed as %+v", p)
	}
	// The copy checks again: a folder outside the cache is refused.
	for _, dir := range []string{
		filepath.Join(e.home, "elsewhere", "p"),
		filepath.Join(e.source, "plugins", "cache", "mk", "b", "1"),
		filepath.Join(e.source, "plugins", "cache"),
	} {
		dst := stageFor(t)
		it := HostItem{Kind: KindPlugin, Name: "b", Dir: dir, Source: e.source, Market: "mk", Guard: e.m.HostGuard()}
		if _, err := CopyFromHost(it, dst, DefaultLimits()); !errors.Is(err, ErrHostInstallPath) {
			t.Fatalf("%s: err = %v, want ErrHostInstallPath", dir, err)
		}
	}
	if _, err := CopyFromHost(e.pluginItem(t, "d"), stageFor(t), DefaultLimits()); err != nil {
		t.Fatalf("d: %v", err)
	}
}

func TestCopyHostMCPURLOnly(t *testing.T) {
	e := newHostEnv(t)
	e.write(t, ".claude.json", `{"tips":1,"mcpServers":{
		"web":   {"type":"http","url":"https://mcp.example.com/mcp"},
		"plain": {"url":"https://mcp2.example.com/"},
		"hdr":   {"type":"http","url":"https://h.example.com/","headers":{"X-Team":"blue-team-value"}},
		"empty": {"url":"https://e.example.com/","headers":{}},
		"sse":   {"type":"sse","url":"https://s.example.com/sse"},
		"local": {"command":"npx","args":["-y","pkg"]},
		"cred":  {"url":"https://`+"u:"+"pw"+`@c.example.com/"},
		"envy":  {"command":"node","env":{"K":"env-value-here"}},
		"addr":  {"url":"http://100.64.0.7:8080/mcp"}
	}}`)
	got := map[string]bundle.HostMCP{}
	for _, s := range e.m.HostSetup().MCP {
		got[s.Name] = s
		if txt := fmt.Sprintf("%+v", s); strings.Contains(txt, "blue-team-value") || strings.Contains(txt, "env-value-here") || strings.Contains(txt, "pw@") {
			t.Fatalf("a value leaked into the list: %s", txt)
		}
	}
	want := map[string]bundle.HostMCP{
		"web":   {Name: "web", URL: "https://mcp.example.com/mcp", Tickable: true},
		"plain": {Name: "plain", URL: "https://mcp2.example.com/", Tickable: true},
		"empty": {Name: "empty", URL: "https://e.example.com/", Tickable: true},
		"sse":   {Name: "sse", OtherType: true},
		"local": {Name: "local", Program: true},
		"addr":  {Name: "addr", URL: "http://100.64.0.7:8080/mcp", Tickable: true},
	}
	for n, w := range want {
		if got[n] != w {
			t.Fatalf("%s = %+v, want %+v", n, got[n], w)
		}
	}
	for _, n := range []string{"cred", "envy", "hdr"} {
		if s := got[n]; s.Reason == "" || s.Tickable || s.URL != "" {
			t.Fatalf("%s = %+v, want refused with MCPRejectReason's words", n, s)
		}
	}
	if !got["hdr"].Headers || got["hdr"].OtherType || got["web"].Headers || got["empty"].Headers || got["cred"].OtherType {
		t.Fatalf("headers/type flags: hdr %+v web %+v empty %+v cred %+v", got["hdr"], got["web"], got["empty"], got["cred"])
	}
	if !got["cred"].URLSecret || got["web"].URLSecret || got["hdr"].URLSecret {
		t.Fatalf("url secret flags: cred %+v web %+v hdr %+v", got["cred"], got["web"], got["hdr"])
	}
	if !got["envy"].Program || got["cred"].Program {
		t.Fatalf("program flags: envy %+v, cred %+v", got["envy"], got["cred"])
	}
	if len(got) != 9 {
		t.Fatalf("listed %d servers, want 9: %v", len(got), got)
	}

	// MCP servers are not copied: the url goes through 1a's check (R9).
	dst := stageFor(t)
	if _, err := CopyFromHost(HostItem{Kind: KindMCP, Name: "web"}, dst, DefaultLimits()); !errors.Is(err, ErrHostKind) {
		t.Fatalf("mcp: err = %v, want ErrHostKind", err)
	}
	if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("an mcp copy staged something")
	}
}

// treeState is every path under root with its mode, mtime, size and either
// its content hash or its link target.
func treeState(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		v := fmt.Sprintf("%v|%d|%d", fi.Mode(), fi.ModTime().UnixNano(), fi.Size())
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			tgt, _ := os.Readlink(p)
			v += "|->" + tgt
		case fi.Mode().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(b)
			v += "|" + hex.EncodeToString(sum[:])
		}
		out[p] = v
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCopyHostNeverWritesSource(t *testing.T) {
	e := newHostEnv(t)
	e.write(t, ".claude/skills/foo/SKILL.md", hostSkillMD)
	p := e.write(t, ".claude/skills/foo/run.sh", "#!/bin/sh\n")
	if err := os.Chmod(p, 0o750); err != nil {
		t.Fatal(err)
	}
	e.write(t, "code/shared/a.md", "a\n")
	e.link(t, ".claude/skills/foo/ref", filepath.Join(e.home, "code", "shared"))
	e.write(t, ".claude/skills/foo/.git/config", "x\n")
	if err := os.Chmod(filepath.Join(e.source, "skills", "foo", "SKILL.md"), 0o400); err != nil {
		t.Fatal(err)
	}
	e.plugins(t, installed(map[string]string{"plug@mk": "/x/plugins/cache/mk/plug/1"}), knownClean)
	pd := ".claude/plugins/cache/mk/plug/1/"
	e.write(t, pd+".claude-plugin/plugin.json", `{"name":"plug"}`)
	e.write(t, pd+"README.md", "r\n")
	e.link(t, pd+"AGENTS.md", "README.md")
	e.write(t, pd+".git/config", "x\n")

	before := treeState(t, e.home)
	if _, err := CopyFromHost(e.skillItem("foo"), stageFor(t), DefaultLimits()); err != nil {
		t.Fatalf("skill: %v", err)
	}
	if _, err := CopyFromHost(e.pluginItem(t, "plug"), stageFor(t), DefaultLimits()); err != nil {
		t.Fatalf("plugin: %v", err)
	}
	_ = e.m.HostSetup()
	after := treeState(t, e.home)
	if fmt.Sprint(before) != fmt.Sprint(after) {
		for k, v := range before {
			if after[k] != v {
				t.Errorf("%s: %s -> %s", k, v, after[k])
			}
		}
		for k := range after {
			if _, ok := before[k]; !ok {
				t.Errorf("%s: added", k)
			}
		}
		t.Fatal("the copy changed the source tree")
	}
}

func TestCopyHostDigestDeterministic(t *testing.T) {
	e := newHostEnv(t)
	files := []struct{ rel, body string }{
		{"SKILL.md", "---\nname: foo\ndescription: d\nzeta: 1\nalpha: 2\nallowed-tools: Bash\n---\nbody\n"},
		{"b/run.sh", "#!/bin/sh\n"},
		{"a/tool.py", "print(1)\n"},
		{"c/z.md", "z\n"},
		{"c/a.md", "a\n"},
		{"bin.dat", "\x00\x01"},
	}
	for i := range files {
		e.write(t, ".claude/skills/one/"+files[i].rel, files[i].body)
	}
	for i := len(files) - 1; i >= 0; i-- { // the other order on disk
		e.write(t, ".claude/skills/two/"+files[i].rel, files[i].body)
	}
	digest := func(it HostItem) string {
		t.Helper()
		inv, err := CopyFromHost(it, stageFor(t), DefaultLimits())
		if err != nil {
			t.Fatalf("CopyFromHost: %v", err)
		}
		return HostDigest(inv)
	}
	d1, d2, d3 := digest(e.skillItem("one")), digest(e.skillItem("one")), digest(e.skillItem("two"))
	if d1 != d2 || d1 != d3 {
		t.Fatalf("skill digests differ: %s %s %s", d1, d2, d3)
	}

	e.plugins(t, installed(map[string]string{"p@mk": "/x/plugins/cache/mk/p/1", "q@mk": "/x/plugins/cache/mk/q/1"}), knownClean)
	pfiles := []struct{ rel, body string }{
		{".claude-plugin/plugin.json", `{"name":"p","description":"d"}`},
		{"hooks/hooks.json", `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"b.sh"}]},{"matcher":"Edit","hooks":[{"type":"command","command":"a.sh"}]}],"Stop":[{"hooks":[{"type":"command","command":"s.sh"}]}]}}`},
		{"skills/z/SKILL.md", "---\nname: z\ndescription: d\n---\n"},
		{"skills/a/SKILL.md", "---\nname: a\ndescription: d\nhooks: x\n---\n"},
		{"commands/c.md", "---\ndescription: d\nallowed-tools: Bash\n---\n"},
		{"scripts/b.sh", "#!/bin/sh\n"},
		{"scripts/a.sh", "#!/bin/sh\n"},
	}
	for i := range pfiles {
		e.write(t, ".claude/plugins/cache/mk/p/1/"+pfiles[i].rel, pfiles[i].body)
	}
	for i := len(pfiles) - 1; i >= 0; i-- {
		e.write(t, ".claude/plugins/cache/mk/q/1/"+pfiles[i].rel, pfiles[i].body)
	}
	p1, p2, p3 := digest(e.pluginItem(t, "p")), digest(e.pluginItem(t, "p")), digest(e.pluginItem(t, "q"))
	if p1 != p2 || p1 != p3 {
		t.Fatalf("plugin digests differ: %s %s %s", p1, p2, p3)
	}
	if p1 == d1 {
		t.Fatal("a skill and a plugin share a digest")
	}
}

// Review fix #1: the copy takes no folder but <Source>/skills/<name>, and the
// folder it starts from is held to the guard even when no link leads there.
func TestCopyHostSkillRefusesDirOutsideSkills(t *testing.T) {
	e := newHostEnv(t)
	e.write(t, ".aws/SKILL.md", hostSkillMD)
	e.write(t, ".aws/credentials", "[default]\n")
	e.write(t, ".aws/skills/x/SKILL.md", hostSkillMD)
	e.write(t, "../skills/x/SKILL.md", hostSkillMD) // beside the home, not in it
	g := e.m.HostGuard()
	for name, it := range map[string]HostItem{
		"plain":   {Kind: KindSkill, Dir: filepath.Join(e.home, ".aws"), Source: e.source, Guard: g},
		"dotdot":  {Kind: KindSkill, Dir: e.source + "/skills/../../.aws", Source: e.source, Guard: g},
		"nosrc":   {Kind: KindSkill, Dir: filepath.Join(e.home, ".aws"), Guard: g},
		"skills":  {Kind: KindSkill, Dir: filepath.Join(e.source, "skills"), Source: e.source, Guard: g},
		"denied":  {Kind: KindSkill, Dir: filepath.Join(e.home, ".aws", "skills", "x"), Source: filepath.Join(e.home, ".aws"), Guard: g},
		"outside": {Kind: KindSkill, Dir: filepath.Join(e.home, "..", "skills", "x"), Source: filepath.Join(e.home, ".."), Guard: g},
	} {
		t.Run(name, func(t *testing.T) {
			dst := stageFor(t)
			_, err := CopyFromHost(it, dst, DefaultLimits())
			var r *Refusal
			switch name {
			case "denied", "outside": // spelled right: the guard refuses where it resolves
				if !errors.Is(err, ErrHostRefusedPlace) {
					t.Fatalf("err = %v, want ErrHostRefusedPlace", err)
				}
				if name == "outside" && !strings.HasSuffix(err.Error(), bundle.ReasonImportOutsideHome) {
					t.Fatalf("err = %v, want the list's reason %q", err, bundle.ReasonImportOutsideHome)
				}
			default:
				if !errors.As(err, &r) || r.Code != "unsafe_content" || r.reason != reasonEscape {
					t.Fatalf("err = %v, want a reasonEscape refusal", err)
				}
			}
			if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("staged %s", dst)
			}
		})
	}
}

// Review fix #2: a hard link to a credential file is the credential file.
func TestCopyHostSkillRefusesHardLinkToDenyFile(t *testing.T) {
	e := newHostEnv(t)
	cred := e.write(t, ".claude/.credentials.json", `{"k":"v"}`)
	e.write(t, ".claude/skills/h/SKILL.md", hostSkillMD)
	if err := os.Link(cred, filepath.Join(e.source, "skills", "h", "creds.json")); err != nil {
		t.Fatal(err)
	}
	dst := stageFor(t)
	_, err := CopyFromHost(e.skillItem("h"), dst, DefaultLimits())
	wantHostRefusal(t, err, "unsafe_content", reasonSymlink, dst)
}

// Review fix #4: a .json that is not valid json is "could not be read", not a
// credential, unless its raw bytes hold a credentialed url.
func TestCopyHostPluginInvalidJSON(t *testing.T) {
	e := newHostEnv(t)
	e.plugins(t, installed(map[string]string{"c@mk": "/x/plugins/cache/mk/c/1", "u@mk": "/x/plugins/cache/mk/u/1"}), knownClean)
	e.write(t, ".claude/plugins/cache/mk/c/1/tsconfig.json", "{\n  // comment\n  \"strict\": true\n}\n")
	e.write(t, ".claude/plugins/cache/mk/u/1/x.json", "{ // c\n \"u\": \"https://"+"tok"+"@h.example.com/\"}\n")
	dst := stageFor(t)
	_, err := CopyFromHost(e.pluginItem(t, "c"), dst, DefaultLimits())
	wantHostRefusal(t, err, "unsafe_content", reasonPluginJSON, dst)
	dst = stageFor(t)
	if _, err := CopyFromHost(e.pluginItem(t, "u"), dst, DefaultLimits()); !errors.Is(err, ErrHostCredentialURL) {
		t.Fatalf("err = %v, want ErrHostCredentialURL", err)
	}
}

// Review fix #6c: an installPath naming a whole marketplace folder is refused.
func TestCopyHostPluginRefusesMarketplaceFolder(t *testing.T) {
	e := newHostEnv(t)
	e.plugins(t, installed(map[string]string{"m@mk": "/x/plugins/cache/mk"}), knownClean)
	e.write(t, ".claude/plugins/cache/mk/p/1/.claude-plugin/plugin.json", `{"name":"p"}`)
	for _, p := range e.m.HostSetup().Plugins {
		if p.Name == "m" && (p.Refused != bundle.ReasonHostPluginPath || p.Dir != "") {
			t.Fatalf("m listed as %+v, want refused", p)
		}
	}
	it := HostItem{Kind: KindPlugin, Name: "m", Dir: filepath.Join(e.source, "plugins", "cache", "mk"), Source: e.source, Market: "mk", Guard: e.m.HostGuard()}
	if _, err := CopyFromHost(it, stageFor(t), DefaultLimits()); !errors.Is(err, ErrHostInstallPath) {
		t.Fatalf("err = %v, want ErrHostInstallPath", err)
	}
}

// A plugin file hard-linked to a credential file is the credential file; a
// plugin item without a guard copies nothing.
func TestCopyHostPluginRefusesHardLinkToDenyFile(t *testing.T) {
	e := newHostEnv(t)
	cred := e.write(t, ".claude/.credentials.json", `{"k":"v"}`)
	e.plugins(t, installed(map[string]string{"h@mk": "/x/plugins/cache/mk/h/1", "ok@mk": "/x/plugins/cache/mk/ok/1"}), knownClean)
	e.write(t, ".claude/plugins/cache/mk/h/1/.claude-plugin/plugin.json", `{"name":"h"}`)
	if err := os.Link(cred, filepath.Join(e.source, "plugins", "cache", "mk", "h", "1", "creds.json")); err != nil {
		t.Fatal(err)
	}
	e.write(t, ".claude/plugins/cache/mk/ok/1/.claude-plugin/plugin.json", `{"name":"ok"}`)
	e.link(t, ".claude/plugins/cache/mk/h/1/via-link.md", "creds.json")

	dst := stageFor(t)
	_, err := CopyFromHost(e.pluginItem(t, "h"), dst, DefaultLimits())
	wantHostRefusal(t, err, "unsafe_content", reasonSymlink, dst)

	it := e.pluginItem(t, "ok")
	it.Guard = nil
	dst = stageFor(t)
	_, err = CopyFromHost(it, dst, DefaultLimits())
	wantHostRefusal(t, err, "unsafe_content", reasonSymlink, dst)
}

// Fix round 2: any file with more than one name is refused (its other name
// may be in a credential folder no rule on this name can see), in a skill and
// in a plugin; a link that cannot be resolved is refused.
func TestCopyHostRefusesHardLinksAndUnresolvedLinks(t *testing.T) {
	e := newHostEnv(t)
	targets := map[string]string{
		"aws":  e.write(t, ".aws/credentials", "[default]\n"),
		"ssh":  e.write(t, ".ssh/id_ed25519", "key\n"),
		"gh":   e.write(t, ".config/gh/hosts.yml", "x\n"),
		"data": e.write(t, ".local/share/culibox/state.json", "{}\n"),
		"own":  e.write(t, "code/plain.md", "plain\n"),
	}
	entries := map[string]string{}
	for n := range targets {
		entries["p"+n+"@mk"] = "/x/plugins/cache/mk/p" + n + "/1"
	}
	e.plugins(t, installed(entries), knownClean)
	for n, target := range targets {
		t.Run(n, func(t *testing.T) {
			e.write(t, ".claude/skills/h"+n+"/SKILL.md", hostSkillMD)
			if err := os.Link(target, filepath.Join(e.source, "skills", "h"+n, "f.md")); err != nil {
				t.Fatal(err)
			}
			dst := stageFor(t)
			_, err := CopyFromHost(e.skillItem("h"+n), dst, DefaultLimits())
			wantHostRefusal(t, err, "unsafe_content", reasonOddFile, dst)

			pd := filepath.Join(e.source, "plugins", "cache", "mk", "p"+n, "1")
			e.write(t, ".claude/plugins/cache/mk/p"+n+"/1/.claude-plugin/plugin.json", `{"name":"p`+n+`"}`)
			if err := os.Link(target, filepath.Join(pd, "f.md")); err != nil {
				t.Fatal(err)
			}
			dst = stageFor(t)
			_, err = CopyFromHost(e.pluginItem(t, "p"+n), dst, DefaultLimits())
			wantHostRefusal(t, err, "unsafe_content", reasonOddFile, dst)
		})
	}

	// A link through a file (ENOTDIR) and a link loop are refused, never
	// returned raw or skipped.
	e.write(t, "notes/one.md", "one\n")
	e.write(t, ".claude/skills/u1/SKILL.md", hostSkillMD)
	e.link(t, ".claude/skills/u1/x", filepath.Join(e.home, "notes", "one.md", "sub"))
	e.write(t, ".claude/skills/u2/SKILL.md", hostSkillMD)
	e.link(t, ".claude/skills/u2/a", "b")
	e.link(t, ".claude/skills/u2/b", "a")
	for _, n := range []string{"u1", "u2"} {
		dst := stageFor(t)
		_, err := CopyFromHost(e.skillItem(n), dst, DefaultLimits())
		wantHostRefusal(t, err, "unsafe_content", reasonSymlink, dst)
	}
}

// M2 (a), B6 security review (fix round 2: one line per link): each link in
// the skill that leads out of its own folder, a file or a folder link, is
// named with where it leads on this machine, from the same walk that read the
// staged bytes. A link inside the skill, a link in a linked-out folder that
// leads back into the skill, and a skill folder that is itself a link name
// nothing.
func TestCopyHostSkillNamesLinksLeavingTheSkill(t *testing.T) {
	e := newHostEnv(t)
	e.write(t, ".config/acme/adc.json", "{}\n")
	e.write(t, ".claude/secrets.zsh", "x\n")
	e.write(t, "code/shared/a.md", "shared\n")
	e.write(t, "code/shared/sub/b.md", "b\n")
	e.write(t, ".claude/skills/x/SKILL.md", hostSkillMD)
	e.write(t, ".claude/skills/x/docs/own.md", "own\n")
	e.link(t, ".claude/skills/x/ref/notes.md", filepath.Join(e.home, ".config", "acme", "adc.json"))
	e.link(t, ".claude/skills/x/ref/env.sh", "../../../secrets.zsh")
	e.link(t, ".claude/skills/x/shared", filepath.Join(e.home, "code", "shared"))
	e.link(t, ".claude/skills/x/inner.md", "docs/own.md")
	e.link(t, "code/shared/back.md", filepath.Join(e.source, "skills", "x", "docs", "own.md"))
	e.write(t, "code/top/SKILL.md", hostSkillMD)
	e.write(t, "code/top/a.md", "a\n")
	e.link(t, ".claude/skills/top", filepath.Join(e.home, "code", "top"))

	dst := stageFor(t)
	_, links, err := copyFromHost(e.skillItem("x"), dst, DefaultLimits())
	if err != nil {
		t.Fatalf("copyFromHost: %v", err)
	}
	want := []HostLink{
		{Rel: "ref/env.sh", Origin: "~/.claude/secrets.zsh"},
		{Rel: "ref/notes.md", Origin: "~/.config/acme/adc.json"},
		{Rel: "shared", Origin: "~/code/shared"},
	}
	if fmt.Sprint(links) != fmt.Sprint(want) {
		t.Fatalf("links = %v\nwant %v", links, want)
	}
	// #435 host minor 2: a skill folder that is itself a link is named, by its
	// folder name, with where it resolves.
	if _, links, err := copyFromHost(e.skillItem("top"), stageFor(t), DefaultLimits()); err != nil ||
		fmt.Sprint(links) != fmt.Sprint([]HostLink{{Rel: "top", Origin: "~/code/top"}}) {
		t.Fatalf("a skill folder that is a link: links = %v, err = %v", links, err)
	}
}

// L1, B6 security review: a link whose resolved place has a .git step (the
// folder, or a file in it) would copy git metadata under another name. It is
// refused with the unsafe-link words, in a skill and in a plugin; the plugin's
// in-plugin links still copy, and none of them is named as leaving it.
func TestCopyHostRefusesLinksIntoGit(t *testing.T) {
	e := newHostEnv(t)
	e.write(t, "repo/.git/config", "[remote \"origin\"]\n\turl = https://example.com/r.git\n")
	e.write(t, "repo/README.md", "r\n")
	for name, target := range map[string]string{
		"cfg":   filepath.Join(e.home, "repo", ".git", "config"),
		"dir":   filepath.Join(e.home, "repo", ".git"),
		"rel":   "../../../repo/.git/config",
		"upper": filepath.Join(e.home, "repo", ".GIT"),
	} {
		t.Run("skill-"+name, func(t *testing.T) {
			if name == "upper" {
				if _, err := os.Lstat(target); err != nil {
					t.Skip("case-sensitive file system: .GIT does not resolve")
				}
			}
			sk := "g-" + name
			e.write(t, ".claude/skills/"+sk+"/SKILL.md", hostSkillMD)
			e.link(t, ".claude/skills/"+sk+"/ref", target)
			dst := stageFor(t)
			_, err := CopyFromHost(e.skillItem(sk), dst, DefaultLimits())
			wantHostRefusal(t, err, "unsafe_content", reasonSymlink, dst)
		})
	}
	// A link to the repository itself copies its files, never its .git.
	e.write(t, ".claude/skills/repo/SKILL.md", hostSkillMD)
	e.link(t, ".claude/skills/repo/r", filepath.Join(e.home, "repo"))
	dst := stageFor(t)
	if _, err := CopyFromHost(e.skillItem("repo"), dst, DefaultLimits()); err != nil {
		t.Fatalf("a link to a repository: %v", err)
	}
	if got := stagedFiles(t, dst); fmt.Sprint(got) != fmt.Sprint(map[string]string{"SKILL.md": "f", "r/README.md": "f"}) {
		t.Fatalf("staged = %v", got)
	}

	e.plugins(t, installed(map[string]string{
		"pc@mk": "/x/plugins/cache/mk/pc/1", "pd@mk": "/x/plugins/cache/mk/pd/1", "ok@mk": "/x/plugins/cache/mk/ok/1",
	}), knownClean)
	for _, p := range []string{"pc", "pd", "ok"} {
		d := ".claude/plugins/cache/mk/" + p + "/1/"
		e.write(t, d+".claude-plugin/plugin.json", `{"name":"`+p+`"}`)
		e.write(t, d+".git/config", "[core]\n")
		e.write(t, d+"README.md", "r\n")
	}
	e.link(t, ".claude/plugins/cache/mk/pc/1/cfg", ".git/config")
	e.link(t, ".claude/plugins/cache/mk/pd/1/meta", "./.git")
	e.link(t, ".claude/plugins/cache/mk/ok/1/AGENTS.md", "README.md")
	for _, p := range []string{"pc", "pd"} {
		dst := stageFor(t)
		_, _, err := copyFromHost(e.pluginItem(t, p), dst, DefaultLimits())
		wantHostRefusal(t, err, "unsafe_content", reasonSymlink, dst)
	}
	_, links, err := copyFromHost(e.pluginItem(t, "ok"), stageFor(t), DefaultLimits())
	if err != nil || links != nil {
		t.Fatalf("a plugin with an in-plugin link: links = %v, err = %v", links, err)
	}
}

// A skill folder that is itself a link into a .git folder copies git metadata
// as surely as a link inside it: the list shows it refused and the copy
// refuses it as a place CuliBox does not copy from (final review item 9).
func TestCopyHostRefusesASkillFolderLinkedIntoGit(t *testing.T) {
	e := newHostEnv(t)
	e.write(t, "repo/.git/hooks-skill/SKILL.md", hostSkillMD)
	e.link(t, ".claude/skills/gitskill", filepath.Join(e.home, "repo", ".git", "hooks-skill"))
	var listed *bundle.HostSkill
	for _, s := range e.m.HostSetup().Skills {
		if s.Name == "gitskill" {
			listed = &s
		}
	}
	if listed == nil || listed.Refused != bundle.ReasonLinkIntoGit {
		t.Fatalf("listed = %+v, want refused: %s", listed, bundle.ReasonLinkIntoGit)
	}
	dst := stageFor(t)
	_, err := CopyFromHost(e.skillItem("gitskill"), dst, DefaultLimits())
	if !errors.Is(err, ErrHostRefusedPlace) {
		t.Fatalf("err = %v, want ErrHostRefusedPlace", err)
	}
	if r := hostCopyErr(err); refusalCode(r) != "host_"+HostReasonPlace {
		t.Fatalf("refusal = %v", r)
	}
	if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a refused copy staged something")
	}
}

func refusalCode(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Code
	}
	return ""
}

// L4 (final review item 17): a skill or a plugin holds at most as many
// folders as its file limit, the top folder counted (empty folders cost a walk
// as much as files); past it the item is too large. A plugin's files are at
// most 8 folders deep, as a skill's are (D3).
func TestCopyHostCapsFoldersAndPluginDepth(t *testing.T) {
	e := newHostEnv(t)
	lim := Limits{SkillFiles: 5, PluginFiles: 5}
	for _, n := range []int{4, 5} {
		name := fmt.Sprintf("dirs%d", n)
		e.write(t, ".claude/skills/"+name+"/SKILL.md", hostSkillMD)
		for i := 0; i < n; i++ {
			if err := os.MkdirAll(filepath.Join(e.source, "skills", name, fmt.Sprintf("d%d", i)), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := CopyFromHost(e.skillItem("dirs4"), stageFor(t), lim); err != nil {
		t.Fatalf("a skill with 5 folders: %v", err)
	}
	dst := stageFor(t)
	_, err := CopyFromHost(e.skillItem("dirs5"), dst, lim)
	wantHostRefusal(t, err, "too_large", "", dst)

	deep := func(n int) string { // a file n folders deep
		p := ""
		for i := 0; i < n; i++ {
			p += fmt.Sprintf("l%d/", i)
		}
		return p + "f.md"
	}
	e.plugins(t, installed(map[string]string{
		"pdirs4@mk": "/x/plugins/cache/mk/pdirs4/1", "pdirs5@mk": "/x/plugins/cache/mk/pdirs5/1",
		"deep8@mk": "/x/plugins/cache/mk/deep8/1", "deep9@mk": "/x/plugins/cache/mk/deep9/1",
	}), knownClean)
	for _, p := range []string{"pdirs4", "pdirs5", "deep8", "deep9"} {
		e.write(t, ".claude/plugins/cache/mk/"+p+"/1/.claude-plugin/plugin.json", `{"name":"`+p+`"}`)
	}
	// .claude-plugin is one folder already: 3 more make 5 with the top.
	for i := 0; i < 3; i++ {
		e.write(t, fmt.Sprintf(".claude/plugins/cache/mk/pdirs4/1/d%d/x.md", i), "x\n")
	}
	for i := 0; i < 4; i++ {
		e.write(t, fmt.Sprintf(".claude/plugins/cache/mk/pdirs5/1/d%d/x.md", i), "x\n")
	}
	e.write(t, ".claude/plugins/cache/mk/deep8/1/"+deep(7), "x\n")
	e.write(t, ".claude/plugins/cache/mk/deep9/1/"+deep(8), "x\n")
	if _, err := CopyFromHost(e.pluginItem(t, "pdirs4"), stageFor(t), lim); err != nil {
		t.Fatalf("a plugin with 5 folders: %v", err)
	}
	dst = stageFor(t)
	_, err = CopyFromHost(e.pluginItem(t, "pdirs5"), dst, lim)
	wantHostRefusal(t, err, "too_large", "", dst)
	if _, err := CopyFromHost(e.pluginItem(t, "deep8"), stageFor(t), DefaultLimits()); err != nil {
		t.Fatalf("a plugin file 8 deep: %v", err)
	}
	dst = stageFor(t)
	if _, err := CopyFromHost(e.pluginItem(t, "deep9"), dst, DefaultLimits()); !errors.Is(err, ErrHostTooDeep) {
		t.Fatalf("a plugin file 9 deep: err = %v, want ErrHostTooDeep", err)
	}
	if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a refused copy staged something")
	}
}

// A url that cannot be parsed is refused by the MCP rules (D8), never called
// a password or a token (D7) (final review item 11).
func TestHostMCPUnparseableURLIsNotASecret(t *testing.T) {
	e := newHostEnv(t)
	e.write(t, ".claude.json", `{"mcpServers":{"bad":{"url":"https://b.example.com/%zz"}}}`)
	got := e.m.HostSetup().MCP
	if len(got) != 1 || got[0].URLSecret || got[0].Tickable || got[0].Reason == "" {
		t.Fatalf("listed = %+v, want refused by MCPRejectReason, not a url secret", got)
	}
}

// A skill is listed only when its folder holds a file named exactly SKILL.md
// (the copy wants that name): a skill.md is not one, even where the volume
// folds case (final review item 13). A SKILL.md link to a file in it counts.
func TestHostSkillsListOnlyAnExactSKILLMD(t *testing.T) {
	e := newHostEnv(t)
	e.write(t, ".claude/skills/lower/skill.md", hostSkillMD)
	e.write(t, ".claude/skills/upper/SKILL.md", hostSkillMD)
	e.write(t, ".claude/skills/linked/body.md", hostSkillMD)
	e.link(t, ".claude/skills/linked/SKILL.md", "body.md")
	var names []string
	for _, s := range e.m.HostSetup().Skills {
		names = append(names, s.Name)
	}
	sort.Strings(names)
	if fmt.Sprint(names) != "[linked upper]" {
		t.Fatalf("listed %v, want [linked upper]", names)
	}
}
