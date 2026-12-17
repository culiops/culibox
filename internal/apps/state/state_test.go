package state

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

func mkdirs(t *testing.T) (inst, step string) {
	t.Helper()
	base := t.TempDir()
	inst = filepath.Join(base, "apps", "app1")
	step = filepath.Join(base, "steps", "run1", "s1", "state")
	for _, d := range []string{inst, step} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return
}

// makeDB writes a database with one table t(v) holding vals, closed cleanly.
func makeDB(t *testing.T, path string, vals ...string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS t(v TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, v := range vals {
		if _, err := db.Exec(`INSERT INTO t VALUES (?)`, v); err != nil {
			t.Fatal(err)
		}
	}
}

func rows(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rs, err := db.Query(`SELECT v FROM t ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	var out []string
	for rs.Next() {
		var v string
		if err := rs.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

func same(a, b []string) bool { return strings.Join(a, "|") == strings.Join(b, "|") }

func TestCopyInCreatesEmptyOnFirstRun(t *testing.T) {
	inst, step := mkdirs(t)
	if err := CopyIn(inst, step); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(step, StateFile))
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() != 0 || st.Mode().Perm() != 0o600 {
		t.Fatalf("size %d mode %v, want empty 0600", st.Size(), st.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(inst, StateFile)); err == nil {
		t.Fatal("CopyIn must not create the instance state.db")
	}
	if err := CopyIn(inst, step); err == nil {
		t.Fatal("a second CopyIn over an existing copy must fail")
	}
}

func TestCopyInIsACopy(t *testing.T) {
	inst, step := mkdirs(t)
	makeDB(t, filepath.Join(inst, StateFile), "a")
	before, _ := os.ReadFile(filepath.Join(inst, StateFile))
	if err := CopyIn(inst, step); err != nil {
		t.Fatal(err)
	}
	cp := filepath.Join(step, StateFile)
	if got, _ := os.ReadFile(cp); !bytes.Equal(got, before) {
		t.Fatal("copy differs from state.db")
	}
	makeDB(t, cp, "b")
	after, _ := os.ReadFile(filepath.Join(inst, StateFile))
	if !bytes.Equal(after, before) {
		t.Fatal("writing the copy changed state.db")
	}
}

func TestCopyInRefusesSymlinkedStepFolder(t *testing.T) {
	inst, step := mkdirs(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(step, link); err != nil {
		t.Fatal(err)
	}
	if err := CopyIn(inst, link); err == nil {
		t.Fatal("a step folder that is a symlink must be refused")
	}
	// A planted link where the copy belongs is not followed either.
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("keep"), 0o600)
	if err := os.Symlink(victim, filepath.Join(step, StateFile)); err != nil {
		t.Fatal(err)
	}
	if err := CopyIn(inst, step); err == nil {
		t.Fatal("CopyIn over a planted symlink must fail")
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatal("the link target was written")
	}
}

func TestCommitRunsIntegrityCheckAndRenames(t *testing.T) {
	inst, step := mkdirs(t)
	makeDB(t, filepath.Join(inst, StateFile), "old")
	if err := CopyIn(inst, step); err != nil {
		t.Fatal(err)
	}
	makeDB(t, filepath.Join(step, StateFile), "new")
	if err := Commit(inst, step); err != nil {
		t.Fatal(err)
	}
	if got := rows(t, filepath.Join(inst, StateFile)); !same(got, []string{"old", "new"}) {
		t.Fatalf("rows %v", got)
	}
	ents, _ := os.ReadDir(inst)
	for _, e := range ents {
		if e.Name() != StateFile {
			t.Errorf("leftover %s in the instance folder", e.Name())
		}
	}
}

// A write that is still in the step's -wal must survive the commit.
func TestCommitKeepsWriteLeftInWAL(t *testing.T) {
	inst, step := mkdirs(t)
	live := filepath.Join(step, StateFile)
	db, err := sql.Open("sqlite", "file:"+live+"?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, q := range []string{`CREATE TABLE t(v TEXT)`, `INSERT INTO t VALUES ('in-wal')`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	// Snapshot main + wal as the step would leave them (connection still open).
	snap := filepath.Join(t.TempDir(), "state")
	os.MkdirAll(snap, 0o700)
	for _, n := range []string{StateFile, StateFile + "-wal"} {
		b, err := os.ReadFile(live + strings.TrimPrefix(n, StateFile))
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(snap, n), b, 0o600)
	}
	if st, _ := os.Stat(filepath.Join(snap, StateFile+"-wal")); st.Size() == 0 {
		t.Fatal("test setup: wal is empty")
	}
	if err := Commit(inst, snap); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(inst, StateFile+"-wal")); err == nil {
		t.Fatal("a -wal travelled to the instance folder")
	}
	if got := rows(t, filepath.Join(inst, StateFile)); !same(got, []string{"in-wal"}) {
		t.Fatalf("rows %v, want the WAL write", got)
	}
}

func TestCommitRefusesCorruptCopy(t *testing.T) {
	inst, step := mkdirs(t)
	makeDB(t, filepath.Join(inst, StateFile), "keep")
	before, _ := os.ReadFile(filepath.Join(inst, StateFile))
	os.WriteFile(filepath.Join(step, StateFile), bytes.Repeat([]byte("garbage!"), 1000), 0o600)
	err := Commit(inst, step)
	if err == nil || !errors.Is(err, ErrCorrupt) {
		t.Fatalf("err %v, want ErrCorrupt", err)
	}
	after, _ := os.ReadFile(filepath.Join(inst, StateFile))
	if !bytes.Equal(before, after) {
		t.Fatal("state.db changed")
	}
	if ents, _ := os.ReadDir(inst); len(ents) != 1 {
		t.Fatalf("leftovers: %v", ents)
	}
}

func TestCommitRefusesSymlinkOrNonRegular(t *testing.T) {
	inst, step := mkdirs(t)
	makeDB(t, filepath.Join(inst, StateFile), "keep")
	before, _ := os.ReadFile(filepath.Join(inst, StateFile))

	outside := filepath.Join(t.TempDir(), "secret.db")
	makeDB(t, outside, "secret")
	cp := filepath.Join(step, StateFile)
	if err := os.Symlink(outside, cp); err != nil {
		t.Fatal(err)
	}
	if err := Commit(inst, step); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("symlink: err %v, want ErrNotRegular", err)
	}
	os.Remove(cp)

	// A real FIFO must be refused without blocking.
	if err := syscall.Mkfifo(cp, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Commit(inst, step) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotRegular) {
			t.Fatalf("fifo: err %v, want ErrNotRegular", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Commit hung on a FIFO")
	}
	os.Remove(cp)

	// A FIFO as the -wal, and as the step folder itself.
	makeDB(t, cp, "x")
	if err := syscall.Mkfifo(cp+"-wal", 0o600); err != nil {
		t.Fatal(err)
	}
	go func() { done <- Commit(inst, step) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotRegular) {
			t.Fatalf("wal fifo: err %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Commit hung on a FIFO wal")
	}
	fifoDir := filepath.Join(t.TempDir(), "fifodir")
	syscall.Mkfifo(fifoDir, 0o600)
	go func() { done <- Commit(inst, fifoDir) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a FIFO as the step folder must be refused")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Commit hung on a FIFO step folder")
	}

	after, _ := os.ReadFile(filepath.Join(inst, StateFile))
	if !bytes.Equal(before, after) {
		t.Fatal("state.db changed")
	}
}

func TestCommitRefusesSymlinkInParentChain(t *testing.T) {
	inst, step := mkdirs(t)
	makeDB(t, filepath.Join(step, StateFile), "x")
	via := filepath.Join(t.TempDir(), "via")
	if err := os.Symlink(filepath.Dir(step), via); err != nil {
		t.Fatal(err)
	}
	if err := Commit(inst, filepath.Join(via, "state")); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err %v, want ErrNotRegular", err)
	}
}

func TestCommitRefusesTooLarge(t *testing.T) {
	inst, step := mkdirs(t)
	f, err := os.Create(filepath.Join(step, StateFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxStateBytes + 1); err != nil { // sparse
		t.Skip("no sparse files here:", err)
	}
	f.Close()
	if err := Commit(inst, step); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err %v, want ErrTooLarge", err)
	}
	if err := CopyCappedForTest(); err != nil {
		t.Fatal(err)
	}
}

// CopyCappedForTest pins that a stream longer than its cap fails even when the
// size check was passed (a file that grew while it was read).
func CopyCappedForTest() error {
	if err := copyCapped(io.Discard, strings.NewReader("12345"), 4); !errors.Is(err, ErrTooLarge) {
		return errors.New("copyCapped let 5 bytes through a cap of 4")
	}
	return copyCapped(io.Discard, strings.NewReader("1234"), 4)
}

func TestCommitMissingCopy(t *testing.T) {
	inst, step := mkdirs(t)
	if err := Commit(inst, step); err == nil {
		t.Fatal("no copy must be an error")
	}
}

func TestPrevTakenOncePerRun(t *testing.T) {
	inst, step := mkdirs(t)
	makeDB(t, filepath.Join(inst, StateFile), "v0")
	if err := BeginRun(inst, "r1"); err != nil {
		t.Fatal(err)
	}
	prev := filepath.Join(inst, PrevFile)
	if got := rows(t, prev); !same(got, []string{"v0"}) {
		t.Fatalf("prev %v", got)
	}
	for _, v := range []string{"v1", "v2"} {
		os.Remove(filepath.Join(step, StateFile))
		if err := CopyIn(inst, step); err != nil {
			t.Fatal(err)
		}
		makeDB(t, filepath.Join(step, StateFile), v)
		if err := Commit(inst, step); err != nil {
			t.Fatal(err)
		}
		if err := BeginRun(inst, "r1"); err != nil { // same run: no new snapshot
			t.Fatal(err)
		}
	}
	if got := rows(t, prev); !same(got, []string{"v0"}) {
		t.Fatalf("prev changed within the run: %v", got)
	}
	if err := BeginRun(inst, "r2"); err != nil {
		t.Fatal(err)
	}
	if got := rows(t, prev); !same(got, []string{"v0", "v1", "v2"}) {
		t.Fatalf("next run's prev %v", got)
	}
	if err := BeginRun(inst, "a/b"); err == nil {
		t.Fatal("a run id with a slash must be refused")
	}
}

func TestBeginRunFirstRunDropsStalePrev(t *testing.T) {
	inst, _ := mkdirs(t)
	makeDB(t, filepath.Join(inst, PrevFile), "stale")
	if err := BeginRun(inst, "r1"); err != nil {
		t.Fatal(err)
	}
	if err := RestorePrev(inst); !errors.Is(err, ErrNoPrev) {
		t.Fatalf("err %v, want ErrNoPrev", err)
	}
}

func TestRestorePrev(t *testing.T) {
	inst, step := mkdirs(t)
	makeDB(t, filepath.Join(inst, StateFile), "good")
	if err := BeginRun(inst, "r1"); err != nil {
		t.Fatal(err)
	}
	if err := CopyIn(inst, step); err != nil {
		t.Fatal(err)
	}
	makeDB(t, filepath.Join(step, StateFile), "bad")
	if err := Commit(inst, step); err != nil {
		t.Fatal(err)
	}
	if err := RestorePrev(inst); err != nil {
		t.Fatal(err)
	}
	if got := rows(t, filepath.Join(inst, StateFile)); !same(got, []string{"good"}) {
		t.Fatalf("rows %v", got)
	}
	if err := RestorePrev(inst); err != nil { // prev stays: repeatable
		t.Fatal(err)
	}
}

func zipNames(t *testing.T, b []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, f := range zr.File {
		r, _ := f.Open()
		out[f.Name], _ = io.ReadAll(r)
		r.Close()
	}
	return out
}

func putRun(t *testing.T, inst, run, step string, files map[string]string) {
	t.Helper()
	d := filepath.Join(inst, "runs", run, step)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	for n, c := range files {
		p := filepath.Join(d, n)
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExportZip(t *testing.T) {
	inst, _ := mkdirs(t)
	makeDB(t, filepath.Join(inst, StateFile), "a")
	putRun(t, inst, "r1", "report", map[string]string{"report.md": "# one", "report.json": "{}", "stream.jsonl": "SECRET", "conv/x.jsonl": "SECRET"})
	putRun(t, inst, "r2", "report", map[string]string{"report.md": "# two"})
	putRun(t, inst, "r2", "collect", map[string]string{"output.json": "{}"})

	var buf bytes.Buffer
	res, err := Export(&buf, inst)
	if err != nil {
		t.Fatal(err)
	}
	got := zipNames(t, buf.Bytes())
	var names []string
	for n := range got {
		names = append(names, n)
	}
	sort.Strings(names)
	want := []string{"runs/r1/report/report.json", "runs/r1/report/report.md", "runs/r2/report/report.md", "state.db"}
	if !same(names, want) {
		t.Fatalf("zip holds %v, want %v", names, want)
	}
	if string(got["runs/r1/report/report.md"]) != "# one" {
		t.Fatal("report content")
	}
	if res.Reports != 3 || len(res.Skipped) != 0 {
		t.Fatalf("result %+v", res)
	}
	if !bytes.Equal(got["state.db"], mustRead(t, filepath.Join(inst, StateFile))) {
		t.Fatal("state.db bytes differ")
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type countWriter struct{ n int }

func (c *countWriter) Write(p []byte) (int, error) { c.n += len(p); return len(p), nil }

func TestExportSkipsUnsafeReports(t *testing.T) {
	inst, _ := mkdirs(t)
	secret := filepath.Join(t.TempDir(), "credentials")
	os.WriteFile(secret, []byte("AKIA-SECRET"), 0o600)
	putRun(t, inst, "r1", "a", map[string]string{"report.md": "ok"})
	putRun(t, inst, "r1", "b", nil)
	os.Symlink(secret, filepath.Join(inst, "runs", "r1", "b", "report.md"))
	putRun(t, inst, "r1", "c", nil)
	syscall.Mkfifo(filepath.Join(inst, "runs", "r1", "c", "report.json"), 0o600)
	// A step folder that is a link to a folder elsewhere is not entered.
	other := filepath.Join(t.TempDir(), "other")
	os.MkdirAll(other, 0o700)
	os.WriteFile(filepath.Join(other, "report.md"), []byte("AKIA-SECRET"), 0o600)
	os.Symlink(other, filepath.Join(inst, "runs", "r1", "d"))
	// And one over the cap, sparse.
	putRun(t, inst, "r1", "e", nil)
	f, _ := os.Create(filepath.Join(inst, "runs", "r1", "e", "report.md"))
	f.Truncate(MaxReportBytes + 1)
	f.Close()

	var buf bytes.Buffer
	done := make(chan struct{})
	var res ExportResult
	var err error
	go func() { res, err = Export(&buf, inst); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Export hung")
	}
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(buf.Bytes(), []byte("AKIA-SECRET")) {
		t.Fatal("a secret reached the zip")
	}
	got := zipNames(t, buf.Bytes())
	if len(got) != 1 || string(got["runs/r1/a/report.md"]) != "ok" {
		t.Fatalf("zip %v", got)
	}
	if len(res.Skipped) != 3 {
		t.Fatalf("skipped %v, want the link, the FIFO and the oversize file", res.Skipped)
	}
}

func TestExportStreams(t *testing.T) {
	inst, _ := mkdirs(t)
	putRun(t, inst, "r1", "a", map[string]string{"report.md": strings.Repeat("x", 1<<20)})
	cw := &countWriter{}
	if _, err := Export(cw, inst); err != nil {
		t.Fatal(err)
	}
	if cw.n == 0 {
		t.Fatal("nothing written")
	}
}

func TestDeleteFacts(t *testing.T) {
	inst, _ := mkdirs(t)
	makeDB(t, filepath.Join(inst, StateFile), "a")
	putRun(t, inst, "r1", "report", map[string]string{"report.md": "1", "report.json": "{}"})
	putRun(t, inst, "r2", "report", map[string]string{"report.md": "2"})
	putRun(t, inst, "r3", "collect", map[string]string{"output.json": "{}"})
	t1 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	f, err := DeleteFacts(inst, []time.Time{t2, t1, t3})
	if err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(filepath.Join(inst, StateFile))
	if f.Runs != 3 || !f.FirstRun.Equal(t1) || !f.LastRun.Equal(t2) || f.Reports != 2 || f.StateBytes != st.Size() {
		t.Fatalf("facts %+v", f)
	}
	empty, err := DeleteFacts(filepath.Join(t.TempDir(), "gone"), nil)
	if err != nil || empty.Runs != 0 || !empty.FirstRun.IsZero() || empty.Reports != 0 {
		t.Fatalf("empty facts %+v %v", empty, err)
	}
}
