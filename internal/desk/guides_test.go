package desk

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// guideSrc is a small stand-in for the embedded docs, with entries that are
// outside the guides set (they must never reach guides/).
func guideSrc() fstest.MapFS {
	return fstest.MapFS{
		"README.md":             {Data: []byte("# readme\n")},
		"docs/ONE.md":           {Data: []byte("one\n")},
		"docs/TWO.md":           {Data: []byte("two\n")},
		"docs/images/a.png":     {Data: []byte("PNGA")},
		"docs/images/b.png":     {Data: []byte("PNGB")},
		"docs/notes.txt":        {Data: []byte("not a guide")},
		"docs/superpowers/x.md": {Data: []byte("never")},
		"docs/handover/y.md":    {Data: []byte("never")},
		"CLAUDE.md":             {Data: []byte("never")},
		"AGENTS.md":             {Data: []byte("never")},
	}
}

var guideSet = []string{
	"README.md", "docs/ONE.md", "docs/TWO.md", "docs/images/a.png", "docs/images/b.png",
	"ABOUT.md", ".culibox-guides",
}

// readyDesk is a fixture with a created Desk and guides set to guideSrc.
func readyDesk(t *testing.T) fixture {
	t.Helper()
	f := newFixture(t, true)
	f.d.SetGuides(guideSrc(), "v9.9.9", "abc123")
	if st, err := f.d.Create(""); err != nil || st.Kind != Ours {
		t.Fatalf("Create = %+v, %v", st, err)
	}
	return f
}

func (f fixture) guides() string { return filepath.Join(f.desk(), "guides") }

// listFiles is every regular file under dir, slash-separated, sorted. Any
// non-regular entry is reported as "<name> (type)".
func listFiles(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir || e.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		if !e.Type().IsRegular() {
			rel += " (" + e.Type().String() + ")"
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

func sameList(a, b []string) bool {
	x, y := append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	return strings.Join(x, "\n") == strings.Join(y, "\n")
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func skipRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores file modes")
	}
}

func TestResyncWritesSet(t *testing.T) {
	f := readyDesk(t)
	p, err := f.d.Prepare()
	if err != nil || p.Notice != "" {
		t.Fatalf("Prepare = %+v, %v", p, err)
	}
	if got := listFiles(t, f.guides()); !sameList(got, guideSet) {
		t.Fatalf("guides/ = %v, want %v", got, guideSet)
	}
	src := guideSrc()
	for _, name := range []string{"README.md", "docs/ONE.md", "docs/TWO.md", "docs/images/a.png", "docs/images/b.png"} {
		if got := readFile(t, filepath.Join(f.guides(), name)); got != string(src[name].Data) {
			t.Fatalf("%s = %q", name, got)
		}
	}
	about := readFile(t, filepath.Join(f.guides(), "ABOUT.md"))
	wantAbout := "Managed by CuliBox v9.9.9 (abc123). CuliBox replaces this folder on every update and every Desk session; edits here are lost. Put your notes outside `guides/`.\n"
	if about != wantAbout {
		t.Fatalf("ABOUT.md = %q, want %q", about, wantAbout)
	}
	var m struct {
		Version, Commit string
		Files           map[string]string
	}
	raw := readFile(t, filepath.Join(f.guides(), ".culibox-guides"))
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("%v in %s", err, raw)
	}
	if m.Version != "v9.9.9" || m.Commit != "abc123" {
		t.Fatalf("manifest = %s", raw)
	}
	for name, want := range m.Files {
		b := []byte(readFile(t, filepath.Join(f.guides(), name)))
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) != want {
			t.Fatalf("manifest sha for %s is %s", name, want)
		}
	}
	if len(m.Files) != 6 {
		t.Fatalf("manifest lists %d files, want the 5 guides and ABOUT.md: %s", len(m.Files), raw)
	}
	if v, ok := GuidesVersion(f.desk()); !ok || v != "v9.9.9" {
		t.Fatalf("GuidesVersion = %q, %v", v, ok)
	}
}

func TestResyncRestoresChanged(t *testing.T) {
	f := readyDesk(t)
	for _, name := range []string{"README.md", "docs/images/a.png", "ABOUT.md", ".culibox-guides"} {
		if err := os.WriteFile(filepath.Join(f.guides(), name), []byte("tampered"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if p, err := f.d.Prepare(); err != nil || p.Notice != "" {
		t.Fatalf("Prepare = %+v, %v", p, err)
	}
	if got := readFile(t, filepath.Join(f.guides(), "README.md")); got != "# readme\n" {
		t.Fatalf("README.md = %q", got)
	}
	if got := readFile(t, filepath.Join(f.guides(), "docs/images/a.png")); got != "PNGA" {
		t.Fatalf("a.png = %q", got)
	}
	if !strings.Contains(readFile(t, filepath.Join(f.guides(), "ABOUT.md")), "v9.9.9") {
		t.Fatal("ABOUT.md not restored")
	}
	if v, ok := GuidesVersion(f.desk()); !ok || v != "v9.9.9" {
		t.Fatalf("GuidesVersion = %q, %v", v, ok)
	}
}

func TestResyncRestoresDeleted(t *testing.T) {
	f := readyDesk(t)
	for _, name := range []string{"docs/TWO.md", "ABOUT.md", ".culibox-guides"} {
		if err := os.Remove(filepath.Join(f.guides(), name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(filepath.Join(f.guides(), "docs", "images")); err != nil {
		t.Fatal(err)
	}
	if p, err := f.d.Prepare(); err != nil || p.Notice != "" {
		t.Fatalf("Prepare = %+v, %v", p, err)
	}
	if got := listFiles(t, f.guides()); !sameList(got, guideSet) {
		t.Fatalf("guides/ = %v", got)
	}
}

func TestResyncRemovesExtra(t *testing.T) {
	f := readyDesk(t)
	g := f.guides()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(g, "CLAUDE.local.md"), []byte("planted"), 0o644))
	must(os.WriteFile(filepath.Join(g, "docs", "EXTRA.md"), []byte("planted"), 0o644))
	must(os.MkdirAll(filepath.Join(g, "evil", "deep"), 0o755))
	must(os.WriteFile(filepath.Join(g, "evil", "deep", "x"), []byte("planted"), 0o644))
	must(os.MkdirAll(filepath.Join(g, "docs", "images", "sub"), 0o755))
	must(os.WriteFile(filepath.Join(g, "docs", "images", "sub", "y"), []byte("planted"), 0o644))
	must(os.Symlink("/etc", filepath.Join(g, "link")))
	must(os.WriteFile(filepath.Join(g, ".culibox-tmp-README.md"), []byte("leftover"), 0o644))
	if p, err := f.d.Prepare(); err != nil || p.Notice != "" {
		t.Fatalf("Prepare = %+v, %v", p, err)
	}
	if got := listFiles(t, g); !sameList(got, guideSet) {
		t.Fatalf("guides/ = %v", got)
	}
	if _, err := os.Lstat(filepath.Join(g, "evil")); !os.IsNotExist(err) {
		t.Fatalf("extra subdir survived: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(g, "docs", "images", "sub")); !os.IsNotExist(err) {
		t.Fatalf("extra nested subdir survived: %v", err)
	}
	if _, err := os.Stat("/etc/passwd"); err != nil {
		t.Fatal("the symlink's target was damaged")
	}
}

func TestResyncReplacesSymlinkedEntries(t *testing.T) {
	f := readyDesk(t)
	outside := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("keep"), 0o644))
	must(os.Remove(filepath.Join(f.guides(), "README.md")))
	must(os.Symlink(filepath.Join(outside, "keep.txt"), filepath.Join(f.guides(), "README.md")))
	must(os.RemoveAll(filepath.Join(f.guides(), "docs")))
	must(os.Symlink(outside, filepath.Join(f.guides(), "docs")))
	if p, err := f.d.Prepare(); err != nil || p.Notice != "" {
		t.Fatalf("Prepare = %+v, %v", p, err)
	}
	if got := listFiles(t, f.guides()); !sameList(got, guideSet) {
		t.Fatalf("guides/ = %v", got)
	}
	if got := listFiles(t, outside); !sameList(got, []string{"keep.txt"}) {
		t.Fatalf("outside folder = %v: Prepare wrote through a link", got)
	}
	if readFile(t, filepath.Join(outside, "keep.txt")) != "keep" {
		t.Fatal("link target changed")
	}
}

func TestResyncReplacesSymlink(t *testing.T) {
	f := readyDesk(t)
	target := t.TempDir()
	secret := filepath.Join(target, "secret.txt")
	if err := os.WriteFile(secret, []byte("original bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(f.guides()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, f.guides()); err != nil {
		t.Fatal(err)
	}
	p, err := f.d.Prepare()
	if err != nil || p.Notice != "" {
		t.Fatalf("Prepare = %+v, %v", p, err)
	}
	st, err := os.Lstat(f.guides())
	if err != nil || !st.IsDir() || st.Mode()&fs.ModeSymlink != 0 {
		t.Fatalf("guides = %v, %v", st, err)
	}
	if got := readFile(t, secret); got != "original bytes" {
		t.Fatalf("secret.txt = %q", got)
	}
	if got := listFiles(t, target); !sameList(got, []string{"secret.txt"}) {
		t.Fatalf("link target gained files: %v", got)
	}
	if got := listFiles(t, f.guides()); !sameList(got, guideSet) {
		t.Fatalf("guides/ = %v", got)
	}
}

func TestResyncGuidesIsAFile(t *testing.T) {
	f := readyDesk(t)
	if err := os.RemoveAll(f.guides()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.guides(), []byte("a file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Prepare(); err != nil {
		t.Fatal(err)
	}
	if got := listFiles(t, f.guides()); !sameList(got, guideSet) {
		t.Fatalf("guides/ = %v", got)
	}
}

func TestResyncWriteErrorKeepsOld(t *testing.T) {
	skipRoot(t)
	f := readyDesk(t)
	if err := os.WriteFile(filepath.Join(f.guides(), "README.md"), []byte("old copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.guides(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(f.guides(), 0o755) })
	p, err := f.d.Prepare()
	if err != nil {
		t.Fatalf("Prepare error = %v, want none: the old copy is mounted", err)
	}
	if !strings.HasPrefix(p.Notice, "Guides could not be refreshed:") || !strings.Contains(p.Notice, "previous copy") {
		t.Fatalf("Notice = %q", p.Notice)
	}
	if got := readFile(t, filepath.Join(f.guides(), "README.md")); got != "old copy" {
		t.Fatalf("README.md = %q", got)
	}
	var hosts []string
	for _, m := range p.Mounts {
		hosts = append(hosts, m.Host)
	}
	if !sameList(hosts, []string{f.guides(), filepath.Join(f.desk(), ".culibox-desk")}) {
		t.Fatalf("mounts = %v", hosts)
	}
	if left := listFiles(t, f.guides()); !sameList(left, guideSet) {
		t.Fatalf("a temp file was left: %v", left)
	}
}

func TestResyncCannotMakeDir(t *testing.T) {
	skipRoot(t)
	f := readyDesk(t)
	if err := os.RemoveAll(f.guides()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.guides(), []byte("a file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.desk(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(f.desk(), 0o700) })
	p, err := f.d.Prepare()
	if err == nil || !strings.Contains(err.Error(), "guides") {
		t.Fatalf("Prepare = %+v, %v; want an error naming guides", p, err)
	}
	if !errors.Is(err, ErrGuides) || errors.Is(err, ErrInvalid) || errors.Is(err, ErrNotReady) {
		t.Fatalf("Prepare error %v: want ErrGuides only (Repair cannot help)", err)
	}
	if len(p.Mounts) != 0 {
		t.Fatalf("mounts with a refused spawn: %v", p.Mounts)
	}
}

func TestDevBuildLabel(t *testing.T) {
	f := newFixture(t, true)
	f.d.SetGuides(guideSrc(), "", "abc123")
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Prepare(); err != nil {
		t.Fatal(err)
	}
	if got, want := readFile(t, filepath.Join(f.guides(), "ABOUT.md")), "Managed by CuliBox dev (abc123). CuliBox replaces this folder on every update and every Desk session; edits here are lost. Put your notes outside `guides/`.\n"; got != want {
		t.Fatalf("ABOUT.md = %q, want %q", got, want)
	}
	if got := readFile(t, filepath.Join(f.guides(), ".culibox-guides")); !strings.Contains(got, "dev (abc123)") {
		t.Fatalf(".culibox-guides = %q", got)
	}
	if v, ok := GuidesVersion(f.desk()); !ok || v != "dev (abc123)" {
		t.Fatalf("GuidesVersion = %q, %v", v, ok)
	}
}

func TestNoGuidesSet(t *testing.T) {
	f := newFixture(t, true)
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	p, err := f.d.Prepare()
	if err != nil || p.Notice != "" {
		t.Fatalf("Prepare = %+v, %v", p, err)
	}
	if got := listFiles(t, f.guides()); !sameList(got, []string{"ABOUT.md"}) {
		t.Fatalf("guides/ = %v", got)
	}
	if got := readFile(t, filepath.Join(f.guides(), "ABOUT.md")); !strings.HasPrefix(got, "Managed by CuliBox. CuliBox replaces this folder on every update and every Desk session; edits here are lost. Put your notes outside `guides/`. ") || !strings.Contains(got, "not available in this build") {
		t.Fatalf("ABOUT.md = %q", got)
	}
	if len(p.Mounts) != 2 {
		t.Fatalf("mounts = %v", p.Mounts)
	}
	if v, ok := GuidesVersion(f.desk()); ok {
		t.Fatalf("GuidesVersion = %q, true; want none", v)
	}
}

func TestGuidesVersionMissing(t *testing.T) {
	f := readyDesk(t)
	if err := os.Remove(filepath.Join(f.guides(), ".culibox-guides")); err != nil {
		t.Fatal(err)
	}
	if v, ok := GuidesVersion(f.desk()); ok {
		t.Fatalf("GuidesVersion = %q, true", v)
	}
	if v, ok := GuidesVersion(filepath.Join(f.home, "nowhere")); ok {
		t.Fatalf("GuidesVersion of a missing folder = %q, true", v)
	}
}

func TestGuidesVersionNoFollow(t *testing.T) {
	f := readyDesk(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, ".culibox-guides"), []byte(`{"version":"fake"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(f.guides()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, f.guides()); err != nil {
		t.Fatal(err)
	}
	if v, ok := GuidesVersion(f.desk()); ok {
		t.Fatalf("GuidesVersion followed a link: %q", v)
	}
}

func TestResyncUnreadableSourceKeepsOld(t *testing.T) {
	f := readyDesk(t)
	if _, err := f.d.Prepare(); err != nil {
		t.Fatal(err)
	}
	before := listFiles(t, f.guides())
	f.d.SetGuides(badFS{}, "v1", "c")
	p, err := f.d.Prepare()
	if err != nil || !strings.HasPrefix(p.Notice, "Guides could not be refreshed:") {
		t.Fatalf("Prepare = %+v, %v", p, err)
	}
	if got := listFiles(t, f.guides()); !sameList(got, before) {
		t.Fatalf("guides/ changed: %v", got)
	}
}

type badFS struct{}

func (badFS) Open(string) (fs.File, error) { return nil, fs.ErrPermission }

func TestResyncTiming(t *testing.T) {
	if testing.Short() {
		t.Skip("timing")
	}
	f := newFixture(t, true)
	src := fstest.MapFS{"README.md": {Data: bytes.Repeat([]byte("r"), 20_000)}}
	for i := 0; i < 20; i++ {
		src["docs/D"+string(rune('A'+i))+".md"] = &fstest.MapFile{Data: bytes.Repeat([]byte{byte('a' + i)}, 15_000)}
	}
	for i := 0; i < 10; i++ {
		src["docs/images/i"+string(rune('a'+i))+".png"] = &fstest.MapFile{Data: bytes.Repeat([]byte{byte(i)}, 28_000)}
	}
	f.d.SetGuides(src, "v9.9.9", "abc123")
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Prepare(); err != nil {
		t.Fatal(err)
	}
	best := time.Hour
	for i := 0; i < 3; i++ {
		start := time.Now()
		p, err := f.d.Prepare()
		el := time.Since(start)
		if err != nil || p.Notice != "" {
			t.Fatalf("Prepare = %+v, %v", p, err)
		}
		if el < best {
			best = el
		}
		t.Logf("unchanged Prepare with 600 KB of guides: %v", el)
	}
	if best >= 50*time.Millisecond {
		t.Fatalf("unchanged Prepare took %v, want under 50ms", best)
	}
}

// countingFS counts the files read from the source.
type countingFS struct {
	fs.FS
	opens int
}

func (c *countingFS) Open(name string) (fs.File, error) {
	c.opens++
	return c.FS.Open(name)
}

// The source never changes once set, so its plan (bytes and hashes) is built
// once per SetGuides: a later Prepare reads nothing from it, and a new
// SetGuides builds a new one.
func TestGuidesPlanIsBuiltOncePerSetGuides(t *testing.T) {
	f := newFixture(t, true)
	src := &countingFS{FS: fstest.MapFS{"README.md": {Data: []byte("r")}, "docs/A.md": {Data: []byte("a")}}}
	f.d.SetGuides(src, "v1.0.0", "abc")
	if _, err := f.d.Create(""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Prepare(); err != nil {
		t.Fatal(err)
	}
	n := src.opens
	if n == 0 {
		t.Fatal("the source was never read")
	}
	if _, err := f.d.Prepare(); err != nil {
		t.Fatal(err)
	}
	if src.opens != n {
		t.Fatalf("a second Prepare read the source again (%d opens, was %d)", src.opens, n)
	}
	src2 := &countingFS{FS: fstest.MapFS{"README.md": {Data: []byte("r2")}}}
	f.d.SetGuides(src2, "v1.0.1", "def")
	if _, err := f.d.Prepare(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(f.d.Path(), "guides", "README.md"))
	if src2.opens == 0 || string(b) != "r2" {
		t.Fatalf("a new SetGuides was not used: opens=%d README=%q %v", src2.opens, b, err)
	}
}
