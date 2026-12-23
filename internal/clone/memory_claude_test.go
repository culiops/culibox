package clone

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/memhome"
)

func memRel(of string) string {
	return filepath.Join("projects", memhome.ClaudeProjectSlug(memhome.ClaudeProjectRoot(of)), "memory")
}

func mkdirMode(t *testing.T, p string) {
	t.Helper()
	mustMkdir(t, p)
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestMemorySourceDefault(t *testing.T) {
	t.Parallel()
	of := makeOf(t, false)
	def := t.TempDir()
	want := filepath.Join(def, memRel(of))
	got, ok, err := MemorySource("", def, false, of)
	if err != nil || ok || got != want {
		t.Fatalf("absent: %q %v %v, want %q false nil", got, ok, err, want)
	}
	mkdirMode(t, want)
	got, ok, err = MemorySource("", def, false, of)
	if err != nil || !ok || got != want {
		t.Fatalf("present: %q %v %v, want %q true nil", got, ok, err, want)
	}
}

func TestMemorySourceLinkedOwnDir(t *testing.T) {
	t.Parallel()
	of := makeOf(t, false)
	def, acct := t.TempDir(), t.TempDir()
	mkdirMode(t, filepath.Join(def, memRel(of)))
	own := filepath.Join(acct, memRel(of))
	mkdirMode(t, own)
	got, ok, err := MemorySource(acct, def, true, of)
	if err != nil || !ok || got != own {
		t.Fatalf("%q %v %v, want %q true nil", got, ok, err, own)
	}
}

func TestMemorySourceLinkedSymlinkResolved(t *testing.T) {
	t.Parallel()
	of := makeOf(t, false)
	def, acct := t.TempDir(), t.TempDir()
	target := filepath.Join(def, memRel(of))
	mkdirMode(t, target)
	mkdirMode(t, filepath.Dir(filepath.Join(acct, memRel(of))))
	mustSymlink(t, target, filepath.Join(acct, memRel(of)))
	got, ok, err := MemorySource(acct, def, false, of)
	if err != nil || !ok || got != target {
		t.Fatalf("%q %v %v, want %q true nil", got, ok, err, target)
	}
}

func TestMemorySourceLinkedSymlinkUnsafe(t *testing.T) {
	t.Parallel()
	of := makeOf(t, false)
	def := t.TempDir()
	for name, mk := range map[string]func(t *testing.T) string{
		"file": func(t *testing.T) string {
			f := filepath.Join(t.TempDir(), "f")
			mustWrite(t, f, "x")
			return f
		},
		"comma": func(t *testing.T) string {
			d := filepath.Join(t.TempDir(), "a,b")
			mkdirMode(t, d)
			return d
		},
	} {
		acct := t.TempDir()
		mkdirMode(t, filepath.Dir(filepath.Join(acct, memRel(of))))
		mustSymlink(t, mk(t), filepath.Join(acct, memRel(of)))
		if _, _, err := MemorySource(acct, def, true, of); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestMemorySourceLinkedMissingInherits(t *testing.T) {
	t.Parallel()
	of := makeOf(t, false)
	def, acct := t.TempDir(), t.TempDir()
	want := filepath.Join(def, memRel(of))
	mkdirMode(t, want)
	got, ok, err := MemorySource(acct, def, true, of)
	if err != nil || !ok || got != want {
		t.Fatalf("%q %v %v, want %q true nil", got, ok, err, want)
	}
}

func TestMemorySourceLinkedMissingNoInherit(t *testing.T) {
	t.Parallel()
	of := makeOf(t, false)
	def, acct := t.TempDir(), t.TempDir()
	mkdirMode(t, filepath.Join(def, memRel(of)))
	want := filepath.Join(acct, memRel(of))
	got, ok, err := MemorySource(acct, def, false, of)
	if err != nil || ok || got != want {
		t.Fatalf("%q %v %v, want %q false nil", got, ok, err, want)
	}
}

// memFixture is a share fixture whose default memory holds MEMORY.md and a.md.
func memFixture(t *testing.T) shareFixture {
	t.Helper()
	f := newShareFixture(t)
	d := filepath.Join(f.mem, memRel(f.of))
	mustWrite(t, filepath.Join(d, "MEMORY.md"), "- [A note](a.md) - about a\n")
	mustWrite(t, filepath.Join(d, "a.md"), "a body\n")
	return f
}

func (f shareFixture) key(account string) string {
	return box.ConversationsKey("T", f.dir, account, f.c.Profile)
}

func (f shareFixture) convMemory(account string) string {
	return filepath.Join(box.ConversationsDir(f.state, f.key(account)), memhome.ClaudeProjectSlug(f.dir), "memory")
}

func TestPrepareMemoryLinkedAccountGetsMount(t *testing.T) {
	t.Parallel()
	f := memFixture(t)
	e := f.env(t)
	e.DataDir = t.TempDir()
	acct := t.TempDir()
	cm, _, err := Prepare(context.Background(), e, f.c, Memory{Account: "work", AcctDir: acct, Inherit: true})
	if err != nil {
		t.Fatal(err)
	}
	key := f.key("work")
	want := box.Mount{
		Host:     HostMemoryDir(f.state, key),
		Box:      "/home/agent/.claude/projects/" + memhome.ClaudeProjectSlug(f.dir) + "/memory/host",
		Optional: true,
	}
	if got := roByBox(cm.RO)[want.Box]; got != want {
		t.Fatalf("mount = %+v, want %+v (RO %+v)", got, want, cm.RO)
	}
	for _, n := range []string{"MEMORY.md", "a.md"} {
		if _, err := os.Stat(filepath.Join(want.Host, n)); err != nil {
			t.Errorf("snapshot lacks %s: %v", n, err)
		}
	}
	idx, err := os.ReadFile(filepath.Join(f.convMemory("work"), "MEMORY.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(idx), memhome.BlockStart) || !strings.Contains(string(idx), "](host/a.md)") {
		t.Errorf("box MEMORY.md = %q, want a block pointing at host/a.md", idx)
	}
	rec, err := readMemRecord(e.DataDir, key)
	if err != nil {
		t.Fatal(err)
	}
	wantSrc := filepath.Join(f.mem, memRel(f.of))
	if rec.Account != "work" || rec.Source != wantSrc || rec.CloneDir != f.dir || rec.Slug != memhome.ClaudeProjectSlug(f.dir) {
		t.Errorf("record = %+v", rec)
	}
	if st, err := os.Stat(filepath.Join(e.DataDir, "memory-home", key+".json")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("record file: %v %v, want mode 0600", st, err)
	}
	// The snapshot is only ever mounted read-only.
	for _, m := range cm.RO {
		if m.Host == want.Host {
			return
		}
	}
	t.Error("snapshot is not in CloneMounts.RO")
}

func TestPrepareMemoryOffWithoutDefaultDir(t *testing.T) {
	t.Parallel()
	f := memFixture(t)
	e := f.env(t)
	e.DefaultDir, e.DataDir = "", t.TempDir()
	cm, _, err := Prepare(context.Background(), e, f.c, Memory{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cm.RO) != 3 {
		t.Errorf("RO = %+v, want .git and two shares", cm.RO)
	}
	if _, err := os.Lstat(filepath.Join(e.DataDir, "memory-home")); err == nil {
		t.Error("a record was written with memory off")
	}
	if _, err := os.Lstat(f.convMemory("")); err == nil {
		t.Error("a conversations memory folder was made with memory off")
	}
}

func TestPrepareMemoryNoSourceRemovesBlock(t *testing.T) {
	t.Parallel()
	f := memFixture(t)
	e := f.env(t)
	e.DataDir = t.TempDir()
	if _, _, err := Prepare(context.Background(), e, f.c, Memory{}); err != nil {
		t.Fatal(err)
	}
	idx := filepath.Join(f.convMemory(""), "MEMORY.md")
	mustWrite(t, idx, mustRead(t, idx)+"- [mine](mine.md)\n")
	if err := os.RemoveAll(filepath.Join(f.mem, "projects")); err != nil {
		t.Fatal(err)
	}
	cm, _, err := Prepare(context.Background(), e, f.c, Memory{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cm.RO) != 3 {
		t.Errorf("RO = %+v, want no memory mount", cm.RO)
	}
	if got := mustRead(t, idx); strings.Contains(got, memhome.BlockStart) || !strings.Contains(got, "mine.md") {
		t.Errorf("MEMORY.md = %q, want the block gone and the box's line kept", got)
	}
	if _, err := os.Stat(filepath.Join(e.DataDir, "memory-home", f.key("")+".json")); err != nil {
		t.Errorf("record not written: %v", err)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPrepareMemoryExcludesBroughtHomeNotes(t *testing.T) {
	t.Parallel()
	f := memFixture(t)
	e := f.env(t)
	e.DataDir = t.TempDir()
	conv := f.convMemory("")
	mustWrite(t, filepath.Join(conv, "a.md"), "a body\n")
	if err := writeMemRecord(e.DataDir, f.key(""), memRecord{Notes: map[string]noteEntry{
		"a.md": {Host: "a.md", SHA: memhome.SHA([]byte("a body\n"))},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Prepare(context.Background(), e, f.c, Memory{}); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, filepath.Join(conv, "MEMORY.md")); strings.Contains(got, "host/a.md") {
		t.Errorf("block lists a note already home: %q", got)
	}
	mustWrite(t, filepath.Join(conv, "a.md"), "edited in the box\n")
	if _, _, err := Prepare(context.Background(), e, f.c, Memory{}); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, filepath.Join(conv, "MEMORY.md")); !strings.Contains(got, "](host/a.md)") {
		t.Errorf("an edited note's line is not back: %q", got)
	}
}

func TestPrepareMemoryOldLayoutConvFolder(t *testing.T) {
	t.Parallel()
	f := memFixture(t)
	e := f.env(t)
	conv := f.convMemory("")
	mkdirMode(t, conv) // the old mountpoint of the read-only host memory
	cm, _, err := Prepare(context.Background(), e, f.c, Memory{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cm.RO) != 4 {
		t.Errorf("RO = %+v, want the memory/host mount", cm.RO)
	}
	if got := mustRead(t, filepath.Join(conv, "MEMORY.md")); !strings.HasPrefix(got, memhome.BlockStart) {
		t.Errorf("MEMORY.md = %q, want a block", got)
	}
}

func TestPrepareMemoryKeepsLedgerOnRewrite(t *testing.T) {
	t.Parallel()
	f := memFixture(t)
	e := f.env(t)
	e.DataDir = t.TempDir()
	notes := map[string]noteEntry{"z.md": {Host: "z.md", SHA: "abc"}}
	if err := writeMemRecord(e.DataDir, f.key(""), memRecord{Notes: notes}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Prepare(context.Background(), e, f.c, Memory{}); err != nil {
		t.Fatal(err)
	}
	rec, err := readMemRecord(e.DataDir, f.key(""))
	if err != nil {
		t.Fatal(err)
	}
	if rec.Notes["z.md"] != notes["z.md"] || rec.Slug == "" {
		t.Errorf("record = %+v, want the ledger kept and the spawn fields set", rec)
	}
}

func TestPrepareMemorySeededEntryExcludesNothing(t *testing.T) {
	t.Parallel()
	f := memFixture(t)
	e := f.env(t)
	e.DataDir = t.TempDir()
	d := filepath.Join(f.mem, memRel(f.of))
	mustWrite(t, filepath.Join(d, "MEMORY.md"), "- [N](n.md) - n\n")
	mustWrite(t, filepath.Join(d, "n.md"), "n\n")
	conv := f.convMemory("")
	mustWrite(t, filepath.Join(conv, "n.md"), "n\n")
	if err := writeMemRecord(e.DataDir, f.key(""), memRecord{Notes: map[string]noteEntry{
		"n.md": {Host: "", SHA: memhome.SHA([]byte("n\n"))},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Prepare(context.Background(), e, f.c, Memory{}); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, filepath.Join(conv, "MEMORY.md")); !strings.Contains(got, "](host/n.md)") {
		t.Errorf("a seeded entry hid the host note: %q", got)
	}
}

func TestPrepareMemorySnapshotFailureRemovesOldBlock(t *testing.T) {
	t.Parallel()
	f := memFixture(t)
	e := f.env(t)
	if _, _, err := Prepare(context.Background(), e, f.c, Memory{}); err != nil {
		t.Fatal(err)
	}
	idx := filepath.Join(f.convMemory(""), "MEMORY.md")
	if !strings.Contains(mustRead(t, idx), memhome.BlockStart) {
		t.Fatal("no block to start with")
	}
	snap := HostMemoryDir(f.state, f.key(""))
	if err := os.RemoveAll(snap); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, snap, "a file where the snapshot folder belongs")
	cm, _, err := Prepare(context.Background(), e, f.c, Memory{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cm.RO) != 3 {
		t.Errorf("RO = %+v, want no memory mount", cm.RO)
	}
	if got := mustRead(t, idx); strings.Contains(got, memhome.BlockStart) {
		t.Errorf("a dead block was left: %q", got)
	}
}

func TestUpdateMemRecordKeepsConcurrentNotes(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	key := "0123456789ab"
	const n = 20
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := fmt.Sprintf("n%d.md", i)
			err := updateMemRecord(data, key, func(r *memRecord) error {
				if r.Notes == nil {
					r.Notes = map[string]noteEntry{}
				}
				r.Notes[name] = noteEntry{Host: name, SHA: "x"}
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	rec, err := readMemRecord(data, key)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Notes) != n {
		t.Errorf("record holds %d notes, want %d: a writer overwrote another", len(rec.Notes), n)
	}
	ents, _ := os.ReadDir(filepath.Join(data, "memory-home"))
	if len(ents) != 1 {
		t.Errorf("memory-home holds %d entries, want only the record", len(ents))
	}
}

// Memory turned off after a spawn with memory: the next prepare removes the
// managed block, keeps the box's own lines, and the old record no longer
// names a host dir, so no note of that clone comes home.
func TestPrepareMemoryTurnedOffClearsBlockAndRecord(t *testing.T) {
	t.Parallel()
	f := memFixture(t)
	e := f.env(t)
	e.DataDir = t.TempDir()
	if _, _, err := Prepare(context.Background(), e, f.c, Memory{}); err != nil {
		t.Fatal(err)
	}
	idx := filepath.Join(f.convMemory(""), "MEMORY.md")
	mustWrite(t, idx, mustRead(t, idx)+"- [mine](mine.md)\n")
	e.DefaultDir = ""
	if _, _, err := Prepare(context.Background(), e, f.c, Memory{}); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, idx); strings.Contains(got, memhome.BlockStart) || !strings.Contains(got, "mine.md") {
		t.Errorf("MEMORY.md = %q, want the block gone and the box's line kept", got)
	}
	rec, err := readMemRecord(e.DataDir, f.key(""))
	if err != nil || rec.Source != "" {
		t.Fatalf("record = %+v %v, want no source", rec, err)
	}
	mustWrite(t, filepath.Join(f.convMemory(""), "fact.md"), "box fact\n")
	if res := NotesHome(e.DataDir, e.StateRoot, f.dir, nil); res.Copied != 0 || res.Error != "" {
		t.Errorf("NotesHome = %+v, want nothing and no error", res)
	}
}

// MemoryOff, at a return with memory off, does the same for a box that is
// still running: its block goes and its records stop naming a host dir.
func TestMemoryOffClearsEveryRecordOfTheClone(t *testing.T) {
	t.Parallel()
	f := memFixture(t)
	e := f.env(t)
	e.DataDir = t.TempDir()
	if _, _, err := Prepare(context.Background(), e, f.c, Memory{}); err != nil {
		t.Fatal(err)
	}
	idx := filepath.Join(f.convMemory(""), "MEMORY.md")
	if !strings.Contains(mustRead(t, idx), memhome.BlockStart) {
		t.Fatal("no block after a prepare with memory")
	}
	MemoryOff(e.DataDir, e.StateRoot, f.dir)
	if got := mustRead(t, idx); strings.Contains(got, memhome.BlockStart) {
		t.Errorf("MEMORY.md = %q, want the block gone", got)
	}
	if rec, err := readMemRecord(e.DataDir, f.key("")); err != nil || rec.Source != "" {
		t.Errorf("record = %+v %v, want no source", rec, err)
	}
}
