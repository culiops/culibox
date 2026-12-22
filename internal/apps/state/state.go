// Package state is the host side of an app instance's one SQLite state file.
//
// Layout (the caller picks both folders, nothing here knows <data>):
//
//	<instanceDir>/state.db        the committed state
//	<instanceDir>/state.prev.db   the copy taken before the current run
//	<instanceDir>/runs/<run>/<step>/report.md, report.json, ...   kept outputs
//	<stepStateDir>/state.db       the step's working copy (box-writable)
//
// A step works on a copy (CopyIn). Only a step that succeeded is committed
// (Commit): the copy is read back, integrity-checked on a host temp file and
// renamed over state.db. A failed run leaves state.db as it was.
//
// The step folder is writable by the box and, on macOS, by the VM, so every
// byte read back from it is untrusted: it is opened through an os.Root with no
// symlink, only a regular file, a size cap, and never blocks on a FIFO. The
// instance folder is host-only and is opened plainly, but the same safe open
// reads files inside it. One instance has one run at a time; the runner
// serialises callers, nothing here locks.
package state

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

// File names inside the instance and step folders.
const (
	StateFile = "state.db"
	PrevFile  = "state.prev.db"
	walSuffix = "-wal"

	prevRunMarker = "state.prev.run"
	commitPrefix  = ".commit-"
	tmpPrefix     = ".tmp-state-"
)

// Size caps. A state file over MaxStateBytes is refused: the runner records
// the run as class crash, reason "state too large".
const (
	MaxStateBytes  int64 = 1 << 30
	MaxReportBytes int64 = 32 << 20
)

// Errors a caller can test with errors.Is.
var (
	// ErrTooLarge: a file is over its cap. For the state copy the run's
	// reason is "state too large".
	ErrTooLarge = errors.New("state too large")
	// ErrNotRegular: a link, FIFO, device or folder where a file belongs.
	ErrNotRegular = errors.New("not a regular file")
	// ErrNoPrev: RestorePrev has no state.prev.db to put back.
	ErrNoPrev = errors.New("no state.prev.db to restore")
	// ErrCorrupt: the committed copy failed the integrity check.
	ErrCorrupt = errors.New("state copy failed the integrity check")
)

// stateCap is MaxStateBytes; a variable only so tests can lower it.
var stateCap = MaxStateBytes

// reportCap is MaxReportBytes; a variable only so tests can lower it.
var reportCap = MaxReportBytes

// reportOpenHook, when set by a test, runs in Export after a report was opened
// and before it is copied, where the file could still grow.
var reportOpenHook func(rel string)

// hopHook, when set by a test, runs inside subRoot between the Lstat and the
// open of one folder, where a box could swap that folder.
var hopHook func(name string)

// integrityTimeout bounds checkpoint + integrity_check on a copy of up to
// stateCap.
const integrityTimeout = 10 * time.Minute

// CopyIn makes the step's working copy <base>/<rel>/state.db: an empty file
// when the instance has no state yet (first run, including no instance folder),
// otherwise a byte copy of <instanceDir>/state.db. base is the share root
// <data>/boxstate (its parent is host-only) and rel the whole box-writable path
// below it (.appsteps/<run>/<step>/state, .appsteps included); the step folder
// must exist (the caller creates it). The path is descended one checked level at a
// time, the copy is created exclusively, mode 0600, and a link or file already
// at that name is an error.
func CopyIn(instanceDir, base, rel string) error {
	dst, err := openStepRoot(base, rel)
	if err != nil {
		return err
	}
	defer dst.Close()
	out, err := dst.OpenFile(StateFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("creating the state copy: %w", err)
	}
	ok := false
	defer func() {
		out.Close()
		if !ok {
			dst.Remove(StateFile)
		}
	}()

	src, err := os.OpenRoot(instanceDir)
	if errors.Is(err, fs.ErrNotExist) {
		ok = true // no instance folder yet: first run
		return out.Close()
	}
	if err != nil {
		return err
	}
	defer src.Close()
	in, _, err := openRegular(src, StateFile, stateCap)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		ok = true // first run: the empty file is the state
		return out.Close()
	case err != nil:
		return fmt.Errorf("reading state.db: %w", err)
	}
	defer in.Close()
	if err := copyCapped(out, in, stateCap); err != nil {
		return err
	}
	ok = true
	return out.Close()
}

// BeginRun takes the run's one snapshot: state.db -> state.prev.db. A second
// call with the same runID does nothing, so a run with several state-writing
// steps keeps the state from before the run. With no state.db yet (first run)
// there is nothing to snapshot and an older state.prev.db is removed, so
// RestorePrev never brings back state from before an earlier run.
func BeginRun(instanceDir, runID string) error {
	if runID == "" || strings.ContainsAny(runID, "/\n\x00") {
		return fmt.Errorf("bad run id %q", runID)
	}
	if err := os.MkdirAll(instanceDir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(instanceDir)
	if err != nil {
		return err
	}
	defer root.Close()
	sweepTemps(instanceDir)

	if b, err := readSmall(root, prevRunMarker); err == nil && string(b) == runID {
		return nil
	}
	in, _, err := openRegular(root, StateFile, stateCap)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := root.Remove(PrevFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	case err != nil:
		return fmt.Errorf("reading state.db: %w", err)
	default:
		defer in.Close()
		tmp, err := tempCopy(instanceDir, in, stateCap)
		if err != nil {
			return err
		}
		if err := publish(tmp, filepath.Join(instanceDir, PrevFile)); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	mk, err := tempCopy(instanceDir, strings.NewReader(runID), 1024)
	if err != nil {
		return err
	}
	if err := publish(mk, filepath.Join(instanceDir, prevRunMarker)); err != nil {
		os.Remove(mk)
		return err
	}
	return nil
}

// RestorePrev puts state.prev.db back as state.db (undo of one bad run). The
// snapshot stays, so a second call does the same again.
func RestorePrev(instanceDir string) error {
	root, err := os.OpenRoot(instanceDir)
	if err != nil {
		return err
	}
	defer root.Close()
	in, _, err := openRegular(root, PrevFile, stateCap)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNoPrev
	}
	if err != nil {
		return fmt.Errorf("reading state.prev.db: %w", err)
	}
	defer in.Close()
	tmp, err := tempCopy(instanceDir, in, stateCap)
	if err != nil {
		return err
	}
	if err := publish(tmp, filepath.Join(instanceDir, StateFile)); err != nil {
		os.Remove(tmp)
		return err
	}
	root.Remove(StateFile + walSuffix)
	root.Remove(StateFile + "-shm")
	return nil
}

// Commit makes the step's state copy (<base>/<rel>, as for CopyIn) the instance's
// state.db. The step may
// have left a -wal next to its copy: both files are read through the safe open
// (each capped at stateCap) into a host temp folder inside instanceDir,
// SQLite replays the WAL there, the log is checkpointed into the main file,
// PRAGMA integrity_check must say ok, and only then is the file fsynced and
// renamed over state.db. The checkpointed file must still be within the cap
// (a main file and a WAL can fold into more than either). Any failure leaves state.db as it was; an over-cap
// file is ErrTooLarge, garbage is ErrCorrupt (or the SQLite error).
func Commit(instanceDir, base, rel string) error {
	src, err := openStepRoot(base, rel)
	if err != nil {
		return err
	}
	defer src.Close()
	if err := os.MkdirAll(instanceDir, 0o700); err != nil {
		return err
	}
	work, err := os.MkdirTemp(instanceDir, commitPrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	tmpDB := filepath.Join(work, StateFile)
	if err := copyFromStep(src, StateFile, tmpDB, true); err != nil {
		return err
	}
	if err := copyFromStep(src, StateFile+walSuffix, tmpDB+walSuffix, false); err != nil {
		return err
	}
	if err := checkpointAndVerify(tmpDB); err != nil {
		return err
	}
	// The checkpoint can fold a WAL into a main file larger than either was.
	if st, err := os.Stat(tmpDB); err != nil {
		return err
	} else if st.Size() > stateCap {
		return fmt.Errorf("state is %d bytes after the checkpoint, over %d: %w", st.Size(), stateCap, ErrTooLarge)
	}
	// The checkpoint left everything in the main file; nothing else may travel.
	os.Remove(tmpDB + walSuffix)
	os.Remove(tmpDB + "-shm")
	return publish(tmpDB, filepath.Join(instanceDir, StateFile))
}

func copyFromStep(src *os.Root, name, dst string, required bool) error {
	in, _, err := openRegular(src, name, stateCap)
	if errors.Is(err, fs.ErrNotExist) && !required {
		return nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the step left no %s", name)
	}
	if err != nil {
		return fmt.Errorf("reading %s from the step: %w", name, err)
	}
	defer in.Close()
	if st, err := in.Stat(); err != nil || linkCount(st) != 1 {
		return fmt.Errorf("%s has more than one hard link: %w", name, ErrNotRegular)
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := copyCapped(out, in, stateCap); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// checkpointAndVerify opens the host copy (SQLite replays a WAL beside it),
// folds the log into the main file and requires integrity_check = ok.
func checkpointAndVerify(path string) error {
	db, err := sql.Open("sqlite", "file:"+dsnPath(path)+"?_pragma=busy_timeout(5000)&_pragma=trusted_schema(0)&_pragma=cell_size_check(1)")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), integrityTimeout)
	defer cancel()

	// The result row is (busy, log, checkpointed); busy=1 means it did not finish.
	var busy, logFrames, done int
	if err := db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &done); err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if busy != 0 {
		return fmt.Errorf("%w: checkpoint did not finish", ErrCorrupt)
	}
	var res string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&res); err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if res != "ok" {
		return fmt.Errorf("%w: %s", ErrCorrupt, res)
	}
	return db.Close()
}

var dsnEscaper = strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23")

func dsnPath(p string) string { return dsnEscaper.Replace(p) }

// ExportResult says what an Export wrote.
type ExportResult struct {
	Reports int      // report files in the zip
	Skipped []string // kept reports left out as unsafe or over the cap
}

// ExportFile is one extra entry for Export: a file the caller made from data
// that does not live in the instance folder (the feedback answers).
type ExportFile struct {
	Name string
	Data []byte
	Mod  time.Time
}

// Export streams a zip to w: state.db, the extra files (after state.db) and
// every kept runs/*/*/report.md and report.json (entry names are the relative
// paths). Transcripts (stream.jsonl,
// conv/) are never read. Each file goes through the safe open; a report that
// is a link, FIFO or over MaxReportBytes (also one that grows past it while it
// is copied) is left out and named in Skipped. A
// state.db that is missing (the app never ran) is simply absent from the zip.
func Export(w io.Writer, instanceDir string, extra ...ExportFile) (ExportResult, error) {
	var res ExportResult
	root, err := os.OpenRoot(instanceDir)
	if err != nil {
		return res, err
	}
	defer root.Close()
	zw := zip.NewWriter(w)

	in, _, err := openRegular(root, StateFile, stateCap)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return res, fmt.Errorf("reading state.db: %w", err)
	default:
		err := addEntry(zw, StateFile, in, stateCap)
		in.Close()
		if err != nil {
			return res, err
		}
	}

	for _, x := range extra {
		if err := addReader(zw, x.Name, bytes.NewReader(x.Data), x.Mod, int64(len(x.Data))); err != nil {
			return res, err
		}
	}

	err = walkReports(root, func(rel string, stepRoot *os.Root, name string) error {
		f, _, err := openRegular(stepRoot, name, reportCap)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			res.Skipped = append(res.Skipped, rel)
			return nil
		}
		defer f.Close()
		if reportOpenHook != nil {
			reportOpenHook(rel)
		}
		ok, err := addReport(zw, instanceDir, rel, f)
		if err != nil {
			return err
		}
		if !ok {
			res.Skipped = append(res.Skipped, rel)
			return nil
		}
		res.Reports++
		return nil
	})
	if err != nil {
		return res, err
	}
	return res, zw.Close()
}

func addEntry(zw *zip.Writer, name string, f *os.File, max int64) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	return addReader(zw, name, f, st.ModTime(), max)
}

func addReader(zw *zip.Writer, name string, r io.Reader, mod time.Time, max int64) error {
	h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: mod}
	h.SetMode(0o600)
	ew, err := zw.CreateHeader(h)
	if err != nil {
		return err
	}
	return copyCapped(ew, r, max)
}

// addReport adds one report to the zip. A report can grow after the size check;
// a zip entry that was started cannot be taken back, so the report is copied to
// a temp file first (capped) and the entry is written from that. The temp file
// is a 0600 file in instanceDir (under the data root, host-only) named with
// tmpPrefix: walkReports only reads runs/, so the export never takes it for a
// report, and sweepTemps removes one a crash left behind. It returns false,
// with the zip untouched, when the report grew past the cap.
func addReport(zw *zip.Writer, instanceDir, rel string, f *os.File) (bool, error) {
	st, err := f.Stat()
	if err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(instanceDir, tmpPrefix+"export-*")
	if err != nil {
		return false, err
	}
	defer func() {
		tmp.Close()
		os.Remove(tmp.Name())
	}()
	if err := copyCapped(tmp, f, reportCap); err != nil {
		if errors.Is(err, ErrTooLarge) {
			return false, nil
		}
		return false, err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return false, err
	}
	return true, addReader(zw, rel, tmp, st.ModTime(), reportCap)
}

// Facts are the generic numbers the delete warning shows (spec section 7).
type Facts struct {
	Runs       int       // len(runStarts)
	FirstRun   time.Time // zero when there is no run
	LastRun    time.Time
	Reports    int   // kept report.md files under runs/*/*/
	StateBytes int64 // size of state.db, 0 when absent
}

// DeleteFacts gathers the facts for the warning before an instance is deleted.
// The store owns the runs, so the caller passes each run's start time; the
// reports and the state size are read from instanceDir (reports counted as
// regular report.md files only, never following a link).
func DeleteFacts(instanceDir string, runStarts []time.Time) (Facts, error) {
	f := Facts{Runs: len(runStarts)}
	for i, t := range runStarts {
		if i == 0 || t.Before(f.FirstRun) {
			f.FirstRun = t
		}
		if i == 0 || t.After(f.LastRun) {
			f.LastRun = t
		}
	}
	root, err := os.OpenRoot(instanceDir)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	defer root.Close()
	if st, err := root.Lstat(StateFile); err == nil && st.Mode().IsRegular() {
		f.StateBytes = st.Size()
	}
	err = walkReports(root, func(rel string, stepRoot *os.Root, name string) error {
		if name != "report.md" {
			return nil
		}
		if st, err := stepRoot.Lstat(name); err == nil && st.Mode().IsRegular() {
			f.Reports++
		}
		return nil
	})
	return f, err
}

var reportNames = []string{"report.md", "report.json"}

// walkReports calls fn for each report.md / report.json that exists directly
// in runs/<run>/<step>/ (sorted, so the zip is stable). Only real folders are
// entered; a link or file where a run or step folder belongs is skipped.
func walkReports(root *os.Root, fn func(rel string, stepRoot *os.Root, name string) error) error {
	runs, err := subRoot(root, "runs")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer runs.Close()
	runNames, err := dirNames(runs)
	if err != nil {
		return err
	}
	for _, run := range runNames {
		runRoot, err := subRoot(runs, run)
		if err != nil {
			continue
		}
		stepNames, err := dirNames(runRoot)
		if err != nil {
			runRoot.Close()
			continue
		}
		for _, step := range stepNames {
			stepRoot, err := subRoot(runRoot, step)
			if err != nil {
				continue
			}
			for _, n := range reportNames {
				rel := "runs/" + run + "/" + step + "/" + n
				if err := fn(rel, stepRoot, n); err != nil {
					stepRoot.Close()
					runRoot.Close()
					return err
				}
			}
			stepRoot.Close()
		}
		runRoot.Close()
	}
	return nil
}

// subRoot opens a direct child folder of r. The trailing slash makes os.Root
// refuse a non-folder before opening it (a FIFO would block a plain open), and
// the opened folder must be the one Lstat'd (not a link, not swapped).
func subRoot(r *os.Root, name string) (*os.Root, error) {
	st, err := r.Lstat(name)
	if err != nil {
		return nil, err
	}
	if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
		return nil, fmt.Errorf("%s: %w", name, ErrNotRegular)
	}
	if hopHook != nil {
		hopHook(name)
	}
	sub, err := r.OpenRoot(name + "/")
	if err != nil {
		return nil, err
	}
	got, err := sub.Stat(".")
	if err != nil || !os.SameFile(got, st) {
		sub.Close()
		return nil, fmt.Errorf("%s changed while it was opened", name)
	}
	return sub, nil
}

func dirNames(r *os.Root) ([]string, error) {
	d, err := r.Open(".")
	if err != nil {
		return nil, err
	}
	defer d.Close()
	ents, err := d.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range ents {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// OpenStepRoot is openStepRoot for the step box runner (internal/apps/stepbox),
// which makes the rest of the step folder through the same checked descent.
func OpenStepRoot(base, rel string) (*os.Root, error) { return openStepRoot(base, rel) }

// openStepRoot opens the step state folder rel under base. base is the share
// root <data>/boxstate: the VM shares it read-write on macOS, but its parent is
// host-only, so it is the first folder the box cannot replace. Everything below
// it, .appsteps included, is box-writable, so rel (.appsteps/<run>/<step>/state)
// is never resolved in one call: every component is descended one checked
// level at a time (subRoot: Lstat says real folder, open it under the previous
// level, same folder), and a folder the box swaps for a link mid-walk is
// refused, never followed.
func openStepRoot(base, rel string) (*os.Root, error) {
	if rel == "" || filepath.IsAbs(rel) || filepath.Clean(rel) != rel {
		return nil, fmt.Errorf("step folder %q is not a clean relative path", rel)
	}
	parts := strings.Split(rel, string(filepath.Separator))
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return nil, fmt.Errorf("step folder %q is not a clean relative path", rel)
		}
	}
	// base is opened once: Lstat says a real folder, and the folder opened is
	// that one (its parent is host-only, so this is a sanity check, not a race
	// defence).
	bst, err := os.Lstat(base)
	if err != nil {
		return nil, err
	}
	if !bst.IsDir() {
		return nil, fmt.Errorf("step base %s is not a real folder: %w", base, ErrNotRegular)
	}
	cur, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	if got, err := cur.Stat("."); err != nil || !os.SameFile(got, bst) {
		cur.Close()
		return nil, fmt.Errorf("step base %s changed while it was opened: %w", base, ErrNotRegular)
	}
	for _, p := range parts {
		next, err := subRoot(cur, p)
		cur.Close()
		if err != nil {
			return nil, fmt.Errorf("step folder %s: %w", rel, err)
		}
		cur = next
	}
	return cur, nil
}

// openRegular opens name (a single file name) in r for reading: Lstat must
// say regular file, the open is O_NOFOLLOW|O_NONBLOCK so a FIFO cannot block
// it, and what opened must be the file Lstat'd. Size is checked against max
// (ErrTooLarge). A missing file is an error wrapping fs.ErrNotExist.
func openRegular(r *os.Root, name string, max int64) (*os.File, int64, error) {
	lst, err := r.Lstat(name)
	if err != nil {
		return nil, 0, err
	}
	if !lst.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s: %w", name, ErrNotRegular)
	}
	f, err := r.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || !os.SameFile(st, lst) {
		f.Close()
		return nil, 0, fmt.Errorf("%s: %w", name, ErrNotRegular)
	}
	if st.Size() > max {
		f.Close()
		return nil, 0, fmt.Errorf("%s is %d bytes, over %d: %w", name, st.Size(), max, ErrTooLarge)
	}
	return f, st.Size(), nil
}

// OpenPlain opens name in r for reading by the runner, for files a step box
// (or the macOS VM) wrote: the checks of the state commit's own reads. Lstat
// must say regular file, the open is O_NOFOLLOW|O_NONBLOCK, what opened must
// be the file Lstat'd, the size is within max (ErrTooLarge) and the file has
// exactly one hard link, so a link to a host file the box could reach is never
// read (ErrNotRegular). A missing file wraps fs.ErrNotExist. name may have
// folders; os.Root keeps the whole path inside r.
func OpenPlain(r *os.Root, name string, max int64) (*os.File, error) {
	f, _, err := openRegular(r, name, max)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || linkCount(st) != 1 {
		f.Close()
		return nil, fmt.Errorf("%s has more than one hard link: %w", name, ErrNotRegular)
	}
	return f, nil
}

// copyCapped copies src to dst and fails with ErrTooLarge if src yields more
// than max bytes (a file that grew after the size check).
func copyCapped(dst io.Writer, src io.Reader, max int64) error {
	n, err := io.Copy(dst, io.LimitReader(src, max+1))
	if err != nil {
		return err
	}
	if n > max {
		return fmt.Errorf("over %d bytes: %w", max, ErrTooLarge)
	}
	return nil
}

func readSmall(r *os.Root, name string) ([]byte, error) {
	f, _, err := openRegular(r, name, 1024)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 1025))
}

// tempCopy writes src to a new 0600 file in dir (same folder as its final
// name, so the rename is atomic) and returns its path.
func tempCopy(dir string, src io.Reader, max int64) (string, error) {
	f, err := os.CreateTemp(dir, tmpPrefix+"*")
	if err != nil {
		return "", err
	}
	if err := copyCapped(f, src, max); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// publish fsyncs tmp, renames it to final and fsyncs the folder.
func publish(tmp, final string) error {
	f, err := os.OpenFile(tmp, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, final); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(final)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// sweepTemps removes temp files and commit folders a crashed run left behind.
func sweepTemps(dir string) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		n := e.Name()
		if strings.HasPrefix(n, commitPrefix) || strings.HasPrefix(n, tmpPrefix) {
			os.RemoveAll(filepath.Join(dir, n))
		}
	}
}

// linkCount is the number of hard links to the file (0 when unknown).
func linkCount(st fs.FileInfo) uint64 {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return uint64(s.Nlink)
	}
	return 0
}
