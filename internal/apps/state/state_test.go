package state

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

// split gives the share root (the boxstate folder, whose parent is host-only)
// and the relative step path of a step folder made by mkdirs
// (boxstate/.appsteps/run1/s1/state).
func split(step string) (base, rel string) {
	base = filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(step))))
	rel, _ = filepath.Rel(base, step)
	return
}

func commit(inst, step string) error { b, r := split(step); return Commit(inst, b, r) }
func copyIn(inst, step string) error { b, r := split(step); return CopyIn(inst, b, r) }

func mkdirs(t *testing.T) (inst, step string) {
	t.Helper()
	base := t.TempDir()
	inst = filepath.Join(base, "apps", "app1")
	step = filepath.Join(base, "boxstate", ".appsteps", "run1", "s1", "state")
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
	if err := copyIn(inst, step); err != nil {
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
	if err := copyIn(inst, step); err == nil {
		t.Fatal("a second CopyIn over an existing copy must fail")
	}
}

func TestCopyInIsACopy(t *testing.T) {
	inst, step := mkdirs(t)
	makeDB(t, filepath.Join(inst, StateFile), "a")
	before, _ := os.ReadFile(filepath.Join(inst, StateFile))
	if err := copyIn(inst, step); err != nil {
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
	base, _ := split(step)
	if err := os.Symlink(step, filepath.Join(base, ".appsteps", "run1", "s1", "link")); err != nil {
		t.Fatal(err)
	}
	if err := CopyIn(inst, base, ".appsteps/run1/s1/link"); err == nil {
		t.Fatal("a step folder that is a symlink must be refused")
	}
	// A planted link where the copy belongs is not followed either.
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("keep"), 0o600)
	if err := os.Symlink(victim, filepath.Join(step, StateFile)); err != nil {
		t.Fatal(err)
	}
	if err := copyIn(inst, step); err == nil {
		t.Fatal("CopyIn over a planted symlink must fail")
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatal("the link target was written")
	}
}

func TestCommitRunsIntegrityCheckAndRenames(t *testing.T) {
	inst, step := mkdirs(t)
	makeDB(t, filepath.Join(inst, StateFile), "old")
	if err := copyIn(inst, step); err != nil {
		t.Fatal(err)
	}
	makeDB(t, filepath.Join(step, StateFile), "new")
	if err := commit(inst, step); err != nil {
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
	if err := commit(inst, snap); err != nil {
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
	err := commit(inst, step)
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
	if err := commit(inst, step); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("symlink: err %v, want ErrNotRegular", err)
	}
	os.Remove(cp)

	// A real FIFO must be refused without blocking.
	if err := syscall.Mkfifo(cp, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- commit(inst, step) }()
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
	go func() { done <- commit(inst, step) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotRegular) {
			t.Fatalf("wal fifo: err %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Commit hung on a FIFO wal")
	}
	base, _ := split(step)
	syscall.Mkfifo(filepath.Join(base, "fifodir"), 0o600)
	go func() { done <- Commit(inst, base, "fifodir") }()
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
	base, _ := split(step)
	if err := os.Symlink(filepath.Dir(step), filepath.Join(base, "via")); err != nil {
		t.Fatal(err)
	}
	if err := Commit(inst, base, "via/state"); !errors.Is(err, ErrNotRegular) {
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
	if err := commit(inst, step); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err %v, want ErrTooLarge", err)
	}
	// A stream longer than its cap fails even when the size check was passed
	// (a file that grew while it was read).
	t.Run("copyCapped", func(t *testing.T) {
		if err := copyCapped(io.Discard, strings.NewReader("12345"), 4); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("5 bytes through a cap of 4: err %v", err)
		}
		if err := copyCapped(io.Discard, strings.NewReader("1234"), 4); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCommitMissingCopy(t *testing.T) {
	inst, step := mkdirs(t)
	if err := commit(inst, step); err == nil {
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
		if err := copyIn(inst, step); err != nil {
			t.Fatal(err)
		}
		makeDB(t, filepath.Join(step, StateFile), v)
		if err := commit(inst, step); err != nil {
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
	if err := copyIn(inst, step); err != nil {
		t.Fatal(err)
	}
	makeDB(t, filepath.Join(step, StateFile), "bad")
	if err := commit(inst, step); err != nil {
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

// firstWrite runs fn on the first Write, as the zip's first bytes reach it.
type firstWrite struct {
	fn   func()
	done bool
	n    int
}

func (w *firstWrite) Write(p []byte) (int, error) {
	if !w.done {
		w.done = true
		w.fn()
	}
	w.n += len(p)
	return len(p), nil
}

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

// Streaming: the first bytes reach the writer while the first report is still
// being copied, so the second report (removed at that moment) is never read.
// A buffering Export would already hold it and put it in the zip.
func TestExportStreams(t *testing.T) {
	inst, _ := mkdirs(t)
	big := make([]byte, 4<<20)
	rand.New(rand.NewSource(1)).Read(big) // incompressible, so deflate emits as it reads
	putRun(t, inst, "r1", "a", map[string]string{"report.md": string(big)})
	putRun(t, inst, "r2", "a", map[string]string{"report.md": "second"})
	w := &firstWrite{fn: func() { os.RemoveAll(filepath.Join(inst, "runs", "r2")) }}
	res, err := Export(w, inst)
	if err != nil {
		t.Fatal(err)
	}
	if !w.done || res.Reports != 1 {
		t.Fatalf("reports %d (done %v): the second report was read before output started", res.Reports, w.done)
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

// I1: a box can swap a folder on the path between the walk and the open. Each
// hop is Lstat'd, opened under the previous hop's root, and compared.
func TestDescentRefusesFolderSwappedBetweenLstatAndOpen(t *testing.T) {
	for _, op := range []string{"commit", "copyin"} {
		for _, victim := range []string{".appsteps", "run1", "s1", "state"} {
			t.Run(op+"/"+victim, func(t *testing.T) {
				inst, step := mkdirs(t)
				base, rel := split(step)
				makeDB(t, filepath.Join(step, StateFile), "mine")
				makeDB(t, filepath.Join(inst, StateFile), "instance")
				parts := strings.Split(rel, "/")
				parent := base
				var rest []string
				for i, p := range parts {
					if p == victim {
						rest = parts[i+1:]
						break
					}
					parent = filepath.Join(parent, p)
				}
				// A look-alike folder, next to the real one, holding another
				// instance's state (commit) or nothing (copy-in).
				evil := filepath.Join(parent, victim+"-evil")
				evilStep := filepath.Join(append([]string{evil}, rest...)...)
				os.MkdirAll(evilStep, 0o700)
				if op == "commit" {
					makeDB(t, filepath.Join(evilStep, StateFile), "other-instance")
				}
				swapped := false
				hopHook = func(name string) {
					if name != victim || swapped {
						return
					}
					swapped = true
					os.Rename(filepath.Join(parent, victim), filepath.Join(parent, victim+"-orig"))
					os.Symlink(victim+"-evil", filepath.Join(parent, victim))
				}
				defer func() { hopHook = nil }()
				var err error
				if op == "commit" {
					err = Commit(inst, base, rel)
				} else {
					os.Remove(filepath.Join(step, StateFile))
					err = CopyIn(inst, base, rel)
				}
				if !swapped {
					t.Fatal("hook never ran")
				}
				if err == nil {
					t.Fatalf("%s went through a swapped %s", op, victim)
				}
				if got := rows(t, filepath.Join(inst, StateFile)); !same(got, []string{"instance"}) {
					t.Fatalf("state.db changed: %v", got)
				}
				if op == "copyin" {
					if _, serr := os.Lstat(filepath.Join(evilStep, StateFile)); serr == nil {
						t.Fatal("CopyIn created a file in the look-alike folder")
					}
				}
			})
		}
	}
}

// I2: a 1 GiB main file plus a 1 GiB WAL can checkpoint to more than the cap;
// that state would wedge every later BeginRun/CopyIn/Export.
func TestCommitRefusesStateThatGrowsPastTheCapOnCheckpoint(t *testing.T) {
	inst, step := mkdirs(t)
	makeDB(t, filepath.Join(inst, StateFile), "keep")
	live := filepath.Join(step, StateFile)
	db, err := sql.Open("sqlite", "file:"+live+"?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ins := `INSERT INTO t SELECT zeroblob(1000) FROM (WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x<100) SELECT x FROM c)`
	for _, q := range []string{`CREATE TABLE t(v)`, ins, `PRAGMA wal_checkpoint(TRUNCATE)`, ins} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	snap := filepath.Join(filepath.Dir(step), "snap")
	os.MkdirAll(snap, 0o700)
	for _, suffix := range []string{"", "-wal"} {
		os.WriteFile(filepath.Join(snap, StateFile+suffix), mustRead(t, live+suffix), 0o600)
	}
	mainSize := int64(len(mustRead(t, filepath.Join(snap, StateFile))))
	walSize := int64(len(mustRead(t, filepath.Join(snap, StateFile+"-wal"))))
	// Each file fits under the cap; their checkpointed sum does not.
	old := stateCap
	stateCap = max(mainSize, walSize) + 20_000
	defer func() { stateCap = old }()
	if mainSize+walSize <= stateCap {
		t.Fatalf("test setup: main %d + wal %d fits the cap %d", mainSize, walSize, stateCap)
	}
	base, rel := split(snap)
	if err := Commit(inst, base, rel); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err %v, want ErrTooLarge", err)
	}
	if got := rows(t, filepath.Join(inst, StateFile)); !same(got, []string{"keep"}) {
		t.Fatalf("state.db changed: %v", got)
	}
}

// I3: a valid file with a damaged table page opens and checkpoints fine; only
// integrity_check sees it.
func TestCommitRefusesDamagedPageViaIntegrityCheck(t *testing.T) {
	inst, step := mkdirs(t)
	makeDB(t, filepath.Join(inst, StateFile), "keep")
	before := mustRead(t, filepath.Join(inst, StateFile))
	cp := filepath.Join(step, StateFile)
	var vals []string
	for i := 0; i < 300; i++ {
		vals = append(vals, strings.Repeat("row-data-", 12))
	}
	makeDB(t, cp, vals...)
	b := mustRead(t, cp)
	const page = 4096
	if len(b) < 4*page {
		t.Fatalf("test setup: only %d pages", len(b)/page)
	}
	// Page 3 is a table leaf (page 1 = schema, page 2 = the table's root).
	for i := 3*page - 3000; i < 3*page-2000; i++ {
		b[i] = 0xFF
	}
	os.WriteFile(cp, b, 0o600)
	err := commit(inst, step)
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("err %v, want ErrCorrupt from integrity_check", err)
	}
	if after := mustRead(t, filepath.Join(inst, StateFile)); !bytes.Equal(before, after) {
		t.Fatal("state.db changed")
	}
}

// Minor 4: a step-side file with a second hard link is refused.
func TestCommitRefusesHardLinkedCopy(t *testing.T) {
	inst, step := mkdirs(t)
	other := filepath.Join(t.TempDir(), "elsewhere.db")
	makeDB(t, other, "x")
	if err := os.Link(other, filepath.Join(step, StateFile)); err != nil {
		t.Skip("no hard links here:", err)
	}
	if err := commit(inst, step); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("err %v, want ErrNotRegular", err)
	}
}

// Minor 6: an instance folder that does not exist yet is a first run.
func TestCopyInMissingInstanceFolderIsFirstRun(t *testing.T) {
	_, step := mkdirs(t)
	if err := copyIn(filepath.Join(t.TempDir(), "not-yet"), step); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(step, StateFile)); err != nil || st.Size() != 0 {
		t.Fatalf("copy: %v %v", st, err)
	}
}

// The share root is the first folder whose parent is host-only; .appsteps lies
// below it, box-writable, and is walked like every other level. A base that is
// itself a link is refused too (opened once, no follow).
func TestBaseIsOpenedOnceWithoutFollowing(t *testing.T) {
	inst, step := mkdirs(t)
	base, rel := split(step)
	makeDB(t, filepath.Join(step, StateFile), "x")
	link := base + "-link"
	if err := os.Symlink(base, link); err != nil {
		t.Fatal(err)
	}
	if err := Commit(inst, link, rel); err == nil {
		t.Fatal("a base that is a symlink must be refused")
	}
	if err := Commit(inst, base, rel); err != nil {
		t.Fatalf("the real base: %v", err)
	}
}

// A report that grows past the cap while it is being copied is left out and
// named in Skipped: the zip is still whole, and the other entries are in it.
func TestExportSkipsAReportThatGrowsDuringTheCopy(t *testing.T) {
	inst, _ := mkdirs(t)
	makeDB(t, filepath.Join(inst, StateFile), "a")
	putRun(t, inst, "r1", "a", map[string]string{"report.md": "small"})
	putRun(t, inst, "r1", "b", map[string]string{"report.md": "grows"})
	putRun(t, inst, "r1", "c", map[string]string{"report.md": "after"})
	reportCap = 16
	t.Cleanup(func() { reportCap = MaxReportBytes; reportOpenHook = nil })
	reportOpenHook = func(rel string) {
		if rel == "runs/r1/b/report.md" {
			f, err := os.OpenFile(filepath.Join(inst, rel), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Error(err)
				return
			}
			f.Write(bytes.Repeat([]byte("x"), 100))
			f.Close()
		}
	}
	var buf bytes.Buffer
	res, err := Export(&buf, inst)
	if err != nil {
		t.Fatalf("Export failed on one report: %v", err)
	}
	if len(res.Skipped) != 1 || res.Skipped[0] != "runs/r1/b/report.md" || res.Reports != 2 {
		t.Fatalf("result %+v", res)
	}
	got := zipNames(t, buf.Bytes())
	if string(got["runs/r1/a/report.md"]) != "small" || string(got["runs/r1/c/report.md"]) != "after" || got[StateFile] == nil {
		t.Fatalf("zip %v", got)
	}
	if _, ok := got["runs/r1/b/report.md"]; ok {
		t.Fatal("the grown report is in the zip")
	}
}

// Export copies each report through a temp file, and that file lives in the
// instance folder (under the data root), never in the OS temp dir. It is gone
// after the export, and a leftover from a crash is swept by the next BeginRun
// without ever being taken for a report.
func TestExportTempFileStaysInTheInstanceFolder(t *testing.T) {
	inst, _ := mkdirs(t)
	makeDB(t, filepath.Join(inst, StateFile), "a")
	putRun(t, inst, "r1", "a", map[string]string{"report.md": "one"})
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "no-such-dir"))

	var seen []string
	reportOpenHook = func(string) {}
	t.Cleanup(func() { reportOpenHook = nil })
	leftover := filepath.Join(inst, tmpPrefix+"crashed")
	if err := os.WriteFile(leftover, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	res, err := Export(&buf, inst)
	if err != nil {
		t.Fatalf("Export needs the OS temp dir: %v", err)
	}
	if res.Reports != 1 || len(res.Skipped) != 0 {
		t.Fatalf("result %+v", res)
	}
	for name := range zipNames(t, buf.Bytes()) {
		seen = append(seen, name)
		if strings.HasPrefix(filepath.Base(name), tmpPrefix) {
			t.Fatalf("a temp file is in the zip: %s", name)
		}
	}
	ents, err := os.ReadDir(inst)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), tmpPrefix) && e.Name() != tmpPrefix+"crashed" {
			t.Fatalf("export left %s behind (zip had %v)", e.Name(), seen)
		}
	}
	if err := BeginRun(inst, "run-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(leftover); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("leftover temp not swept: %v", err)
	}
}

// OpenPlain is the checked read the runner uses on a step's out/ folder: a
// regular file with one link, no link followed, no FIFO opened, a size cap.
func TestOpenPlainRefusesWhatIsNotAPlainFile(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	os.WriteFile(filepath.Join(dir, "ok"), []byte("fine"), 0o600)
	os.Symlink(outside, filepath.Join(dir, "link"))
	syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o600)
	if err := os.Link(outside, filepath.Join(dir, "hard")); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "big"), make([]byte, 20), 0o600)

	f, err := OpenPlain(root, "ok", 100)
	if err != nil {
		t.Fatalf("ok file: %v", err)
	}
	f.Close()
	for _, n := range []string{"link", "fifo", "hard"} {
		if f, err := OpenPlain(root, n, 100); !errors.Is(err, ErrNotRegular) {
			if f != nil {
				f.Close()
			}
			t.Fatalf("%s: err = %v, want ErrNotRegular", n, err)
		}
	}
	if _, err := OpenPlain(root, "big", 10); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("big: err = %v, want ErrTooLarge", err)
	}
	if _, err := OpenPlain(root, "nope", 10); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("nope: err = %v, want ErrNotExist", err)
	}
}

// Export writes the extra files the caller gives it, after state.db and
// before the reports, with the bytes it was given.
func TestExportWritesExtraFiles(t *testing.T) {
	inst := t.TempDir()
	var buf bytes.Buffer
	_, err := Export(&buf, inst, ExportFile{Name: "feedback.json", Data: []byte("[]\n"), Mod: time.Unix(1_700_000_000, 0)})
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil || len(zr.File) != 1 || zr.File[0].Name != "feedback.json" {
		t.Fatalf("zip %v %v", err, zr)
	}
	rc, _ := zr.File[0].Open()
	b, _ := io.ReadAll(rc)
	rc.Close()
	if string(b) != "[]\n" {
		t.Fatalf("feedback.json = %q", b)
	}
}
