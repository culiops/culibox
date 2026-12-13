package clone

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestReturnStateRoundTrip(t *testing.T) {
	t.Parallel()
	dd, dir := t.TempDir(), "/some/clone"
	at := time.Date(2026, 10, 31, 1, 2, 3, 0, time.UTC)
	in := ReturnState{
		At:   at,
		Base: shaN(1),
		NotHome: []NotHome{
			{Branch: "feat/a", Reason: ReasonNotFF, Detail: "host box/feat/a has commits"},
			{Branch: "b", Reason: ReasonOff},
		},
		Error: "could not list branches",
	}
	if err := WriteReturnState(dd, dir, in); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadReturnState(dd, dir)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if got.V != 1 || !got.At.Equal(at) || got.Base != in.Base || got.Error != in.Error {
		t.Fatalf("got %+v", got)
	}
	if len(got.NotHome) != 2 || got.NotHome[0] != in.NotHome[0] || got.NotHome[1] != in.NotHome[1] {
		t.Fatalf("entries %+v", got.NotHome)
	}
	h, _ := cloneKeyHash(dir)
	fi, err := os.Stat(filepath.Join(dd, returnStateDir, h+".json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state file: %v %v", fi, err)
	}
	di, _ := os.Stat(filepath.Join(dd, returnStateDir))
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", di.Mode().Perm())
	}
}

func TestReturnStateMissingIsNotAnError(t *testing.T) {
	t.Parallel()
	st, ok, err := ReadReturnState(t.TempDir(), "/some/clone")
	if err != nil || ok || st.V != 0 || len(st.NotHome) != 0 {
		t.Fatalf("st=%+v ok=%v err=%v; want zero, false, nil", st, ok, err)
	}
	// A data dir that does not exist yet is the same as no file.
	if _, ok, err := ReadReturnState(filepath.Join(t.TempDir(), "absent"), "/some/clone"); err != nil || ok {
		t.Fatalf("absent data dir: ok=%v err=%v", ok, err)
	}
}

func TestReturnStateRefusesSymlinkedDir(t *testing.T) {
	t.Parallel()
	dd, target := t.TempDir(), t.TempDir()
	if err := os.Symlink(target, filepath.Join(dd, returnStateDir)); err != nil {
		t.Fatal(err)
	}
	err := WriteReturnState(dd, "/some/clone", ReturnState{NotHome: []NotHome{{Branch: "a", Reason: ReasonOff}}})
	if err == nil {
		t.Fatal("write through a symlinked clone-return dir succeeded")
	}
	ents, _ := os.ReadDir(target)
	if len(ents) != 0 {
		t.Fatalf("os.Root allowed a write through a symlink: %v", ents)
	}
	if err := ForgetNotHome(dd, "/some/clone", "a"); err == nil {
		t.Fatal("forget through a symlinked dir succeeded")
	}
	ents, _ = os.ReadDir(target)
	if len(ents) != 0 {
		t.Fatalf("forget created files outside the data dir: %v", ents)
	}
}

func TestReturnStateRefusesSymlinkedFile(t *testing.T) {
	t.Parallel()
	dd, dir := t.TempDir(), "/some/clone"
	if err := WriteReturnState(dd, dir, ReturnState{}); err != nil {
		t.Fatal(err)
	}
	h, _ := cloneKeyHash(dir)
	p := filepath.Join(dd, returnStateDir, h+".json")
	other := filepath.Join(t.TempDir(), "x.json")
	if err := os.WriteFile(other, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Remove(p)
	if err := os.Symlink(other, p); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadReturnState(dd, dir); err == nil {
		t.Fatal("read followed a symlinked state file")
	}
}

func TestReturnStateCapsSize(t *testing.T) {
	t.Parallel()
	dd, dir := t.TempDir(), "/some/clone"
	if err := WriteReturnState(dd, dir, ReturnState{}); err != nil {
		t.Fatal(err)
	}
	h, _ := cloneKeyHash(dir)
	p := filepath.Join(dd, returnStateDir, h+".json")
	if err := os.WriteFile(p, []byte(`{"v":1,"error":"`+strings.Repeat("a", maxReturnStateFile)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadReturnState(dd, dir); err == nil {
		t.Fatal("read accepted a file over the cap")
	}
}

func TestReturnStateCapsEntries(t *testing.T) {
	t.Parallel()
	dd, dir := t.TempDir(), "/some/clone"
	var in ReturnState
	for i := 0; i < 150; i++ {
		in.NotHome = append(in.NotHome, NotHome{Branch: fmt.Sprintf("b%03d", i), Reason: ReasonNotFF})
	}
	if err := WriteReturnState(dd, dir, in); err != nil {
		t.Fatal(err)
	}
	got, _, err := ReadReturnState(dd, dir)
	if err != nil || len(got.NotHome) != maxNotHome {
		t.Fatalf("len=%d err=%v; want %d", len(got.NotHome), err, maxNotHome)
	}
	if got.NotHome[0].Branch != "b000" || got.NotHome[maxNotHome-1].Branch != "b099" {
		t.Fatalf("kept the wrong entries: %s .. %s", got.NotHome[0].Branch, got.NotHome[maxNotHome-1].Branch)
	}
	// A hand-edited file with more entries is capped on read too.
	h, _ := cloneKeyHash(dir)
	p := filepath.Join(dd, returnStateDir, h+".json")
	var sb strings.Builder
	sb.WriteString(`{"v":1,"not_home":[`)
	for i := 0; i < 150; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		fmt.Fprintf(&sb, `{"branch":"b%d","reason":"off"}`, i)
	}
	sb.WriteString(`]}`)
	if err := os.WriteFile(p, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	got, _, err = ReadReturnState(dd, dir)
	if err != nil || len(got.NotHome) != maxNotHome {
		t.Fatalf("read len=%d err=%v; want %d", len(got.NotHome), err, maxNotHome)
	}
}

func TestReturnStateSanitizesOnRead(t *testing.T) {
	t.Parallel()
	dd, dir := t.TempDir(), "/some/clone"
	if err := WriteReturnState(dd, dir, ReturnState{}); err != nil {
		t.Fatal(err)
	}
	h, _ := cloneKeyHash(dir)
	p := filepath.Join(dd, returnStateDir, h+".json")
	raw := `{"v":1,"error":"e\u001b[31m","not_home":[{"branch":"a‮b","reason":"off","detail":"` +
		strings.Repeat("x", 500) + `"}]}`
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	got, _, err := ReadReturnState(dd, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Error != "e?[31m" || got.NotHome[0].Branch != "a?b" || len([]rune(got.NotHome[0].Detail)) != 200 {
		t.Fatalf("not sanitized: %+v", got)
	}
}

func TestForgetNotHome(t *testing.T) {
	t.Parallel()
	dd, dir := t.TempDir(), "/some/clone"
	at := time.Date(2026, 10, 31, 1, 2, 3, 0, time.UTC)
	in := ReturnState{At: at, Base: shaN(7), Error: "keep", NotHome: []NotHome{
		{Branch: "a", Reason: ReasonOff}, {Branch: "b", Reason: ReasonNotFF}, {Branch: "c", Reason: ReasonFailed},
	}}
	if err := WriteReturnState(dd, dir, in); err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	if err := ForgetNotHome(dd, dir, "b"); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadReturnState(dd, dir)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if len(got.NotHome) != 2 || got.NotHome[0].Branch != "a" || got.NotHome[1].Branch != "c" {
		t.Fatalf("entries %+v", got.NotHome)
	}
	// The time moves to now: a session's older return that still lists "b" must
	// lose to this state, which no longer does.
	if got.At.Before(before) || got.Base != in.Base || got.Error != "keep" || got.V != 1 {
		t.Fatalf("Forget changed more than the entry and the time: %+v", got)
	}
	// A branch that is not listed changes nothing, the time included.
	again := got.At
	if err := ForgetNotHome(dd, dir, "zzz"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := ReadReturnState(dd, dir); !got.At.Equal(again) || len(got.NotHome) != 2 {
		t.Fatalf("an unlisted branch changed the state: %+v", got)
	}
	// No file for this clone: nil, and no file is made.
	other := "/another/clone"
	if err := ForgetNotHome(dd, other, "a"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := ReadReturnState(dd, other); ok {
		t.Fatal("Forget created a state file")
	}
}

func TestReturnStateWritersSerialize(t *testing.T) {
	t.Parallel()
	dd, dir := t.TempDir(), "/some/clone"
	var in ReturnState
	for i := 0; i < 20; i++ {
		in.NotHome = append(in.NotHome, NotHome{Branch: fmt.Sprintf("b%d", i), Reason: ReasonNotFF})
	}
	if err := WriteReturnState(dd, dir, in); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- ForgetNotHome(dd, dir, fmt.Sprintf("b%d", i))
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	got, _, err := ReadReturnState(dd, dir)
	if err != nil || len(got.NotHome) != 0 {
		t.Fatalf("left %d entries, err=%v; a lost update", len(got.NotHome), err)
	}
	ents, _ := os.ReadDir(filepath.Join(dd, returnStateDir))
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

func TestReturnStateUncommittedRoundTrip(t *testing.T) {
	t.Parallel()
	dd, dir := t.TempDir(), "/some/clone"
	if err := WriteReturnState(dd, dir, ReturnState{Uncommitted: intp(7), UncommittedCut: true}); err != nil {
		t.Fatal(err)
	}
	got, _, err := ReadReturnState(dd, dir)
	if err != nil || got.Uncommitted == nil || *got.Uncommitted != 7 || !got.UncommittedCut {
		t.Fatalf("got %+v, %v", got, err)
	}
	// Zero is a value, not an absence.
	if err := WriteReturnState(dd, dir, ReturnState{Uncommitted: intp(0)}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ = ReadReturnState(dd, dir); got.Uncommitted == nil || *got.Uncommitted != 0 {
		t.Errorf("Uncommitted = %v, want 0", got.Uncommitted)
	}
}

func TestReturnStateOldFileLoads(t *testing.T) {
	t.Parallel()
	dd, dir := t.TempDir(), "/some/clone"
	h, _ := cloneKeyHash(dir)
	if err := os.MkdirAll(filepath.Join(dd, returnStateDir), 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"v":1,"at":"2026-10-31T01:02:03Z","base":"main","not_home":[{"branch":"b","reason":"off"}]}`
	if err := os.WriteFile(filepath.Join(dd, returnStateDir, h+".json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadReturnState(dd, dir)
	if err != nil || !ok || got.V != 1 || got.Base != "main" || len(got.NotHome) != 1 {
		t.Fatalf("got %+v, %v, %v", got, ok, err)
	}
	if got.Uncommitted != nil || got.UncommittedCut {
		t.Errorf("Uncommitted = %v cut=%v, want unknown", got.Uncommitted, got.UncommittedCut)
	}
}

func TestCleanReturnStateMerge(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 5000)
	st := cleanReturnState(ReturnState{Merge: &MergeResult{Branch: "m\x1b[31main", Attempted: true, Detail: long, Paths: []string{"a\x1b[2J", long}}})
	m := st.Merge
	if m == nil {
		t.Fatal("Merge dropped")
	}
	if !m.Attempted {
		t.Error("Attempted dropped: the retry window would not hold after a restart")
	}
	if strings.ContainsRune(m.Branch, 0x1b) || strings.ContainsRune(m.Paths[0], 0x1b) {
		t.Errorf("control characters survived: %q %q", m.Branch, m.Paths[0])
	}
	if len([]rune(m.Detail)) > maxErrRunes || len([]rune(m.Paths[1])) > maxErrRunes {
		t.Errorf("long strings not capped: %d %d", len(m.Detail), len(m.Paths[1]))
	}
}

// Overridable survives the state file, which is what the page and the
// bring-home route read; false is left out of the file.
func TestReturnStateKeepsOverridable(t *testing.T) {
	t.Parallel()
	dd, dir := t.TempDir(), "/some/clone"
	in := ReturnState{At: time.Now().UTC(), NotHome: []NotHome{
		{Branch: "a", Reason: ReasonRefused, Detail: "stale", Overridable: true},
		{Branch: "b", Reason: ReasonRefused, Detail: "no shared history"},
	}}
	if err := WriteReturnState(dd, dir, in); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadReturnState(dd, dir)
	if err != nil || !ok || len(got.NotHome) != 2 || got.NotHome[0] != in.NotHome[0] || got.NotHome[1] != in.NotHome[1] {
		t.Fatalf("got %+v, %v, %v; want %+v", got.NotHome, ok, err, in.NotHome)
	}
	raw, err := os.ReadFile(filepath.Join(dd, returnStateDir, mustStateName(t, dir)))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), `"overridable":true`); n != 1 || strings.Contains(string(raw), `"overridable":false`) {
		t.Errorf("state file %s: want one \"overridable\":true and no false", raw)
	}
	// ForgetNotHome keeps it on the entries it leaves.
	if err := ForgetNotHome(dd, dir, "b"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := ReadReturnState(dd, dir); len(got.NotHome) != 1 || !got.NotHome[0].Overridable {
		t.Errorf("after ForgetNotHome: %+v", got.NotHome)
	}
}

// The override marks (#426): kept through a round trip, ForgetNotHome and a
// mark added under the lock; bounded to the newest maxOverrideMarks; a tip that
// is not a full commit id is dropped (it is never handed to git); one tip is
// kept once, with its newest time.
func TestReturnStateOverrideMarks(t *testing.T) {
	t.Parallel()
	dd, dir := t.TempDir(), "/some/clone"
	at := time.Date(2026, 12, 9, 1, 2, 3, 0, time.UTC)
	in := ReturnState{At: at, Base: "main", NotHome: []NotHome{{Branch: "a", Reason: ReasonNotFF}, {Branch: "b", Reason: ReasonOff}},
		Overrides: []OverrideMark{{Branch: "feat", Tip: shaN(1), At: at}}}
	if err := WriteReturnState(dd, dir, in); err != nil {
		t.Fatal(err)
	}
	got, _, err := ReadReturnState(dd, dir)
	if err != nil || len(got.Overrides) != 1 || got.Overrides[0] != in.Overrides[0] {
		t.Fatalf("round trip: %+v, %v", got.Overrides, err)
	}
	// A mark added under the lock keeps everything else as it was, the time too.
	later := at.Add(time.Hour)
	if err := AddOverrideMark(dd, dir, OverrideMark{Branch: "fix", Tip: shaN(2), At: later}); err != nil {
		t.Fatal(err)
	}
	got, _, _ = ReadReturnState(dd, dir)
	if want := []OverrideMark{{Branch: "feat", Tip: shaN(1), At: at}, {Branch: "fix", Tip: shaN(2), At: later}}; !slices.Equal(got.Overrides, want) {
		t.Fatalf("after add: %+v, want %+v", got.Overrides, want)
	}
	if !got.At.Equal(at) || len(got.NotHome) != 2 || got.Base != "main" {
		t.Fatalf("adding a mark changed the rest: %+v", got)
	}
	// ForgetNotHome keeps them.
	if err := ForgetNotHome(dd, dir, "a"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ = ReadReturnState(dd, dir); len(got.Overrides) != 2 || len(got.NotHome) != 1 {
		t.Fatalf("after forget: %+v", got)
	}
	// The same tip again: one entry, at its newest time and branch.
	if err := AddOverrideMark(dd, dir, OverrideMark{Branch: "feat2", Tip: shaN(1), At: later.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	got, _, _ = ReadReturnState(dd, dir)
	if want := []OverrideMark{{Branch: "fix", Tip: shaN(2), At: later}, {Branch: "feat2", Tip: shaN(1), At: later.Add(time.Hour)}}; !slices.Equal(got.Overrides, want) {
		t.Fatalf("same tip twice: %+v, want %+v", got.Overrides, want)
	}
	// No state file yet: the mark makes one.
	other := "/another/clone"
	if err := AddOverrideMark(dd, other, OverrideMark{Branch: "x", Tip: shaN(3), At: at}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := ReadReturnState(dd, other); err != nil || !ok || len(got.Overrides) != 1 {
		t.Fatalf("new file: %+v %v %v", got, ok, err)
	}
	// A tip that is not a full commit id is refused when added and dropped when read.
	if err := AddOverrideMark(dd, other, OverrideMark{Branch: "x", Tip: "-all", At: at}); err == nil {
		t.Fatal("a mark with a tip that is not a commit id was added")
	}
	var many []OverrideMark
	for i := range maxOverrideMarks + 5 {
		many = append(many, OverrideMark{Branch: fmt.Sprintf("b%02d", i), Tip: shaN(100 + i), At: at.Add(time.Duration(i) * time.Minute)})
	}
	many = append(many, OverrideMark{Branch: "bad", Tip: "--output=/tmp/x", At: at}, OverrideMark{Branch: "short", Tip: "abc123", At: at},
		OverrideMark{Branch: "upper", Tip: strings.ToUpper(shaN(9)), At: at}, OverrideMark{Branch: "sha256", Tip: strings.Repeat("ab", 32), At: at})
	cl := cleanReturnState(ReturnState{Overrides: many})
	if len(cl.Overrides) != maxOverrideMarks {
		t.Fatalf("%d marks kept, want %d", len(cl.Overrides), maxOverrideMarks)
	}
	if last := cl.Overrides[len(cl.Overrides)-1]; last.Tip != strings.Repeat("ab", 32) {
		t.Fatalf("the newest mark (a sha-256 id) was not kept: %+v", last)
	}
	for _, m := range cl.Overrides {
		if !shaRE.MatchString(m.Tip) || m.Branch == "b00" {
			t.Fatalf("kept %+v: an invalid tip, or an oldest mark past the bound", m)
		}
	}
}

// The bound fits the file: maxOverrideMarks marks with the longest names next
// to maxNotHome long entries write and read back with every mark kept (the
// writer gives up not-home entries first).
func TestReturnStateOverrideMarksFitTheCap(t *testing.T) {
	t.Parallel()
	dd, dir := t.TempDir(), "/some/clone"
	at := time.Date(2026, 12, 10, 1, 2, 3, 0, time.UTC)
	var st ReturnState
	for i := range maxOverrideMarks {
		st.Overrides = append(st.Overrides, OverrideMark{Branch: fmt.Sprintf("%03d", i) + strings.Repeat("b", maxBranchLen-3),
			Tip: strings.Repeat(fmt.Sprintf("%02x", i%256), 32), At: at})
	}
	for i := range maxNotHome {
		st.NotHome = append(st.NotHome, NotHome{Branch: fmt.Sprintf("%03d", i) + strings.Repeat("n", maxBranchLen-3), Reason: ReasonRefused,
			Detail: strings.Repeat("é", 200)})
	}
	if maxOverrideMarks < 100 {
		t.Fatalf("maxOverrideMarks = %d, want at least 100", maxOverrideMarks)
	}
	if err := WriteReturnState(dd, dir, st); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadReturnState(dd, dir)
	if err != nil || !ok || len(got.Overrides) != maxOverrideMarks {
		t.Fatalf("%d marks read back (%v %v), want %d", len(got.Overrides), ok, err, maxOverrideMarks)
	}
}
