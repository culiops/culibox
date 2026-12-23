package account

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/memhome"
)

var mergeDay = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

func writeNote(t *testing.T, p, body string) {
	t.Helper()
	mustDir(t, filepath.Dir(p))
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readStr(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type auditRec struct {
	mu   sync.Mutex
	rows []string
}

func (a *auditRec) add(acct, detail string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rows = append(a.rows, acct+"|"+detail)
	return nil
}

func (a *auditRec) list() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.rows...)
}

// splitFixture is an inheriting account "work" whose project "s" still has its
// own memory folder with notes (inherit was turned on before any hooks were set,
// so it stayed split), and a default memory that already holds b.md with other
// content and an index line for it.
func splitFixture(t *testing.T) (*Store, string, Resolved) {
	t.Helper()
	s, data := newStore(t)
	r, err := s.Create(Account{Name: "work", Provider: ProviderClaude})
	if err != nil {
		t.Fatal(err)
	}
	am := acctMem(r, "s")
	writeNote(t, filepath.Join(am, "MEMORY.md"), "- [A](a.md) — a thing\n- [B](b.md) — b thing\n")
	writeNote(t, filepath.Join(am, "a.md"), "A")
	writeNote(t, filepath.Join(am, "b.md"), "B-acct")
	dm := defMem(s, "s")
	writeNote(t, filepath.Join(dm, "b.md"), "B-def")
	writeNote(t, filepath.Join(dm, "MEMORY.md"), "- [B](b.md) — default b\n")
	if _, err := s.Update("work", "", true); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(am); err != nil || !fi.IsDir() {
		t.Fatalf("fixture: the account memory must still be a folder: %v %v", fi, err)
	}
	return s, data, r
}

func hooks(a *auditRec, live func(string) bool) MergeHooks {
	if live == nil {
		live = func(string) bool { return false }
	}
	return MergeHooks{Live: live, Audit: a.add, Now: func() time.Time { return mergeDay }}
}

func tarNames(t *testing.T, p string) []string {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tr := tar.NewReader(f)
	var names []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag != tar.TypeReg {
			t.Fatalf("tar entry %s has type %c, want only regular files", h.Name, h.Typeflag)
		}
		names = append(names, h.Name)
	}
	sort.Strings(names)
	return names
}

func readStatus(t *testing.T, data string) map[string]struct{ Reason, At string } {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(data, mergeStatusFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Version int                                    `json:"version"`
		Split   map[string]struct{ Reason, At string } `json:"split"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	if st.Version != 1 {
		t.Fatalf("status version = %d", st.Version)
	}
	return st.Split
}

func TestMergeSplitMemory(t *testing.T) {
	s, data, r := splitFixture(t)
	am, dm := acctMem(r, "s"), defMem(s, "s")
	// A link in the account's memory is neither followed into the tar nor copied.
	outside := filepath.Join(t.TempDir(), "secret.md")
	writeNote(t, outside, "secret")
	if err := os.Symlink(outside, filepath.Join(am, "link.md")); err != nil {
		t.Fatal(err)
	}
	var a auditRec
	s.SetMemoryMerge(hooks(&a, nil))
	outs := s.MergeSplitMemory()
	if len(outs) != 1 || !outs[0].Merged || outs[0].Account != "work" || outs[0].Slug != "s" || outs[0].Reason != "" {
		t.Fatalf("outcomes = %+v", outs)
	}
	if got := readStr(t, filepath.Join(dm, "a.md")); got != "A" {
		t.Errorf("a.md = %q", got)
	}
	if got := readStr(t, filepath.Join(dm, "b.md")); got != "B-def" {
		t.Errorf("b.md replaced: %q", got)
	}
	if got := readStr(t, filepath.Join(dm, "b.work.md")); got != "B-acct" {
		t.Errorf("b.work.md = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(dm, "link.md")); !os.IsNotExist(err) {
		t.Errorf("the link was copied: %v", err)
	}
	wantIdx := "- [B](b.md) — default b\n- [A](a.md) — a thing\n- [B](b.work.md) — b thing\n"
	if got := readStr(t, filepath.Join(dm, "MEMORY.md")); got != wantIdx {
		t.Errorf("index =\n%s\nwant\n%s", got, wantIdx)
	}
	bdir := filepath.Join(data, "backups", "memory-merge-2026-12-17")
	tarPath := filepath.Join(bdir, "work-s.tar")
	fi, err := os.Stat(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("tar mode = %v, want 0600", fi.Mode().Perm())
	}
	if got := tarNames(t, tarPath); strings.Join(got, ",") != "MEMORY.md,a.md,b.md" {
		t.Errorf("tar holds %v", got)
	}
	if got := readStr(t, filepath.Join(bdir, "work-s", "a.md")); got != "A" {
		t.Errorf("moved folder a.md = %q", got)
	}
	wantLink(t, am, dm)
	if rows := a.list(); len(rows) != 1 || rows[0] != "work|s: 2 notes, 1 other file kept in backup" {
		t.Errorf("audit = %v", rows)
	}
	if outs[0].Kept != 1 {
		t.Errorf("kept = %d", outs[0].Kept)
	}
	if st := readStatus(t, data); len(st) != 0 {
		t.Errorf("status after a merge = %v", st)
	}
}

func TestMergeSkipsLiveHostSession(t *testing.T) {
	s, data, r := splitFixture(t)
	var a auditRec
	s.SetMemoryMerge(hooks(&a, func(n string) bool { return n == "work" }))
	outs := s.MergeSplitMemory()
	const why = "a host session of this account is running"
	if len(outs) != 1 || outs[0].Merged || outs[0].Reason != why {
		t.Fatalf("outcomes = %+v", outs)
	}
	if fi, err := os.Lstat(acctMem(r, "s")); err != nil || !fi.IsDir() {
		t.Fatalf("moved while live: %v %v", fi, err)
	}
	if _, err := os.Lstat(filepath.Join(defMem(s, "s"), "a.md")); !os.IsNotExist(err) {
		t.Fatalf("copied while live: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(data, "backups")); !os.IsNotExist(err) {
		t.Fatalf("backed up while live: %v", err)
	}
	st := readStatus(t, data)
	if e, ok := st["work/s"]; !ok || e.Reason != why || e.At == "" {
		t.Fatalf("status = %v", st)
	}
	if rows := a.list(); len(rows) != 0 {
		t.Fatalf("audit while live = %v", rows)
	}
	// Once the session is gone the next run merges and clears the entry.
	s.SetMemoryMerge(hooks(&a, nil))
	if outs := s.MergeSplitMemory(); len(outs) != 1 || !outs[0].Merged {
		t.Fatalf("second run = %+v", outs)
	}
	if st := readStatus(t, data); len(st) != 0 {
		t.Fatalf("status kept after the merge: %v", st)
	}
}

func TestMergeIdempotent(t *testing.T) {
	s, data, r := splitFixture(t)
	var a auditRec
	s.SetMemoryMerge(hooks(&a, nil))
	s.MergeSplitMemory()
	idx := readStr(t, filepath.Join(defMem(s, "s"), "MEMORY.md"))
	if outs := s.MergeSplitMemory(); len(outs) != 0 {
		t.Fatalf("second run = %+v", outs)
	}
	if rows := a.list(); len(rows) != 1 {
		t.Fatalf("audit = %v", rows)
	}
	if got := readStr(t, filepath.Join(defMem(s, "s"), "MEMORY.md")); got != idx {
		t.Fatalf("index changed: %q", got)
	}
	ents, _ := os.ReadDir(filepath.Join(data, "backups", "memory-merge-2026-12-17"))
	if len(ents) != 2 {
		t.Fatalf("backup dir holds %d entries, want 2", len(ents))
	}
	wantLink(t, acctMem(r, "s"), defMem(s, "s"))
}

// A run that stopped after copying (a crash before the move) is finished by the
// next run: equal notes are not copied twice, no line is added twice, and the
// second backup takes the -2 name.
func TestMergeResumesAfterACopy(t *testing.T) {
	s, data, r := splitFixture(t)
	dm := defMem(s, "s")
	writeNote(t, filepath.Join(dm, "a.md"), "A")
	writeNote(t, filepath.Join(dm, "MEMORY.md"), "- [B](b.md) — default b\n- [A](a.md) — a thing\n")
	bdir := filepath.Join(data, "backups", "memory-merge-2026-12-17")
	writeNote(t, filepath.Join(bdir, "work-s.tar"), "old")
	var a auditRec
	s.SetMemoryMerge(hooks(&a, nil))
	if outs := s.MergeSplitMemory(); len(outs) != 1 || !outs[0].Merged {
		t.Fatalf("outcomes = %+v", outs)
	}
	want := "- [B](b.md) — default b\n- [A](a.md) — a thing\n- [B](b.work.md) — b thing\n"
	if got := readStr(t, filepath.Join(dm, "MEMORY.md")); got != want {
		t.Fatalf("index = %q", got)
	}
	if _, err := os.Stat(filepath.Join(bdir, "work-s-2.tar")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bdir, "work-s-2")); err != nil {
		t.Fatal(err)
	}
	if rows := a.list(); len(rows) != 1 || rows[0] != "work|s: 1 note" {
		t.Fatalf("audit = %v", rows)
	}
	wantLink(t, acctMem(r, "s"), dm)
}

// A note with no index line gets a generated one; a note already linked in the
// default index gets none.
func TestMergeGeneratesMissingIndexLine(t *testing.T) {
	s, _, r := splitFixture(t)
	writeNote(t, filepath.Join(acctMem(r, "s"), "c.md"), "---\ndescription: Kiwi rule\n---\n")
	var a auditRec
	s.SetMemoryMerge(hooks(&a, nil))
	s.MergeSplitMemory()
	idx := readStr(t, filepath.Join(defMem(s, "s"), "MEMORY.md"))
	if !strings.Contains(idx, "- [c](c.md) — Kiwi rule\n") {
		t.Fatalf("index = %q", idx)
	}
	if strings.Count(idx, "(b.md)") != 1 {
		t.Fatalf("b.md linked twice: %q", idx)
	}
}

// Every name taken by other content: nothing is moved, the reason is recorded.
func TestMergeNoRoomStaysSplit(t *testing.T) {
	s, data, r := splitFixture(t)
	writeNote(t, filepath.Join(defMem(s, "s"), "b.work.md"), "other")
	var a auditRec
	s.SetMemoryMerge(hooks(&a, nil))
	outs := s.MergeSplitMemory()
	if len(outs) != 1 || outs[0].Merged || !strings.Contains(outs[0].Reason, "b.md") {
		t.Fatalf("outcomes = %+v", outs)
	}
	if fi, err := os.Lstat(acctMem(r, "s")); err != nil || !fi.IsDir() {
		t.Fatalf("moved after a failure: %v %v", fi, err)
	}
	if st := readStatus(t, data); st["work/s"].Reason != outs[0].Reason {
		t.Fatalf("status = %v", st)
	}
	if len(a.list()) != 0 {
		t.Fatalf("audit = %v", a.list())
	}
	// The pre-check fails before any backup: a retry writes no tar.
	s.MergeSplitMemory()
	if tars := backupTars(t, data); len(tars) != 0 {
		t.Fatalf("a failing merge wrote backups: %v", tars)
	}
}

func backupTars(t *testing.T, data string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(data, "backups", "*", "*.tar"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// The user's own notes keep any file name and any size: a Vietnamese name with
// a space and a 300 KiB note are merged, and the account's index line is
// rewritten to the escaped clash name.
func TestMergeOwnNoteNamesAndSizes(t *testing.T) {
	s, _, r := splitFixture(t)
	am, dm := acctMem(r, "s"), defMem(s, "s")
	writeNote(t, filepath.Join(am, "ghi chú.md"), "vn mine")
	big := strings.Repeat("z", 300<<10)
	writeNote(t, filepath.Join(am, "big.md"), big)
	writeNote(t, filepath.Join(am, "MEMORY.md"), "- [A](a.md) — a thing\n- [B](b.md) — b thing\n- [Ghi chú](ghi%20chú.md) — vn\n")
	writeNote(t, filepath.Join(dm, "ghi chú.md"), "vn other")
	var a auditRec
	s.SetMemoryMerge(hooks(&a, nil))
	outs := s.MergeSplitMemory()
	if len(outs) != 1 || !outs[0].Merged || outs[0].Reason != "" {
		t.Fatalf("outcomes = %+v", outs)
	}
	if got := readStr(t, filepath.Join(dm, "ghi chú.work.md")); got != "vn mine" {
		t.Fatalf("ghi chú.work.md = %q", got)
	}
	if got := readStr(t, filepath.Join(dm, "big.md")); got != big {
		t.Fatalf("big.md has %d bytes", len(got))
	}
	idx := readStr(t, filepath.Join(dm, "MEMORY.md"))
	for _, want := range []string{"- [Ghi chú](ghi%20chú.work.md) — vn\n", "- [big](big.md) — note from account work\n"} {
		if !strings.Contains(idx, want) {
			t.Errorf("index lacks %q:\n%s", want, idx)
		}
	}
	if rows := a.list(); len(rows) != 1 || rows[0] != "work|s: 4 notes" {
		t.Errorf("audit = %v", rows)
	}
}

// A top-level note that still cannot be copied (a control character in its
// name) keeps the whole project split, named in the reason, with no backup.
func TestMergeUncopyableNoteStaysSplit(t *testing.T) {
	s, data, r := splitFixture(t)
	writeNote(t, filepath.Join(acctMem(r, "s"), "a\tb.md"), "x")
	var a auditRec
	s.SetMemoryMerge(hooks(&a, nil))
	outs := s.MergeSplitMemory()
	if len(outs) != 1 || outs[0].Merged || !strings.Contains(outs[0].Reason, `"a\tb.md"`) {
		t.Fatalf("outcomes = %+v", outs)
	}
	if fi, err := os.Lstat(acctMem(r, "s")); err != nil || !fi.IsDir() {
		t.Fatalf("moved: %v %v", fi, err)
	}
	if _, err := os.Lstat(filepath.Join(defMem(s, "s"), "a.md")); !os.IsNotExist(err) {
		t.Fatalf("copied before the check: %v", err)
	}
	if st := readStatus(t, data); st["work/s"].Reason != outs[0].Reason {
		t.Fatalf("status = %v", st)
	}
	if tars := backupTars(t, data); len(tars) != 0 {
		t.Fatalf("backups = %v", tars)
	}
}

// A default MEMORY.md that is a link fails the pre-check: no tar, stays split.
func TestMergePrecheckDefaultIndexLink(t *testing.T) {
	s, data, r := splitFixture(t)
	idx := filepath.Join(defMem(s, "s"), "MEMORY.md")
	other := filepath.Join(t.TempDir(), "elsewhere.md")
	writeNote(t, other, "x")
	if err := os.Remove(idx); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, idx); err != nil {
		t.Fatal(err)
	}
	var a auditRec
	s.SetMemoryMerge(hooks(&a, nil))
	if outs := s.MergeSplitMemory(); len(outs) != 1 || outs[0].Merged || !strings.Contains(outs[0].Reason, "MEMORY.md") {
		t.Fatalf("outcomes = %+v", outs)
	}
	if tars := backupTars(t, data); len(tars) != 0 {
		t.Fatalf("backups = %v", tars)
	}
	if fi, err := os.Lstat(acctMem(r, "s")); err != nil || !fi.IsDir() {
		t.Fatalf("moved: %v %v", fi, err)
	}
}

// An account index line linking several notes is appended once, with every
// target rewritten.
func TestMergeMultiLinkLine(t *testing.T) {
	s, _, r := splitFixture(t)
	am, dm := acctMem(r, "s"), defMem(s, "s")
	writeNote(t, filepath.Join(am, "c.md"), "C-acct")
	writeNote(t, filepath.Join(dm, "c.md"), "C-def")
	writeNote(t, filepath.Join(am, "MEMORY.md"), "- [A](a.md) and [C](c.md) — both\n- [B](b.md) — b thing\n")
	var a auditRec
	s.SetMemoryMerge(hooks(&a, nil))
	s.MergeSplitMemory()
	idx := readStr(t, filepath.Join(dm, "MEMORY.md"))
	if !strings.Contains(idx, "- [A](a.md) and [C](c.work.md) — both\n") {
		t.Fatalf("index = %q", idx)
	}
	if strings.Count(idx, "(a.md)") != 1 || strings.Count(idx, "(c.work.md)") != 1 {
		t.Fatalf("a line is repeated: %q", idx)
	}
}

// The folder moved but the link failed: the notes did move, so the audit row
// is written, and a status entry keeps the reason.
func TestMergeLinkFailsAfterMove(t *testing.T) {
	s, data, r := splitFixture(t)
	am := acctMem(r, "s")
	afterMemoryMove = func() { writeNote(t, am, "in the way") }
	t.Cleanup(func() { afterMemoryMove = nil })
	var a auditRec
	s.SetMemoryMerge(hooks(&a, nil))
	outs := s.MergeSplitMemory()
	if len(outs) != 1 || !outs[0].Merged || !strings.Contains(outs[0].Reason, "link") {
		t.Fatalf("outcomes = %+v", outs)
	}
	if rows := a.list(); len(rows) != 1 || !strings.HasPrefix(rows[0], "work|s: 2 notes") {
		t.Fatalf("audit = %v", rows)
	}
	if st := readStatus(t, data); st["work/s"].Reason != outs[0].Reason {
		t.Fatalf("status = %v", st)
	}
}

// An unreadable status file is kept aside as .bad, never silently emptied.
func TestMergeBadStatusFileKeptAside(t *testing.T) {
	s, data, _ := splitFixture(t)
	writeNote(t, filepath.Join(data, mergeStatusFile), "not json")
	var a auditRec
	s.SetMemoryMerge(hooks(&a, func(string) bool { return true }))
	s.MergeSplitMemory()
	if got := readStr(t, filepath.Join(data, mergeStatusFile+".bad")); got != "not json" {
		t.Fatalf(".bad = %q", got)
	}
	if st := readStatus(t, data); st["work/s"].Reason != ReasonLive {
		t.Fatalf("status = %v", st)
	}
}

func TestMergeInheritOffNeverMerged(t *testing.T) {
	s, data, r := splitFixture(t)
	if _, err := s.Update("work", "", false); err != nil {
		t.Fatal(err)
	}
	var a auditRec
	s.SetMemoryMerge(hooks(&a, nil))
	if outs := s.MergeSplitMemory(); len(outs) != 0 {
		t.Fatalf("outcomes = %+v", outs)
	}
	if fi, err := os.Lstat(acctMem(r, "s")); err != nil || !fi.IsDir() {
		t.Fatalf("inherit off was merged: %v %v", fi, err)
	}
	if st := readStatus(t, data); len(st) != 0 {
		t.Fatalf("status = %v", st)
	}
}

func TestMergeNeverRunsFromOpen(t *testing.T) {
	s, data, r := splitFixture(t)
	def := s.defaultDir
	s.Close()
	s2, err := Open(filepath.Join(data, "accounts.json"), data, def)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if fi, err := os.Lstat(acctMem(r, "s")); err != nil || !fi.IsDir() {
		t.Fatalf("Open merged: %v %v", fi, err)
	}
	if _, err := os.Lstat(filepath.Join(data, "backups")); !os.IsNotExist(err) {
		t.Fatalf("Open backed up: %v", err)
	}
	// No hooks: MergeSplitMemory does nothing either.
	if outs := s2.MergeSplitMemory(); outs != nil {
		t.Fatalf("no hooks: %+v", outs)
	}
}

func TestUpdateInheritOnMerges(t *testing.T) {
	s, _ := newStore(t)
	r, err := s.Create(Account{Name: "work", Provider: ProviderClaude})
	if err != nil {
		t.Fatal(err)
	}
	writeNote(t, filepath.Join(acctMem(r, "s"), "a.md"), "A")
	mustDir(t, defMem(s, "s"))
	var a auditRec
	h := hooks(&a, func(string) bool { _ = s.List(); return false })
	s.SetMemoryMerge(h)
	done := make(chan error, 1)
	go func() { _, err := s.Update("work", "", true); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Update deadlocked: Live was called with s.mu held")
	}
	wantLink(t, acctMem(r, "s"), defMem(s, "s"))
	if got := readStr(t, filepath.Join(defMem(s, "s"), "a.md")); got != "A" {
		t.Fatalf("a.md = %q", got)
	}
	if rows := a.list(); len(rows) != 1 || rows[0] != "work|s: 1 note" {
		t.Fatalf("audit = %v", rows)
	}
}

// A host session's spawn merges its own project first when the hooks are set
// and no other host session of the account runs.
func TestLinkProjectMemoryMergesFirst(t *testing.T) {
	s, _ := newStore(t)
	r, err := s.Create(Account{Name: "work", Provider: ProviderClaude})
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	slug := memhome.ClaudeProjectSlug(memhome.ClaudeProjectRoot(cwd))
	writeNote(t, filepath.Join(acctMem(r, slug), "a.md"), "A")
	if _, err := s.Update("work", "", true); err != nil {
		t.Fatal(err)
	}
	live := true
	var a auditRec
	s.SetMemoryMerge(hooks(&a, func(string) bool { _ = s.List(); return live }))
	if err := s.LinkProjectMemory("work", cwd); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(acctMem(r, slug)); err != nil || !fi.IsDir() {
		t.Fatalf("merged while another host session runs: %v %v", fi, err)
	}
	live = false
	if err := s.LinkProjectMemory("work", cwd); err != nil {
		t.Fatal(err)
	}
	wantLink(t, acctMem(r, slug), defMem(s, slug))
	if got := readStr(t, filepath.Join(defMem(s, slug), "a.md")); got != "A" {
		t.Fatalf("a.md = %q", got)
	}
	if rows := a.list(); len(rows) != 1 {
		t.Fatalf("audit = %v", rows)
	}
}

// upgradebackup's retention prunes only backups/<name> ending in
// "-YYYYMMDDTHHMMSSZ" (backupTime). The merge backup must never match it.
func TestBackupNameOutsideRetention(t *testing.T) {
	s, data, _ := splitFixture(t)
	var a auditRec
	s.SetMemoryMerge(hooks(&a, nil))
	s.MergeSplitMemory()
	ents, err := os.ReadDir(filepath.Join(data, "backups"))
	if err != nil || len(ents) == 0 {
		t.Fatalf("no backup: %v", err)
	}
	const stampLayout = "20060102T150405Z" // upgradebackup.stampLayout
	for _, e := range ents {
		n, name := len(stampLayout), e.Name()
		if len(name) > n+1 && name[len(name)-n-1] == '-' {
			if _, err := time.Parse(stampLayout, name[len(name)-n:]); err == nil {
				t.Fatalf("backup %s ends in an upgrade-backup timestamp: retention would remove it", name)
			}
		}
		if !strings.HasPrefix(name, "memory-merge-") {
			t.Fatalf("unexpected backup %s", name)
		}
	}
}

// Two notes whose free names in the default memory are the same name: the
// plan gives it to the first and refuses before any backup, instead of the
// copy failing after the tar (a new tar at every retry).
func TestMergePlanReservesNames(t *testing.T) {
	s, data, r := splitFixture(t)
	writeNote(t, filepath.Join(acctMem(r, "s"), "b.work.md"), "BW")
	writeNote(t, filepath.Join(defMem(s, "s"), "b.work.work.md"), "other")
	var a auditRec
	s.SetMemoryMerge(hooks(&a, nil))
	for i := 0; i < 2; i++ {
		outs := s.MergeSplitMemory()
		if len(outs) != 1 || outs[0].Merged || !strings.Contains(outs[0].Reason, "b.work.md") {
			t.Fatalf("outcomes = %+v", outs)
		}
	}
	if tars := backupTars(t, data); len(tars) != 0 {
		t.Fatalf("a merge the plan should refuse wrote backups: %v", tars)
	}
	if _, err := os.Lstat(filepath.Join(defMem(s, "s"), "b.work.md")); err == nil {
		t.Fatal("a note was copied by a merge that cannot finish")
	}
}
