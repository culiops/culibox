package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/permission"
)

// The permission records of the instances. An app's own approval is a reusable
// record: at most one of an instance is live (in trial or approved), and it is
// always the newest. It says until when and for what power; approved_hash of
// the instance says the same for the needs. Every write here keeps the two in
// step:
//
//   - an approved record is written only while the instance is on and approved for the
//     same needs on the same trial run (settleApproval);
//   - a record that becomes void, or is followed by a new trial, takes the
//     approval of the instance with it, in the same write;
//   - taking power away never reads the record first, so one that is damaged
//     can still be stopped.

var (
	// ErrNoRequest: a run cannot start because the instance has no record.
	ErrNoRequest = errors.New("this app has no approval record")
	// ErrRequestChanged: the record or the approval is not what the caller
	// saw any more, so nothing was written. Read it again.
	ErrRequestChanged = errors.New("apps store: the approval changed in the meantime")
	// ErrOtherNeeds: a write request was asked for while the app was confirmed
	// for other needs than now.
	ErrOtherNeeds = errors.New("the app was confirmed for something else since this change was asked for")
)

const requestCols = `id, instance_id, project, app, mode, state, term, needs_hash, trial_run, power, bound_to, task, reason,
  approved_by, approved_where, created_at, approved_at, starts_at, ends_at, used_at`

// liveRequest is the condition of the permission_requests_one_live index.
const liveRequest = `mode = 'reusable' AND state IN ('trial', 'approved')`

// scanRequest reads one record. One that cannot be read comes back with its
// error and only its id, instance, mode and state: enough to end it, and
// without a power it allows nothing.
func scanRequest(r scanner) (permission.Request, error) {
	q, err := readRequest(r)
	if err != nil {
		return permission.Request{ID: q.ID, InstanceID: q.InstanceID, Mode: q.Mode, State: q.State}, err
	}
	return q, nil
}

func readRequest(r scanner) (permission.Request, error) {
	var q permission.Request
	var power, bound string
	var created, approved, starts, ends, used int64
	if err := r.Scan(&q.ID, &q.InstanceID, &q.Project, &q.App, &q.Mode, &q.State, &q.Term, &q.NeedsHash, &q.TrialRun, &power, &bound,
		&q.Task, &q.Reason, &q.ApprovedBy, &q.ApprovedWhere, &created, &approved, &starts, &ends, &used); err != nil {
		if q.ID == "" {
			return q, err
		}
		return q, fmt.Errorf("apps store: the approval record %s cannot be read: %w", q.ID, err)
	}
	if err := json.Unmarshal([]byte(power), &q.Power); err != nil {
		return q, fmt.Errorf("apps store: the power of the approval record %s cannot be read: %w", q.ID, err)
	}
	if bound != "" {
		if err := json.Unmarshal([]byte(bound), &q.Bound); err != nil {
			return q, fmt.Errorf("apps store: what the approval record %s is bound to cannot be read: %w", q.ID, err)
		}
	}
	for _, sec := range []int64{created, approved, starts, ends, used} {
		if sec < 0 || sec > maxSec {
			return q, fmt.Errorf("apps store: the approval record %s has a time that cannot be: %d", q.ID, sec)
		}
	}
	q.CreatedAt, q.ApprovedAt, q.StartsAt, q.EndsAt, q.UsedAt = fromSec(created), fromSec(approved), fromSec(starts), fromSec(ends), fromSec(used)
	return q, nil
}

// maxSec is the last second of the year 9999. A time beyond it, or below 0, is
// damage: far enough out it would wrap around when it is compared.
const maxSec = 253402300799

func toSec(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func fromSec(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

// powerText is p as the store keeps it. A power that would read back as
// another one (text that is not UTF-8) is refused.
func powerText(p permission.Power) (string, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("apps store: the power of an approval record cannot be written: %w", err)
	}
	var back permission.Power
	if err := json.Unmarshal(b, &back); err != nil {
		return "", err
	}
	if back.Digest() != p.Digest() {
		return "", errors.New("apps store: the power of an approval record cannot be written as it is")
	}
	return string(b), nil
}

// boundText is b as the store keeps it, "" for none. One that would read back as
// another change (text that is not UTF-8) is refused.
func boundText(b *permission.Binding) (string, error) {
	if b == nil {
		return "", nil
	}
	text, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	var back permission.Binding
	if err := json.Unmarshal(text, &back); err != nil {
		return "", err
	}
	if back != *b {
		return "", errors.New("apps store: what a request is bound to cannot be written as it is")
	}
	return string(text), nil
}

// insertRequest adds r as it is. The caller has checked it.
func insertRequest(tx *sql.Tx, r permission.Request) error {
	power, err := powerText(r.Power)
	if err != nil {
		return err
	}
	bound, err := boundText(r.Bound)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO permission_requests (`+requestCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.ID, r.InstanceID, r.Project, r.App, r.Mode, r.State, r.Term, r.NeedsHash, r.TrialRun, power, bound, r.Task, r.Reason,
		r.ApprovedBy, r.ApprovedWhere, toSec(r.CreatedAt), toSec(r.ApprovedAt), toSec(r.StartsAt), toSec(r.EndsAt), toSec(r.UsedAt))
	return err
}

// insertLive adds r as the live record of its instance: in trial, or approved
// in a form the claim accepts from its start on. A zero CreatedAt is the
// current time.
func (s *Store) insertLive(tx *sql.Tx, in Instance, r permission.Request) error {
	switch {
	case r.ID == "":
		return errors.New("apps store: an approval record needs an id")
	case r.InstanceID != in.ID || r.Project != in.Project || r.App != in.App:
		return errors.New("apps store: the approval record is for another app")
	case r.NeedsHash == "":
		return errors.New("apps store: an approval record needs the hash of what was shown")
	case r.Power.Format == "":
		return errors.New("apps store: an approval record needs the format of its power")
	}
	if err := r.Usable(r.State == permission.Trial, r.StartsAt); err != nil {
		return fmt.Errorf("apps store: the approval record could never be used: %w", err)
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = s.now()
	}
	return insertRequest(tx, r)
}

// closeLive ends the live record of the instance, if there is one, in state to.
func closeLive(tx *sql.Tx, instanceID string, to permission.State) error {
	if to != permission.Void && to != permission.Ended && to != permission.Stopped {
		return fmt.Errorf("apps store: %q is no state for a replaced approval record", to)
	}
	_, err := tx.Exec(`UPDATE permission_requests SET state = ? WHERE instance_id = ? AND `+liveRequest, to, instanceID)
	return err
}

// clearApproval takes the approval of the instance away, and with it every write
// request of the app that is open.
func clearApproval(tx *sql.Tx, instanceID string) (sql.Result, error) {
	if err := voidOpen(tx, `'the approval of the app was cleared'`, `instance_id = ?`, instanceID); err != nil {
		return nil, err
	}
	return tx.Exec(`UPDATE instances SET approved_hash = '', approved_trial_run = NULL WHERE id = ?`, instanceID)
}

// settleApproval makes the instance's approval agree with what this write did
// to its record: old is the state the replaced record got ("" for none), r the
// new record (nil for none).
func settleApproval(tx *sql.Tx, instanceID string, old permission.State, r *permission.Request) error {
	if r != nil && r.State == permission.Approved {
		var agrees int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM instances WHERE id = ? AND enabled = 1 AND approved_hash = needs_hash AND approved_hash = ? AND approved_trial_run = ?`,
			instanceID, r.NeedsHash, r.TrialRun).Scan(&agrees); err != nil {
			return err
		}
		if agrees == 0 {
			return fmt.Errorf("%w: the app is off, or not approved for this record", ErrRequestChanged)
		}
		return nil
	}
	if r != nil || old == permission.Void {
		_, err := clearApproval(tx, instanceID)
		return err
	}
	return nil
}

type querier interface {
	QueryRow(query string, args ...any) *sql.Row
}

func oneRequest(row *sql.Row) (permission.Request, error) {
	r, err := scanRequest(row)
	if errors.Is(err, sql.ErrNoRows) {
		return permission.Request{}, ErrNotFound
	}
	if err != nil {
		return permission.Request{}, err
	}
	return r, nil
}

// latestRequest goes by the order of insertion, not by the date: a record made
// while the clock was ahead must not stay the latest.
func latestRequest(q querier, instanceID string) (permission.Request, error) {
	return oneRequest(q.QueryRow(`SELECT `+requestCols+` FROM permission_requests
  WHERE instance_id = ? AND mode = 'reusable' ORDER BY rowid DESC LIMIT 1`, instanceID))
}

// InsertInstanceRequest adds an instance with its first record, which is in
// trial and for the needs the instance is confirmed with, in one write.
// ErrExists as InsertInstance.
func (s *Store) InsertInstanceRequest(in Instance, r permission.Request) error {
	if r.State != permission.Trial {
		return errors.New("apps store: a new app starts in trial")
	}
	if r.NeedsHash != in.NeedsHash {
		return errors.New("apps store: the approval record is for other needs than the confirmed ones")
	}
	return mapWrite(s.tx(func(tx *sql.Tx) error {
		if err := s.insertInstance(tx, in); err != nil {
			return err
		}
		return s.insertLive(tx, in, r)
	}))
}

// LiveRequest is the instance's reusable record that is in trial or approved,
// whatever its dates (permission.Request.Usable reads them). ErrNotFound
// without one.
func (s *Store) LiveRequest(instanceID string) (permission.Request, error) {
	return oneRequest(s.db.QueryRow(`SELECT `+requestCols+` FROM permission_requests WHERE instance_id = ? AND `+liveRequest, instanceID))
}

// LatestRequest is the newest reusable record of the instance, in any state.
// ErrNotFound without one.
func (s *Store) LatestRequest(instanceID string) (permission.Request, error) {
	return latestRequest(s.db, instanceID)
}

// GetRequest is the record with this id, of either mode, or ErrNotFound.
func (s *Store) GetRequest(id string) (permission.Request, error) {
	return oneRequest(s.db.QueryRow(`SELECT `+requestCols+` FROM permission_requests WHERE id = ?`, id))
}

// ListRequests returns the records of an instance, of either mode, newest
// first. limit <= 0 means all. Records that cannot be read are in the list too,
// with only their id, instance, mode and state; the error then names each, and
// the list is good beside it.
func (s *Store) ListRequests(instanceID string, limit int) ([]permission.Request, error) {
	if limit <= 0 {
		limit = -1 // SQLite: no limit
	}
	return s.requests(`WHERE instance_id = ? ORDER BY rowid DESC LIMIT ?`, instanceID, limit)
}

// DueRequests returns the records, of either mode, that are still approved but
// past their end at now, oldest first. They allow nothing any more; the caller
// moves them to ended. Records that cannot be read come as in ListRequests, so
// one of them does not keep the others from being ended.
func (s *Store) DueRequests(now time.Time) ([]permission.Request, error) {
	return s.requests(`WHERE state = 'approved' AND ends_at <> 0 AND ends_at <= ? ORDER BY rowid`, now.Unix())
}

func (s *Store) requests(where string, args ...any) ([]permission.Request, error) {
	rows, err := s.db.Query(`SELECT `+requestCols+` FROM permission_requests `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []permission.Request
	var damaged []error
	for rows.Next() {
		r, err := scanRequest(rows)
		if err != nil {
			damaged = append(damaged, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, errors.Join(damaged...)
}

// Replacement is one new record of ReplaceRequests: LatestID is the newest
// reusable record the caller saw ("" for none), Old the state that record gets
// if it is still live (void, ended or stopped), Request the new live one.
type Replacement struct {
	InstanceID, LatestID string
	Old                  permission.State
	Request              permission.Request
	// TakeTrials makes the trial runs of LatestID count as trials of Request,
	// which is in trial for the same needs as LatestID was. With LatestID "" they
	// are those of a CuliBox that kept no records.
	TakeTrials bool
	// Idle refuses with ErrBusy while a run of the instance is running: it was
	// claimed under LatestID, and would get no credential any more.
	Idle bool
}

// ReplaceRequest makes r the live record of the instance, only while latestID
// is still its newest reusable record ("" when it has none): ErrRequestChanged
// otherwise. A live one becomes old; one that ended or was stopped stays as it
// is. r is for the needs the instance is confirmed with. An approved r needs the
// instance to be on and approved for them on the same trial run
// (ErrRequestChanged); an r in trial clears that approval. ErrNotFound for an
// unknown instance. One write.
//
// latestID says which record the caller saw, not which state it was in then. So
// the caller holds one lock from reading the record to this write (the apps
// service its mutex), as every writer of records does; SetConfirmed has the same
// rule.
func (s *Store) ReplaceRequest(instanceID, latestID string, old permission.State, r permission.Request) error {
	return s.ReplaceRequests([]Replacement{{InstanceID: instanceID, LatestID: latestID, Old: old, Request: r}})
}

// ReplaceRequests is ReplaceRequest for many instances in one write: when one
// of them fails, none changes.
func (s *Store) ReplaceRequests(rs []Replacement) error {
	return mapWrite(s.tx(func(tx *sql.Tx) error {
		for _, p := range rs {
			if err := s.replaceRequest(tx, p); err != nil {
				return err
			}
		}
		return nil
	}))
}

func (s *Store) replaceRequest(tx *sql.Tx, p Replacement) error {
	in, err := getInstance(tx, p.InstanceID)
	if err != nil {
		return err
	}
	// The id and the state only: a damaged record can be replaced too.
	var latest string
	var state permission.State
	if err := tx.QueryRow(`SELECT id, state FROM permission_requests WHERE instance_id = ? AND mode = 'reusable' ORDER BY rowid DESC LIMIT 1`,
		in.ID).Scan(&latest, &state); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if latest != p.LatestID {
		return ErrRequestChanged
	}
	if p.Request.NeedsHash != in.NeedsHash {
		return fmt.Errorf("%w: the app is confirmed for other needs than this record", ErrRequestChanged)
	}
	if p.Idle {
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM runs WHERE instance_id = ? AND state = ?`, in.ID, StateRunning).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrBusy
		}
	}
	if p.TakeTrials {
		var hash string
		if latest != "" {
			if err := tx.QueryRow(`SELECT needs_hash FROM permission_requests WHERE id = ?`, latest).Scan(&hash); err != nil {
				return err
			}
		}
		if p.Request.State != permission.Trial || (latest != "" && (state != permission.Trial || hash != p.Request.NeedsHash)) {
			return fmt.Errorf("%w: its trials are not trials of the new record", ErrRequestChanged)
		}
		if _, err := tx.Exec(`UPDATE runs SET request_id = ? WHERE instance_id = ? AND trigger = ? AND request_id = ? AND needs_hash = ?`,
			p.Request.ID, in.ID, TriggerTrial, latest, p.Request.NeedsHash); err != nil {
			return err
		}
	}
	old := permission.State("")
	if state == permission.Trial || state == permission.Approved {
		old = p.Old
		if err := closeLive(tx, in.ID, old); err != nil {
			return err
		}
	}
	if err := s.insertLive(tx, in, p.Request); err != nil {
		return err
	}
	return settleApproval(tx, in.ID, old, &p.Request)
}

// moves are the states MoveRequest may bring a record to. None of them gives
// power: a trial is approved by ApproveTrial, and a closed record stays closed.
var moves = map[permission.Mode]map[permission.State][]permission.State{
	permission.Reusable: {
		permission.Trial:    {permission.Void, permission.Ended, permission.Stopped},
		permission.Approved: {permission.Void, permission.Ended, permission.Stopped},
	},
	permission.SingleUse: {
		permission.Waiting:  {permission.Void, permission.Ended, permission.Stopped, permission.Refused},
		permission.Approved: {permission.Used, permission.Void, permission.Ended, permission.Stopped},
	},
}

// MoveRequest brings the record from one state to another, only while it is
// still in from, and reports whether it did; an unknown id is (false, nil). A
// move that is not in moves is an error. A reusable record that becomes void
// clears the instance's approval in the same write. at is kept as the time of
// use of a single-use record; for every other move the audit row has the time.
func (s *Store) MoveRequest(id string, from, to permission.State, at time.Time) (bool, error) {
	var done bool
	err := s.tx(func(tx *sql.Tx) error {
		done = false
		var mode permission.Mode
		var state permission.State
		var instance string
		switch err := tx.QueryRow(`SELECT mode, state, instance_id FROM permission_requests WHERE id = ?`, id).Scan(&mode, &state, &instance); {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil:
			return err
		}
		if !slices.Contains(moves[mode][from], to) {
			return fmt.Errorf("apps store: a %s approval record does not go from %q to %q", mode, from, to)
		}
		if state != from {
			return nil
		}
		used := int64(0)
		if to == permission.Used {
			used = toSec(at)
		}
		if _, err := tx.Exec(`UPDATE permission_requests SET state = ?, used_at = ? WHERE id = ?`, to, used, id); err != nil {
			return err
		}
		if mode == permission.Reusable {
			if err := settleApproval(tx, instance, to, nil); err != nil {
				return err
			}
		}
		done = true
		return nil
	})
	return done && err == nil, err
}

// ApproveTrial approves the instance and its record in trial in one write, and
// reports whether it did: the instance is still at version with needs hash
// hash and not waiting for a reconfirm, and its live record is in trial for
// that hash. Anything else changed since the caller checked is (false, nil), as
// is an unknown id. The days of the record's term start at at.
func (s *Store) ApproveTrial(instanceID, version, hash, trialRun string, by, where string, at time.Time) (bool, error) {
	if hash == "" || trialRun == "" {
		return false, nil
	}
	var done bool
	err := s.tx(func(tx *sql.Tx) error {
		done = false
		r, err := latestRequest(tx, instanceID)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if r.State != permission.Trial || r.NeedsHash != hash {
			return nil
		}
		r.State, r.TrialRun, r.ApprovedBy, r.ApprovedWhere = permission.Approved, trialRun, by, where
		r.ApprovedAt, r.StartsAt, r.EndsAt = at, at, r.Term.End(at)
		if err := r.Usable(false, at); err != nil {
			return fmt.Errorf("apps store: the approval could never be used: %w", err)
		}
		ok, err := setApproval(tx, instanceID, version, hash, trialRun)
		if err != nil || !ok {
			return err
		}
		if _, err := tx.Exec(`UPDATE permission_requests SET state = ?, trial_run = ?, approved_by = ?, approved_where = ?,
  approved_at = ?, starts_at = ?, ends_at = ? WHERE id = ?`,
			r.State, r.TrialRun, r.ApprovedBy, r.ApprovedWhere, toSec(r.ApprovedAt), toSec(r.StartsAt), toSec(r.EndsAt), r.ID); err != nil {
			return err
		}
		done = true
		return nil
	})
	return done && err == nil, err
}

// moveReads brings the approved record of in to the needs hash and the power of
// an app update that asks for the same or less. in is the instance before that
// update, which carries in's approval to hash in the same write. The record must
// be on the trial run in is approved on and inside its dates (ErrRequestChanged),
// and cover p (permission.ErrOtherPower): another account, identity or narrowing
// is no update. The record's own needs hash may be behind: an earlier CuliBox
// moves the instance's hashes with an update and does not know the record.
func (s *Store) moveReads(tx *sql.Tx, in Instance, hash string, p permission.Power) error {
	r, err := latestRequest(tx, in.ID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if err != nil || r.Usable(false, s.now()) != nil || in.ApprovedHash == "" || in.ApprovedHash != in.NeedsHash ||
		r.TrialRun != in.ApprovedTrialRun {
		return fmt.Errorf("%w: there is no approved record to keep", ErrRequestChanged)
	}
	if hash == "" {
		return errors.New("apps store: an approval record needs the hash of what was shown")
	}
	if ok, why := permission.Covers(r.Power, p); !ok {
		return fmt.Errorf("%w: %s", permission.ErrOtherPower, why)
	}
	power, err := powerText(p)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE permission_requests SET needs_hash = ?, power = ? WHERE id = ?`, hash, power, r.ID)
	return err
}

// ClaimRefusal is why ClaimRun would refuse r for its approval now, nil when it
// would not: the same rule, asked ahead, before anything is started for a run that
// cannot be claimed. in is the instance as the caller read it. ClaimRun still has
// the last word.
func (s *Store) ClaimRefusal(in Instance, r Run) error {
	_, err := s.claimRequest(s.db, in, r)
	return err
}

// claimRequest is the record's part of the claim: the id of the record that
// lets r run now, or why none does. in is the instance as the claim's own
// transaction reads it.
//
// The record is asked first, so an approval that ended says so. Then the
// instance's approval and the needs the run starts under must agree with it.
func (s *Store) claimRequest(q querier, in Instance, r Run) (string, error) {
	req, err := latestRequest(q, in.ID)
	if errors.Is(err, ErrNotFound) {
		return "", ErrNoRequest
	}
	if err != nil {
		return "", err
	}
	if req.Power.Format == "" {
		return "", ErrNotApproved // it does not say what it allows
	}
	trial := r.Trigger == TriggerTrial
	// A trial of an approved app is one whose project changed since: it runs
	// under other needs than the approved ones, and its first step pauses the
	// app. It needs an approval that did not end.
	drifted := trial && req.State == permission.Approved
	if err := req.Usable(trial && !drifted, s.now()); errors.Is(err, permission.ErrNotApproved) {
		return "", ErrNotApproved
	} else if err != nil {
		return "", err
	}
	if err := ApprovalRefusal(r.Trigger, r.NeedsHash, in.ApprovedHash, in.NeedsHash); err != nil {
		return "", err
	}
	// An earlier CuliBox changes the instance and does not know the record: one
	// that still says approved counts only while the instance holds that very
	// approval, for a drifted trial as for any run.
	if req.State == permission.Approved && (in.ApprovedHash != in.NeedsHash || req.NeedsHash != in.ApprovedHash ||
		req.TrialRun != in.ApprovedTrialRun) {
		return "", ErrNotApproved
	}
	if same := req.NeedsHash == r.NeedsHash; same == drifted {
		return "", ErrNotApproved
	}
	return req.ID, nil
}

// requestConflict says whether a unique failure is a second live record.
func requestConflict(msg string) bool {
	return strings.Contains(msg, "permission_requests.instance_id")
}

// NarrowRequest notes that the credentials of connection are limited to the
// actions of the task from now on, in the live reusable record id: its
// not_narrowed target becomes per_task. Everything else of the record stays, so
// the run it was claimed for goes on. It reports whether it changed something;
// an unknown id, a closed record and a connection that is narrowed already are
// (false, nil).
func (s *Store) NarrowRequest(id, connection string) (bool, error) {
	var done bool
	err := s.tx(func(tx *sql.Tx) error {
		done = false
		r, err := oneRequest(tx.QueryRow(`SELECT `+requestCols+` FROM permission_requests WHERE id = ? AND `+liveRequest, id))
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		for i := range r.Power.Targets {
			if t := &r.Power.Targets[i]; t.Connection == connection && t.NarrowedBy == permission.NotNarrowed {
				t.NarrowedBy, done = permission.PerTask, true
			}
		}
		if !done {
			return nil
		}
		power, err := powerText(r.Power)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE permission_requests SET power = ? WHERE id = ?`, power, r.ID)
		return err
	})
	return done && err == nil, err
}

// ---- write requests ----
//
// A single-use record is one change of an app, not its approval: an instance
// may have several, and none of them touches approved_hash. Whether a write may
// happen is always decided inside the write that says so, never before it.
//
// record, where a function takes one, writes the audit row. It runs as the last
// step of the write: when it fails nothing changes, and what is refused never
// gets there. Should the commit fail after it, there is a row too many and
// nothing was given. It must not write to this store. key is the key of the
// prints (permission.Print).
//
// The limits:
//
// An earlier CuliBox knows no write requests. When one of them turns
// the app off and on again between the approval and its use, no column of the
// instance tells, and the approval is still good, for at most the 24 hours it
// had. No released CuliBox has an app that makes changes.
//
// An end counts from the first time it is seen, and is seen while CuliBox runs.
// When the time of an approved request runs out while CuliBox is closed, and the
// clock is set back before it starts again, the request is good once more until
// the clock reaches its end.
//
// The audit log does not wait for the disk, and this store does for a write
// request. After a power cut the row of an ask or a yes may be missing; the row of
// the use names who approved it. The row of a use or of a close is written again
// from its mark (rowDue), unless the power went when the mark was already gone
// from the disk and the row was not yet on it: nobody orders those two writes.

// openWrites is the condition of the permission_requests_open_writes index.
const openWrites = `mode = 'single_use' AND state IN ('waiting', 'approved')`

// errWaitForDisk: the transaction voids a write request and has to be done by
// durableTx.
var errWaitForDisk = errors.New("apps store: this write has to wait for the disk")

// keepWrites runs fn and voids every open write request whose instance is not as
// the request needs it any more. It looks at the instances and not at what fn
// did, so no function that turns an app off, pauses it or confirms it for
// something else can forget to. It looks before fn too: an earlier CuliBox may
// have turned an app off, and fn turns it on again.
//
// Unless durable, it gives errWaitForDisk when it closed one.
func keepWrites(tx *sql.Tx, durable bool, fn func(*sql.Tx) error) error {
	was, err := countOpenWrites(tx)
	if err != nil {
		return err
	}
	if was == 0 { // so it is for nearly every write; fn adds none
		return fn(tx)
	}
	if err := voidStale(tx); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := voidStale(tx); err != nil {
		return err
	}
	now, err := countOpenWrites(tx)
	if err == nil && now < was && !durable {
		err = errWaitForDisk
	}
	return err
}

func countOpenWrites(q querier) (n int, err error) {
	err = q.QueryRow(`SELECT COUNT(*) FROM permission_requests WHERE ` + openWrites).Scan(&n)
	return n, err
}

// voidStale voids every open write request for whose instance appAllows would
// say no.
func voidStale(tx *sql.Tx) error {
	return voidOpen(tx, `COALESCE((SELECT CASE WHEN i.enabled = 0 THEN 'the app was turned off'
    WHEN i.paused <> '' THEN 'the app was paused'
    ELSE 'the app was confirmed for something else' END
  FROM instances i WHERE i.id = instance_id), 'the app is gone')`,
		`(needs_hash = '' OR NOT EXISTS (SELECT 1 FROM instances i WHERE i.id = instance_id
    AND i.enabled = 1 AND i.paused = '' AND i.needs_hash = permission_requests.needs_hash))`)
}

// voidOpen voids the open write requests that fit where. why and where are SQL.
func voidOpen(tx *sql.Tx, why, where string, args ...any) error {
	_, err := closeOpen(tx, `'void'`, `''`, why, where, args...)
	return err
}

// closeOpen closes the open write requests that fit where, each marked for its
// audit row, and reports whether there was one. It needs nothing else of them to
// be readable, so a damaged one is closed too. All the texts are SQL.
func closeOpen(tx *sql.Tx, to, actor, why, where string, args ...any) (bool, error) {
	res, err := tx.Exec(`UPDATE permission_requests SET state = `+to+`, `+rowDue(actor, why)+`
  WHERE `+openWrites+` AND `+where, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// rowDue is the part of an UPDATE that marks a write request: its audit row is
// not known to be written (UnrecordedWrites). The mark is set in the write that
// closes or uses the request and lives in extra, whatever is in there. actor and
// why are SQL.
func rowDue(actor, why string) string {
	return `extra = json_set(
  CASE WHEN json_valid(extra) THEN CASE json_type(extra) WHEN 'object' THEN extra ELSE '{}' END ELSE '{}' END,
  '$.row_due', json_object('actor', ` + actor + `, 'why', ` + why + `))`
}

// UnrecordedWrite is a write request that is closed or used and may have no
// audit row about that.
type UnrecordedWrite struct {
	permission.Request        // its id, project, app, instance, mode and state
	Actor, Why         string // "" when it was CuliBox itself, or there is nothing to say
}

// UnrecordedWrites are the write requests that were closed or used, by whatever
// function, and are not noted by WriteRecorded since, oldest first. So a row that
// could not be written, or a stop in between, only delays it.
func (s *Store) UnrecordedWrites() ([]UnrecordedWrite, error) {
	if s.ReadOnly() {
		return nil, nil // nothing here was closed by this CuliBox
	}
	// An earlier CuliBox may have turned an app off, and nothing was written since.
	if n, err := countOpenWrites(s.db); err != nil {
		return nil, err
	} else if n > 0 {
		if err := s.tx(func(*sql.Tx) error { return nil }); err != nil {
			return nil, err
		}
	}
	rows, err := s.db.Query(`SELECT id, project, app, instance_id, mode, state,
    COALESCE(json_extract(extra, '$.row_due.actor'), ''), COALESCE(json_extract(extra, '$.row_due.why'), '')
  FROM permission_requests WHERE mode = 'single_use' AND state NOT IN ('waiting', 'approved')
    AND CASE WHEN json_valid(extra) THEN json_type(extra, '$.row_due') END IS NOT NULL ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UnrecordedWrite
	for rows.Next() {
		var v UnrecordedWrite
		if err := rows.Scan(&v.ID, &v.Project, &v.App, &v.InstanceID, &v.Mode, &v.State, &v.Actor, &v.Why); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// WriteRecorded notes that the audit row of a closed or used write request is
// written. On purpose it does not wait for the disk: the audit log does not
// either, and a power cut that takes the row should take this note too.
func (s *Store) WriteRecorded(id string) error {
	return s.tx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE permission_requests SET extra = json_remove(extra, '$.row_due')
  WHERE id = ? AND mode = 'single_use' AND json_valid(extra)`, id)
		return err
	})
}

// durableTx is tx for what must still be so after a power cut: the commit is on
// disk when it returns. The store's other writes may lose the last ones then,
// which is harmless for them, but a used request would be good once more.
func (s *Store) durableTx(fn func(*sql.Tx) error) error {
	ctx := context.Background()
	if err := s.writable(); err != nil {
		return err
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	// fullfsync is for macOS, where a plain fsync stops at the drive's cache;
	// elsewhere it does nothing.
	if _, err := conn.ExecContext(ctx, `PRAGMA synchronous=FULL; PRAGMA fullfsync=ON`); err != nil {
		return err
	}
	defer conn.ExecContext(ctx, `PRAGMA synchronous=NORMAL; PRAGMA fullfsync=OFF`) //nolint:errcheck // Open's setting; the other one is only slower
	tx, err := conn.BeginTx(ctx, nil)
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
	tighten(s.path)
	return nil
}

// getWrite is the single-use record with this id. The id of an app's own
// approval is ErrNotFound: that one is never carried out, decided or voided as
// a write.
func getWrite(q querier, id string) (permission.Request, error) {
	return oneRequest(q.QueryRow(`SELECT `+requestCols+` FROM permission_requests WHERE id = ? AND mode = 'single_use'`, id))
}

// appAllows is nil while the instance of r is on, not paused for any reason
// (ErrNotRunnable), and confirmed for the needs r was asked under
// (ErrOtherNeeds).
func appAllows(q querier, r permission.Request) error {
	in, err := getInstance(q, r.InstanceID)
	if err != nil {
		return err
	}
	if !in.Enabled || in.Paused != "" {
		return ErrNotRunnable
	}
	if r.NeedsHash == "" || r.NeedsHash != in.NeedsHash {
		return ErrOtherNeeds
	}
	return nil
}

// InsertWrite adds r, a request for one change that waits for a decision. It
// names the change with valid prints, one of them of its power, and has no term,
// dates or approver: the store sets the time it was asked, and only ApproveWrite
// the rest. ErrNotRunnable while its instance is off or paused, ErrOtherNeeds
// when that is confirmed for other needs than r says.
func (s *Store) InsertWrite(key []byte, r permission.Request, record func() error) error {
	switch {
	case r.ID == "" || r.Mode != permission.SingleUse || r.State != permission.Waiting:
		return errors.New("apps store: a write request starts waiting, with an id, and is used once")
	case r.Term != "" || r.ApprovedBy != "" || r.ApprovedWhere != "" || !r.ApprovedAt.IsZero() || !r.StartsAt.IsZero() ||
		!r.EndsAt.IsZero() || !r.UsedAt.IsZero():
		return errors.New("apps store: a write request is not approved, and has no dates, before it is decided")
	case r.Bound == nil:
		return fmt.Errorf("%w: the request is bound to nothing", permission.ErrBadBinding)
	}
	if err := r.Bound.Named(); err != nil {
		return err
	}
	if err := r.Bound.Matches(r.Bound.Prints); err != nil {
		return err
	}
	if err := r.PowerPrinted(key); err != nil {
		return err
	}
	// A power that does not even cover itself names something unknown.
	if ok, why := permission.Covers(r.Power, r.Power); !ok {
		return fmt.Errorf("apps store: the power of the write request could never be given: %s", why)
	}
	return mapWrite(s.durableTx(func(tx *sql.Tx) error {
		in, err := getInstance(tx, r.InstanceID)
		if err != nil {
			return err
		}
		if r.Project != in.Project || r.App != in.App {
			return errors.New("apps store: the write request is for another app")
		}
		if err := appAllows(tx, r); err != nil {
			return err
		}
		r.CreatedAt = s.now()
		if err := insertRequest(tx, r); err != nil {
			return err
		}
		return record()
	}))
}

// ApproveWrite stores the yes d to a request that waits (ErrRequestChanged when
// it does not any more), given at the place where. It must be about exactly that
// change and dated between the request and now. It is good for one use within a
// day of it, and is stored only with its audit row, while the instance is as
// InsertWrite wants it and the power is the one that was asked for.
func (s *Store) ApproveWrite(key []byte, d permission.Decision, where string, record func(permission.Request) error) (permission.Request, error) {
	var out permission.Request
	err := s.durableTx(func(tx *sql.Tx) error {
		r, err := getWrite(tx, d.RequestID)
		if err != nil {
			return err
		}
		if r.State != permission.Waiting {
			return ErrRequestChanged
		}
		now := s.now()
		if err := d.Fits(r, now); err != nil {
			return err
		}
		if err := r.PowerPrinted(key); err != nil {
			return err
		}
		if err := appAllows(tx, r); err != nil {
			return err
		}
		// In whole seconds, as they are stored.
		at := time.Unix(d.At.Unix(), 0)
		r.State, r.ApprovedBy, r.ApprovedWhere = permission.Approved, d.By, where
		r.ApprovedAt, r.StartsAt, r.EndsAt = at, at, permission.WriteEnd(at)
		if err := r.Redeemable(now); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE permission_requests SET state = ?, approved_by = ?, approved_where = ?,
  approved_at = ?, starts_at = ?, ends_at = ? WHERE id = ?`,
			r.State, r.ApprovedBy, r.ApprovedWhere, toSec(r.ApprovedAt), toSec(r.StartsAt), toSec(r.EndsAt), r.ID); err != nil {
			return err
		}
		out = r
		return record(r)
	})
	if err != nil {
		return permission.Request{}, err
	}
	return out, nil
}

// WriteReady is the write request with this id when it could be carried out
// now, or why it could not. It promises nothing for later: RedeemWrite asks
// everything again. It closes a request as RedeemWrite does.
func (s *Store) WriteReady(key []byte, id string) (permission.Request, error) {
	return s.spendWrite(key, id, nil, nil)
}

// RedeemWrite spends the one use of an approved write request. In one write it
// reads the state, the dates, the instance, the power and the prints, compares
// the prints with live, those of what is about to be done, and marks the request
// used. Only a nil error gives the request back with its power. record has written
// the audit row then, and the caller notes that (WriteRecorded).
//
// A request that can never be good again is closed at once, or it would come
// back when the clock is set back or the app turned on again: ended when its
// time is over, void when the instance is off, paused or confirmed for other
// needs, and when the power or live is not what was approved. Then it returns
// the reason, and the record in that state without a power; the caller writes
// its audit row from UnrecordedWrites.
func (s *Store) RedeemWrite(key []byte, id string, live permission.Fingerprints, record func(permission.Request) error) (permission.Request, error) {
	return s.spendWrite(key, id, &live, record)
}

// spendWrite is RedeemWrite, and with live nil WriteReady.
func (s *Store) spendWrite(key []byte, id string, live *permission.Fingerprints, record func(permission.Request) error) (permission.Request, error) {
	var out permission.Request
	var refused error
	err := s.durableTx(func(tx *sql.Tx) error {
		r, err := getWrite(tx, id)
		if err != nil {
			return err
		}
		now := s.now()
		refused = r.Redeemable(now)
		if refused == nil {
			refused = appAllows(tx, r)
		}
		if refused == nil {
			refused = r.PowerPrinted(key)
		}
		if refused == nil && live != nil {
			refused = r.Bound.Matches(*live)
		}
		if refused != nil {
			to := permission.State("")
			switch {
			case r.State != permission.Approved: // closed already, or not decided
			case errors.Is(refused, permission.ErrEnded):
				to = permission.Ended
			case errors.Is(refused, ErrNotRunnable), errors.Is(refused, ErrOtherNeeds), errors.Is(refused, permission.ErrOtherPlan):
				to = permission.Void
			}
			if to == "" {
				return refused
			}
			out = permission.Request{ID: r.ID, Project: r.Project, App: r.App, InstanceID: r.InstanceID, Mode: r.Mode, State: to}
			why := refused.Error()
			if errors.Is(refused, ErrNotRunnable) {
				why = "the app was off or paused"
			}
			_, err := closeOpen(tx, `'`+string(to)+`'`, `''`, `?`, `id = ?`, strings.ToValidUTF8(why, "?"), r.ID)
			return err
		}
		if live == nil {
			out = r
			return nil
		}
		r.State, r.UsedAt = permission.Used, now
		if _, err := tx.Exec(`UPDATE permission_requests SET state = ?, used_at = ?, `+rowDue(`''`, `''`)+` WHERE id = ?`, r.State, toSec(r.UsedAt), r.ID); err != nil {
			return err
		}
		out = r
		return record(r)
	})
	if err != nil {
		return permission.Request{}, err
	}
	return out, refused
}

// VoidWrite voids a write request that waits or is approved and not used, and
// reports whether it did. by and why are for its audit row, which the caller
// writes from UnrecordedWrites. One that is closed already stays as it is
// (false), with permission.ErrUsed when it was used: that change was let go.
// ErrNotFound for an unknown id.
func (s *Store) VoidWrite(id, by, why string) (bool, error) {
	return s.closeWrite(id, `'void'`, by, why)
}

// RefuseWrite is a person's no: VoidWrite, but a request that still waits
// becomes refused.
func (s *Store) RefuseWrite(id, by, why string) (bool, error) {
	return s.closeWrite(id, `CASE state WHEN 'waiting' THEN 'refused' ELSE 'void' END`, by, why)
}

// EndWrite ends an approved write request that nobody used, as VoidWrite does.
// The caller read that its time is over (DueRequests).
func (s *Store) EndWrite(id, why string) (bool, error) {
	return s.closeWrite(id, `'ended'`, "", why)
}

func (s *Store) closeWrite(id, to, by, why string) (closed bool, err error) {
	err = s.durableTx(func(tx *sql.Tx) error {
		// Text that is not UTF-8 would make a mark nobody can read.
		by, why := strings.ToValidUTF8(by, "?"), strings.ToValidUTF8(why, "?")
		if closed, err = closeOpen(tx, to, `?`, `?`, `id = ?`, by, why, id); err != nil || closed {
			return err
		}
		var state permission.State
		if err := tx.QueryRow(`SELECT state FROM permission_requests WHERE id = ? AND mode = 'single_use'`, id).Scan(&state); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if state == permission.Used {
			return permission.ErrUsed
		}
		return nil
	})
	return closed && err == nil, err
}
