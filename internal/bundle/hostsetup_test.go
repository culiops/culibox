package bundle

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// hostFifoSetup is a home with a config folder and the Manager a host listing
// is built from.
func hostFifoSetup(t *testing.T) (src string, m *Manager) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	src = filepath.Join(home, ".claude")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	m, err = New(Options{Source: src, Root: filepath.Join(base, "bundles"), HostHome: home})
	if err != nil {
		t.Fatal(err)
	}
	return src, m
}

// mkfifo makes a named pipe at p. If a test body is still blocked in an open
// of it when the test ends (a regression), the cleanup opens it for writing
// so the stuck goroutine is released.
func mkfifo(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(p, 0o644); err != nil {
		t.Skipf("no named pipes here: %v", err)
	}
	t.Cleanup(func() {
		if f, err := os.OpenFile(p, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
	})
}

// within5s runs fn and fails the test when it has not returned in 5 seconds,
// so a regression to a blocking open fails instead of hanging the suite.
func within5s(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not return in 5 s: a named pipe where a folder is expected blocked it", what)
	}
}

// #435 host minor 1: a named pipe where a folder is expected never blocks a
// host listing (the list, the New session preview, the first serve start).
func TestHostSetupNamedPipeAtTheSkillsFolderDoesNotBlock(t *testing.T) {
	src, m := hostFifoSetup(t)
	mkfifo(t, filepath.Join(src, "skills"))
	var set HostSetup
	within5s(t, "HostSetup", func() { set = m.HostSetup() })
	if len(set.Skills) != 0 || set.SkillsRefused != ReasonHostNotFolder {
		t.Fatalf("skills = %+v, refused = %q, want none and %q", set.Skills, set.SkillsRefused, ReasonHostNotFolder)
	}
}

func TestHostSetupNamedPipeAtOneSkillFolderIsARefusedRow(t *testing.T) {
	src, m := hostFifoSetup(t)
	impWrite(t, filepath.Join(src, "skills", "ok", "SKILL.md"), "---\nname: ok\n---\n")
	mkfifo(t, filepath.Join(src, "skills", "piped"))
	if err := os.Symlink(filepath.Join(src, "skills", "piped"), filepath.Join(src, "skills", "linked")); err != nil {
		t.Fatal(err)
	}
	var set HostSetup
	within5s(t, "HostSetup", func() { set = m.HostSetup() })
	got := map[string]string{}
	for _, sk := range set.Skills {
		got[sk.Name] = sk.Refused
	}
	if len(got) != 3 || got["ok"] != "" || got["linked"] != ReasonHostNotFolder || got["piped"] != ReasonHostNotFolder {
		t.Fatalf("skills = %+v, want ok, and linked and piped refused as %q", set.Skills, ReasonHostNotFolder)
	}
}

func TestHostSetupNamedPipeAtAPluginFolderIsRefused(t *testing.T) {
	src, m := hostFifoSetup(t)
	mkfifo(t, filepath.Join(src, "plugins", "cache", "mk", "p"))
	inst := `{"plugins":{"p@mk":[{"scope":"user","installPath":"` + filepath.Join(src, "plugins", "cache", "mk", "p") + `"}]}}`
	impWrite(t, filepath.Join(src, "plugins", "installed_plugins.json"), inst)
	var set HostSetup
	within5s(t, "HostSetup", func() { set = m.HostSetup() })
	if len(set.Plugins) != 1 || set.Plugins[0].Refused == "" || set.Plugins[0].Dir != "" {
		t.Fatalf("plugins = %+v, want one refused", set.Plugins)
	}
}

func TestHasSkillMDNamedPipeFolderDoesNotBlock(t *testing.T) {
	src, _ := hostFifoSetup(t)
	p := filepath.Join(src, "skills", "piped")
	mkfifo(t, p)
	got, why := true, ""
	within5s(t, "hasSkillMD", func() { got, why = hasSkillMD(p) })
	if got || why != ReasonHostNotFolder {
		t.Fatalf("a named pipe: has = %v, why = %q", got, why)
	}
}

// The listing reads at most the cap and fails closed over it.
func TestReadHostDirCapsAndFailsClosed(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a", "b", "c"} {
		impWrite(t, filepath.Join(dir, n), "x")
	}
	if ents, err := readHostDir(dir, 3); err != nil || len(ents) != 3 {
		t.Fatalf("at the cap: %d entries, %v", len(ents), err)
	}
	if _, err := readHostDir(dir, 2); err != errHostDirTooBig {
		t.Fatalf("over the cap: err = %v, want errHostDirTooBig", err)
	}
	if _, err := readHostDir(filepath.Join(dir, "a"), 3); err == nil {
		t.Fatal("a file listed as a folder")
	}
}

// A folder with more than the cap is not listed, and says why: no skill is
// offered from it, and the group is refused as a whole.
func TestHostSkillsOverTheCapOffersNothing(t *testing.T) {
	src, m := hostFifoSetup(t)
	impWrite(t, filepath.Join(src, "skills", "ok", "SKILL.md"), "---\nname: ok\n---\n")
	for i := 0; i <= maxHostDirEntries; i++ {
		if err := os.Mkdir(filepath.Join(src, "skills", "d"+strconv.Itoa(i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if set := m.HostSetup(); len(set.Skills) != 0 || set.SkillsRefused != ReasonHostTooManyEntries {
		t.Fatalf("%d skills, refused = %q, from a folder over the cap", len(set.Skills), set.SkillsRefused)
	}
}

// One skill folder over the cap is a refused row, not a silent gap.
func TestHostSkillFolderOverTheCapIsARefusedRow(t *testing.T) {
	src, m := hostFifoSetup(t)
	impWrite(t, filepath.Join(src, "skills", "ok", "SKILL.md"), "---\nname: ok\n---\n")
	big := filepath.Join(src, "skills", "big")
	if err := os.MkdirAll(big, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= maxHostDirEntries; i++ {
		if err := os.Mkdir(filepath.Join(big, "d"+strconv.Itoa(i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	set := m.HostSetup()
	got := map[string]string{}
	for _, sk := range set.Skills {
		got[sk.Name] = sk.Refused
	}
	if len(got) != 2 || got["big"] != ReasonHostTooManyEntries || got["ok"] != "" {
		t.Fatalf("skills = %+v", set.Skills)
	}
}

// A skills folder or a skill folder that cannot be read is refused with its
// own reason; a stray plain file is no skill and no row.
func TestHostSkillsUnreadableIsRefusedAndStrayFilesAreNot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a folder with no permission")
	}
	src, m := hostFifoSetup(t)
	impWrite(t, filepath.Join(src, "skills", "README.md"), "x\n")
	impWrite(t, filepath.Join(src, "skills", "locked", "SKILL.md"), "---\nname: l\n---\n")
	if err := os.Chmod(filepath.Join(src, "skills", "locked"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(src, "skills", "locked"), 0o755) })
	set := m.HostSetup()
	if len(set.Skills) != 1 || set.Skills[0].Name != "locked" || set.Skills[0].Refused != ReasonHostUnreadable {
		t.Fatalf("skills = %+v", set.Skills)
	}
	if err := os.Chmod(filepath.Join(src, "skills"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(src, "skills"), 0o755) })
	if set := m.HostSetup(); len(set.Skills) != 0 || set.SkillsRefused != ReasonHostUnreadable {
		t.Fatalf("skills = %+v, refused = %q", set.Skills, set.SkillsRefused)
	}
}

// #435 host minor 2: Walk returns the walked folder itself as the first link
// (Rel ".") when it is a link, and it does not count toward MaxLinksOut.
func TestWalkNamesAFolderThatIsALink(t *testing.T) {
	src, m := hostFifoSetup(t)
	home := filepath.Dir(src)
	impWrite(t, filepath.Join(home, "code", "s", "SKILL.md"), "---\nname: s\n---\n")
	if err := os.MkdirAll(filepath.Join(src, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "code", "s"), filepath.Join(src, "skills", "s")); err != nil {
		t.Fatal(err)
	}
	out, err := m.HostGuard().Walk(filepath.Join(src, "skills", "s"), 1000, func(HostFile) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0] != (HostLinkOut{Rel: ".", Origin: "~/code/s"}) {
		t.Fatalf("links out = %+v", out)
	}
}

// hostListSetup is hostFifoSetup with the host MCP file beside the config
// folder, as the daemon wires it.
func hostListSetup(t *testing.T) (src, mcp string, m *Manager) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	src = filepath.Join(home, ".claude")
	mcp = filepath.Join(home, ".claude.json")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	m, err = New(Options{Source: src, Root: filepath.Join(base, "bundles"), MCPFile: mcp, HostHome: home})
	if err != nil {
		t.Fatal(err)
	}
	return src, mcp, m
}

// Final review I2 and M4: an MCP file that is there but cannot be read (not
// valid JSON, a server list of the wrong shape, over the size cap, a named
// pipe, a folder, no permission) lists no server and says so in MCPRefused,
// never as an empty file; the pipe never blocks the listing. Only a file that
// does not exist (a dangling link included) is no file. A link to a readable
// file is read, as the bundle always read it.
func TestHostSetupMCPFileThatCannotBeReadIsRefused(t *testing.T) {
	type shape struct {
		name string
		make func(t *testing.T, p string)
		want string
	}
	write := func(body string) func(*testing.T, string) {
		return func(t *testing.T, p string) { impWrite(t, p, body) }
	}
	shapes := []shape{
		{"not json", write(`{"mcpServers":`), ReasonHostNotJSON},
		{"wrong shape", write(`{"mcpServers":["a"]}`), ReasonHostNotJSON},
		{"over the cap", func(t *testing.T, p string) {
			impWrite(t, p, `{"mcpServers":{}}`)
			if err := os.Truncate(p, maxHostMCPFile+1); err != nil {
				t.Fatal(err)
			}
		}, ReasonHostFileTooLarge},
		{"named pipe", func(t *testing.T, p string) { mkfifo(t, p) }, ReasonHostUnreadable},
		{"folder", func(t *testing.T, p string) {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}, ReasonHostUnreadable},
		{"link to a pipe", func(t *testing.T, p string) {
			mkfifo(t, p+"-pipe")
			if err := os.Symlink(p+"-pipe", p); err != nil {
				t.Fatal(err)
			}
		}, ReasonHostUnreadable},
	}
	if os.Geteuid() != 0 {
		shapes = append(shapes, shape{"no permission", func(t *testing.T, p string) {
			impWrite(t, p, `{"mcpServers":{"web":{"url":"https://mcp.example.com/"}}}`)
			if err := os.Chmod(p, 0); err != nil {
				t.Fatal(err)
			}
		}, ReasonHostUnreadable})
	}
	for _, s := range shapes {
		t.Run(s.name, func(t *testing.T) {
			_, mcp, m := hostListSetup(t)
			s.make(t, mcp)
			var set HostSetup
			within5s(t, "HostSetup", func() { set = m.HostSetup() })
			if len(set.MCP) != 0 || set.MCPRefused != s.want {
				t.Fatalf("servers = %+v, refused = %q, want none and %q", set.MCP, set.MCPRefused, s.want)
			}
		})
	}
	t.Run("absent or a dangling link", func(t *testing.T) {
		_, mcp, m := hostListSetup(t)
		if set := m.HostSetup(); len(set.MCP) != 0 || set.MCPRefused != "" {
			t.Fatalf("no file: %+v %q", set.MCP, set.MCPRefused)
		}
		if err := os.Symlink(mcp+"-gone", mcp); err != nil {
			t.Fatal(err)
		}
		if set := m.HostSetup(); len(set.MCP) != 0 || set.MCPRefused != "" {
			t.Fatalf("a dangling link: %+v %q", set.MCP, set.MCPRefused)
		}
	})
	t.Run("a link to a readable file", func(t *testing.T) {
		_, mcp, m := hostListSetup(t)
		impWrite(t, mcp+"-real", `{"mcpServers":{"web":{"url":"https://mcp.example.com/"}}}`)
		if err := os.Symlink(mcp+"-real", mcp); err != nil {
			t.Fatal(err)
		}
		if set := m.HostSetup(); len(set.MCP) != 1 || set.MCPRefused != "" {
			t.Fatalf("a linked file: %+v %q", set.MCP, set.MCPRefused)
		}
	})
}

// Final review M4: the MCP file the bundle and the account provisioning read
// is read without blocking and with a cap: a named pipe there is an error,
// not a wait.
func TestReadMCPSourceNamedPipeDoesNotBlock(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".claude.json")
	mkfifo(t, p)
	var src mcpSource
	within5s(t, "readMCPSource", func() { src = readMCPSource(p) })
	if src.err == nil {
		t.Fatalf("a named pipe read as %q", src.raw)
	}
}

// Final review I2: an installed plugins list that is there but cannot be
// read (not valid JSON, the wrong shape, a link, over the size cap, a named
// pipe, no permission) lists no plugin and says so in PluginsRefused; only a
// list that does not exist is no list.
func TestHostSetupPluginListThatCannotBeReadIsRefused(t *testing.T) {
	list := func(src string) string { return filepath.Join(src, "plugins", "installed_plugins.json") }
	type shape struct {
		name string
		make func(t *testing.T, src string)
		want string
	}
	write := func(body string) func(*testing.T, string) {
		return func(t *testing.T, src string) { impWrite(t, list(src), body) }
	}
	shapes := []shape{
		{"not json", write(`{"plugins":`), ReasonHostNotJSON},
		{"wrong shape", write(`{"plugins":["a"]}`), ReasonHostNotJSON},
		{"over the cap", func(t *testing.T, src string) {
			impWrite(t, list(src), `{"plugins":{}}`)
			if err := os.Truncate(list(src), maxCredFile+1); err != nil {
				t.Fatal(err)
			}
		}, ReasonHostFileTooLarge},
		{"a link", func(t *testing.T, src string) {
			impWrite(t, list(src)+"-real", `{"plugins":{}}`)
			if err := os.Symlink(list(src)+"-real", list(src)); err != nil {
				t.Fatal(err)
			}
		}, ReasonHostUnreadable},
		{"named pipe", func(t *testing.T, src string) { mkfifo(t, list(src)) }, ReasonHostUnreadable},
	}
	if os.Geteuid() != 0 {
		shapes = append(shapes, shape{"no permission", func(t *testing.T, src string) {
			impWrite(t, list(src), `{"plugins":{}}`)
			if err := os.Chmod(list(src), 0); err != nil {
				t.Fatal(err)
			}
		}, ReasonHostUnreadable})
	}
	for _, s := range shapes {
		t.Run(s.name, func(t *testing.T) {
			src, _, m := hostListSetup(t)
			s.make(t, src)
			var set HostSetup
			within5s(t, "HostSetup", func() { set = m.HostSetup() })
			if len(set.Plugins) != 0 || set.PluginsRefused != s.want {
				t.Fatalf("plugins = %+v, refused = %q, want none and %q", set.Plugins, set.PluginsRefused, s.want)
			}
		})
	}
	t.Run("absent", func(t *testing.T) {
		_, _, m := hostListSetup(t)
		if set := m.HostSetup(); len(set.Plugins) != 0 || set.PluginsRefused != "" {
			t.Fatalf("no list: %+v %q", set.Plugins, set.PluginsRefused)
		}
	})
}

// Final review M5: only "it does not exist" is gone. A skills folder whose
// place cannot be looked at (no search permission on the config folder) is
// refused as a whole; a skill entry that cannot be looked at, or a skill link
// that cannot be resolved for another reason than a missing target, is a
// refused row; a dangling skill link is still no skill.
func TestHostSkillsLookupErrorsAreRefusedNotGone(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root looks up anything")
	}
	t.Run("the skills folder", func(t *testing.T) {
		src, _, m := hostListSetup(t)
		impWrite(t, filepath.Join(src, "skills", "ok", "SKILL.md"), "---\nname: ok\n---\n")
		if err := os.Chmod(src, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(src, 0o755) })
		if set := m.HostSetup(); len(set.Skills) != 0 || set.SkillsRefused != ReasonHostUnreadable {
			t.Fatalf("skills = %+v, refused = %q", set.Skills, set.SkillsRefused)
		}
	})
	t.Run("an entry", func(t *testing.T) {
		src, _, m := hostListSetup(t)
		impWrite(t, filepath.Join(src, "skills", "ok", "SKILL.md"), "---\nname: ok\n---\n")
		if err := os.Chmod(filepath.Join(src, "skills"), 0o444); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(filepath.Join(src, "skills"), 0o755) })
		set := m.HostSetup()
		if set.SkillsRefused != "" || len(set.Skills) != 1 || set.Skills[0].Name != "ok" || set.Skills[0].Refused != ReasonHostUnreadable {
			t.Fatalf("skills = %+v, refused = %q", set.Skills, set.SkillsRefused)
		}
	})
	t.Run("a link", func(t *testing.T) {
		src, _, m := hostListSetup(t)
		home := filepath.Dir(src)
		impWrite(t, filepath.Join(home, "locked", "s", "SKILL.md"), "---\nname: s\n---\n")
		if err := os.Chmod(filepath.Join(home, "locked"), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(filepath.Join(home, "locked"), 0o755) })
		if err := os.MkdirAll(filepath.Join(src, "skills"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(home, "locked", "s"), filepath.Join(src, "skills", "s")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(home, "nowhere"), filepath.Join(src, "skills", "dangling")); err != nil {
			t.Fatal(err)
		}
		set := m.HostSetup()
		if len(set.Skills) != 1 || set.Skills[0].Name != "s" || set.Skills[0].Refused != ReasonHostUnreadable {
			t.Fatalf("skills = %+v", set.Skills)
		}
	})
}

// Round 3 F3: SKILL.md is listed in a skill's folder, but the lookup of it
// fails with anything but "it does not exist" (a folder that can be listed and
// not searched): that is an unreadable folder, shown with its reason, never
// "not a skill" (which would count its recorded skill as gone).
func TestHasSkillMDStatErrorIsUnreadableNotGone(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root looks up anything")
	}
	src, _, m := hostListSetup(t)
	dir := filepath.Join(src, "skills", "s")
	impWrite(t, filepath.Join(dir, "SKILL.md"), "---\nname: s\n---\n")
	if err := os.Chmod(dir, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	if has, why := hasSkillMD(dir); has || why != ReasonHostUnreadable {
		t.Fatalf("hasSkillMD = %v, %q", has, why)
	}
	set := m.HostSetup()
	if len(set.Skills) != 1 || set.Skills[0].Name != "s" || set.Skills[0].Refused != ReasonHostUnreadable {
		t.Fatalf("skills = %+v", set.Skills)
	}
	// A SKILL.md link whose target is gone is still not a skill.
	dir2 := filepath.Join(src, "skills", "d")
	if err := os.MkdirAll(dir2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir2, "nowhere"), filepath.Join(dir2, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if has, why := hasSkillMD(dir2); has || why != "" {
		t.Fatalf("a dangling SKILL.md: %v, %q", has, why)
	}
}

// Round 3 F4: the file readHostJSON opened must still be a regular file: a pipe
// swapped in between the Lstat and the open is refused, not read (a read of a
// pipe with no writer waits).
func TestReadOpenHostJSONRefusesWhatIsNotARegularFile(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	done := make(chan error, 1)
	go func() {
		_, err := readOpenHostJSON(r, "known_marketplaces.json")
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errHostNotRegular) {
			t.Fatalf("err = %v, want errHostNotRegular", err)
		}
	case <-time.After(5 * time.Second):
		w.Close() // release the stuck read so the test ends
		t.Fatal("a pipe was read, not refused")
	}
	p := filepath.Join(t.TempDir(), "ok.json")
	if err := os.WriteFile(p, []byte(`{"a":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := readHostJSON(p)
	if err != nil || string(b) != `{"a":1}` {
		t.Fatalf("a regular file: %q, %v", b, err)
	}
}

// Round 3 F6: the account provisioning's drop (FilterMCP) says what is true
// about the MCP file: there is none, it is larger than a read allows, it is
// not a regular file, or it could not be read. Internal text, not UI.
func TestFilterMCPDropReasonSaysWhyTheFileWasNotRead(t *testing.T) {
	dir := t.TempDir()
	reason := func(p string) string {
		t.Helper()
		var drops []Drop
		within5s(t, "FilterMCP", func() { _, drops = FilterMCP(p, DenyAllProber{}) })
		if len(drops) != 1 || drops[0].Kind != "mcp" || drops[0].Name != "*" {
			t.Fatalf("drops = %+v", drops)
		}
		return drops[0].Reason
	}
	missing := filepath.Join(dir, "none.json")
	if got := reason(missing); got != "no MCP configuration file at "+missing {
		t.Errorf("missing: %q", got)
	}
	big := filepath.Join(dir, "big.json")
	impWrite(t, big, `{"mcpServers":{}}`)
	if err := os.Truncate(big, maxHostMCPFile+1); err != nil {
		t.Fatal(err)
	}
	if got := reason(big); got != "the MCP configuration file is larger than a read allows" {
		t.Errorf("over the cap: %q", got)
	}
	pipe := filepath.Join(dir, "pipe.json")
	mkfifo(t, pipe)
	if got := reason(pipe); got != "the MCP configuration file is not a regular file" {
		t.Errorf("pipe: %q", got)
	}
	if os.Geteuid() != 0 {
		locked := filepath.Join(dir, "locked.json")
		impWrite(t, locked, `{"mcpServers":{}}`)
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		if got := reason(locked); got != "the MCP configuration file could not be read" {
			t.Errorf("no permission: %q", got)
		}
	}
}
