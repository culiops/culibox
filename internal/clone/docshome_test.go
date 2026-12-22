package clone

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
	toolDirs            []string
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
	res := DocsHome(context.Background(), f.rec, DocsRequest{Of: f.of, Dir: dir, Shares: f.shares, DataDir: f.data, Home: f.home, ToolDirs: f.toolDirs})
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
	f.box(".claude/notes.md", "n\n")
	f.box(".claude/settings.local.json", `{"hooks":{}}`) // not doc-like (R14): never a candidate
	f.box("sub/CLAUDE.md", "c\n")
	f.box("x.mdc", "m\n")
	f.box(".vscode/notes.md", "v\n") // .vscode is a MergeDenyTop dir: the guard denies it
	f.box(".next/a.md", "{}")        // a dot dir the guard does not deny: never copied, never counted
	f.box("docs/handover/.draft.md", "d\n")
	f.box("docs/handover/AGENTS.md", "a\n")
	res := f.run()
	wantCounts(t, res, 0, 0, 0, 5)
	if res.HostLoadedWhere != ".claude/" {
		t.Fatalf("where %q", res.HostLoadedWhere)
	}
	for _, rel := range []string{".claude/notes.md", ".claude/settings.local.json", "sub/CLAUDE.md", "x.mdc", ".vscode/notes.md",
		".next/a.md", "docs/handover/.draft.md", "docs/handover/AGENTS.md"} {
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
	f.box(".claude/notes.md", "c\n")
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

func TestDocsHomeJSONNotCopied(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("out/terraform.auto.tfvars.json", `{"a":1}`)
	f.box("out/local.settings.json", `{}`)
	f.box("out/ok.md", "ok\n")
	res := f.run()
	wantCounts(t, res, 1, 0, 0, 0)
	for _, rel := range []string{"out/terraform.auto.tfvars.json", "out/local.settings.json"} {
		if _, ok := f.read(rel); ok {
			t.Fatalf("%s reached of", rel)
		}
	}
}

func TestDocsHomeAltNameNeedsIgnore(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	writeMode(t, filepath.Join(f.of, ".gitignore"), "docs/handover/x.md\n") // only that exact file
	f.box("docs/handover/x.md", "from a\n")
	wantCounts(t, f.run(), 1, 0, 0, 0)
	other := filepath.Join(filepath.Dir(f.dir), "box-b")
	writeMode(t, filepath.Join(other, "docs/handover/x.md"), "from b\n")
	res := f.runDir(other)
	wantCounts(t, res, 0, 1, 0, 0)
	if _, ok := f.read("docs/handover/x.box-b.md"); ok {
		t.Fatal("an alternate name git does not ignore was written")
	}
	if got, _ := f.read("docs/handover/x.md"); got != "from a\n" {
		t.Fatalf("original changed: %q", got)
	}
}

func TestDocsHomeAltNameTrackedKept(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("docs/handover/x.md", "from a\n")
	wantCounts(t, f.run(), 1, 0, 0, 0)
	f.host("docs/handover/x.box-b.md", "tracked\n")
	fixtureGit(t, f.of, "add", "-f", "--", "docs/handover/x.box-b.md")
	other := filepath.Join(filepath.Dir(f.dir), "box-b")
	writeMode(t, filepath.Join(other, "docs/handover/x.md"), "from b\n")
	wantCounts(t, f.runDir(other), 0, 1, 0, 0)
	if got, _ := f.read("docs/handover/x.box-b.md"); got != "tracked\n" {
		t.Fatalf("tracked alt name changed: %q", got)
	}
}

func TestDocsHomeHostLoadedWhereAgentName(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("sub/CLAUDE.md", "c\n")
	res := f.run()
	if res.HostLoaded != 1 || res.HostLoadedWhere != "CLAUDE.md" {
		t.Fatalf("%+v", res)
	}
	g := newDocsFx(t)
	g.box("docs/handover/rules.mdc", "r\n")
	if res := g.run(); res.HostLoadedWhere != "rules.mdc" {
		t.Fatalf("%+v", res)
	}
}

// mangleGit answers check-ignore for a batch holding "bad" with a name it was
// not given (as an NFD spelling of an NFC name would come back).
type mangleGit struct{ *recGit }

func (m mangleGit) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	b, err := io.ReadAll(stdin)
	if err != nil {
		return nil, err
	}
	if slices.Contains(args, "check-ignore") && bytes.Contains(b, []byte("bad")) {
		return []byte(":(top)out/BAD-other.md\x00"), nil
	}
	return m.recGit.RunStdin(ctx, dir, env, bytes.NewReader(b), args...)
}

// Not parallel: it sets docsListBatch.
func TestDocsHomeIgnoreOutputMismatch(t *testing.T) {
	f := newDocsFx(t)
	old := docsListBatch
	docsListBatch = 1
	t.Cleanup(func() { docsListBatch = old })
	f.box("out/bad.md", "b\n")
	f.box("out/good.md", "g\n")
	res := DocsHome(context.Background(), mangleGit{f.rec}, DocsRequest{Of: f.of, Dir: f.dir, DataDir: f.data, Home: f.home})
	if res.Error != "" || res.Copied != 1 || len(res.Paths) != 1 || res.Paths[0] != "out/good.md" {
		t.Fatalf("one odd batch failed the run: %+v", res)
	}
	if _, ok := f.read("out/bad.md"); ok {
		t.Fatal("a path the ignore check did not answer for was copied")
	}
}

// Not parallel: it sets hookDocRead.
func TestDocsHomeUnchangedNotReread(t *testing.T) {
	f := newDocsFx(t)
	var reads []string
	hookDocRead = func(rel string) { reads = append(reads, rel) }
	t.Cleanup(func() { hookDocRead = nil })
	f.box("out/a.md", "a\n")
	f.box("notes.md", "n\n")
	f.box("README.md", "readme\n")
	f.run()
	reads = nil
	f.run()
	if len(reads) != 0 {
		t.Fatalf("unchanged docs read again: %v", reads)
	}
	f.box("out/a.md", "a2\n")
	f.run()
	if !slices.Contains(reads, "out/a.md") {
		t.Fatalf("a changed doc was not read: %v", reads)
	}
}

// Not parallel: it sets docsNow and hookDocRead.
func TestDocsHomeResumesAfterCut(t *testing.T) {
	f := newDocsFx(t)
	now := time.Unix(1e9, 0)
	docsNow = func() time.Time { return now }
	hookDocRead = func(string) { now = now.Add(time.Second) }
	t.Cleanup(func() { docsNow, hookDocRead = time.Now, nil })
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		f.box("out/"+n+".md", n+"\n")
	}
	run := func() DocsResult {
		return DocsHome(context.Background(), f.rec, DocsRequest{Of: f.of, Dir: f.dir, DataDir: f.data, Home: f.home, Budget: 2500 * time.Millisecond})
	}
	r1 := run()
	if r1.Error != "" || r1.Copied == 0 || r1.Copied == 5 {
		t.Fatalf("first run should be cut part way: %+v", r1)
	}
	r2 := run()
	if r2.Error != "" || r2.Copied == 0 {
		t.Fatalf("the second run did not resume past the cut: %+v", r2)
	}
	for i := 0; i < 3; i++ {
		run()
	}
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		if _, ok := f.read("out/" + n + ".md"); !ok {
			t.Fatalf("out/%s.md never came home", n)
		}
	}
}

func TestDocsHomeNotIgnoredThenIgnored(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("notes/n.md", "n\n")
	wantCounts(t, f.run(), 0, 0, 1, 0)
	writeMode(t, filepath.Join(f.of, ".gitignore"), "docs/handover/\nout/\nnotes/\n")
	wantCounts(t, f.run(), 1, 0, 0, 0)
	if got, _ := f.read("notes/n.md"); got != "n\n" {
		t.Fatalf("not copied after the user ignored it: %q", got)
	}
}

func TestDocsHomeKeptThenHostDeletes(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.host("docs/handover/k.md", "host\n")
	f.box("docs/handover/k.md", "box\n")
	wantCounts(t, f.run(), 0, 1, 0, 0)
	wantCounts(t, f.run(), 0, 0, 0, 0)
	if err := os.Remove(filepath.Join(f.of, "docs/handover/k.md")); err != nil {
		t.Fatal(err)
	}
	wantCounts(t, f.run(), 1, 0, 0, 0)
	if got, _ := f.read("docs/handover/k.md"); got != "box\n" {
		t.Fatalf("not copied after the host deleted its file: %q", got)
	}
}

func TestDocsHomeRefusedThenFixed(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("docs/handover/box/x.md", "x\n")
	mkdirMode(t, filepath.Join(f.of, "docs/handover"))
	writeMode(t, filepath.Join(f.of, "docs/handover/box"), "a file where a dir belongs\n")
	wantCounts(t, f.run(), 0, 0, 0, 0)
	if err := os.Remove(filepath.Join(f.of, "docs/handover/box")); err != nil {
		t.Fatal(err)
	}
	wantCounts(t, f.run(), 1, 0, 0, 0)
}

// failAltGit fails every ignore check that names an alternate name of box-b
// (the alt step's first git call: tracked paths come from one listing).
type failAltGit struct{ *recGit }

func (f failAltGit) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	b, err := io.ReadAll(stdin)
	if err != nil {
		return nil, err
	}
	if bytes.Contains(b, []byte(".box-b.md")) {
		return nil, errors.New("git failed")
	}
	return f.recGit.RunStdin(ctx, dir, env, bytes.NewReader(b), args...)
}

func TestDocsHomeAltStepErrorKeepsFirstPassCopies(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.box("docs/handover/x.md", "from a\n")
	wantCounts(t, f.run(), 1, 0, 0, 0)
	other := filepath.Join(filepath.Dir(f.dir), "box-b")
	writeMode(t, filepath.Join(other, "docs/handover/x.md"), "from b\n")
	writeMode(t, filepath.Join(other, "docs/handover/y.md"), "y1\n")
	res := DocsHome(context.Background(), failAltGit{f.rec}, DocsRequest{Of: f.of, Dir: other, DataDir: f.data, Home: f.home})
	if res.Error == "" || res.Copied != 1 {
		t.Fatalf("want the first-pass copy and an error: %+v", res)
	}
	if e := f.ledger().Files["docs/handover/y.md"]; e.SHA != memhome.SHA([]byte("y1\n")) || e.CloneDir != resolvedDir(other) {
		t.Fatalf("first-pass copy not in the ledger: %+v", e)
	}
	// The box edits it: CuliBox's own copy is updated, not kept.
	writeMode(t, filepath.Join(other, "docs/handover/y.md"), "y2\n")
	res = f.runDir(other)
	if res.Kept != 0 {
		t.Fatalf("CuliBox's own copy counted as the host's: %+v", res)
	}
	if got, _ := f.read("docs/handover/y.md"); got != "y2\n" {
		t.Fatalf("own copy not updated: %q", got)
	}
}

// A clone with many tracked doc-like files and a host index that changed
// (git status, an IDE, the auto-merge): one run costs one git call, not one
// per batch of tracked docs plus the host rules, and the ledger holds no
// entry per tracked doc.
func TestDocsHomeTrackedDocsCostOneGitCall(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	const n = 450
	for i := 0; i < n; i++ {
		rel := fmt.Sprintf("d%d/f%03d.md", i%7, i)
		f.host(rel, fmt.Sprintf("doc %d\n", i))
		f.box(rel, fmt.Sprintf("doc %d\n", i))
	}
	fixtureGit(t, f.of, "add", "-A")
	fixtureGit(t, f.of, "commit", "-q", "-m", "many")
	f.box("out/new.md", "new\n")
	wantCounts(t, f.run(), 1, 0, 0, 0)
	if got := len(f.ledger().Reported[resolvedDir(f.dir)]); got > 2 {
		t.Errorf("ledger holds %d reported entries, want none per tracked doc", got)
	}
	calls := func() []call {
		f.rec.mu.Lock()
		defer f.rec.mu.Unlock()
		return slices.Clone(f.rec.calls)
	}
	for i := 0; i < 2; i++ {
		now := time.Now().Add(time.Duration(i+1) * time.Second)
		if err := os.Chtimes(filepath.Join(f.of, ".git", "index"), now, now); err != nil {
			t.Fatal(err)
		}
		f.rec.reset()
		wantCounts(t, f.run(), 0, 0, 0, 0)
		if got := calls(); len(got) > 1 {
			t.Fatalf("index touched: %d git calls, want at most 1", len(got))
		}
	}
	// Nothing changed at home: no git call at all.
	f.rec.reset()
	wantCounts(t, f.run(), 0, 0, 0, 0)
	if got := calls(); len(got) != 0 {
		t.Fatalf("idle run: %d git calls, want 0: %v", len(got), got)
	}
}

// A path git tracks is never written, even when it is gitignored, missing
// from the work tree, or became tracked after an earlier run listed the index.
func TestDocsHomeNeverWritesATrackedPath(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	f.host("out/forced.md", "host\n")
	fixtureGit(t, f.of, "add", "-f", "--", "out/forced.md")
	fixtureGit(t, f.of, "commit", "-q", "-m", "forced")
	if err := os.Remove(filepath.Join(f.of, "out/forced.md")); err != nil {
		t.Fatal(err)
	}
	f.box("out/forced.md", "box\n")
	f.box("out/first.md", "first\n")
	wantCounts(t, f.run(), 1, 0, 0, 0)
	if _, ok := f.read("out/forced.md"); ok {
		t.Fatal("a tracked path missing from the work tree was written")
	}
	// Tracked after the listing was cached: the moved index is listed again.
	f.host("out/later.md", "host later\n")
	fixtureGit(t, f.of, "add", "-f", "--", "out/later.md")
	if err := os.Remove(filepath.Join(f.of, "out/later.md")); err != nil {
		t.Fatal(err)
	}
	f.box("out/later.md", "box later\n")
	wantCounts(t, f.run(), 0, 0, 0, 0)
	if _, ok := f.read("out/later.md"); ok {
		t.Fatal("a path tracked since the last listing was written")
	}
}

// Instruction files other agent tools load by themselves (Warp, Qwen Code,
// Crush, Amp, Codex) are never copied, in any letter case.
func TestDocsHomeOtherAgentInstructionNames(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	names := []string{"WARP.md", "QWEN.md", "CRUSH.md", "crush.local.md", "AGENT.md", "AGENTS.override.md"}
	for _, n := range names {
		f.box("docs/handover/"+n, "x\n")
	}
	wantCounts(t, f.run(), 0, 0, 0, len(names))
	for _, n := range names {
		if _, ok := f.read("docs/handover/" + n); ok {
			t.Fatalf("%s reached of", n)
		}
	}
}

// trackedCalls counts the whole-index listings recorded since the last reset.
func (f *docsFx) trackedCalls() int {
	f.rec.mu.Lock()
	defer f.rec.mu.Unlock()
	n := 0
	for _, c := range f.rec.calls {
		if i := slices.Index(c.args, "ls-files"); i >= 0 && len(c.args) == i+2 && c.args[i+1] == "-z" {
			n++
		}
	}
	return n
}

// An index replaced in place by one of the same size, in the same mtime tick
// and on the same inode, still gets listed again: the key holds its checksum.
func TestDocsHomeTrackedCacheKeysOnIndexChecksum(t *testing.T) {
	t.Parallel()
	f := newDocsFx(t)
	idx := filepath.Join(f.of, ".git", "index")
	f.host("out/a.md", "same\n")
	f.host("out/b.md", "same\n")
	fixtureGit(t, f.of, "add", "-f", "--", "out/a.md")
	withA, err := os.ReadFile(idx)
	if err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, f.of, "rm", "-q", "--cached", "--", "out/a.md")
	fixtureGit(t, f.of, "add", "-f", "--", "out/b.md")
	withB, err := os.ReadFile(idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(withA) != len(withB) || bytes.Equal(withA, withB) {
		t.Fatalf("fixture: want two indexes of one size, %d and %d bytes", len(withA), len(withB))
	}
	for _, p := range []string{"out/a.md", "out/b.md"} {
		if err := os.Remove(filepath.Join(f.of, p)); err != nil {
			t.Fatal(err)
		}
	}
	tick := time.Unix(1_700_000_000, 0)
	put := func(b []byte) {
		t.Helper()
		fh, err := os.OpenFile(idx, os.O_WRONLY|os.O_TRUNC, 0) // in place: the same inode
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fh.Write(b); err != nil {
			t.Fatal(err)
		}
		if err := fh.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(idx, tick, tick); err != nil {
			t.Fatal(err)
		}
	}
	put(withA)
	f.box("out/c.md", "c\n")
	f.run() // lists the index with out/a.md tracked
	f.rec.reset()
	f.run()
	if n := f.trackedCalls(); n != 0 {
		t.Fatalf("fixture: an unchanged index was listed again: %d", n)
	}
	put(withB)
	f.box("out/b.md", "box\n")
	f.rec.reset()
	f.run()
	if n := f.trackedCalls(); n != 1 {
		t.Fatalf("an index with another checksum was not listed again: %d listings", n)
	}
	if _, ok := f.read("out/b.md"); ok {
		t.Fatal("a path the new index tracks was written")
	}
}

// failListGit fails, or garbles, the whole-index listing; every other call goes to git.
type failListGit struct {
	*recGit
	mode string // "error", "over" (one entry past the token cap), "cut" (no final NUL)
}

func isListing(args []string) bool {
	i := slices.Index(args, "ls-files")
	return i >= 0 && len(args) == i+2 && args[i+1] == "-z"
}

func (g failListGit) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	if !isListing(args) {
		return g.recGit.Stream(ctx, dir, env, stdin, stdout, args...)
	}
	switch g.mode {
	case "over":
		_, err := stdout.Write(append(bytes.Repeat([]byte("a"), maxRawToken+1), 0))
		if err != nil {
			return err
		}
		return nil
	case "cut":
		_, err := stdout.Write([]byte("out/x.md\x00out/y"))
		return err
	}
	return errors.New("git ls-files failed")
}

// listRunOnlyGit is a git that cannot stream: the listing goes through Run, whose
// output cap (maxGitStdout) the real runner enforces as an error.
type listRunOnlyGit struct{ g *recGit }

func (r listRunOnlyGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	if isListing(args) {
		return nil, errors.New("git output is larger than the cap")
	}
	return r.g.Run(ctx, dir, env, args...)
}

func (r listRunOnlyGit) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	return r.g.RunStdin(ctx, dir, env, stdin, args...)
}

// A listing that fails, overflows or is cut short copies nothing, writes
// nothing into clone_of or the ledger, and says so.
func TestDocsHomeTrackedListingFailsClosed(t *testing.T) {
	t.Parallel()
	for name, mk := range map[string]func(*recGit) Git{
		"error":    func(r *recGit) Git { return failListGit{r, "error"} },
		"over cap": func(r *recGit) Git { return failListGit{r, "over"} },
		"cut":      func(r *recGit) Git { return failListGit{r, "cut"} },
		"run cap":  func(r *recGit) Git { return listRunOnlyGit{r} },
	} {
		t.Run(name, func(t *testing.T) {
			f := newDocsFx(t)
			f.box("out/x.md", "x\n")
			res := DocsHome(context.Background(), mk(f.rec), DocsRequest{Of: f.of, Dir: f.dir, DataDir: f.data, Home: f.home})
			if !strings.Contains(res.Error, "cannot list the files tracked at home") || res.Copied != 0 {
				t.Fatalf("res = %+v, want the listing error and no copy", res)
			}
			if _, ok := f.read("out/x.md"); ok {
				t.Fatal("a doc was copied without a listing")
			}
			if _, err := os.Stat(filepath.Join(f.data, "docs-home")); err == nil {
				t.Fatal("a ledger was written by a run that could not list")
			}
		})
	}
}

// An index CuliBox cannot key (missing, a symlink, or behind a .git file of a
// linked worktree) is listed at every run, never reused: a path tracked since
// the last run is still never written.
func TestDocsHomeUnkeyedIndexIsListedEveryRun(t *testing.T) {
	t.Parallel()
	cases := map[string]func(t *testing.T, f *docsFx){
		"missing": func(t *testing.T, f *docsFx) {
			if err := os.Rename(filepath.Join(f.of, ".git", "index"), filepath.Join(f.of, ".git", "index.saved")); err != nil {
				t.Fatal(err)
			}
		},
		"symlink": func(t *testing.T, f *docsFx) {
			idx := filepath.Join(f.of, ".git", "index")
			if err := os.Rename(idx, idx+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("index.real", idx); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newDocsFx(t)
			setup(t, f)
			f.box("out/first.md", "1\n")
			f.run()
			f.rec.reset()
			f.run()
			if n := f.trackedCalls(); n != 1 {
				t.Fatalf("an unkeyed index was reused: %d listings on the second run", n)
			}
		})
	}
	t.Run("linked worktree", func(t *testing.T) {
		f := newDocsFx(t)
		wt := filepath.Join(filepath.Dir(f.of), "linked")
		fixtureGit(t, f.of, "worktree", "add", "-q", wt)
		if fi, err := os.Lstat(filepath.Join(wt, ".git")); err != nil || fi.IsDir() {
			t.Fatalf("fixture: .git of a linked worktree should be a file: %v %v", fi, err)
		}
		run := func() DocsResult {
			return DocsHome(context.Background(), f.rec, DocsRequest{Of: wt, Dir: f.dir, DataDir: f.data, Home: f.home})
		}
		writeMode(t, filepath.Join(wt, "out/later.md"), "host\n")
		f.box("out/first.md", "1\n")
		run()
		fixtureGit(t, wt, "add", "-f", "--", "out/later.md")
		if err := os.Remove(filepath.Join(wt, "out/later.md")); err != nil {
			t.Fatal(err)
		}
		f.box("out/later.md", "box\n")
		f.rec.reset()
		run()
		if n := f.trackedCalls(); n != 1 {
			t.Fatalf("the linked worktree's index was reused: %d listings", n)
		}
		if _, err := os.Lstat(filepath.Join(wt, "out/later.md")); err == nil {
			t.Fatal("a path the worktree tracks was written")
		}
	})
}
