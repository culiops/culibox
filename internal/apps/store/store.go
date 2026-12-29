// Package store is the durable home of CuliBox apps: the instances a person
// turned on, their runs and steps, and the paid-request ledger. It is one
// SQLite file, <data>/apps/apps.db, versioned with PRAGMA user_version. It knows
// nothing about boxes, sessions or the web layer; the runner, the schedule and
// the API read and write it.
package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/datacompat"
	"github.com/culiops/culibox/internal/permission"
	"modernc.org/sqlite"
)

// Run and step states and the run classes the store itself writes or reads.
// Other classes (quota, auth, check_failed, budget_hit, ...) are the runner's
// words; the store keeps them as text.
const (
	StateRunning   = "running"
	StateSucceeded = "succeeded"
	StateFailed    = "failed"
	StateSkipped   = "skipped"
	// StateNotRun is a step that did not start because an input step did not
	// finish (or the run stopped first); skipped is a step whose `when` was false.
	StateNotRun = "not_run"

	ClassCrash          = "crash"
	ClassSkippedMissed  = "skipped_missed"
	ClassSkippedOverlap = "skipped_overlap"
	ClassSkippedReconf  = "skipped_reconfirm"
	// ClassSkippedPaused: a slot of an instance paused for something other
	// than a reconfirm (budget_ceiling, migration_failed).
	ClassSkippedPaused = "skipped_paused"
	// ClassSkippedVMOff: a scheduled slot (or its catch_up) while the person
	// has the box VM stopped by hand; the run did not start it (F5).
	ClassSkippedVMOff = "skipped_vm_off"
	// ClassSkippedEnded: a scheduled slot of an app whose approval ended and
	// was not renewed.
	ClassSkippedEnded = "skipped_ended"

	crashReason = "CuliBox stopped during the run"

	// TriggerTrial is the trigger of a supervised trial run (E5, plan §8 A2):
	// a real run with every fence, before the person approves the instance.
	TriggerTrial = "trial"
)

var (
	// ErrNotFound: no such instance, run or step.
	ErrNotFound = errors.New("apps store: not found")
	// ErrExists: the id, the (project, app) pair or the step key is taken.
	ErrExists = errors.New("apps store: already exists")
	// ErrBusy: the instance already has a running run, or has one and cannot be
	// deleted.
	ErrBusy = errors.New("apps store: the instance already has a running run")
	// ErrRowDue: an instance cannot be deleted while the audit row of one of its
	// write requests is not written (UnrecordedWrites).
	ErrRowDue = errors.New("apps store: a request for a change has no audit row yet")
	// ErrNotRunnable: a run cannot start because the instance is turned off or
	// paused.
	ErrNotRunnable = errors.New("apps store: the instance is turned off or paused")
	// ErrNotApproved: a run (not a trial) cannot start because the instance is
	// not approved for the needs hash it would run under (E5).
	ErrNotApproved = errors.New("apps store: the instance is waiting for its trial and approval")
	// ErrAlreadyApproved: a trial cannot start because the instance is already
	// approved for the needs hash it would run under (E5).
	ErrAlreadyApproved = errors.New("apps store: the instance's trial is already approved")
	// ErrMissingColumns: the file is at this schema version but lacks columns
	// this build reads (schema v1 grew in place before release).
	ErrMissingColumns = errors.New("apps store: the file lacks columns this CuliBox reads")
)

// Store is an open apps.db. It is safe for concurrent use.
type Store struct {
	db       *sql.DB
	path     string
	newerErr error // non-nil: the file is from a newer CuliBox; every write returns it
	now      func() time.Time
	// saidByConfirmed is confirmedKey -> confirmedApp (confirmedSays).
	saidByConfirmed sync.Map
}

// Open opens (creating if needed) the apps database at path.
//
// A file whose user_version is higher than this build understands is opened
// read-only and Open returns BOTH the store, so reads keep working, and an
// error with errors.Is(err, datacompat.ErrNewer). Every write on that store
// returns the same error; nothing in the file is changed. Callers that cannot
// live with a read-only store check the error and Close the store.
//
// The file and its -wal and -shm are 0600, its folder 0700.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err == nil {
		if s, err := openNewer(path); s != nil || err != nil {
			return s, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	// Create the file 0600 first: SQLite gives -wal and -shm the main file's mode.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()

	// Pragmas in the DSN so every pooled connection has them; _txlock=immediate
	// makes a write transaction take the write lock at BEGIN, where busy_timeout
	// applies, instead of failing at its first write with a stale snapshot.
	// secure_delete: what is deleted, as the old text of a skill is after an Undo, is overwritten and not left in the file.
	db, err := sql.Open("sqlite", "file:"+dsnPath(path)+
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=secure_delete(ON)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, path: path, now: time.Now}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	// Tables added after schemaV1 shipped: a phase 1 file has none of them, and
	// they must exist before checkColumns looks for their columns.
	if _, err := db.Exec(schemaFeedback); err != nil {
		db.Close()
		return nil, fmt.Errorf("apps schema (feedback): %w", err)
	}
	if _, err := db.Exec(schemaRequests); err != nil {
		db.Close()
		if msg, ok := uniqueViolation(err); ok && requestConflict(msg) {
			return nil, fmt.Errorf("%s holds more than one live approval for one app. CuliBox never writes that, so something else changed the file, and which approval is yours is not known. Stop CuliBox, move it aside with its -wal and -shm files, then start CuliBox again: it makes a new apps store, and the app folders it had are kept (the log lists them; delete them by hand if you no longer need them): %w", path, err)
		}
		return nil, fmt.Errorf("apps schema (permission requests): %w", err)
	}
	if _, err := db.Exec(schemaTold); err != nil {
		db.Close()
		return nil, fmt.Errorf("apps schema (told findings): %w", err)
	}
	if _, err := db.Exec(schemaSkillChanges); err != nil {
		db.Close()
		return nil, fmt.Errorf("apps schema (skill changes): %w", err)
	}
	if err := s.addColumns(); err != nil {
		db.Close()
		return nil, fmt.Errorf("apps schema (added columns): %w", err)
	}
	if err := checkColumns(db, path); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.markAllOff(); err != nil {
		db.Close()
		return nil, fmt.Errorf("apps store (turned off apps): %w", err)
	}
	if err := s.dropOrphanedSkillChanges(); err != nil {
		db.Close()
		return nil, fmt.Errorf("apps store (changes of deleted apps): %w", err)
	}
	tighten(path)
	return s, nil
}

// addedColumns are the columns that came after schemaV1 shipped, which stays as it
// was. An earlier CuliBox names the columns it writes, so it goes on with the
// file, and its rows have the default "".
var addedColumns = []struct{ table, column string }{
	{"runs", "request_id"}, // the permission record the run was claimed under
	{"steps", "no_limit"},  // JSON NoLimit; '' = none
}

// addColumns adds addedColumns to a store that lacks them: every file made so
// far, and a new one. A file without the table is checkColumns' to refuse.
func (s *Store) addColumns() error {
	return s.tx(func(tx *sql.Tx) error {
		for _, c := range addedColumns {
			var table, col int
			if err := tx.QueryRow(`SELECT count(*), coalesce(sum(name = ?), 0) FROM pragma_table_info(?)`, c.column, c.table).Scan(&table, &col); err != nil {
				return err
			}
			if table == 0 || col > 0 {
				continue
			}
			if _, err := tx.Exec(`ALTER TABLE ` + c.table + ` ADD COLUMN ` + c.column + ` TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
		return nil
	})
}

// wantColumns is every column of schemaV1, schemaFeedback, schemaRequests,
// schemaTold and schemaSkillChanges, by table, read once from an in-memory database made from them: the
// schema text is the one list.
var wantColumns = sync.OnceValues(func() (map[string][]string, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1) // one in-memory database
	if _, err := db.Exec(schemaV1 + schemaFeedback + schemaRequests + schemaTold + schemaSkillChanges); err != nil {
		return nil, err
	}
	return columnsOf(db)
})

// columnsOf reads the columns of every table in db.
func columnsOf(db *sql.DB) (map[string][]string, error) {
	rows, err := db.Query(`SELECT m.name, p.name FROM sqlite_master m JOIN pragma_table_info(m.name) p
  WHERE m.type = 'table' ORDER BY m.name, p.cid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var table, col string
		if err := rows.Scan(&table, &col); err != nil {
			return nil, err
		}
		out[table] = append(out[table], col)
	}
	return out, rows.Err()
}

// checkColumns refuses a file at this schema version that lacks a column
// this build reads (slice E review m4): schema v1 grew in place before
// release, so a store an earlier build made says version 1 and would fail
// every read with "no such column". Moving the file aside is safe: the next
// start makes a new store with a new id, and the boot sweep never removes a
// folder made under another store.
func checkColumns(db *sql.DB, path string) error {
	want, err := wantColumns()
	if err != nil {
		return fmt.Errorf("apps schema columns: %w", err)
	}
	have, err := columnsOf(db)
	if err != nil {
		return fmt.Errorf("read the columns of %s: %w", path, err)
	}
	var missing []string
	for _, table := range slices.Sorted(maps.Keys(want)) {
		for _, col := range want[table] {
			if !slices.Contains(have[table], col) {
				missing = append(missing, table+"."+col)
			}
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s was made by an earlier CuliBox build and lacks %s. Stop CuliBox, move it aside with its -wal and -shm files, then start CuliBox again: it makes a new apps store, and the app folders it had are kept (the log lists them; delete them by hand if you no longer need them)",
		ErrMissingColumns, path, strings.Join(missing, ", "))
}

// dsnPath escapes the characters that would end the path part of a file: URI.
var dsnEscaper = strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23")

func dsnPath(p string) string { return dsnEscaper.Replace(p) }

// openNewer returns a read-only store plus datacompat.ErrNewer when the file's
// user_version is above schemaVersion. It returns (nil, nil) when the file is
// not newer, and (nil, err) when it cannot tell. The probe is a mode=ro
// connection, so nothing is written to a file this build does not understand.
func openNewer(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+dsnPath(path)+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	var v int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		db.Close()
		return nil, fmt.Errorf("read user_version of %s: %w", path, err)
	}
	if v <= schemaVersion {
		db.Close()
		return nil, nil
	}
	nerr := datacompat.Newer(path, fmt.Sprintf("schema version %d, this build understands %d", v, schemaVersion))
	return &Store{db: db, path: path, newerErr: nerr, now: time.Now}, nerr
}

// migrate brings the database to schemaVersion. Version 1 is the first, so a
// new file is the only case today; a later version adds a step here that backs
// the file up (VACUUM INTO) first and changes schema and user_version in one
// transaction, as analytics does.
func (s *Store) migrate() error {
	var v int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return fmt.Errorf("read user_version: %w", err)
	}
	if v >= schemaVersion {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	if _, err := tx.Exec(schemaV1); err != nil {
		return fmt.Errorf("apps schema: %w", err)
	}
	// The store's own id, made with its schema: an instance folder carries the
	// id of the store it was made under, so a folder older than this store is
	// never taken for one whose row a delete removed (slice E re-review N1).
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('store_id', ?)`, hex.EncodeToString(raw[:])); err != nil {
		return fmt.Errorf("apps store id: %w", err)
	}
	if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion)); err != nil {
		return fmt.Errorf("set user_version: %w", err)
	}
	return tx.Commit()
}

// tighten makes the database and its sidecars owner-only. Best effort: a
// missing sidecar is normal, and the files were created 0600 already.
func tighten(path string) {
	for _, f := range []string{path, path + "-wal", path + "-shm"} {
		if fi, err := os.Stat(f); err == nil && fi.Mode().Perm() != 0o600 {
			_ = os.Chmod(f, 0o600)
		}
	}
}

// StoreID is the store's own id, made when Open made its schema: a new file
// (missing, 0 bytes, or a link to nothing) gets a new one. An error when it
// cannot be read, never "".
func (s *Store) StoreID() (string, error) {
	var id string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = 'store_id'`).Scan(&id)
	if err == nil && id == "" {
		err = errors.New("apps store: the store id is empty")
	}
	if err != nil {
		return "", fmt.Errorf("apps store: read the store id: %w", err)
	}
	return id, nil
}

// ReadOnly reports whether the file came from a newer CuliBox, so every write
// is refused.
func (s *Store) ReadOnly() bool { return s.newerErr != nil }

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) writable() error { return s.newerErr }

// tx runs fn in one write transaction. Every write of the store goes through
// here, or through durableTx when it is about a write request itself.
//
// An open write request whose instance is off, paused or confirmed for something
// else after fn is voided in the same transaction (keepWrites). That has to wait
// for the disk, and only then: whether it is so is known after fn, so such a
// transaction is taken back and runs once more in durableTx. fn may therefore run
// twice, and sets what it gives out each time.
func (s *Store) tx(fn func(*sql.Tx) error) error {
	err := s.plainTx(func(tx *sql.Tx) error { return keepWrites(tx, false, fn) })
	if errors.Is(err, errWaitForDisk) {
		// Nothing of the first time counts. A request that was asked for or
		// approved since is found by this one, which looks again itself.
		err = s.durableTx(func(tx *sql.Tx) error { return keepWrites(tx, true, fn) })
	}
	return err
}

// plainTx runs fn in one write transaction, once. Only tx uses it.
func (s *Store) plainTx(fn func(*sql.Tx) error) error {
	if err := s.writable(); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	tighten(s.path) // -wal and -shm appear on the first write
	return nil
}

// uniqueViolation returns the SQLite message of a UNIQUE or PRIMARY KEY failure.
func uniqueViolation(err error) (string, bool) {
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch se.Code() {
		case 1555, 2067: // SQLITE_CONSTRAINT_PRIMARYKEY, SQLITE_CONSTRAINT_UNIQUE
			return se.Error(), true
		}
	}
	return "", false
}

// mapWrite turns a unique failure into ErrExists, ErrBusy when it is the
// one-running-run index, or ErrRequestChanged when it is the one-live-record
// index.
func mapWrite(err error) error {
	if msg, ok := uniqueViolation(err); ok {
		if strings.Contains(msg, "runs.instance_id") {
			return ErrBusy
		}
		if requestConflict(msg) {
			return ErrRequestChanged
		}
		return ErrExists
	}
	return err
}

func toUnix(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}

func fromUnix(n sql.NullInt64) time.Time {
	if !n.Valid {
		return time.Time{}
	}
	return time.Unix(n.Int64, 0)
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---- instances ----

// Instance is one app turned on in one project. The JSON fields hold JSON text
// the store does not interpret; empty ones are stored as their default
// ("{}" or "[]").
type Instance struct {
	ID, Project, App, Version string
	StateVersion              string
	Enabled                   bool
	Paused                    string // "" | need_reconfirm | migration_failed | budget_ceiling
	PauseReason               string
	ConfirmedNeeds, NeedsHash string
	Params                    string // JSON object
	Picks                     string // JSON object: source -> connection name
	SourcesOn                 string // JSON array
	Acks                      string // JSON object: connection -> accepted acknowledgement digest
	ScheduleHHMM              string
	CeilingOverride           string // JSON object
	CreatedAt                 time.Time
	// ApprovedHash is the needs hash a person approved a trial run under (E5,
	// plan §8 A2), and ApprovedTrialRun that run's id; both "" while the
	// instance is in trial. Read-only here: InsertInstance and UpdateInstance
	// never write them (a new instance always starts in trial). ApproveTrial
	// gives the approval and Confirmed.CarryApproval moves it; every write that
	// voids the instance's permission record clears it (requests.go).
	ApprovedHash     string
	ApprovedTrialRun string
}

// instanceCols are the columns InsertInstance writes; instanceRead adds the
// approval, which only its own setters write.
const instanceCols = `id, project, app, version, state_version, enabled, paused, pause_reason,
  confirmed_needs, needs_hash, params, picks, sources_on, acks, schedule_hhmm, ceiling_override, created_at`

const instanceRead = instanceCols + `, approved_hash, approved_trial_run`

type scanner interface{ Scan(...any) error }

func scanInstance(r scanner) (Instance, error) {
	var in Instance
	var enabled int
	var created int64
	var trialRun sql.NullString
	err := r.Scan(&in.ID, &in.Project, &in.App, &in.Version, &in.StateVersion, &enabled, &in.Paused,
		&in.PauseReason, &in.ConfirmedNeeds, &in.NeedsHash, &in.Params, &in.Picks, &in.SourcesOn, &in.Acks,
		&in.ScheduleHHMM, &in.CeilingOverride, &created, &in.ApprovedHash, &trialRun)
	in.Enabled = enabled != 0
	in.CreatedAt = time.Unix(created, 0)
	in.ApprovedTrialRun = trialRun.String
	return in, err
}

func (in Instance) args() []any {
	created := in.CreatedAt
	return []any{in.ID, in.Project, in.App, in.Version, in.StateVersion, b2i(in.Enabled), in.Paused,
		in.PauseReason, in.ConfirmedNeeds, in.NeedsHash, orDefault(in.Params, "{}"), orDefault(in.Picks, "{}"),
		orDefault(in.SourcesOn, "[]"), orDefault(in.Acks, "{}"), in.ScheduleHHMM, orDefault(in.CeilingOverride, "{}"), created.Unix()}
}

// InsertInstance adds an instance with no permission record, so nothing of it
// can run (InsertInstanceRequest adds both). ErrExists when the id or the (project, app)
// pair is taken. A zero CreatedAt is the current time.
func (s *Store) InsertInstance(in Instance) error {
	return mapWrite(s.tx(func(tx *sql.Tx) error { return s.insertInstance(tx, in) }))
}

func (s *Store) insertInstance(tx *sql.Tx, in Instance) error {
	if in.CreatedAt.IsZero() {
		in.CreatedAt = s.now()
	}
	_, err := tx.Exec(`INSERT INTO instances (`+instanceCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, in.args()...)
	return err
}

// GetInstance returns the instance with this id, or ErrNotFound.
func (s *Store) GetInstance(id string) (Instance, error) { return getInstance(s.db, id) }

func getInstance(q querier, id string) (Instance, error) {
	in, err := scanInstance(q.QueryRow(`SELECT `+instanceRead+` FROM instances WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Instance{}, ErrNotFound
	}
	return in, err
}

// FindInstance returns the instance of app in project, or ErrNotFound.
func (s *Store) FindInstance(project, app string) (Instance, error) {
	in, err := scanInstance(s.db.QueryRow(`SELECT `+instanceRead+` FROM instances WHERE project = ? AND app = ?`, project, app))
	if errors.Is(err, sql.ErrNoRows) {
		return Instance{}, ErrNotFound
	}
	return in, err
}

// ListInstances returns every instance, ordered by project then app.
func (s *Store) ListInstances() ([]Instance, error) {
	rows, err := s.db.Query(`SELECT ` + instanceRead + ` FROM instances ORDER BY project, app`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Instance
	for rows.Next() {
		in, err := scanInstance(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// UpdateInstance rewrites every field of the instance with in.ID except its
// creation time and its approval. Turning it off stops its permission record.
// ErrNotFound for an unknown id, ErrExists if the new (project,
// app) belongs to another instance.
func (s *Store) UpdateInstance(in Instance) error {
	return mapWrite(s.tx(func(tx *sql.Tx) error {
		a := in.args()
		// SET columns in table order, then the id; created_at (last) is left alone.
		res, err := tx.Exec(`UPDATE instances SET project=?, app=?, version=?, state_version=?, enabled=?, paused=?,
  pause_reason=?, confirmed_needs=?, needs_hash=?, params=?, picks=?, sources_on=?, acks=?, schedule_hhmm=?, ceiling_override=?
  WHERE id = ?`, append(a[1:len(a)-1:len(a)-1], in.ID)...)
		if err != nil {
			return err
		}
		if err := needOne(res); err != nil || in.Enabled {
			return err
		}
		if err := s.markOff(tx, in.ID); err != nil {
			return err
		}
		return closeLive(tx, in.ID, permission.Stopped)
	}))
}

func needOne(res sql.Result) error {
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteInstance removes the instance with its runs, steps, feedback, told findings, skill changes and permission records. Its ledger is the person's money limit, so it is not simply dropped:
// the rows of month ("2006-01", the month of the caller's clock, the one the ledger is written and read in) are kept under the app's own
// key, goneKey(project, app), and MonthUSD adds them to the spending of the next instance of the same app in the same project, so
// deleting an app and turning it on again does not reset the month's paid-API ceiling. Several deletes in a month add up in the same
// rows (a trial row stays a trial row). The older months go, the instance's own and the kept ones of this app. month "" keeps nothing
// (the take-back of an instance just made). ErrBusy while it has a running run, ErrNotFound for an unknown id. ErrRowDue while an audit
// row of its write requests is not written, since nothing could write it afterwards: WriteRecorded clears that.
func (s *Store) DeleteInstance(id, month string) error {
	return s.tx(func(tx *sql.Tx) error {
		var project, app string
		if err := tx.QueryRow(`SELECT project, app FROM instances WHERE id = ?`, id).Scan(&project, &app); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		var running int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM runs WHERE instance_id = ? AND state = 'running'`, id).Scan(&running); err != nil {
			return err
		}
		if running > 0 {
			return ErrBusy
		}
		var due int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM permission_requests WHERE instance_id = ? AND `+rowIsDue, id).Scan(&due); err != nil {
			return err
		}
		if due > 0 {
			return ErrRowDue
		}
		if _, err := tx.Exec(`DELETE FROM steps WHERE run_id IN (SELECT id FROM runs WHERE instance_id = ?)`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM runs WHERE instance_id = ?`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM feedback WHERE instance_id = ?`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM told_findings WHERE instance_id = ?`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM skill_changes WHERE instance_id = ?`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM permission_requests WHERE instance_id = ?`, id); err != nil {
			return err
		}
		gone := goneKey(project, app)
		if month == "" {
			if _, err := tx.Exec(`DELETE FROM ledger WHERE instance_id = ?`, id); err != nil {
				return err
			}
		} else {
			// The kept rows of earlier months are no longer this month's spend.
			if _, err := tx.Exec(`DELETE FROM ledger WHERE instance_id = ? AND month <> ?`, gone, month); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO ledger (instance_id, month, source, requests, usd, trial)
  SELECT ?, month, source, requests, usd, trial FROM ledger WHERE instance_id = ? AND month = ? AND true
  ON CONFLICT(instance_id, month, source, trial) DO UPDATE SET requests = requests + excluded.requests, usd = usd + excluded.usd`,
				gone, id, month); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM ledger WHERE instance_id = ?`, id); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM meta WHERE key = 'off:' || ?`, id); err != nil {
			return err
		}
		res, err := tx.Exec(`DELETE FROM instances WHERE id = ?`, id)
		if err != nil {
			return err
		}
		return needOne(res)
	})
}

// goneKey is the ledger key of the spending a deleted app left in a month: it belongs to the project and app, not to an instance id
// (a new Enable makes a new id). The same text is built in SQL by MonthUSD.
func goneKey(project, app string) string { return "gone:" + project + "/" + app }

// ---- runs ----

// Run is one execution (or one skipped slot) of an instance. Zero times are
// stored as NULL (Slot, StartedAt, EndedAt) or the current time (CreatedAt).
type Run struct {
	ID, InstanceID string
	Trigger        string // schedule | now | catch_up | trial
	Slot           time.Time
	State          string
	Class, Reason  string
	AppVersion     string
	PromptVersions string // JSON object
	Model          string
	AgentRetries   int
	CheckResult    string
	CostUSD        float64
	PaidRequests   string // JSON object
	Tunnels        string // JSON object
	// NeedsHash is the instance's confirmed needs hash the run started under,
	// set at insert and never updated: Approve binds a trial to it (E5).
	NeedsHash string
	// RequestID is the permission record the run was claimed under: only a trial
	// of this very record can approve it. The claim sets it. "" for a run of an
	// earlier CuliBox and a skipped slot.
	RequestID string
	CreatedAt time.Time
	StartedAt time.Time
	EndedAt   time.Time
	Kept      bool
}

const runCols = `id, instance_id, trigger, slot, state, class, reason, app_version, prompt_versions, model,
  agent_retries, check_result, cost_usd, paid_requests, tunnels, needs_hash, created_at, started_at, ended_at, kept, request_id`

func scanRun(r scanner) (Run, error) {
	var x Run
	var slot, started, ended sql.NullInt64
	var created int64
	var kept int
	err := r.Scan(&x.ID, &x.InstanceID, &x.Trigger, &slot, &x.State, &x.Class, &x.Reason, &x.AppVersion,
		&x.PromptVersions, &x.Model, &x.AgentRetries, &x.CheckResult, &x.CostUSD, &x.PaidRequests, &x.Tunnels,
		&x.NeedsHash, &created, &started, &ended, &kept, &x.RequestID)
	x.Slot, x.StartedAt, x.EndedAt = fromUnix(slot), fromUnix(started), fromUnix(ended)
	x.CreatedAt = time.Unix(created, 0)
	x.Kept = kept != 0
	return x, err
}

// ApprovalRefusal is the claim's approval rule (E5) for a run with trigger
// and needs hash runHash, on an instance with these approved_hash and
// needs_hash: a run that is not a trial needs the instance approved for
// exactly runHash (ErrNotApproved); a trial is refused when it is
// (ErrAlreadyApproved). The claim applies it beside the permission record's own
// rule (ClaimRun); the runner asks it first so a refused run never readies the
// box layer.
func ApprovalRefusal(trigger, runHash, approved, needsHash string) error {
	approvedFor := approved != "" && approved == needsHash && needsHash == runHash
	if trigger == TriggerTrial && approvedFor {
		return ErrAlreadyApproved
	}
	if trigger != TriggerTrial && !approvedFor {
		return ErrNotApproved
	}
	return nil
}

// InsertRun adds a run. The instance must exist (ErrNotFound). With State
// running it is the claim of ClaimRun, with the same refusals. Rows in any
// other state, such as a skipped slot, never claim. ErrExists for a duplicate
// id.
func (s *Store) InsertRun(r Run) error {
	_, err := s.insertRun(r)
	return err
}

// ClaimRun adds a run in state running and returns the id of the permission
// record it was claimed under, read in the same write. It refuses:
//   - ErrNotFound: no such instance;
//   - ErrNotRunnable: the instance is turned off or paused;
//   - ErrNoRequest: it has no permission record;
//   - permission.ErrTrialOnly, ErrEnded, ErrNotYet: what its newest record says
//     now, by the store's clock (a trial needs one in trial);
//   - ErrNotApproved: a run that is not a trial needs the record and the
//     instance (approved_hash = needs_hash) approved for r.NeedsHash on the
//     same trial run, and a trial a record in trial for r.NeedsHash (E5);
//   - ErrAlreadyApproved: a trial of what is approved. A trial under other
//     needs than the approved ones is claimed: the project changed since;
//   - ErrBusy: the instance already has a running run (one run at a time per
//     instance, spec §8 layer 6).
func (s *Store) ClaimRun(r Run) (requestID string, err error) {
	if r.State != StateRunning {
		return "", fmt.Errorf("apps store: a run in state %q claims nothing", r.State)
	}
	return s.insertRun(r)
}

func (s *Store) insertRun(r Run) (string, error) {
	if r.CreatedAt.IsZero() {
		r.CreatedAt = s.now()
	}
	var requestID string
	err := s.tx(func(tx *sql.Tx) error {
		// The instance and its record are read in the same write transaction (it
		// holds the write lock from BEGIN), so a delete, a turn-off, a pause or
		// a new record that already happened is seen, and one that comes next
		// waits for this insert.
		in, err := getInstance(tx, r.InstanceID)
		if err != nil {
			return err
		}
		if r.State == StateRunning {
			if !in.Enabled || in.Paused != "" {
				return ErrNotRunnable
			}
			if requestID, err = s.claimRequest(tx, in, r); err != nil {
				return err
			}
			r.RequestID = requestID
		}
		_, err = tx.Exec(`INSERT INTO runs (`+runCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			r.ID, r.InstanceID, r.Trigger, toUnix(r.Slot), r.State, r.Class, r.Reason, r.AppVersion,
			orDefault(r.PromptVersions, "{}"), r.Model, r.AgentRetries, r.CheckResult, r.CostUSD,
			orDefault(r.PaidRequests, "{}"), orDefault(r.Tunnels, "{}"), r.NeedsHash, r.CreatedAt.Unix(),
			toUnix(r.StartedAt), toUnix(r.EndedAt), b2i(r.Kept), r.RequestID)
		return err
	})
	if err != nil {
		return "", mapWrite(err)
	}
	return requestID, nil
}

// UpdateRun rewrites the mutable fields of run r.ID: state, class, reason,
// prompt versions, model, retries, check result, cost, paid requests, tunnels,
// started, ended and kept. The instance, trigger, slot, app version, needs hash,
// permission record and creation time are fixed at insert. ErrNotFound for an unknown id; ErrBusy if it sets
// state running while another run of the instance is running. A caller must not
// move an ended run back to running.
func (s *Store) UpdateRun(r Run) error {
	return mapWrite(s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE runs SET state=?, class=?, reason=?, prompt_versions=?, model=?, agent_retries=?,
  check_result=?, cost_usd=?, paid_requests=?, tunnels=?, started_at=?, ended_at=?, kept=? WHERE id = ?`,
			r.State, r.Class, r.Reason, orDefault(r.PromptVersions, "{}"), r.Model, r.AgentRetries, r.CheckResult,
			r.CostUSD, orDefault(r.PaidRequests, "{}"), orDefault(r.Tunnels, "{}"), toUnix(r.StartedAt),
			toUnix(r.EndedAt), b2i(r.Kept), r.ID)
		if err != nil {
			return err
		}
		return needOne(res)
	}))
}

// GetRun returns the run with this id, or ErrNotFound.
func (s *Store) GetRun(id string) (Run, error) {
	r, err := scanRun(s.db.QueryRow(`SELECT `+runCols+` FROM runs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, ErrNotFound
	}
	return r, err
}

// ListRuns returns the runs of an instance, newest first. limit <= 0 means all.
func (s *Store) ListRuns(instanceID string, limit int) ([]Run, error) {
	return s.listRuns(instanceID, "", limit)
}

// ListStartedRuns is ListRuns without the skipped slots, which are no runs.
func (s *Store) ListStartedRuns(instanceID string, limit int) ([]Run, error) {
	return s.listRuns(instanceID, ` AND state <> 'skipped'`, limit)
}

func (s *Store) listRuns(instanceID, and string, limit int) ([]Run, error) {
	q := `SELECT ` + runCols + ` FROM runs WHERE instance_id = ?` + and + ` ORDER BY created_at DESC, rowid DESC`
	args := []any{instanceID}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListRunsBefore is the next page of ListRuns: at most limit runs of the
// instance that come after the run `before` in ListRuns' order (newest
// first). ErrNotFound when `before` is not a run of this instance.
func (s *Store) ListRunsBefore(instanceID, before string, limit int) ([]Run, error) {
	var at int64
	var row int64
	err := s.db.QueryRow(`SELECT created_at, rowid FROM runs WHERE id = ? AND instance_id = ?`, before, instanceID).Scan(&at, &row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	q := `SELECT ` + runCols + ` FROM runs WHERE instance_id = ? AND (created_at < ? OR (created_at = ? AND rowid < ?))
  ORDER BY created_at DESC, rowid DESC`
	args := []any{instanceID, at, at, row}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatestTrial returns the newest trial run of an instance, in ListRuns'
// order, whatever its state (ErrNotFound without one).
func (s *Store) LatestTrial(instanceID string) (Run, error) {
	r, err := scanRun(s.db.QueryRow(`SELECT `+runCols+` FROM runs WHERE instance_id = ? AND trigger = ?
  ORDER BY created_at DESC, rowid DESC LIMIT 1`, instanceID, TriggerTrial))
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, ErrNotFound
	}
	return r, err
}

// RunsToday counts the runs of instanceID with this trigger created since
// midnight in loc (and before the next one), by the store's clock. Skipped
// rows never count: a skipped slot is not a run the person asked for.
func (s *Store) RunsToday(instanceID, trigger string, loc *time.Location) (int, error) {
	if loc == nil {
		loc = time.Local
	}
	y, m, d := s.now().In(loc).Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, loc)
	end := time.Date(y, m, d+1, 0, 0, 0, 0, loc)
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM runs WHERE instance_id = ? AND trigger = ? AND state <> 'skipped'
  AND created_at >= ? AND created_at < ?`, instanceID, trigger, start.Unix(), end.Unix()).Scan(&n)
	return n, err
}

// ReasonPaidCapsUnreadable is the pause reason (need_reconfirm) of an
// instance whose paid step a stopped CuliBox left running with caps that
// cannot be read: what it spent is not counted, so it runs again only after
// the person confirms. OnCatalogLoad never clears it by itself.
const ReasonPaidCapsUnreadable = "needs to be confirmed again: a paid step was cut off when CuliBox stopped, and its paid-request limits could not be read from apps.db, so what it spent is not counted"

// ReasonPaidUncountedPause is the pause reason (need_reconfirm) of an instance
// whose paid step ran but whose charge could not be written. The month has
// room (that step is what the ledger lacks), so a budget_ceiling pause would be
// cleared by the next slot's new-month resume; this one holds until the
// person confirms. OnCatalogLoad never clears it by itself (HoldsForPerson).
const ReasonPaidUncountedPause = "needs to be confirmed again: a paid step's requests could not be recorded, so this month's paid-API total may be short; they are counted when CuliBox next starts"

// HoldsForPerson says whether a need_reconfirm pause with this reason ends
// only by the person's confirm, never by a catalog load or an upgrade.
func HoldsForPerson(reason string) bool {
	return reason == ReasonPaidCapsUnreadable || reason == ReasonPaidUncountedPause
}

// ReasonPaidUncounted is the reason of a step that ran and used its paid
// source but whose charge could not be written (R14). Its row ends failed
// with class crash, caps still set: the next start's sweep charges the caps
// (chargeOrphans) and clears them.
const ReasonPaidUncounted = "the paid-request count could not be recorded"

// pausedNeedReconfirm is the instances.paused value of a confirm wait (the
// apps package's PausedNeedReconfirm).
const pausedNeedReconfirm = "need_reconfirm"

// Orphans is what MarkOrphansCrashedReport did: the runs it ended, and the
// instances it paused (ReasonPaidCapsUnreadable).
type Orphans struct {
	Ended  int
	Paused []string
	// Unreadable is every instance with an interrupted paid step whose caps
	// could not be read, paused by this sweep (Paused) or already paused.
	Unreadable []string
}

// MarkOrphansCrashed is MarkOrphansCrashedReport's count of ended runs.
func (s *Store) MarkOrphansCrashed(now time.Time) (int, error) {
	o, err := s.MarkOrphansCrashedReport(now)
	return o.Ended, err
}

// MarkOrphansCrashedReport ends every run still marked running, and its
// running steps, as failed with class crash: no run can be live in a process
// that has just started, so those belong to a CuliBox that stopped mid-run (a
// crash, a kill, or a shutdown that stopped waiting for the engine).
//
// A running step that still has its paid caps was never settled, so its count
// is unreadable: each source is charged its whole cap (R14: a crash must not
// undercount the ceiling) in the same transaction, to the month the step
// started in, on the trial ledger for a trial run. A cap of 0 never started,
// so it makes no row. Caps that cannot be read (only a hand edit or damage)
// fail closed for that row alone: nothing can be charged, so its instance is
// paused need_reconfirm with ReasonPaidCapsUnreadable, unless it is paused
// already; every run still ends.
func (s *Store) MarkOrphansCrashedReport(now time.Time) (Orphans, error) {
	var out Orphans
	err := s.tx(func(tx *sql.Tx) error {
		out = Orphans{}
		unread, err := chargeOrphans(tx, now)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE steps SET state = ?, class = ?, reason = ?, ended_at = ?
  WHERE state = 'running' AND run_id IN (SELECT id FROM runs WHERE state = 'running')`,
			StateFailed, ClassCrash, crashReason, now.Unix()); err != nil {
			return err
		}
		res, err := tx.Exec(`UPDATE runs SET state = ?, class = ?, reason = ?, ended_at = ? WHERE state = 'running'`,
			StateFailed, ClassCrash, crashReason, now.Unix())
		if err != nil {
			return err
		}
		c, err := res.RowsAffected()
		if err != nil {
			return err
		}
		out.Ended = int(c)
		out.Unreadable = unread
		for _, id := range unread {
			res, err := tx.Exec(`UPDATE instances SET paused = ?, pause_reason = ? WHERE id = ? AND paused = ''`,
				pausedNeedReconfirm, ReasonPaidCapsUnreadable, id)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil {
				return err
			} else if n > 0 {
				out.Paused = append(out.Paused, id)
			}
		}
		return nil
	})
	return out, err
}

// chargeOrphans charges the caps of every running step of a running run that
// was never settled, and of every step that ended with ReasonPaidUncounted
// (its charge write failed: the caps are still set, and are cleared here), and
// returns the instances whose caps could not be read, each once
// (MarkOrphansCrashedReport).
func chargeOrphans(tx *sql.Tx, now time.Time) ([]string, error) {
	const uncounted = `s.state = 'failed' AND s.class = 'crash' AND s.reason = ?`
	rows, err := tx.Query(`SELECT r.instance_id, s.started_at, s.paid_caps
  FROM steps s JOIN runs r ON r.id = s.run_id
  WHERE s.paid_caps <> '' AND ((s.state = 'running' AND r.state = 'running') OR (`+uncounted+`))`, ReasonPaidUncounted)
	if err != nil {
		return nil, err
	}
	type orphan struct {
		instance string
		month    string
		caps     *PaidCaps
	}
	var list []orphan
	var unread []string
	for rows.Next() {
		var o orphan
		var text string
		var started sql.NullInt64
		if err := rows.Scan(&o.instance, &started, &text); err != nil {
			rows.Close()
			return nil, err
		}
		if o.caps, err = capsOf(text); err != nil {
			if !slices.Contains(unread, o.instance) {
				unread = append(unread, o.instance)
			}
			continue
		}
		at := now
		if started.Valid {
			at = time.Unix(started.Int64, 0)
		}
		o.month = at.Format("2006-01")
		list = append(list, o)
	}
	err = rows.Err()
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	for _, o := range list {
		for _, c := range o.caps.Sources {
			if c.Cap <= 0 {
				continue
			}
			if err := addLedgerTx(tx, o.instance, o.month, c.Source, c.Cap, float64(c.Cap)*c.USDPerRequest, o.caps.Trial); err != nil {
				return nil, err
			}
		}
	}
	// An uncounted step is settled now (a running one ends crashed, caps and
	// all, right after): its caps go, so a later start never charges it twice.
	if _, err := tx.Exec(`UPDATE steps AS s SET paid_caps = '' WHERE paid_caps <> '' AND `+uncounted, ReasonPaidUncounted); err != nil {
		return nil, err
	}
	return unread, nil
}

// ---- steps ----

// Step is one attempt of one step of a run. NotNarrowed is true only when the
// step got AWS credentials that were not limited to its actions (sso_direct), and
// while it runs when it may get such; one that got limited credentials or none
// leaves it false. The zero value matches the column default (narrowed = 1).
type Step struct {
	RunID, Step    string
	Attempt        int
	State          string
	Class, Reason  string
	AgentSessionID string
	CostUSD        float64
	PaidRequests   int
	NotNarrowed    bool
	NoLimit        NoLimit
	StartedAt      time.Time
	EndedAt        time.Time
	// PaidCaps is what the step may be charged (R14), written with the row
	// before its box starts; nil when it has no paid source, was settled
	// (ChargeStep), or its column cannot be read. A step a stopped CuliBox left running is charged these
	// caps at the next start (MarkOrphansCrashed). UpdateStep never writes it.
	PaidCaps *PaidCaps
	// Principal is the step's box principal (step-<hex>: its egress and
	// broker session), set before the box runs (SetStepPrincipal); "" for a
	// step that never got that far, or an agent step. A run's minted
	// credentials are the broker rows of its steps' principals (F1 review
	// m4). UpdateStep never writes it.
	Principal string
}

// NoLimit is why a step got no credential of Connection: its approval says that
// AWS limits it, and AWS did not. The broker's own words of it, never a text
// of the step. The zero value is none.
type NoLimit struct {
	Connection string `json:"connection"`
	Code       string `json:"code"`           // AWS's error code, or one of CuliBox
	Lost       bool   `json:"lost,omitempty"` // AWS does not allow it
}

func noLimitText(n NoLimit) (string, error) {
	if n == (NoLimit{}) {
		return "", nil
	}
	b, err := json.Marshal(n)
	return string(b), err
}

// noLimitOf reads none from a text that cannot be read (a hand edit).
func noLimitOf(text string) NoLimit {
	var n NoLimit
	if text == "" || json.Unmarshal([]byte(text), &n) != nil {
		return NoLimit{}
	}
	return n
}

// PaidCaps is what a code step started with of each paid source, and whether
// its run is a trial, so a step whose end CuliBox never saw is still charged.
type PaidCaps struct {
	Trial   bool      `json:"trial"`
	Sources []PaidCap `json:"sources"`
}

// PaidCap is one paid source's request cap for a step and its price.
type PaidCap struct {
	Source        string  `json:"source"`
	Cap           int     `json:"cap"`
	USDPerRequest float64 `json:"usd_per_request"`
}

// Charge is one paid source's charge of a settled step.
type Charge struct {
	Source   string
	Requests int
	USD      float64
}

const stepCols = `run_id, step, attempt, state, class, reason, agent_session_id, cost_usd, paid_requests, narrowed, started_at, ended_at, paid_caps, principal, no_limit`

func capsText(c *PaidCaps) (string, error) {
	if c == nil {
		return "", nil
	}
	b, err := json.Marshal(c)
	return string(b), err
}

func capsOf(text string) (*PaidCaps, error) {
	if text == "" {
		return nil, nil
	}
	var c PaidCaps
	if err := json.Unmarshal([]byte(text), &c); err != nil {
		return nil, fmt.Errorf("apps store: a step's paid caps are not JSON: %w", err)
	}
	return &c, nil
}

// InsertStep adds a step attempt. ErrExists for a duplicate (run, step, attempt).
func (s *Store) InsertStep(st Step) error {
	caps, err := capsText(st.PaidCaps)
	if err != nil {
		return err
	}
	noLimit, err := noLimitText(st.NoLimit)
	if err != nil {
		return err
	}
	return mapWrite(s.tx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO steps (`+stepCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			st.RunID, st.Step, st.Attempt, st.State, st.Class, st.Reason, st.AgentSessionID, st.CostUSD,
			st.PaidRequests, b2i(!st.NotNarrowed), toUnix(st.StartedAt), toUnix(st.EndedAt), caps, st.Principal, noLimit)
		return err
	}))
}

// SetStepPrincipal records the principal id of a step attempt's box, before
// the box runs. ErrNotFound for an unknown step key.
func (s *Store) SetStepPrincipal(runID, step string, attempt int, principal string) error {
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE steps SET principal = ? WHERE run_id = ? AND step = ? AND attempt = ?`, principal, runID, step, attempt)
		if err != nil {
			return err
		}
		return needOne(res)
	})
}

// ChargeStep settles a step's paid requests (R14): each charge is added to
// the ledger of instanceID in month ("2006-01"), the trial ledger when trial,
// and the step's caps are cleared, in one transaction, so a CuliBox that stops
// after it is not charged the caps a second time at the next start. A step
// with no charge (it reported 0) is settled the same way. ErrNotFound for an
// unknown step key; nothing is charged then.
func (s *Store) ChargeStep(runID, step string, attempt int, instanceID, month string, trial bool, charges []Charge) error {
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE steps SET paid_caps = '' WHERE run_id = ? AND step = ? AND attempt = ?`, runID, step, attempt)
		if err != nil {
			return err
		}
		if err := needOne(res); err != nil {
			return err
		}
		for _, c := range charges {
			if err := addLedgerTx(tx, instanceID, month, c.Source, c.Requests, c.USD, trial); err != nil {
				return err
			}
		}
		return nil
	})
}

// UpdateStep rewrites the mutable fields of the step attempt named by its key:
// state, class, reason, session, cost, paid requests, NotNarrowed, NoLimit,
// started, ended. ErrNotFound for an unknown key.
func (s *Store) UpdateStep(st Step) error {
	noLimit, err := noLimitText(st.NoLimit)
	if err != nil {
		return err
	}
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE steps SET state=?, class=?, reason=?, agent_session_id=?, cost_usd=?, paid_requests=?,
  narrowed=?, no_limit=?, started_at=?, ended_at=? WHERE run_id=? AND step=? AND attempt=?`,
			st.State, st.Class, st.Reason, st.AgentSessionID, st.CostUSD, st.PaidRequests, b2i(!st.NotNarrowed), noLimit,
			toUnix(st.StartedAt), toUnix(st.EndedAt), st.RunID, st.Step, st.Attempt)
		if err != nil {
			return err
		}
		return needOne(res)
	})
}

// ListSteps returns the step attempts of a run in the order they were added.
func (s *Store) ListSteps(runID string) ([]Step, error) {
	rows, err := s.db.Query(`SELECT `+stepCols+` FROM steps WHERE run_id = ? ORDER BY rowid`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Step
	for rows.Next() {
		var st Step
		var narrowed int
		var started, ended sql.NullInt64
		var caps, noLimit string
		if err := rows.Scan(&st.RunID, &st.Step, &st.Attempt, &st.State, &st.Class, &st.Reason, &st.AgentSessionID,
			&st.CostUSD, &st.PaidRequests, &narrowed, &started, &ended, &caps, &st.Principal, &noLimit); err != nil {
			return nil, err
		}
		// Caps that cannot be read (a hand edit) are unknown, not an error:
		// the run's other steps stay readable; the boot sweep reads the
		// column itself.
		st.PaidCaps, _ = capsOf(caps)
		st.NotNarrowed, st.NoLimit = narrowed == 0, noLimitOf(noLimit)
		st.StartedAt, st.EndedAt = fromUnix(started), fromUnix(ended)
		out = append(out, st)
	}
	return out, rows.Err()
}

// NoLimits are the marks of the app's newest run, in the order of its steps, when
// that run was claimed under permission record requestID. After any newer run,
// also one of an earlier CuliBox, which names no record, they say nothing any
// more. A skipped slot is no run.
func (s *Store) NoLimits(requestID string) ([]NoLimit, error) {
	if requestID == "" {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT no_limit FROM steps WHERE no_limit <> '' AND
  run_id = (SELECT r.id FROM runs r WHERE r.request_id = ? AND NOT EXISTS (SELECT 1 FROM runs n
    WHERE n.instance_id = r.instance_id AND n.rowid > r.rowid AND n.state <> 'skipped')) ORDER BY rowid`, requestID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NoLimit
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return nil, err
		}
		if n := noLimitOf(text); n != (NoLimit{}) {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

// ---- ledger ----

// AddLedger adds requests and usd to the (instance, month, source) row,
// creating it if needed, in one transaction. month is "2006-01". A trial
// run's charge goes through AddTrialLedger.
func (s *Store) AddLedger(instanceID, month, source string, requests int, usd float64) error {
	return s.addLedger(instanceID, month, source, requests, usd, false)
}

func (s *Store) addLedger(instanceID, month, source string, requests int, usd float64, trial bool) error {
	return s.tx(func(tx *sql.Tx) error {
		return addLedgerTx(tx, instanceID, month, source, requests, usd, trial)
	})
}

func addLedgerTx(tx *sql.Tx, instanceID, month, source string, requests int, usd float64, trial bool) error {
	_, err := tx.Exec(`INSERT INTO ledger (instance_id, month, source, requests, usd, trial) VALUES (?,?,?,?,?,?)
  ON CONFLICT(instance_id, month, source, trial) DO UPDATE SET requests = requests + excluded.requests, usd = usd + excluded.usd`,
		instanceID, month, source, requests, usd, b2i(trial))
	return err
}

// HasLedger reports whether the instance's source has a ledger row in any
// month from a run that was not a trial: a request of it was paid for, so a
// run is no longer its first (R14 backfill). A trial's charges never count
// (plan §8 A2: the first approved run with a paid charge uses the backfill).
func (s *Store) HasLedger(instanceID, source string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM ledger WHERE instance_id = ? AND source = ? AND trial = 0`, instanceID, source).Scan(&n)
	return n > 0, err
}

// MonthUSD is the total usd the ledger holds for the instance in month
// ("2006-01"), across sources, trial or not, with what an earlier instance of
// the same project and app spent in that month before it was deleted (see
// DeleteInstance). Every reader of the month's total (the ceiling check, the
// pause, the card) goes through here. 0 when there is nothing.
func (s *Store) MonthUSD(instanceID, month string) (float64, error) {
	var usd float64
	err := s.db.QueryRow(`SELECT COALESCE(SUM(usd), 0) FROM ledger WHERE month = ? AND
  (instance_id = ? OR instance_id = (SELECT 'gone:' || project || '/' || app FROM instances WHERE id = ?))`, month, instanceID, instanceID).Scan(&usd)
	return usd, err
}

// ---- narrow setters ----
//
// Each setter writes only its own columns, in one statement, so a runner that
// pauses an instance and a person who turns it off from the UI cannot undo each
// other the way a read-modify-write through UpdateInstance can.

// SetEnabled turns the instance on or off. Turning it off stops its live
// permission record in the same write (the approval stays, so turning it on
// again for the same needs may go without a trial); turning it on brings no
// record back. ErrNotFound for an unknown id.
func (s *Store) SetEnabled(id string, enabled bool) error {
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE instances SET enabled = ? WHERE id = ?`, b2i(enabled), id)
		if err != nil {
			return err
		}
		if err := needOne(res); err != nil || enabled {
			return err
		}
		if err := s.markOff(tx, id); err != nil {
			return err
		}
		return closeLive(tx, id, permission.Stopped)
	})
}

// SetPaused sets the pause ("" clears it) and its reason. The permission record
// and the approval stay: it is for a pause that ends with nothing more asked
// (SetPausedClearingApproval is for the other kind). ErrNotFound for an unknown
// id.
func (s *Store) SetPaused(id, paused, reason string) error {
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE instances SET paused = ?, pause_reason = ? WHERE id = ?`, paused, reason, id)
		if err != nil {
			return err
		}
		return needOne(res)
	})
}

// SetScheduleHHMM sets the instance's time of day ("HH:MM", R16; the caller
// checks the form). ErrNotFound for an unknown id.
func (s *Store) SetScheduleHHMM(id, hhmm string) error {
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE instances SET schedule_hhmm = ? WHERE id = ?`, hhmm, id)
		if err != nil {
			return err
		}
		return needOne(res)
	})
}

// SetStateVersion records the app version the instance's state file was last
// migrated to (D12). ErrNotFound for an unknown id.
func (s *Store) SetStateVersion(id, version string) error {
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE instances SET state_version = ? WHERE id = ?`, version, id)
		if err != nil {
			return err
		}
		return needOne(res)
	})
}

// SetPausedIfClear sets the pause and its reason only while the instance is
// not paused, and reports whether it did. A pause that is already there stays
// (the runner's budget_ceiling must never replace need_reconfirm, or raising
// the ceiling would skip the confirm); an unknown id is (false, nil). Like
// SetPaused it leaves the permission record; SetPausedIfClearClearingApproval
// voids it.
func (s *Store) SetPausedIfClear(id, paused, reason string) (bool, error) {
	var done bool
	err := s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE instances SET paused = ?, pause_reason = ? WHERE id = ? AND paused = ''`, paused, reason, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		done = n > 0
		return err
	})
	return done, err
}

// ClearPaused clears the pause only while it is still ifPaused, and reports
// whether it did. A pause another writer set in the meantime stays; an unknown
// id is (false, nil).
func (s *Store) ClearPaused(id, ifPaused string) (bool, error) {
	var done bool
	err := s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE instances SET paused = '', pause_reason = '' WHERE id = ? AND paused = ?`, id, ifPaused)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		done = n > 0
		return err
	})
	return done, err
}

// Confirmed is what a person confirmed: the app version, the needs they saw
// (JSON of which the store reads only notify, for ListNews), the hash of that
// summary, and the choices behind it. ClearPaused, when set, clears the pause in
// the same statement if it is still that one.
type Confirmed struct {
	Version        string
	ConfirmedNeeds string
	NeedsHash      string
	Params         string // JSON object, "" = {}
	Picks          string // JSON object, "" = {}
	SourcesOn      string // JSON array, "" = []
	Acks           string // JSON object, "" = {}
	ClearPaused    string
	// Enabled, when set, also turns the instance on or off in the same write.
	Enabled *bool
	// CarryApproval: an upgrade that asks for nothing new keeps the approval
	// (plan §8 A3). An approval of the hash being replaced moves to NeedsHash
	// in the same write; any other approval stays as it is. Without it the
	// approval is never touched, so a new hash no longer matches it.
	CarryApproval bool

	// Request, when set, becomes the live permission record in the same write:
	// one in trial clears the approval, an approved one needs the instance to be
	// approved for it once this confirm is stored (ErrRequestChanged).
	Request *permission.Request
	// OldRequest is the state a record that is still live gets (void, ended or
	// stopped); needed when Request is set and there is one. Void without a new
	// approved record clears the approval.
	OldRequest permission.State
	// MoveReads, for an app update that asks for the same or less, keeps the
	// approved record and moves it to NeedsHash and this power, which the record
	// must cover (permission.ErrOtherPower). It goes with CarryApproval.
	MoveReads *permission.Power
}

// SetConfirmed rewrites the confirmed columns (version, confirmed_needs,
// needs_hash, params, picks, sources_on, acks), the pause it is told to clear,
// if Enabled is set the switch, with CarryApproval the approval of the
// replaced hash, and the permission record as Request, OldRequest and MoveReads
// say, and nothing else. Turning the instance off stops its live record. With
// none of those the record stays for the replaced hash, so it lets nothing of
// the new one run. ErrNotFound for an unknown id.
func (s *Store) SetConfirmed(id string, c Confirmed) error {
	switch {
	case c.MoveReads != nil && (c.Request != nil || c.OldRequest != "" || !c.CarryApproval):
		return errors.New("apps store: an approval record is kept only with its approval, and not replaced too")
	case c.Request != nil && c.Request.NeedsHash != c.NeedsHash:
		return errors.New("apps store: the approval record is for other needs than the confirmed ones")
	}
	return mapWrite(s.tx(func(tx *sql.Tx) error {
		in, err := getInstance(tx, id)
		if err != nil {
			return err
		}
		if c.MoveReads != nil {
			if err := s.moveReads(tx, in, c.NeedsHash, *c.MoveReads); err != nil {
				return err
			}
		}
		var enabled any // NULL keeps the switch as it is
		if c.Enabled != nil {
			enabled = b2i(*c.Enabled)
		}
		// Every right-hand side reads the row as it was before this UPDATE, so
		// needs_hash in the approval's CASE is the hash being replaced.
		res, err := tx.Exec(`UPDATE instances SET version = ?, confirmed_needs = ?, needs_hash = ?,
  params = ?, picks = ?, sources_on = ?, acks = ?, enabled = COALESCE(?, enabled),
  paused = CASE WHEN ? <> '' AND paused = ? THEN '' ELSE paused END,
  pause_reason = CASE WHEN ? <> '' AND paused = ? THEN '' ELSE pause_reason END,
  approved_hash = CASE WHEN ? AND approved_hash <> '' AND approved_hash = needs_hash THEN ? ELSE approved_hash END
  WHERE id = ?`, c.Version, c.ConfirmedNeeds, c.NeedsHash, orDefault(c.Params, "{}"), orDefault(c.Picks, "{}"),
			orDefault(c.SourcesOn, "[]"), orDefault(c.Acks, "{}"), enabled, c.ClearPaused, c.ClearPaused, c.ClearPaused, c.ClearPaused,
			b2i(c.CarryApproval), c.NeedsHash, id)
		if err != nil {
			return err
		}
		if err := needOne(res); err != nil {
			return err
		}
		if c.OldRequest != "" {
			if err := closeLive(tx, id, c.OldRequest); err != nil {
				return err
			}
		}
		if c.Request != nil {
			// A record that is still live is refused here, by the index.
			if err := s.insertLive(tx, in, *c.Request); err != nil {
				return err
			}
		}
		if err := settleApproval(tx, id, c.OldRequest, c.Request); err != nil {
			return err
		}
		if c.Enabled != nil && !*c.Enabled {
			if err := s.markOff(tx, id); err != nil {
				return err
			}
			return closeLive(tx, id, permission.Stopped)
		}
		return nil
	}))
}

// SetCeilingOverride raises the paid-API ceiling of one month ("2026-12") to
// usd, keeping the other months. The read and the write are one transaction.
// ErrNotFound for an unknown id; an error for a month that is not YYYY-MM or a
// usd that is not above zero.
func (s *Store) SetCeilingOverride(id, month string, usd float64) error {
	if _, err := time.Parse("2006-01", month); err != nil || len(month) != 7 {
		return fmt.Errorf("apps store: ceiling month %q is not YYYY-MM", month)
	}
	if !(usd > 0) {
		return fmt.Errorf("apps store: ceiling %v is not above zero", usd)
	}
	return s.tx(func(tx *sql.Tx) error {
		var cur string
		if err := tx.QueryRow(`SELECT ceiling_override FROM instances WHERE id = ?`, id).Scan(&cur); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		m := map[string]float64{}
		if err := json.Unmarshal([]byte(cur), &m); err != nil {
			return fmt.Errorf("apps store: ceiling_override of %s is not JSON: %w", id, err)
		}
		m[month] = usd
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE instances SET ceiling_override = ? WHERE id = ?`, string(b), id)
		return err
	})
}

// ---- schedule slots ----

// SetClock replaces the store's clock: RunsToday's "today" and the creation
// time of a row inserted without one. nil restores time.Now. Call it before
// the store is shared; a scheduler on another clock than the store would count
// Run now against another day.
func (s *Store) SetClock(now func() time.Time) {
	if now == nil {
		now = time.Now
	}
	s.now = now
}

// LastSlot is the latest schedule slot the instance already has an answer for:
// a run or a skipped row recorded for it, or a quiet slot (NoteQuietSlot).
// Zero when there is none. ErrNotFound for an unknown instance. The scheduler
// starts from it after a restart, so only slots after it can be missed.
func (s *Store) LastSlot(instanceID string) (time.Time, error) {
	var n int64
	err := s.db.QueryRow(`SELECT MAX(quiet_slot, IFNULL((SELECT MAX(slot) FROM runs WHERE instance_id = ?), 0))
  FROM instances WHERE id = ?`, instanceID, instanceID).Scan(&n)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return time.Time{}, ErrNotFound
	case err != nil:
		return time.Time{}, err
	case n <= 0:
		return time.Time{}, nil
	}
	return time.Unix(n, 0), nil
}

// NoteQuietSlot records that the schedule slot passed while the instance was
// turned off or waiting for its approval, which writes no row: after a restart
// that slot is not missed. It only moves forward. ErrNotFound for an unknown
// instance.
func (s *Store) NoteQuietSlot(instanceID string, slot time.Time) error {
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE instances SET quiet_slot = MAX(quiet_slot, ?) WHERE id = ?`, slot.Unix(), instanceID)
		if err != nil {
			return err
		}
		return needOne(res)
	})
}

// RunningRuns returns the runs in progress, of every instance, oldest first.
func (s *Store) RunningRuns() ([]Run, error) {
	rows, err := s.db.Query(`SELECT `+runCols+` FROM runs WHERE state = ? ORDER BY created_at, rowid`, StateRunning)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---- trial and approval (E5) ----

// SetApproval stores the approval of a trial: approvedHash and trialRun, only
// while the instance is still at version with needs hash approvedHash and is
// not waiting for a reconfirm, and reports whether it did. Anything else
// changed since the caller checked is (false, nil), as is an unknown id. It
// does not touch the permission record, as an earlier CuliBox approves, so it
// lets nothing run by itself: ApproveTrial approves both.
func (s *Store) SetApproval(id, version, approvedHash, trialRun string) (bool, error) {
	if approvedHash == "" || trialRun == "" {
		return false, nil
	}
	var done bool
	err := s.tx(func(tx *sql.Tx) error {
		var err error
		done, err = setApproval(tx, id, version, approvedHash, trialRun)
		return err
	})
	return done && err == nil, err
}

func setApproval(tx *sql.Tx, id, version, approvedHash, trialRun string) (bool, error) {
	res, err := tx.Exec(`UPDATE instances SET approved_hash = ?, approved_trial_run = ?
  WHERE id = ? AND version = ? AND needs_hash = ? AND paused <> 'need_reconfirm'`, approvedHash, trialRun, id, version, approvedHash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ClearApproval sends the instance back to trial and voids its live permission
// record: a new trial needs a new record. ErrNotFound for an unknown id.
func (s *Store) ClearApproval(id string) error {
	return s.tx(func(tx *sql.Tx) error { return voidApproval(tx, id) })
}

// voidApproval clears the approval and voids the live record, whichever of the
// two there is. ErrNotFound for an unknown id.
func voidApproval(tx *sql.Tx, id string) error {
	res, err := clearApproval(tx, id)
	if err != nil {
		return err
	}
	if err := needOne(res); err != nil {
		return err
	}
	return closeLive(tx, id, permission.Void)
}

// SetPausedClearingApproval sets the pause and its reason, clears the approval
// and voids the live permission record in one write: a growth sends the
// instance back to trial (plan §8 A3). ErrNotFound for an unknown id.
func (s *Store) SetPausedClearingApproval(id, paused, reason string) error {
	return s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE instances SET paused = ?, pause_reason = ? WHERE id = ?`, paused, reason, id); err != nil {
			return err
		}
		return voidApproval(tx, id)
	})
}

// SetPausedIfClearClearingApproval clears the approval and voids the live
// permission record, and in the same write sets the pause and its reason if the
// instance is not paused; it reports whether it paused. A pause that is already
// there stays, as in SetPausedIfClear. An unknown id is (false, nil).
func (s *Store) SetPausedIfClearClearingApproval(id, paused, reason string) (bool, error) {
	var done bool
	err := s.tx(func(tx *sql.Tx) error {
		done = false
		res, err := tx.Exec(`UPDATE instances SET paused = ?, pause_reason = ? WHERE id = ? AND paused = ''`, paused, reason, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		done = n > 0
		if err := voidApproval(tx, id); !errors.Is(err, ErrNotFound) {
			return err
		}
		return nil
	})
	return done && err == nil, err
}

// AddTrialLedger is AddLedger for a charge of a trial run: it counts toward
// the month (MonthUSD) but not toward HasLedger, so a trial never uses up the
// backfill (plan §8 A2).
func (s *Store) AddTrialLedger(instanceID, month, source string, requests int, usd float64) error {
	return s.addLedger(instanceID, month, source, requests, usd, true)
}
