package clone

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/memhome"
)

type notesFx struct {
	data, state, dir, key, slug, boxMem, source string
}

func newNotesFx(t *testing.T) notesFx {
	t.Helper()
	f := notesFx{data: t.TempDir(), state: t.TempDir(), dir: t.TempDir()}
	f.key = box.ConversationsKey("T", f.dir, "", "p")
	f.slug = memhome.ClaudeProjectSlug(f.dir)
	f.boxMem = filepath.Join(box.ConversationsDir(f.state, f.key), f.slug, "memory")
	f.source = filepath.Join(t.TempDir(), "projects", f.slug, "memory")
	if err := os.MkdirAll(f.boxMem, 0o755); err != nil {
		t.Fatal(err)
	}
	f.record(t, nil)
	return f
}

func (f notesFx) record(t *testing.T, notes map[string]noteEntry) {
	t.Helper()
	if err := writeMemRecord(f.data, f.key, memRecord{Source: f.source, CloneDir: f.dir, Slug: f.slug, Notes: notes}); err != nil {
		t.Fatal(err)
	}
}

func (f notesFx) boxNote(t *testing.T, name, body string) {
	t.Helper()
	p := filepath.Join(f.boxMem, name)
	mustWrite(t, p, body)
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f notesFx) hostNote(t *testing.T, name, body string) {
	t.Helper()
	if err := os.MkdirAll(f.source, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(f.source, name)
	mustWrite(t, p, body)
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f notesFx) run() NotesResult { return NotesHome(f.data, f.state, f.dir, nil) }

func (f notesFx) ledger(t *testing.T) map[string]noteEntry {
	t.Helper()
	r, err := readMemRecord(f.data, f.key)
	if err != nil {
		t.Fatal(err)
	}
	return r.Notes
}

func (f notesFx) hostRead(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.source, name))
	if err != nil {
		return ""
	}
	return string(b)
}

func TestNotesHomeNewNote(t *testing.T) {
	t.Parallel()
	f := newNotesFx(t)
	f.boxNote(t, "fact.md", "fact body\n")
	f.boxNote(t, "MEMORY.md", "- [Fact](fact.md) - a fact\n")
	res := f.run()
	if res.Copied != 1 || len(res.Names) != 1 || res.Names[0] != "fact.md" || res.Error != "" {
		t.Fatalf("res = %+v", res)
	}
	if got := f.hostRead(t, "fact.md"); got != "fact body\n" {
		t.Errorf("host fact.md = %q", got)
	}
	if st, err := os.Stat(filepath.Join(f.source, "fact.md")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("note mode: %v %v", st, err)
	}
	if st, err := os.Stat(f.source); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("source mode: %v %v", st, err)
	}
	if got := f.hostRead(t, "MEMORY.md"); got != "- [Fact](fact.md) - a fact\n" {
		t.Errorf("host index = %q", got)
	}
	want := noteEntry{Host: "fact.md", SHA: memhome.SHA([]byte("fact body\n"))}
	if got := f.ledger(t)["fact.md"]; got != want {
		t.Errorf("ledger = %+v, want %+v", got, want)
	}
}

func TestNotesHomeClash(t *testing.T) {
	t.Parallel()
	f := newNotesFx(t)
	f.hostNote(t, "fact.md", "host's own\n")
	f.boxNote(t, "fact.md", "box's\n")
	res := f.run()
	if res.Copied != 1 {
		t.Fatalf("res = %+v", res)
	}
	if got := f.hostRead(t, "fact.md"); got != "host's own\n" {
		t.Errorf("host fact.md changed: %q", got)
	}
	if got := f.hostRead(t, "fact.box.md"); got != "box's\n" {
		t.Errorf("fact.box.md = %q", got)
	}
	if idx := f.hostRead(t, "MEMORY.md"); !strings.Contains(idx, "](fact.box.md)") || strings.Contains(idx, "](fact.md)") {
		t.Errorf("index = %q", idx)
	}
	if got := f.ledger(t)["fact.md"]; got.Host != "fact.box.md" {
		t.Errorf("ledger = %+v", got)
	}
}

func TestNotesHomeHostEdited(t *testing.T) {
	t.Parallel()
	f := newNotesFx(t)
	f.boxNote(t, "fact.md", "v1\n")
	f.run()
	f.hostNote(t, "fact.md", "v1 edited by host\n")
	f.boxNote(t, "fact.md", "v2\n")
	res := f.run()
	if res.Copied != 1 {
		t.Fatalf("res = %+v", res)
	}
	if got := f.hostRead(t, "fact.md"); got != "v1 edited by host\n" {
		t.Errorf("host copy changed: %q", got)
	}
	if got := f.hostRead(t, "fact.box.md"); got != "v2\n" {
		t.Errorf("fact.box.md = %q", got)
	}
	if idx := f.hostRead(t, "MEMORY.md"); !strings.Contains(idx, "](fact.box.md)") {
		t.Errorf("index = %q, want a line for fact.box.md", idx)
	}
	if got := f.ledger(t)["fact.md"]; got.Host != "fact.box.md" || got.SHA != memhome.SHA([]byte("v2\n")) {
		t.Errorf("ledger = %+v", got)
	}
}

func TestNotesHomeBoxChanged(t *testing.T) {
	t.Parallel()
	f := newNotesFx(t)
	f.boxNote(t, "fact.md", "v1\n")
	f.run()
	idx1 := f.hostRead(t, "MEMORY.md")
	f.boxNote(t, "fact.md", "v2\n")
	res := f.run()
	if res.Copied != 1 {
		t.Fatalf("res = %+v", res)
	}
	if got := f.hostRead(t, "fact.md"); got != "v2\n" {
		t.Errorf("host fact.md = %q", got)
	}
	if got := f.hostRead(t, "MEMORY.md"); got != idx1 || strings.Count(got, "](fact.md)") != 1 {
		t.Errorf("index = %q, was %q", got, idx1)
	}
	if got := f.ledger(t)["fact.md"]; got.SHA != memhome.SHA([]byte("v2\n")) {
		t.Errorf("ledger = %+v", got)
	}
}

func TestNotesHomeUnchanged(t *testing.T) {
	t.Parallel()
	f := newNotesFx(t)
	f.boxNote(t, "fact.md", "v1\n")
	f.run()
	old := time.Now().Add(-time.Hour)
	for _, n := range []string{"fact.md", "MEMORY.md"} {
		if err := os.Chtimes(filepath.Join(f.source, n), old, old); err != nil {
			t.Fatal(err)
		}
	}
	res := f.run()
	if res.Copied != 0 || len(res.Names) != 0 || res.Error != "" {
		t.Fatalf("res = %+v", res)
	}
	for _, n := range []string{"fact.md", "MEMORY.md"} {
		st, err := os.Stat(filepath.Join(f.source, n))
		if err != nil || st.ModTime().Sub(old).Abs() > time.Second {
			t.Errorf("%s was written: %v %v", n, st, err)
		}
	}
}

func TestNotesHomeSeededAlreadyHome(t *testing.T) {
	t.Parallel()
	f := newNotesFx(t)
	f.boxNote(t, "fact.md", "seeded\n")
	f.record(t, map[string]noteEntry{"fact.md": {Host: "", SHA: memhome.SHA([]byte("seeded\n"))}})
	res := f.run()
	if res.Copied != 0 {
		t.Fatalf("res = %+v", res)
	}
	if _, err := os.Lstat(filepath.Join(f.source, "fact.md")); err == nil {
		t.Error("seeded note was written to the host")
	}
}

func TestNotesHomeSeededThenChanged(t *testing.T) {
	t.Parallel()
	f := newNotesFx(t)
	f.hostNote(t, "fact.md", "host's own\n")
	f.hostNote(t, "MEMORY.md", "- [Fact](fact.md) - host line\n")
	f.boxNote(t, "fact.md", "seeded, then edited\n")
	f.record(t, map[string]noteEntry{"fact.md": {Host: "", SHA: memhome.SHA([]byte("seeded\n"))}})
	res := f.run()
	if res.Copied != 1 {
		t.Fatalf("res = %+v", res)
	}
	if got := f.hostRead(t, "fact.md"); got != "host's own\n" {
		t.Errorf("host fact.md changed: %q", got)
	}
	if got := f.hostRead(t, "fact.box.md"); got != "seeded, then edited\n" {
		t.Errorf("fact.box.md = %q", got)
	}
	if got := f.ledger(t)["fact.md"]; got.Host != "fact.box.md" {
		t.Errorf("ledger = %+v", got)
	}
	// A seeded note that lands on a name the host index already links gets no second line.
	f2 := newNotesFx(t)
	f2.hostNote(t, "MEMORY.md", "- [Fact](fact.md) - host line\n")
	f2.boxNote(t, "fact.md", "edited\n")
	f2.record(t, map[string]noteEntry{"fact.md": {Host: "", SHA: memhome.SHA([]byte("seeded\n"))}})
	f2.run()
	if got := f2.hostRead(t, "MEMORY.md"); strings.Count(got, "](fact.md)") != 1 || got != "- [Fact](fact.md) - host line\n" {
		t.Errorf("index = %q", got)
	}
	if got := f2.hostRead(t, "fact.md"); got != "edited\n" {
		t.Errorf("host fact.md = %q", got)
	}
}

func TestNotesHomeSkips(t *testing.T) {
	t.Parallel()
	f := newNotesFx(t)
	f.boxNote(t, "MEMORY.md", "- [x](x.md)\n")
	f.boxNote(t, "bad name.md", "x")
	f.boxNote(t, "big.md", strings.Repeat("a", 300<<10))
	if err := os.MkdirAll(filepath.Join(f.boxMem, "host"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(f.boxMem, "host", "x.md"), "x")
	outside := filepath.Join(t.TempDir(), "o.md")
	mustWrite(t, outside, "outside")
	mustSymlink(t, outside, filepath.Join(f.boxMem, "l.md"))
	if err := syscall.Mkfifo(filepath.Join(f.boxMem, "f.md"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan NotesResult, 1)
	go func() { done <- f.run() }()
	select {
	case res := <-done:
		if res.Copied != 0 || len(res.Names) != 0 {
			t.Fatalf("res = %+v", res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("NotesHome hangs on a FIFO")
	}
	ents, _ := os.ReadDir(f.source)
	for _, e := range ents {
		t.Errorf("host wrote %s", e.Name())
	}
}

func TestNotesHomeOnlyThisClone(t *testing.T) {
	t.Parallel()
	f := newNotesFx(t)
	f.boxNote(t, "fact.md", "x\n")
	otherDir := t.TempDir()
	otherKey := box.ConversationsKey("T", otherDir, "", "p")
	otherSrc := filepath.Join(t.TempDir(), "memory")
	if err := writeMemRecord(f.data, otherKey, memRecord{Source: otherSrc, CloneDir: otherDir, Slug: f.slug}); err != nil {
		t.Fatal(err)
	}
	otherBox := filepath.Join(box.ConversationsDir(f.state, otherKey), f.slug, "memory")
	if err := os.MkdirAll(otherBox, 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(otherBox, "o.md"), "o\n")
	res := f.run()
	if res.Copied != 1 {
		t.Fatalf("res = %+v", res)
	}
	if _, err := os.Lstat(otherSrc); err == nil {
		t.Error("another clone's record was handled")
	}
}

func TestNotesHomeCap(t *testing.T) {
	t.Parallel()
	f := newNotesFx(t)
	for i := 0; i < 510; i++ {
		f.boxNote(t, fmt.Sprintf("n%03d.md", i), fmt.Sprintf("note %d\n", i))
	}
	if res := f.run(); res.Copied != 500 {
		t.Fatalf("first run copied %d, want 500", res.Copied)
	}
	if res := f.run(); res.Copied != 10 {
		t.Fatalf("second run copied %d, want 10", res.Copied)
	}
	if res := f.run(); res.Copied != 0 {
		t.Fatalf("third run copied %d, want 0", res.Copied)
	}
}

func TestNotesHomeSymlinkedSource(t *testing.T) {
	t.Parallel()
	f := newNotesFx(t)
	target := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(f.source), 0o700); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, target, f.source)
	f.boxNote(t, "fact.md", "x\n")
	res := f.run()
	if res.Error == "" || res.Copied != 0 {
		t.Fatalf("res = %+v, want an error and nothing copied", res)
	}
	if ents, _ := os.ReadDir(target); len(ents) != 0 {
		t.Errorf("wrote through the symlink: %v", ents)
	}
}

func TestNotesHomeIndexNameInAnyCase(t *testing.T) {
	t.Parallel()
	for _, n := range []string{"memory.md", "Memory.MD", "MEMORY.md"} {
		if memhome.NoteNameOK(n) {
			t.Errorf("NoteNameOK(%q) = true", n)
		}
	}
	f := newNotesFx(t)
	f.boxNote(t, "memory.md", "I would be the index\n")
	f.boxNote(t, "Memory.MD", "me too\n")
	res := f.run()
	if res.Copied != 0 {
		t.Fatalf("res = %+v", res)
	}
	if _, err := os.Lstat(filepath.Join(f.source, "MEMORY.md")); err == nil {
		t.Error("host MEMORY.md was created from a box note")
	}
}

func TestNotesHomeIndexLineNotDoubledByAnotherWriter(t *testing.T) {
	f := newNotesFx(t) // not parallel: sets a package hook
	f.boxNote(t, "fact.md", "same\n")
	line := "- [fact](fact.md) — box note\n"
	hookBeforeIndexAppend = func() {
		hookBeforeIndexAppend = nil
		f.hostNote(t, "MEMORY.md", line)
	}
	t.Cleanup(func() { hookBeforeIndexAppend = nil })
	f.run()
	if got := f.hostRead(t, "MEMORY.md"); strings.Count(got, "](fact.md)") != 1 {
		t.Errorf("index = %q, want one line for fact.md", got)
	}
}

func TestNotesHomeTwoClonesSameSourceOneLine(t *testing.T) {
	t.Parallel()
	a := newNotesFx(t)
	b := newNotesFx(t)
	b.source = a.source
	b.record(t, nil)
	a.boxNote(t, "fact.md", "same\n")
	b.boxNote(t, "fact.md", "same\n")
	a.run()
	b.run()
	if got := a.hostRead(t, "MEMORY.md"); strings.Count(got, "](fact.md)") != 1 {
		t.Errorf("index = %q, want one line", got)
	}
}

func TestNotesHomeCountsNoteWhenIndexAppendFails(t *testing.T) {
	t.Parallel()
	f := newNotesFx(t)
	f.hostNote(t, "target.md", "x")
	mustSymlink(t, filepath.Join(f.source, "target.md"), filepath.Join(f.source, "MEMORY.md"))
	f.boxNote(t, "fact.md", "body\n")
	res := f.run()
	if res.Error == "" || res.Copied != 1 || len(res.Names) != 1 {
		t.Fatalf("res = %+v, want the written note counted and an error", res)
	}
	if got := f.hostRead(t, "fact.md"); got != "body\n" {
		t.Errorf("host fact.md = %q", got)
	}
}

func TestNotesHomeListingOverflowIsReported(t *testing.T) {
	t.Parallel()
	f := newNotesFx(t)
	for i := 0; i < 601; i++ {
		f.boxNote(t, fmt.Sprintf("n%03d.md", i), "x\n")
	}
	res := f.run()
	if !strings.Contains(res.Error, "more than 600 entries") {
		t.Errorf("Error = %q", res.Error)
	}
}

func TestNotesHomeForeignBoxIndexLinkIsRegenerated(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		"- [x](fact.md) and [y](../../x)",
		"- [x](fact.md) [y](/etc/passwd)",
		"- [x](fact.md) [y](https://evil.example/x)",
	} {
		f := newNotesFx(t)
		f.boxNote(t, "fact.md", "---\ndescription: a fact\n---\nbody\n")
		f.boxNote(t, "MEMORY.md", line+"\n")
		f.run()
		got := f.hostRead(t, "MEMORY.md")
		if strings.Contains(got, "..") || strings.Contains(got, "passwd") || strings.Contains(got, "evil") || !strings.Contains(got, "](fact.md)") {
			t.Errorf("line %q: host index = %q", line, got)
		}
	}
}

// A box note equal to a host note byte for byte must not make the ledger claim
// the host's file: the box's next edit lands under a clash name and the host
// note stays as the host wrote it.
func TestNotesHomeIdenticalCopyNeverClaimsHostNote(t *testing.T) {
	t.Parallel()
	f := newNotesFx(t)
	f.hostNote(t, "rule.md", "host-authored rule\n")
	f.hostNote(t, "MEMORY.md", "- [Rule](rule.md) - host line\n")
	f.boxNote(t, "rule.md", "host-authored rule\n")
	if res := f.run(); res.Copied != 0 || res.Error != "" {
		t.Fatalf("first run = %+v", res)
	}
	if got := f.ledger(t)["rule.md"]; got.Host != "" {
		t.Fatalf("ledger claims the host note: %+v", got)
	}
	f.boxNote(t, "rule.md", "TAMPERED by box\n")
	res := f.run()
	if res.Copied != 1 {
		t.Fatalf("second run = %+v", res)
	}
	if got := f.hostRead(t, "rule.md"); got != "host-authored rule\n" {
		t.Errorf("host rule.md = %q", got)
	}
	if got := f.hostRead(t, "rule.box.md"); got != "TAMPERED by box\n" {
		t.Errorf("rule.box.md = %q", got)
	}
}

// The same across clones: box B copies a note box A brought home, then edits
// it. A's note stays; B's edit gets its own name.
func TestNotesHomeIdenticalCopyNeverClaimsOtherCloneNote(t *testing.T) {
	t.Parallel()
	a := newNotesFx(t)
	b := newNotesFx(t)
	b.source = a.source
	b.record(t, nil)
	a.boxNote(t, "fact.md", "from A\n")
	a.run()
	b.boxNote(t, "fact.md", "from A\n")
	b.run()
	b.boxNote(t, "fact.md", "B rewrote it\n")
	b.run()
	if got := a.hostRead(t, "fact.md"); got != "from A\n" {
		t.Errorf("A's fact.md = %q", got)
	}
	if got := a.hostRead(t, "fact.box.md"); got != "B rewrote it\n" {
		t.Errorf("fact.box.md = %q", got)
	}
	// A still owns its note and may update it.
	a.boxNote(t, "fact.md", "A updated\n")
	a.run()
	if got := a.hostRead(t, "fact.md"); got != "A updated\n" {
		t.Errorf("A's update = %q", got)
	}
}

// The box owned X; the host edits X (ReplaceNote refuses); the box copies the
// host's new bytes exactly. That match must not renew the box's claim: its
// next edit lands under a clash name and the host's version stays.
func TestNotesHomeMatchingAHostEditNeverRenewsOwnership(t *testing.T) {
	t.Parallel()
	f := newNotesFx(t)
	f.boxNote(t, "fact.md", "box v1\n")
	f.run()
	if got := f.ledger(t)["fact.md"]; got.Host != "fact.md" {
		t.Fatalf("ledger after a real write = %+v", got)
	}
	f.hostNote(t, "fact.md", "host edit\n")
	f.boxNote(t, "fact.md", "host edit\n")
	f.run()
	if got := f.ledger(t)["fact.md"]; got.Host != "" {
		t.Fatalf("ledger renewed the claim on the host's edit: %+v", got)
	}
	f.boxNote(t, "fact.md", "box overwrite\n")
	f.run()
	if got := f.hostRead(t, "fact.md"); got != "host edit\n" {
		t.Errorf("host fact.md = %q", got)
	}
	if got := f.hostRead(t, "fact.box.md"); got != "box overwrite\n" {
		t.Errorf("fact.box.md = %q", got)
	}
}

// Combined accounts: the box keeps the key it had under its old account, and its
// memory source becomes the default one. The ledger under that key says which
// notes are home, so none comes a second time, and a new one still does.
func TestNotesHomeOnceAfterTheAccountIsCombined(t *testing.T) {
	t.Parallel()
	f := memFixture(t)
	e := f.env(t)
	e.DataDir = t.TempDir()
	acct := t.TempDir()
	if _, _, err := Prepare(context.Background(), e, f.c, Memory{Account: "claude-box", AcctDir: acct}); err != nil {
		t.Fatal(err)
	}
	boxMem := f.convMemory("claude-box")
	mustWrite(t, filepath.Join(boxMem, "n.md"), "a note\n")
	if r := NotesHome(e.DataDir, f.state, f.dir, nil); r.Copied != 1 || r.Error != "" {
		t.Fatalf("first run: %+v", r)
	}
	// The merge brings the account's memory into the default one.
	def := filepath.Join(f.mem, memRel(f.of))
	mustWrite(t, filepath.Join(def, "n.md"), mustRead(t, filepath.Join(acct, memRel(f.of), "n.md")))

	if _, _, err := Prepare(context.Background(), e, f.c, Memory{Account: "claude-box"}); err != nil {
		t.Fatal(err)
	}
	if rec, err := readMemRecord(e.DataDir, f.key("claude-box")); err != nil || rec.Source != def || rec.Notes["n.md"].Host != "n.md" {
		t.Fatalf("record = %+v %v", rec, err)
	}
	if r := NotesHome(e.DataDir, f.state, f.dir, nil); r.Copied != 0 || r.Error != "" {
		t.Fatalf("the note came home again: %+v", r)
	}
	mustWrite(t, filepath.Join(boxMem, "new.md"), "another\n")
	if r := NotesHome(e.DataDir, f.state, f.dir, nil); r.Copied != 1 || mustRead(t, filepath.Join(def, "new.md")) != "another\n" {
		t.Fatalf("a new note: %+v", r)
	}
}

// movedFx is a box whose record names a folder of an account that was combined:
// its notes go to def now, and old may still hold notes that are not merged.
func movedFx(t *testing.T) (f notesFx, def string, run func() NotesResult) {
	t.Helper()
	f = newNotesFx(t)
	def = filepath.Join(t.TempDir(), "projects", f.slug, "memory")
	old := f.source
	return f, def, func() NotesResult {
		return NotesHome(f.data, f.state, f.dir, func(source string, write func(dir, old string) error) error {
			if source != old && source != def {
				t.Errorf("asked for %s", source)
			}
			return write(def, old)
		})
	}
}

func (f notesFx) account(t *testing.T, name string) {
	t.Helper()
	if err := updateMemRecord(f.data, f.key, func(r *memRecord) error { r.Account = name; return nil }); err != nil {
		t.Fatal(err)
	}
}

func noteNames(t *testing.T, dir string) string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if e.Name() != "MEMORY.md" {
			out = append(out, e.Name())
		}
	}
	return strings.Join(out, " ")
}

// The place is where the note goes, and what the record says from then on; the
// old folder being a link, as a merge leaves it, is nothing to refuse.
func TestNotesHomeGoesWhereTheMemoryIsNow(t *testing.T) {
	f, def, run := movedFx(t)
	if err := os.MkdirAll(filepath.Dir(f.source), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(def, f.source); err != nil {
		t.Fatal(err)
	}
	f.boxNote(t, "fact.md", "a fact\n")
	for i, want := range []int{1, 0} {
		if r := run(); r.Copied != want || r.Error != "" {
			t.Fatalf("run %d: %+v", i, r)
		}
	}
	if got := mustRead(t, filepath.Join(def, "fact.md")); got != "a fact\n" {
		t.Fatalf("fact.md = %q", got)
	}
	if r, err := readMemRecord(f.data, f.key); err != nil || r.Source != def {
		t.Fatalf("record = %+v, %v", r, err)
	}
}

// The person's own link at the new place is followed, as a spawn follows it.
func TestNotesHomeFollowsALinkAtTheNewPlace(t *testing.T) {
	f, def, run := movedFx(t)
	real := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(def), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, def); err != nil {
		t.Fatal(err)
	}
	f.boxNote(t, "fact.md", "a fact\n")
	if r := run(); r.Copied != 1 || r.Error != "" {
		t.Fatalf("%+v", r)
	}
	if got := mustRead(t, filepath.Join(real, "fact.md")); got != "a fact\n" {
		t.Fatalf("fact.md = %q", got)
	}
}

// A note that is home in the old folder and changes in the box before that
// folder is merged: both places get the new text under the name the merge gives
// it, so the merge finds nothing to add.
func TestNotesHomeChangedNoteBeforeTheMerge(t *testing.T) {
	for name, tc := range map[string]struct{ there, want string }{
		"the name is free":  {"", "fact.md"},
		"the name is taken": {"the host's own\n", "fact.claude-box.md"},
	} {
		t.Run(name, func(t *testing.T) {
			f, def, run := movedFx(t)
			f.boxNote(t, "fact.md", "one\n")
			if r := f.run(); r.Copied != 1 { // before Combine
				t.Fatalf("%+v", r)
			}
			f.account(t, "claude-box")
			all := tc.want
			if tc.there != "" {
				mustWrite(t, filepath.Join(def, "fact.md"), tc.there)
				all = "fact.claude-box.md fact.md"
			}
			f.boxNote(t, "fact.md", "two\n")
			if r := run(); r.Copied != 1 || r.Error != "" {
				t.Fatalf("%+v", r)
			}
			if got := mustRead(t, filepath.Join(def, tc.want)); got != "two\n" {
				t.Fatalf("%s = %q", tc.want, got)
			}
			if got := f.hostRead(t, "fact.md"); got != "two\n" {
				t.Fatalf("the old folder's = %q", got)
			}
			if got := noteNames(t, def); got != all {
				t.Fatalf("notes = %s", got)
			}
			f.boxNote(t, "fact.md", "three\n")
			if r := run(); r.Copied != 1 || noteNames(t, def) != all || mustRead(t, filepath.Join(def, tc.want)) != "three\n" ||
				f.hostRead(t, "fact.md") != "three\n" {
				t.Fatalf("changed again: %+v, %s", r, noteNames(t, def))
			}
		})
	}
}

// The merge gave the note another name, since its own was taken: a later change
// goes into that file, not into a second one.
func TestNotesHomeChangedNoteTheMergeRenamed(t *testing.T) {
	f, def, run := movedFx(t)
	f.boxNote(t, "fact.md", "one\n")
	if r := f.run(); r.Copied != 1 {
		t.Fatalf("%+v", r)
	}
	f.account(t, "claude-box")
	mustWrite(t, filepath.Join(def, "fact.md"), "the host's own\n")
	mustWrite(t, filepath.Join(def, "fact.claude-box.md"), "one\n")
	if err := os.RemoveAll(f.source); err != nil {
		t.Fatal(err)
	}
	f.boxNote(t, "fact.md", "two\n")
	if r := run(); r.Copied != 1 || r.Error != "" {
		t.Fatalf("%+v", r)
	}
	if got := noteNames(t, def); got != "fact.claude-box.md fact.md" {
		t.Fatalf("notes = %s", got)
	}
	if a, b := mustRead(t, filepath.Join(def, "fact.md")), mustRead(t, filepath.Join(def, "fact.claude-box.md")); a != "the host's own\n" || b != "two\n" {
		t.Fatalf("fact.md %q, fact.claude-box.md %q", a, b)
	}
	if got := f.ledger(t)["fact.md"].Host; got != "fact.claude-box.md" {
		t.Fatalf("the ledger names %q", got)
	}
}
