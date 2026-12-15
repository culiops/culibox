package library

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

const hookFile = `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo hi"}]}]}}`

func hooksDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// #435 host minor 3: the hooks flag reads only what can declare a hook, and
// never says no to a plugin that declares one: inline in plugin.json, in
// hooks/hooks.json, in a file plugin.json names, or in a skill or command
// header. The answer is the same as the full inventory's for each.
func TestPluginHasHooksFindsEveryDeclaration(t *testing.T) {
	skill := "---\nname: s\ndescription: d\nhooks: x\n---\nbody\n"
	cases := []struct {
		name  string
		files map[string]string
		want  bool
	}{
		{"none", map[string]string{".claude-plugin/plugin.json": `{"name":"p"}`}, false},
		{"no manifest", map[string]string{"README.md": "x"}, false},
		{"empty inline", map[string]string{".claude-plugin/plugin.json": `{"name":"p","hooks":{}}`}, false},
		{"inline", map[string]string{".claude-plugin/plugin.json": `{"name":"p","hooks":` + hookFile + `}`}, true},
		{"inline wrapped list", map[string]string{".claude-plugin/plugin.json": `{"name":"p","hooks":[` + hookFile + `]}`}, true},
		{"default file", map[string]string{".claude-plugin/plugin.json": `{"name":"p"}`, "hooks/hooks.json": hookFile}, true},
		{"named path", map[string]string{".claude-plugin/plugin.json": `{"name":"p","hooks":"./cfg/h.json"}`, "cfg/h.json": hookFile}, true},
		{"named path list", map[string]string{".claude-plugin/plugin.json": `{"name":"p","hooks":["./a.json","./b.json"]}`, "a.json": `{"hooks":{}}`, "b.json": hookFile}, true},
		{"skill header", map[string]string{".claude-plugin/plugin.json": `{"name":"p"}`, "skills/s/SKILL.md": skill}, true},
		{"command header", map[string]string{"commands/c.md": "---\nhooks: x\n---\n"}, true},
		{"plain skill", map[string]string{"skills/s/SKILL.md": "---\nname: s\ndescription: d\n---\nb\n"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := hooksDir(t, c.files)
			if got := pluginHasHooks(dir); got != c.want {
				t.Fatalf("pluginHasHooks = %v, want %v", got, c.want)
			}
			if inv, err := BuildPluginInventory(dir); err == nil && (len(inv.Plugin.Hooks) > 0) != c.want {
				t.Fatalf("the full inventory says %d hooks, the flag %v", len(inv.Plugin.Hooks), c.want)
			}
		})
	}
}

// A file nothing declares hooks in is never read: one the daemon cannot open
// does not hide a hook, where the full inventory (which hashes every file)
// fails on it.
func TestPluginHasHooksDoesNotReadOtherFiles(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file with no permission")
	}
	dir := hooksDir(t, map[string]string{
		".claude-plugin/plugin.json": `{"name":"p","hooks":` + hookFile + `}`,
		"assets/big.bin":             "x",
	})
	if err := os.Chmod(filepath.Join(dir, "assets", "big.bin"), 0); err != nil {
		t.Fatal(err)
	}
	if !pluginHasHooks(dir) {
		t.Fatal("an unrelated unreadable file hid a hook")
	}
}

// What the walk cannot classify (a link, a named pipe) might be what a hook
// is read from: the flag says yes, never no.
func TestPluginHasHooksLinkOrPipeCountsAsMaybe(t *testing.T) {
	dir := hooksDir(t, map[string]string{".claude-plugin/plugin.json": `{"name":"p"}`, "real.json": hookFile})
	if err := os.Symlink("real.json", filepath.Join(dir, "hooks.json")); err != nil {
		t.Fatal(err)
	}
	if !pluginHasHooks(dir) {
		t.Fatal("a link in the plugin gave no hooks")
	}
	dir = hooksDir(t, map[string]string{".claude-plugin/plugin.json": `{"name":"p"}`})
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Skip(err)
	}
	if !pluginHasHooks(dir) {
		t.Fatal("a named pipe in the plugin gave no hooks")
	}
}

// A manifest or hooks file that cannot be read leaves the flag false, as
// before: the check refuses such a plugin, so nothing passes on it.
func TestPluginHasHooksUnreadableDeclarationIsFalse(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"bad manifest":   {".claude-plugin/plugin.json": `{"name":"p"`},
		"bad hooks file": {".claude-plugin/plugin.json": `{"name":"p"}`, "hooks/hooks.json": `{"hooks":`},
		"missing named":  {".claude-plugin/plugin.json": `{"name":"p","hooks":"./nope.json"}`},
	} {
		if pluginHasHooks(hooksDir(t, files)) {
			t.Errorf("%s: flag is true", name)
		}
	}
}

// Host review I1: an empty folder in the plugin ends its listing quietly; an
// inline hook is still found.
func TestPluginHasHooksWithAnEmptyFolder(t *testing.T) {
	dir := hooksDir(t, map[string]string{".claude-plugin/plugin.json": `{"name":"p","hooks":` + hookFile + `}`})
	for _, d := range []string{"empty", "a/b/empty"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if !pluginHasHooks(dir) {
		t.Fatal("an empty folder hid an inline hook")
	}
}

// Host review M1: only files count against the cap, as in the full inventory,
// so a plugin the full check accepts (4001 empty folders, one inline hook)
// never answers no.
func TestPluginHasHooksCountsOnlyFilesAgainstTheCap(t *testing.T) {
	dir := hooksDir(t, map[string]string{".claude-plugin/plugin.json": `{"name":"p","hooks":` + hookFile + `}`})
	for i := 0; i <= inventoryMaxFiles; i++ {
		if err := os.Mkdir(filepath.Join(dir, "d"+strconv.Itoa(i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := BuildPluginInventory(dir); err != nil {
		t.Fatalf("the full inventory refuses it: %v", err)
	}
	if !pluginHasHooks(dir) {
		t.Fatal("folders counted against the file cap")
	}
}

// Final review M4: a named pipe swapped in where the plugin folder was listed
// is refused by the open (a trailing slash), never waited on.
func TestPluginHasHooksNamedPipeFolderDoesNotBlock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "plugin")
	if err := syscall.Mkfifo(p, 0o644); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() {
		// Release an open stuck on the pipe (a regression) so the test ends.
		if f, err := os.OpenFile(p, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
	})
	done := make(chan bool, 1)
	go func() { done <- pluginHasHooks(p) }()
	select {
	case got := <-done:
		if got {
			t.Fatal("a named pipe answered has hooks")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pluginHasHooks did not return in 5 s: the named pipe blocked its open")
	}
}
