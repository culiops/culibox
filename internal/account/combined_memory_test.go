package account

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// combinedStore is a combined install whose claude-box holds the note a.md of
// project s, with the merge on.
func combinedStore(t *testing.T) (s *Store, data, old string, a *auditRec) {
	t.Helper()
	s, data = newStore(t)
	old = acctMem(initShaped(t, s, false), "s")
	writeNote(t, filepath.Join(old, "a.md"), "A")
	if _, err := s.RecordCombined(boxID); err != nil {
		t.Fatal(err)
	}
	a = &auditRec{}
	s.SetMemoryMerge(hooks(a, nil))
	return s, data, old, a
}

// Where notes named for a folder of claude-box go: there before Combine, to the
// default folder from the record on. The folder is found under the name a link
// on the way gives it too.
func TestWithMemoryPlaces(t *testing.T) {
	real := t.TempDir()
	data := filepath.Join(t.TempDir(), "data")
	if err := os.Symlink(real, data); err != nil {
		t.Fatal(err)
	}
	s, err := Open(filepath.Join(data, "accounts.json"), data, filepath.Join(t.TempDir(), ".claude"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	old := acctMem(initShaped(t, s, false), "s")
	mustDir(t, old)
	resolved, err := filepath.EvalSymlinks(old)
	if err != nil {
		t.Fatal(err)
	}
	def, other := defMem(s, "s"), filepath.Join(data, "accounts", "work", "claude", "projects", "s", "memory")
	place := func(source string) [2]string {
		t.Helper()
		var got [2]string
		if err := s.WithMemory(source, func(dir, old string) error { got = [2]string{dir, old}; return nil }); err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, src := range []string{old, resolved, def, other} {
		if got := place(src); got != [2]string{src, ""} {
			t.Errorf("not combined: %s goes to %v", src, got)
		}
	}
	if _, err := s.RecordCombined(""); err != nil {
		t.Fatal(err)
	}
	for src, want := range map[string][2]string{old: {def, old}, resolved: {def, resolved}, def: {def, old}, other: {other, ""},
		filepath.Join(data, "accounts", "claude-box", "claude", "projects"): {filepath.Join(data, "accounts", "claude-box", "claude", "projects"), ""}} {
		if got := place(src); got != want {
			t.Errorf("combined: %s goes to %v, want %v", src, got, want)
		}
	}
}

// A writer and the merge of the folder take turns: a note written into a folder
// the merge has moved away would be in the backup only.
func TestWithMemoryKeepsTheMergeOut(t *testing.T) {
	s, _ := newStore(t)
	old := acctMem(initShaped(t, s, false), "s")
	writeNote(t, filepath.Join(old, "a.md"), "A")
	s.SetMemoryMerge(hooks(&auditRec{}, nil))
	merged := make(chan struct{})
	err := s.WithMemory(old, func(dir, _ string) error {
		if dir != old {
			t.Errorf("before the record it goes to %s", dir)
		}
		if _, err := s.RecordCombined(boxID); err != nil { // the click, in between
			return err
		}
		go func() { s.MergeCombinedMemory(); close(merged) }()
		select {
		case <-merged:
			t.Error("the merge did not wait")
		case <-time.After(50 * time.Millisecond):
		}
		writeNote(t, filepath.Join(dir, "late.md"), "L")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-merged
	for _, n := range []string{"a.md", "late.md"} {
		if _, err := os.Stat(filepath.Join(defMem(s, "s"), n)); err != nil {
			t.Error(err)
		}
	}
}

// A memory folder that cannot be read is not nothing: it stays split, with a
// reason, and so does a projects folder nobody can list.
func TestMergeSaysWhatCannotBeRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	s, data, old, _ := combinedStore(t)
	if err := os.Chmod(old, 0); err != nil {
		t.Fatal(err)
	}
	outs, err := s.MergeCombinedMemory()
	if e := os.Chmod(old, 0o700); e != nil {
		t.Fatal(e)
	}
	if err != nil || len(outs) != 1 || outs[0].Merged || outs[0].Reason == "" {
		t.Fatalf("outcomes = %+v, %v", outs, err)
	}
	if st := readStatus(t, data); st["claude-box/s"].Reason == "" {
		t.Errorf("status = %v", st)
	}
	projects := filepath.Dir(filepath.Dir(old))
	if err := os.Chmod(projects, 0); err != nil {
		t.Fatal(err)
	}
	outs, err = s.MergeCombinedMemory()
	if e := os.Chmod(projects, 0o700); e != nil {
		t.Fatal(e)
	}
	if err == nil {
		t.Fatalf("an unreadable projects folder: %+v, no error", outs)
	}
	if st := readStatus(t, data); st["claude-box/s"].Reason == "" {
		t.Errorf("what was not looked at lost its status: %v", st)
	}
	if outs, err := s.MergeCombinedMemory(); err != nil || len(outs) != 1 || !outs[0].Merged {
		t.Fatalf("readable again: %+v, %v", outs, err)
	}
}

// serve started with CLAUDE_CONFIG_DIR of an account folder: there is nothing to
// combine with, and a merge would back the folder up and leave a link to itself.
func TestDefaultInsideAnAccountIsNotCombined(t *testing.T) {
	for _, in := range []string{"claude-box/claude", "claude-box/claude/deeper/not made", "work/claude", "."} {
		t.Run(in, func(t *testing.T) {
			s, data := newStore(t)
			old := acctMem(initShaped(t, s, false), "s")
			writeNote(t, filepath.Join(old, "a.md"), "A")
			def, link := filepath.Join(data, "accounts", in), filepath.Join(t.TempDir(), "cfg")
			if err := os.Symlink(filepath.Join(data, "accounts"), link); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{def, filepath.Join(link, in)} {
				s, err := Open(filepath.Join(data, "accounts.json"), data, dir)
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				if got := s.CombineOffer(); got != "" {
					t.Errorf("%s: offer %q", dir, got)
				}
				if _, err := s.RecordCombined(boxID); err == nil || s.Personal().Combined {
					t.Errorf("%s: combined, %v", dir, err)
				}
			}
			// Combined by a start with the usual folder, then started like this.
			if _, err := s.RecordCombined(boxID); err != nil {
				t.Fatal(err)
			}
			s2, err := Open(filepath.Join(data, "accounts.json"), data, def)
			if err != nil {
				t.Fatal(err)
			}
			defer s2.Close()
			s2.SetMemoryMerge(hooks(&auditRec{}, nil))
			outs, err := s2.MergeCombinedMemory()
			if err != nil || len(outs) > 0 && (outs[0].Merged || !strings.Contains(outs[0].Reason, "accounts folder")) {
				t.Errorf("outcomes = %+v, %v", outs, err)
			}
			if got := readStr(t, filepath.Join(old, "a.md")); got != "A" {
				t.Errorf("the note is %q", got)
			}
		})
	}
	s, _ := newStore(t)
	initShaped(t, s, false)
	if s.CombineOffer() != "offer" {
		t.Error("no offer with the usual folder")
	}
}

// One projects folder both config folders reach has nothing to merge.
func TestMergeLeavesOneSharedFolder(t *testing.T) {
	s, data, old, a := combinedStore(t)
	if err := os.Symlink(filepath.Dir(filepath.Dir(old)), filepath.Join(s.defaultDir, "projects")); err != nil {
		t.Fatal(err)
	}
	outs, err := s.MergeCombinedMemory()
	if err != nil || len(outs) != 0 || len(a.list()) != 0 || len(readStatus(t, data)) != 0 {
		t.Fatalf("outcomes = %+v, %v, audit %v", outs, err, a.list())
	}
	if fi, err := os.Lstat(old); err != nil || !fi.IsDir() || readStr(t, filepath.Join(old, "a.md")) != "A" {
		t.Fatalf("the folder: %v %v", fi, err)
	}
}

// The record that combines cannot be written after the tick was turned off: the
// two accounts are as they were, tick included.
func TestRecordCombinedPutsTheTickBack(t *testing.T) {
	s, data := newStore(t)
	initShaped(t, s, false)
	if _, err := s.SetDefaultInherit(true); err != nil {
		t.Fatal(err)
	}
	block := filepath.Join(data, PersonalFile+".tmp")
	beforeCombinedRecord = func() { mustDir(t, block) }
	defer func() { beforeCombinedRecord = nil }()
	if _, err := s.RecordCombined(boxID); err == nil || s.Personal().Combined {
		t.Fatalf("the blocked write: %v, %+v", err, s.Personal())
	}
	beforeCombinedRecord = nil
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	for _, st := range []*Store{s, reopen(t, s, data)} {
		if r, _ := st.Resolve(Default); !r.InheritPersonal {
			t.Error("the tick stayed off")
		}
	}
	if off, err := s.RecordCombined(boxID); err != nil || !off {
		t.Fatalf("again: %v, %v", off, err)
	}
}

func TestDefaultDirNeedsNoLock(t *testing.T) {
	s, _ := newStore(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	got := make(chan string, 1)
	go func() { got <- s.DefaultDir() }()
	select {
	case d := <-got:
		if !reflect.DeepEqual(d, s.defaultDir) {
			t.Fatalf("DefaultDir = %q", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waited for the Store's lock")
	}
}

// The worker looks every 20 s and says an error once itself, so a merge that
// returns it logs nothing. Create and Update drop it: they log it.
func TestMergeErrorIsLoggedOnce(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	s, _, old, _ := combinedStore(t)
	work := mustCreate(t, s, "work", ProviderClaude)
	mem := acctMem(work, "s")
	writeNote(t, filepath.Join(mem, "b.md"), "B")
	var buf bytes.Buffer
	was := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(was)
	for _, dir := range []string{filepath.Dir(filepath.Dir(old)), filepath.Dir(filepath.Dir(mem))} {
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(dir, 0o700)
	}
	if _, err := s.MergeCombinedMemory(); err == nil || buf.Len() != 0 {
		t.Errorf("returned %v and logged %q", err, buf.String())
	}
	if _, err := s.Update("work", "", true); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(buf.String(), `memory merge: account "work": `); n != 1 {
		t.Errorf("Update logged it %d times: %q", n, buf.String())
	}
	// A deleted account of that name left its folder.
	if _, err := s.Delete("work"); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if _, err := s.Create(Account{Name: "work", Provider: ProviderClaude, InheritPersonal: true}); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(buf.String(), `memory merge: account "work": `); n != 1 {
		t.Errorf("Create logged it %d times: %q", n, buf.String())
	}
}
