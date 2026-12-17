package clone

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/culiops/culibox/internal/memhome"
	"golang.org/x/sys/unix"
)

// docsFx is a host repo (of) whose .gitignore holds docs/handover/ and out/,
// with README.md tracked, a plain clone dir tree, a data dir and a home.
type docsFx struct {
	t                   *testing.T
	of, dir, data, home string
	rec                 *recGit
	shares              []string
}

func newDocsFx(t *testing.T) *docsFx {
	t.Helper()
	base := t.TempDir()
	f := &docsFx{t: t, of: filepath.Join(base, "of"), dir: filepath.Join(base, "box-a"),
		data: filepath.Join(base, "data"), home: filepath.Join(base, "home"), rec: newRec(t)}
	for _, d := range []string{f.of, f.dir, f.data, f.home} {
		mkdirMode(t, d)
	}
	fixtureGit(t, f.of, "init", "-q")
	writeMode(t, filepath.Join(f.of, ".gitignore"), "docs/handover/\nout/\n")
	writeMode(t, filepath.Join(f.of, "README.md"), "readme\n")
	fixtureGit(t, f.of, "add", "--", ".gitignore", "README.md")
	fixtureGit(t, f.of, "commit", "-q", "-m", "init")
	return f
}

func writeMode(t *testing.T, p, body string) {
	t.Helper()
	mkdirMode(t, filepath.Dir(p))
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
}

// box writes rel in the clone.
func (f *docsFx) box(rel, body string) { f.t.Helper(); writeMode(f.t, filepath.Join(f.dir, rel), body) }

// host writes rel in clone_of.
func (f *docsFx) host(rel, body string) { f.t.Helper(); writeMode(f.t, filepath.Join(f.of, rel), body) }

func (f *docsFx) run() DocsResult {
	f.t.Helper()
	return f.runDir(f.dir)
}

func (f *docsFx) runDir(dir string) DocsResult {
	f.t.Helper()
	res := DocsHome(context.Background(), f.rec, DocsRequest{Of: f.of, Dir: dir, Shares: f.shares, DataDir: f.data, Home: f.home})
	if res.Error != "" {
		f.t.Fatalf("DocsHome: %s", res.Error)
	}
	return res
}

func (f *docsFx) read(rel string) (string, bool) {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.of, rel))
	if err != nil {
		return "", false
	}
	return string(b), true
}

func (f *docsFx) ledger() docsLedger {
	f.t.Helper()
	ents, err := os.ReadDir(filepath.Join(f.data, "docs-home"))
	if err != nil {
		f.t.Fatal(err)
	}
	var l docsLedger
	n := 0
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".json") && !strings.HasPrefix(e.Name(), ".") {
			n++
			b, err := os.ReadFile(filepath.Join(f.data, "docs-home", e.Name()))
			if err != nil {
				f.t.Fatal(err)
			}
			if err := json.Unmarshal(b, &l); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	if n != 1 {
		f.t.Fatalf("want one ledger, found %d", n)
	}
	return l
}

func wantCounts(t *testing.T, got DocsResult, copied, kept, notIgnored, hostLoaded int) {
	t.Helper()
	if got.Copied != copied || got.Kept != kept || got.NotIgnored != notIgnored || got.HostLoaded != hostLoaded {
		t.Fatalf("counts copied=%d kept=%d not_ignored=%d host_loaded=%d, want %d %d %d %d (%+v)",
			got.Copied, got.Kept, got.NotIgnored, got.HostLoaded, copied, kept, notIgnored, hostLoaded, got)
	}
}

func TestDocsHomeCopiesIgnoredDoc(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("docs/handover/box/x.md", "hello\n")
	res := f.run()
	wantCounts(t, res, 1, 0, 0, 0)
	if len(res.Paths) != 1 || res.Paths[0] != "docs/handover/box/x.md" {
		t.Fatalf("paths %v", res.Paths)
	}
	if got, ok := f.read("docs/handover/box/x.md"); !ok || got != "hello\n" {
		t.Fatalf("of copy %q %v", got, ok)
	}
	st, err := os.Stat(filepath.Join(f.of, "docs/handover/box/x.md"))
	if err != nil || st.Mode().Perm() != 0o644 {
		t.Fatalf("file mode %v %v", st.Mode(), err)
	}
	for _, d := range []string{"docs", "docs/handover", "docs/handover/box"} {
		st, err := os.Stat(filepath.Join(f.of, d))
		if err != nil || st.Mode().Perm() != 0o755 {
			t.Fatalf("%s mode %v %v", d, st.Mode(), err)
		}
	}
	l := f.ledger()
	e, ok := l.Files["docs/handover/box/x.md"]
	if !ok || e.SHA != memhome.SHA([]byte("hello\n")) || e.CloneDir != resolvedDir(f.dir) {
		t.Fatalf("ledger %+v", l)
	}
	if l.Version != 1 || l.Of != resolvedDir(f.of) {
		t.Fatalf("ledger head %+v", l)
	}
	st, err = os.Stat(filepath.Join(f.data, "docs-home"))
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("ledger dir mode %v %v", st.Mode(), err)
	}
	// No temp file is left behind in the destination dir.
	ents, _ := os.ReadDir(filepath.Join(f.of, "docs/handover/box"))
	if len(ents) != 1 {
		t.Fatalf("destination dir holds %d entries", len(ents))
	}
}

func TestDocsHomeTrackedSkipped(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("README.md", "box edit\n")
	wantCounts(t, f.run(), 0, 0, 0, 0)
	if got, _ := f.read("README.md"); got != "readme\n" {
		t.Fatalf("README changed: %q", got)
	}
}

func TestDocsHomeNotIgnoredCounted(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("notes.md", "n\n")
	res := f.run()
	wantCounts(t, res, 0, 0, 1, 0)
	if _, ok := f.read("notes.md"); ok {
		t.Fatal("a doc that is not ignored was copied")
	}
}

func TestDocsHomeHostLoadedRefused(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box(".claude/settings.local.json", `{"hooks":{}}`)
	f.box("sub/CLAUDE.md", "c\n")
	f.box("x.mdc", "m\n")
	f.box(".vscode/notes.md", "v\n") // .vscode is a MergeDenyTop dir: the guard denies it
	f.box(".next/a.json", "{}")      // a dot dir the guard does not deny: never copied, never counted
	f.box("docs/handover/.draft.md", "d\n")
	f.box("docs/handover/AGENTS.md", "a\n")
	res := f.run()
	wantCounts(t, res, 0, 0, 0, 5)
	if res.HostLoadedWhere != ".claude/" {
		t.Fatalf("where %q", res.HostLoadedWhere)
	}
	for _, rel := range []string{".claude/settings.local.json", "sub/CLAUDE.md", "x.mdc", ".vscode/notes.md",
		".next/a.json", "docs/handover/.draft.md", "docs/handover/AGENTS.md"} {
		if _, ok := f.read(rel); ok {
			t.Fatalf("%s reached of", rel)
		}
	}
}

func TestDocsHomeHostLoadedWhereFileName(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("GEMINI.md", "g\n")
	res := f.run()
	wantCounts(t, res, 0, 0, 0, 1)
	if res.HostLoadedWhere != "GEMINI.md" {
		t.Fatalf("where %q", res.HostLoadedWhere)
	}
}

func TestDocsHomeAgentNamesAnyCase(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("docs/handover/claude.MD", "c\n")
	f.box("docs/handover/Rules.MDC", "r\n")
	f.box("docs/handover/claude.LOCAL.md", "l\n")
	wantCounts(t, f.run(), 0, 0, 0, 3)
}

func TestDocsHomeShareSkipped(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.shares = []string{"docs/handover/shared", "docs/handover/one.md"}
	f.box("docs/handover/shared/a.md", "s\n")
	f.box("docs/handover/one.md", "")
	wantCounts(t, f.run(), 0, 0, 0, 0)
	for _, rel := range []string{"docs/handover/shared/a.md", "docs/handover/one.md"} {
		if _, ok := f.read(rel); ok {
			t.Fatalf("%s reached of", rel)
		}
	}
}

func TestDocsHomeSymlinks(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	outside := filepath.Join(t.TempDir(), "outside")
	mkdirMode(t, outside)
	secret := filepath.Join(t.TempDir(), "secret.md")
	writeMode(t, secret, "secret\n")
	// A symlinked source doc and a symlinked source dir in the clone.
	mkdirMode(t, filepath.Join(f.dir, "docs/handover"))
	if err := os.Symlink(secret, filepath.Join(f.dir, "docs/handover/link.md")); err != nil {
		t.Fatal(err)
	}
	ldir := filepath.Join(t.TempDir(), "ldir")
	writeMode(t, filepath.Join(ldir, "a.md"), "a\n")
	if err := os.Symlink(ldir, filepath.Join(f.dir, "docs/handover/ldir")); err != nil {
		t.Fatal(err)
	}
	wantCounts(t, f.run(), 0, 0, 0, 0)
	if _, err := os.Lstat(filepath.Join(f.of, "docs/handover/link.md")); err == nil {
		t.Fatal("a symlinked source doc was copied")
	}
	if _, err := os.Lstat(filepath.Join(f.of, "docs/handover/ldir")); err == nil {
		t.Fatal("a symlinked source dir was entered")
	}

	// A destination component that is a symlink to outside.
	f.box("docs/handover/box/x.md", "x\n")
	f.box("out/ok.md", "ok\n") // a doc elsewhere still comes home in the same run
	if err := os.RemoveAll(filepath.Join(f.of, "docs/handover")); err != nil {
		t.Fatal(err)
	}
	mkdirMode(t, filepath.Join(f.of, "docs"))
	if err := os.Symlink(outside, filepath.Join(f.of, "docs/handover")); err != nil {
		t.Fatal(err)
	}
	res := DocsHome(context.Background(), f.rec, DocsRequest{Of: f.of, Dir: f.dir, DataDir: f.data, Home: f.home})
	if res.Error != "" || res.Copied != 1 || len(res.Paths) != 1 || res.Paths[0] != "out/ok.md" {
		t.Fatalf("want only out/ok.md copied, no error: %+v", res)
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("outside dir got %d entries", len(ents))
	}
}

func TestDocsHomeNonRegular(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	mkdirMode(t, filepath.Join(f.dir, "docs/handover"))
	if err := unix.Mkfifo(filepath.Join(f.dir, "docs/handover/f.md"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.box("docs/handover/ok.md", "ok\n")
	wantCounts(t, f.run(), 1, 0, 0, 0)
	if _, err := os.Lstat(filepath.Join(f.of, "docs/handover/f.md")); err == nil {
		t.Fatal("a FIFO was copied")
	}
}

func TestDocsHomeHostWins(t *testing.T) {
	t.Parallel()
	// Host content differs, no ledger: the host's copy is kept.
	f := newDocsFx(t)
	f.host("docs/handover/x.md", "host\n")
	f.box("docs/handover/x.md", "box\n")
	res := f.run()
	wantCounts(t, res, 0, 1, 0, 0)
	if len(res.KeptPaths) != 1 || res.KeptPaths[0] != "docs/handover/x.md" {
		t.Fatalf("kept paths %v", res.KeptPaths)
	}
	if got, _ := f.read("docs/handover/x.md"); got != "host\n" {
		t.Fatalf("host bytes changed: %q", got)
	}

	// CuliBox's own unedited copy: updated.
	g := newDocsFx(t)
	g.box("docs/handover/y.md", "v1\n")
	wantCounts(t, g.run(), 1, 0, 0, 0)
	g.box("docs/handover/y.md", "v2\n")
	wantCounts(t, g.run(), 1, 0, 0, 0)
	if got, _ := g.read("docs/handover/y.md"); got != "v2\n" {
		t.Fatalf("not updated: %q", got)
	}
	if e := g.ledger().Files["docs/handover/y.md"]; e.SHA != memhome.SHA([]byte("v2\n")) {
		t.Fatalf("ledger not updated: %+v", e)
	}
	// The host edits it: the next box change keeps the host's version.
	g.host("docs/handover/y.md", "host edit\n")
	g.box("docs/handover/y.md", "v3\n")
	wantCounts(t, g.run(), 0, 1, 0, 0)
	if got, _ := g.read("docs/handover/y.md"); got != "host edit\n" {
		t.Fatalf("host edit lost: %q", got)
	}

	// Equal content: nothing.
	h := newDocsFx(t)
	h.host("docs/handover/z.md", "same\n")
	h.box("docs/handover/z.md", "same\n")
	wantCounts(t, h.run(), 0, 0, 0, 0)
	if _, ok := h.ledger().Files["docs/handover/z.md"]; ok {
		t.Fatal("a host-written file was claimed as CuliBox's copy")
	}
}

func TestDocsHomeOtherCloneName(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("docs/handover/x.md", "from a\n")
	wantCounts(t, f.run(), 1, 0, 0, 0)
	other := filepath.Join(filepath.Dir(f.dir), "box-b")
	writeMode(t, filepath.Join(other, "docs/handover/x.md"), "from b\n")
	res := f.runDir(other)
	wantCounts(t, res, 1, 0, 0, 0)
	if len(res.Paths) != 1 || res.Paths[0] != "docs/handover/x.box-b.md" {
		t.Fatalf("paths %v", res.Paths)
	}
	if got, _ := f.read("docs/handover/x.md"); got != "from a\n" {
		t.Fatalf("original changed: %q", got)
	}
	if got, _ := f.read("docs/handover/x.box-b.md"); got != "from b\n" {
		t.Fatalf("other clone's copy: %q", got)
	}
	// Nothing changed: nothing more.
	wantCounts(t, f.runDir(other), 0, 0, 0, 0)
	// b edits its doc: its own alt copy is updated, a's is untouched.
	writeMode(t, filepath.Join(other, "docs/handover/x.md"), "from b 2\n")
	wantCounts(t, f.runDir(other), 1, 0, 0, 0)
	if got, _ := f.read("docs/handover/x.box-b.md"); got != "from b 2\n" {
		t.Fatalf("alt copy not updated: %q", got)
	}
	if got, _ := f.read("docs/handover/x.md"); got != "from a\n" {
		t.Fatalf("original changed: %q", got)
	}
}

func TestDocsHomeCaps(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	for i := 0; i < 1005; i++ {
		f.box(fmt.Sprintf("docs/handover/many/%04d.md", i), fmt.Sprintf("%d\n", i))
	}
	big := filepath.Join(f.dir, "docs/handover/big.md")
	writeMode(t, big, "")
	if err := os.Truncate(big, 17<<20); err != nil {
		t.Fatal(err)
	}
	f.box("docs/handover/node_modules/a.md", "nm\n")
	f.box("docs/handover/cache/a.md", "c\n")
	f.box("docs/handover/cache/CACHEDIR.TAG", "Signature: 8a477f597d28d172789f06886806bc55\n")
	f.box(".git/x.md", "g\n")
	res := f.run()
	wantCounts(t, res, 1000, 0, 0, 0)
	if len(res.Paths) != 5 {
		t.Fatalf("paths %d, want the first 5", len(res.Paths))
	}
	wantCounts(t, f.run(), 5, 0, 0, 0)
	wantCounts(t, f.run(), 0, 0, 0, 0)
	for _, rel := range []string{"docs/handover/big.md", "docs/handover/node_modules/a.md", "docs/handover/cache/a.md"} {
		if _, ok := f.read(rel); ok {
			t.Fatalf("%s reached of", rel)
		}
	}
}

func TestDocsHomeReportsOncePerContent(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("notes.md", "n1\n")
	f.box(".claude/settings.local.json", "{}")
	f.host("docs/handover/k.md", "host\n")
	f.box("docs/handover/k.md", "box\n")
	f.box("README.md", "readme\n")
	wantCounts(t, f.run(), 0, 1, 1, 1)
	f.rec.reset()
	res := f.run()
	wantCounts(t, res, 0, 0, 0, 0)
	if res.HostLoadedWhere != "" || len(res.KeptPaths) != 0 {
		t.Fatalf("second run reported again: %+v", res)
	}
	if n := len(f.rec.calls); n != 0 {
		t.Fatalf("second run with nothing changed ran git %d times", n)
	}
	f.box("notes.md", "n2\n")
	wantCounts(t, f.run(), 0, 0, 1, 0)
}

func TestDocsHomeLiteralNames(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("out/:(glob)*.md", "glob\n")
	f.box("out/-n.md", "dash\n")
	f.box("out/a\nb.md", "nl\n")
	res := f.run()
	wantCounts(t, res, 2, 0, 0, 0)
	if got, _ := f.read("out/:(glob)*.md"); got != "glob\n" {
		t.Fatalf("glob name: %q", got)
	}
	if got, _ := f.read("out/-n.md"); got != "dash\n" {
		t.Fatalf("dash name: %q", got)
	}
	if _, ok := f.read("out/a\nb.md"); ok {
		t.Fatal("a name with a newline was copied")
	}
}

func TestDocsHomeNoGitInClone(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("docs/handover/x.md", "x\n")
	f.box("notes.md", "n\n")
	f.box("README.md", "changed\n")
	f.rec.reset()
	f.run()
	if len(f.rec.calls) == 0 {
		t.Fatal("no git call recorded")
	}
	for _, c := range f.rec.calls {
		if c.dir != f.of {
			t.Fatalf("git ran in %s, want only %s: %v", c.dir, f.of, c.args)
		}
		if !strings.HasPrefix(strings.Join(c.args, " "), strings.Join(hardenFlags, " ")) {
			t.Fatalf("git call not hardened: %v", c.args)
		}
	}
}

func TestDocsHomeLedgerFileMode(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("docs/handover/x.md", "x\n")
	f.run()
	ents, err := os.ReadDir(filepath.Join(f.data, "docs-home"))
	if err != nil || len(ents) != 1 {
		t.Fatalf("ledger dir: %v %v", ents, err)
	}
	st, err := os.Stat(filepath.Join(f.data, "docs-home", ents[0].Name()))
	if err != nil || st.Mode().Perm() != 0o600 || !st.Mode().IsRegular() {
		t.Fatalf("ledger mode %v %v", st.Mode(), err)
	}
	if len(strings.TrimSuffix(ents[0].Name(), ".json")) != 16 {
		t.Fatalf("ledger name %s", ents[0].Name())
	}
}

// Not parallel: it sets hookBeforeDocWrite.
func TestDocsHomeNeverReplacesARacingFile(t *testing.T) {
	f := newDocsFx(t)
	t.Cleanup(func() { hookBeforeDocWrite = nil })
	// A new file: the host writes the name between the check and the link.
	hookBeforeDocWrite = func(rel string) {
		if rel == "docs/handover/new.md" {
			writeMode(t, filepath.Join(f.of, rel), "host raced\n")
		}
	}
	f.box("docs/handover/new.md", "box\n")
	wantCounts(t, f.run(), 0, 1, 0, 0)
	if got, _ := f.read("docs/handover/new.md"); got != "host raced\n" {
		t.Fatalf("racing host file replaced: %q", got)
	}
	// An update of CuliBox's own copy: the host edits it right before the rename.
	hookBeforeDocWrite = nil
	f.box("docs/handover/own.md", "v1\n")
	wantCounts(t, f.run(), 1, 0, 0, 0)
	hookBeforeDocWrite = func(rel string) {
		if rel == "docs/handover/own.md" {
			writeMode(t, filepath.Join(f.of, rel), "host edit\n")
		}
	}
	f.box("docs/handover/own.md", "v2\n")
	wantCounts(t, f.run(), 0, 1, 0, 0)
	if got, _ := f.read("docs/handover/own.md"); got != "host edit\n" {
		t.Fatalf("host edit replaced: %q", got)
	}
	ents, _ := os.ReadDir(filepath.Join(f.of, "docs/handover"))
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".culibox-") {
			t.Fatalf("temp file left: %s", e.Name())
		}
	}
}

func TestDocsHomeTwoClonesAtOnce(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	other := filepath.Join(filepath.Dir(f.dir), "box-b")
	f.box("docs/handover/a/1.md", "a\n")
	writeMode(t, filepath.Join(other, "docs/handover/b/1.md"), "b\n")
	var wg sync.WaitGroup
	for _, dir := range []string{f.dir, other} {
		wg.Add(1)
		go func(dir string) {
			defer wg.Done()
			res := DocsHome(context.Background(), f.rec, DocsRequest{Of: f.of, Dir: dir, DataDir: f.data, Home: f.home})
			if res.Error != "" || res.Copied != 1 {
				t.Errorf("%s: %+v", dir, res)
			}
		}(dir)
	}
	wg.Wait()
	l := f.ledger()
	if len(l.Files) != 2 {
		t.Fatalf("ledger lost a writer: %+v", l.Files)
	}
}

func TestDocsHomeRefusedDestinationReportedOnce(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("docs/handover/box/x.md", "x\n")
	mkdirMode(t, filepath.Join(f.of, "docs/handover"))
	writeMode(t, filepath.Join(f.of, "docs/handover/box"), "a file where a dir belongs\n")
	wantCounts(t, f.run(), 0, 0, 0, 0)
	f.rec.reset()
	wantCounts(t, f.run(), 0, 0, 0, 0)
	if n := len(f.rec.calls); n != 0 {
		t.Fatalf("a refused destination is checked again every run: %d git calls", n)
	}
}

func TestDocsHomeForgetsGoneClones(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	gone := filepath.Join(filepath.Dir(f.dir), "box-gone")
	writeMode(t, filepath.Join(gone, "notes.md"), "n\n")
	wantCounts(t, f.runDir(gone), 0, 0, 1, 0)
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	f.box("notes.md", "m\n")
	wantCounts(t, f.run(), 0, 0, 1, 0)
	l := f.ledger()
	if _, ok := l.Reported[resolvedDir(gone)]; ok || len(l.Reported) != 1 {
		t.Fatalf("a gone clone stays in the ledger: %+v", l.Reported)
	}
}
