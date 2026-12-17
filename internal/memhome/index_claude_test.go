package memhome

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHostBlockRewritesRelativeLinks(t *testing.T) {
	in := "- [A](a.md) — x\n- [W](https://x/y.md)\n- [S](#sec)\n- [R](/abs.md)\n"
	got := string(HostBlock([]byte(in), nil))
	for _, want := range []string{"- [A](host/a.md) — x", "- [W](https://x/y.md)", "- [S](#sec)", "- [R](/abs.md)"} {
		if !strings.Contains(got, want+"\n") {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if !strings.HasPrefix(got, BlockStart+"\n") || !strings.HasSuffix(got, BlockEnd) {
		t.Errorf("markers wrong:\n%s", got)
	}
}

func TestHostBlockNilIndex(t *testing.T) {
	if HostBlock(nil, nil) != nil {
		t.Fatal("want nil")
	}
}

func TestHostBlockExcludes(t *testing.T) {
	in := "- [N](n.md) — drop\n- [K](k.md) — keep\n"
	got := string(HostBlock([]byte(in), map[string]bool{"n.md": true}))
	if strings.Contains(got, "n.md") || !strings.Contains(got, "host/k.md") {
		t.Fatalf("got\n%s", got)
	}
}

func lineCount(b []byte) int { return bytes.Count(b, []byte("\n")) + 1 }

func TestHostBlockBudget(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&sb, "- [N%d](n%d.md) — d\n", i, i)
	}
	got := HostBlock([]byte(sb.String()), nil)
	if lineCount(got) != BlockMaxLines {
		t.Fatalf("lines = %d", lineCount(got))
	}
	lines := strings.Split(string(got), "\n")
	kept := len(lines) - 3 // start, pointer, end
	want := fmt.Sprintf("- [More host notes](host/MEMORY.md) — %d more index lines", 200-kept)
	if lines[len(lines)-2] != want || lines[len(lines)-1] != BlockEnd {
		t.Fatalf("tail = %q / %q, want %q", lines[len(lines)-2], lines[len(lines)-1], want)
	}
	if lines[1] != "- [N0](host/n0.md) — d" {
		t.Fatalf("first = %q", lines[1])
	}

	sb.Reset()
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&sb, "- [N%d](n%d.md) — %s\n", i, i, strings.Repeat("x", 600))
	}
	got = HostBlock([]byte(sb.String()), nil)
	if len(got)+1 > BlockMaxBytes {
		t.Fatalf("bytes = %d", len(got)+1)
	}
	if !strings.Contains(string(got), "[More host notes](host/MEMORY.md)") {
		t.Fatal("no pointer")
	}
}

func TestHostBlockFitsWithoutPointer(t *testing.T) {
	got := string(HostBlock([]byte("- [A](a.md)\n- [B](b.md)\n"), nil))
	if strings.Contains(got, "More host notes") {
		t.Fatalf("pointer added:\n%s", got)
	}
}

func TestHostBlockDropsMarkersFromSource(t *testing.T) {
	in := BlockStart + "\n- [A](a.md)\n" + BlockEnd + "\n"
	got := string(HostBlock([]byte(in), nil))
	if strings.Count(got, BlockStart) != 1 || strings.Count(got, BlockEnd) != 1 {
		t.Fatalf("got\n%s", got)
	}
}

func convRoot(t *testing.T) (string, *os.Root) {
	d := t.TempDir()
	return d, openRoot(t, d)
}

const memRel = "slug/memory"

func readIdx(t *testing.T, d string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(d, memRel, "MEMORY.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func seedIdx(t *testing.T, d, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(d, memRel), 0o700); err != nil {
		t.Fatal(err)
	}
	writeF(t, filepath.Join(d, memRel, "MEMORY.md"), []byte(content))
}

func TestWriteBlockPrepends(t *testing.T) {
	d, r := convRoot(t)
	seedIdx(t, d, "- [Mine](mine.md)\n")
	blk := HostBlock([]byte("- [A](a.md)\n"), nil)
	ch, err := WriteBlock(r, memRel, blk)
	if err != nil || !ch {
		t.Fatalf("ch=%v err=%v", ch, err)
	}
	if got, want := readIdx(t, d), string(blk)+"\n- [Mine](mine.md)\n"; got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestWriteBlockReplaces(t *testing.T) {
	d, r := convRoot(t)
	rest := "- [Mine](mine.md)\nno newline at end"
	seedIdx(t, d, string(HostBlock([]byte("- [Old](old.md)\n"), nil))+"\n"+rest)
	blk := HostBlock([]byte("- [New](new.md)\n"), nil)
	ch, err := WriteBlock(r, memRel, blk)
	if err != nil || !ch {
		t.Fatalf("ch=%v err=%v", ch, err)
	}
	if got, want := readIdx(t, d), string(blk)+"\n"+rest; got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestWriteBlockNoOp(t *testing.T) {
	d, r := convRoot(t)
	blk := HostBlock([]byte("- [A](a.md)\n"), nil)
	seedIdx(t, d, string(blk)+"\nrest\n")
	p := filepath.Join(d, memRel, "MEMORY.md")
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	ch, err := WriteBlock(r, memRel, blk)
	if err != nil || ch {
		t.Fatalf("ch=%v err=%v", ch, err)
	}
	fi, _ := os.Stat(p)
	if !fi.ModTime().Equal(old) {
		t.Fatal("mtime changed")
	}
}

func TestWriteBlockRemovesWhenNil(t *testing.T) {
	d, r := convRoot(t)
	blk := HostBlock([]byte("- [A](a.md)\n"), nil)
	seedIdx(t, d, string(blk)+"\n- [Mine](mine.md)\n")
	ch, err := WriteBlock(r, memRel, nil)
	if err != nil || !ch {
		t.Fatalf("ch=%v err=%v", ch, err)
	}
	if got := readIdx(t, d); got != "- [Mine](mine.md)\n" {
		t.Fatalf("got %q", got)
	}
}

func TestWriteBlockNilWithNothingToRemove(t *testing.T) {
	d, r := convRoot(t)
	ch, err := WriteBlock(r, memRel, nil)
	if err != nil || ch {
		t.Fatalf("ch=%v err=%v", ch, err)
	}
	if _, err := os.Stat(filepath.Join(d, "slug")); err == nil {
		t.Fatal("dir created for nothing")
	}
}

func TestWriteBlockStartWithoutEnd(t *testing.T) {
	d, r := convRoot(t)
	old := "line one\n" + BlockStart + "\nline two\n"
	seedIdx(t, d, old)
	blk := HostBlock([]byte("- [A](a.md)\n"), nil)
	if _, err := WriteBlock(r, memRel, blk); err != nil {
		t.Fatal(err)
	}
	if got, want := readIdx(t, d), string(blk)+"\n"+old; got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
	// and a second run swaps only the complete block
	blk2 := HostBlock([]byte("- [B](b.md)\n"), nil)
	if _, err := WriteBlock(r, memRel, blk2); err != nil {
		t.Fatal(err)
	}
	if got, want := readIdx(t, d), string(blk2)+"\n"+old; got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

func TestWriteBlockRefusesSymlinkedIndex(t *testing.T) {
	d, r := convRoot(t)
	if err := os.MkdirAll(filepath.Join(d, memRel), 0o700); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "target")
	writeF(t, out, []byte("keep"))
	if err := os.Symlink(out, filepath.Join(d, memRel, "MEMORY.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteBlock(r, memRel, HostBlock([]byte("- [A](a.md)\n"), nil)); err == nil {
		t.Fatal("want error")
	}
	if b, _ := os.ReadFile(out); string(b) != "keep" {
		t.Fatalf("target changed: %q", b)
	}
}

func TestWriteBlockRefusesNonRegularIndex(t *testing.T) {
	d, r := convRoot(t)
	if err := os.MkdirAll(filepath.Join(d, memRel, "MEMORY.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteBlock(r, memRel, HostBlock([]byte("- [A](a.md)\n"), nil)); err == nil {
		t.Fatal("want error")
	}
}

func TestWriteBlockRefusesSymlinkedDir(t *testing.T) {
	d, r := convRoot(t)
	out := t.TempDir()
	if err := os.Symlink(out, filepath.Join(d, "slug")); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteBlock(r, memRel, HostBlock([]byte("- [A](a.md)\n"), nil)); err == nil {
		t.Fatal("want error")
	}
	if es, _ := os.ReadDir(out); len(es) != 0 {
		t.Fatalf("wrote through link: %v", es)
	}
	// the inner dir as a symlink too
	d2, r2 := convRoot(t)
	if err := os.Mkdir(filepath.Join(d2, "slug"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(d2, "slug", "memory")); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteBlock(r2, memRel, HostBlock([]byte("- [A](a.md)\n"), nil)); err == nil {
		t.Fatal("want error")
	}
	if es, _ := os.ReadDir(out); len(es) != 0 {
		t.Fatalf("wrote through link: %v", es)
	}
}

func TestWriteBlockCreatesDir(t *testing.T) {
	d, r := convRoot(t)
	blk := HostBlock([]byte("- [A](a.md)\n"), nil)
	if _, err := WriteBlock(r, memRel, blk); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"slug", memRel} {
		fi, err := os.Stat(filepath.Join(d, p))
		if err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", p, fi, err)
		}
	}
	fi, _ := os.Stat(filepath.Join(d, memRel, "MEMORY.md"))
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	if got := readIdx(t, d); got != string(blk)+"\n" {
		t.Fatalf("got %q", got)
	}
}

func TestBoxLines(t *testing.T) {
	blk := HostBlock([]byte("- [A](a.md)\n"), nil)
	if got := string(BoxLines([]byte(string(blk) + "\nmine\n"))); got != "mine\n" {
		t.Fatalf("got %q", got)
	}
	if got := string(BoxLines([]byte("mine\n"))); got != "mine\n" {
		t.Fatalf("got %q", got)
	}
}

func TestIndexLinks(t *testing.T) {
	idx := "# Memory\n- [A](a.md) — x\n- [W](https://x/y.md)\n- [S](#s)\n- [R](/abs.md)\n- [M](mailto:a@b.c)\n- [B](sub/b.md) and [C](c.md)\nplain\n"
	got := IndexLinks([]byte(idx))
	want := []IndexEntry{{"- [A](a.md) — x", "a.md"}, {"- [B](sub/b.md) and [C](c.md)", "sub/b.md"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestRewriteLinkTarget(t *testing.T) {
	if got := RewriteLinkTarget("- [A](a.md) — x [a.md](a.md)", "a.md", "a.box.md"); got != "- [A](a.box.md) — x [a.md](a.box.md)" {
		t.Fatalf("got %q", got)
	}
	if got := RewriteLinkTarget("- [A](ba.md)", "a.md", "z.md"); got != "- [A](ba.md)" {
		t.Fatalf("got %q", got)
	}
}

func TestWrittenBlockWithinByteCap(t *testing.T) {
	for n := 90; n < 700; n += 13 {
		var sb strings.Builder
		for i := 0; i < 60; i++ {
			fmt.Fprintf(&sb, "- [N%d](n%d.md) — %s\n", i, i, strings.Repeat("x", n))
		}
		d, r := convRoot(t)
		blk := HostBlock([]byte(sb.String()), nil)
		if _, err := WriteBlock(r, memRel, blk); err != nil {
			t.Fatal(err)
		}
		if got := readIdx(t, d); len(got) > BlockMaxBytes {
			t.Fatalf("n=%d: block on disk is %d bytes", n, len(got))
		}
	}
}

// An index line from a box loses Unicode line and paragraph separators and
// bidi controls too, as clone.Sanitize does: no visual line break or reorder
// reaches the host MEMORY.md.
func TestCleanLineDropsUnicodeSeparatorsAndBidi(t *testing.T) {
	in := "- [a](a.md) x\u2028y\u2029z \u202aA\u202bB\u202cC\u202dD\u202eE \u2066F\u2067G\u2068H\u2069I"
	got := cleanLine(in)
	if got != "- [a](a.md) xyz ABCDE FGHI" {
		t.Fatalf("cleanLine = %q", got)
	}
}
