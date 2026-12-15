package bundle

import (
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
