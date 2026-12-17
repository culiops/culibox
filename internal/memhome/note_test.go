package memhome

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoteNameOK(t *testing.T) {
	for _, n := range []string{"a.md", "A-1_b.c.md"} {
		if !NoteNameOK(n) {
			t.Errorf("%q should be ok", n)
		}
	}
	for _, n := range []string{"MEMORY.md", ".x.md", "a b.md", "a/b.md", strings.Repeat("a", 202) + ".md", "a.MD", "", "a.txt", "-a.md"} {
		if NoteNameOK(n) {
			t.Errorf("%q should be refused", n)
		}
	}
	if !NoteNameOK(strings.Repeat("a", 198) + ".md") { // 1 + 200 chars allowed before ".md"
		t.Error("200+ boundary name refused")
	}
}

func TestSHA(t *testing.T) {
	if got := SHA([]byte("abc")); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("got %s", got)
	}
}

func TestClashNames(t *testing.T) {
	got := ClashNames("a.md", "box", "box-abc123")
	want := []string{"a.md", "a.box.md", "a.box-abc123.md"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v", got)
	}
	if got := ClashNames("a.md"); len(got) != 1 || got[0] != "a.md" {
		t.Fatalf("got %v", got)
	}
}

func TestCopyNoteNewSameClash(t *testing.T) {
	d := t.TempDir()
	r := openRoot(t, d)
	names := ClashNames("a.md", "box", "box-abc123")
	w, same, err := CopyNote(r, names, []byte("one"))
	if err != nil || same || w != "a.md" {
		t.Fatalf("%q %v %v", w, same, err)
	}
	fi, _ := os.Stat(filepath.Join(d, "a.md"))
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	w, same, err = CopyNote(r, names, []byte("one"))
	if err != nil || !same || w != "a.md" {
		t.Fatalf("%q %v %v", w, same, err)
	}
	w, same, err = CopyNote(r, names, []byte("two"))
	if err != nil || same || w != "a.box.md" {
		t.Fatalf("%q %v %v", w, same, err)
	}
	w, same, err = CopyNote(r, names, []byte("three"))
	if err != nil || same || w != "a.box-abc123.md" {
		t.Fatalf("%q %v %v", w, same, err)
	}
	if _, _, err = CopyNote(r, names, []byte("four")); !errors.Is(err, ErrNoRoom) {
		t.Fatalf("err = %v", err)
	}
	if got := names2(t, d); strings.Contains(strings.Join(got, ","), ".tmp") {
		t.Fatalf("temp left: %v", got)
	}
}

func names2(t *testing.T, d string) []string { return names(t, d) }

func TestCopyNoteNeverReplacesARacingFile(t *testing.T) {
	d := t.TempDir()
	r := openRoot(t, d)
	hookBeforeLink = func(name string) {
		if name == "a.md" {
			writeF(t, filepath.Join(d, "a.md"), []byte("racer"))
		}
	}
	t.Cleanup(func() { hookBeforeLink = nil })
	w, same, err := CopyNote(r, ClashNames("a.md", "box"), []byte("mine"))
	if err != nil || same || w != "a.box.md" {
		t.Fatalf("%q %v %v", w, same, err)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "a.md")); string(b) != "racer" {
		t.Fatalf("a.md = %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "a.box.md")); string(b) != "mine" {
		t.Fatalf("a.box.md = %q", b)
	}
}

func TestCopyNoteRefusesSymlinkDestination(t *testing.T) {
	d := t.TempDir()
	out := filepath.Join(t.TempDir(), "outside")
	writeF(t, out, []byte("keep"))
	if err := os.Symlink(out, filepath.Join(d, "a.md")); err != nil {
		t.Fatal(err)
	}
	// even a symlink to a file with the same bytes is not "same"
	w, same, err := CopyNote(openRoot(t, d), ClashNames("a.md", "box"), []byte("keep"))
	if err != nil || same || w != "a.box.md" {
		t.Fatalf("%q %v %v", w, same, err)
	}
	if b, _ := os.ReadFile(out); string(b) != "keep" {
		t.Fatal("target changed")
	}
}

func TestReplaceNoteOnlyWhenUnedited(t *testing.T) {
	d := t.TempDir()
	r := openRoot(t, d)
	writeF(t, filepath.Join(d, "a.md"), []byte("old"))
	ok, err := ReplaceNote(r, "a.md", []byte("new"), SHA([]byte("old")))
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "a.md")); string(b) != "new" {
		t.Fatalf("got %q", b)
	}
	writeF(t, filepath.Join(d, "a.md"), []byte("host edit"))
	ok, err = ReplaceNote(r, "a.md", []byte("newer"), SHA([]byte("new")))
	if err != nil || ok {
		t.Fatalf("%v %v", ok, err)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "a.md")); string(b) != "host edit" {
		t.Fatalf("got %q", b)
	}
}

func TestIndexLineFoundBelowBlock(t *testing.T) {
	idx := string(HostBlock([]byte("- [Fact](fact.md) — inside\n"), nil)) + "\n- [Fact](fact.md) — why\n"
	got := IndexLine([]byte(idx), "fact.md", "fact.box.md", []byte("body"))
	if got != "- [Fact](fact.box.md) — why" {
		t.Fatalf("got %q", got)
	}
	// only inside the block: not taken
	only := string(HostBlock([]byte("- [Fact](fact.md) — inside\n"), nil)) + "\n"
	got = IndexLine([]byte(only), "fact.md", "fact.md", []byte("body"))
	if got != "- [fact](fact.md) — box note" {
		t.Fatalf("got %q", got)
	}
}

func TestIndexLineGenerated(t *testing.T) {
	note := []byte("---\nname: x\ndescription: Kiwi rule\n---\nbody\n")
	if got := IndexLine(nil, "fact.md", "fact.md", note); got != "- [fact](fact.md) — Kiwi rule" {
		t.Fatalf("got %q", got)
	}
	if got := IndexLine(nil, "fact.md", "fact.md", []byte("no front matter")); got != "- [fact](fact.md) — box note" {
		t.Fatalf("got %q", got)
	}
	evil := []byte("---\ndescription: a\x1b[31m\rb\x00c\n---\n")
	got := IndexLine(nil, "fact.md", "fact.md", evil)
	for _, r := range got {
		if r < 0x20 || r == 0x7f {
			t.Fatalf("control char in %q", got)
		}
	}
	long := []byte("---\ndescription: " + strings.Repeat("é", 400) + "\n---\n")
	if got := IndexLine(nil, "fact.md", "fact.md", long); len(got) > 300 {
		t.Fatalf("len %d", len(got))
	}
}

func TestAppendIndexLineOwnLine(t *testing.T) {
	d := t.TempDir()
	r := openRoot(t, d)
	if err := AppendIndexLine(r, "- [a](a.md) — x"); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(filepath.Join(d, "MEMORY.md"))
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	if b, _ := os.ReadFile(filepath.Join(d, "MEMORY.md")); string(b) != "- [a](a.md) — x\n" {
		t.Fatalf("got %q", b)
	}
	writeF(t, filepath.Join(d, "MEMORY.md"), []byte("first"))
	if err := AppendIndexLine(r, "second"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "MEMORY.md")); string(b) != "first\nsecond\n" {
		t.Fatalf("got %q", b)
	}
	if err := AppendIndexLine(r, "third"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "MEMORY.md")); string(b) != "first\nsecond\nthird\n" {
		t.Fatalf("got %q", b)
	}
}

func TestAppendIndexLineRefusesSymlink(t *testing.T) {
	d := t.TempDir()
	out := filepath.Join(d, "real")
	writeF(t, out, []byte("keep\n"))
	if err := os.Symlink("real", filepath.Join(d, "MEMORY.md")); err != nil {
		t.Fatal(err)
	}
	if err := AppendIndexLine(openRoot(t, d), "x"); err == nil {
		t.Fatal("want error")
	}
	if b, _ := os.ReadFile(out); string(b) != "keep\n" {
		t.Fatalf("target changed: %q", b)
	}
}

func TestCopyNoteBadNameIsNotNoRoom(t *testing.T) {
	_, _, err := CopyNote(openRoot(t, t.TempDir()), []string{"../x.md"}, []byte("x"))
	if !errors.Is(err, ErrBadName) || errors.Is(err, ErrNoRoom) {
		t.Fatalf("err = %v", err)
	}
}

func TestReplaceNoteReturnsLstatErrors(t *testing.T) {
	d := t.TempDir()
	if ok, err := ReplaceNote(openRoot(t, d), "gone.md", []byte("x"), "s"); ok || err != nil {
		t.Fatalf("missing file: %v %v", ok, err)
	}
	// a closed root gives an Lstat error that is not NotExist
	r, err := os.OpenRoot(d)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	if _, err := ReplaceNote(r, "a.md", []byte("x"), "s"); err == nil {
		t.Fatal("want the Lstat error")
	}
}

// NoteLine generates a line with the caller's fallback description.
func TestNoteLineFallback(t *testing.T) {
	if got := NoteLine("fact.md", "fact.work.md", []byte("no front matter"), "note from account work"); got != "- [fact](fact.work.md) — note from account work" {
		t.Fatalf("got %q", got)
	}
	note := []byte("---\ndescription: Kiwi rule\n---\n")
	if got := NoteLine("fact.md", "fact.md", note, "x"); got != "- [fact](fact.md) — Kiwi rule" {
		t.Fatalf("got %q", got)
	}
}
