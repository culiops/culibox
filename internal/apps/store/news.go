package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/permission"
)

// News is one thing an app that is on has to tell its person: a run that
// ended, or an approval whose time is over. It holds no word of an app's.
type News struct {
	InstanceID, Project, App string
	// RunID and State (succeeded or failed) are the run's, RequestID is the
	// approval's. One of the two ids is "", both for Silent. An app with notify:
	// needs_you also has its slots that wait for a confirm here, State skipped.
	RunID, State string
	RequestID    string
	// At is when the run ended or its slot was skipped, when the approval ended,
	// or, for Silent, when the last full 24 hours were over.
	At time.Time

	// The rest is only set for an app with notify: needs_you.
	NeedsYou int  // the findings this run was the first to report as needing the person
	Again    bool // told already, in a failure or a wait: not to be told
	Silent   bool // no normal run succeeded for 24 hours or more

	// The rest is only set for Silent: the last normal run that succeeded, or the
	// approval when none did, and when the confirmed version runs.
	LastLook  time.Time
	Schedule  manifest.Schedule
	TimeOfDay string // the instance's own "HH:MM"
}

// newsRunAge is how long before since a run may have started and still be
// looked at. A run takes less than a day, but one that a stopped CuliBox cut
// off ends only when CuliBox starts again.
const newsRunAge = 30 * 24 * time.Hour

// silentFor is how long an app that speaks only when something needs the person
// may go without a successful run before that is told, and again after each.
const silentFor = 24 * time.Hour

// newsQuery reads the few instances first (CROSS JOIN keeps that order), then
// for each only the newest runs and the newest approval, both by an index. Its
// last part names every app that is on: one that has not run has no row above
// and may still have something to tell (silent).
const newsQuery = `SELECT i.id, i.project, i.app, r.id, r.state, '', COALESCE(r.ended_at, r.created_at), i.confirmed_needs, i.schedule_hhmm
  FROM instances i CROSS JOIN runs r ON r.instance_id = i.id AND r.created_at >= ?1
  WHERE i.enabled = 1 AND r.trigger <> 'trial' AND (r.state IN ('succeeded', 'failed') AND r.ended_at > ?2 AND r.ended_at <= ?3
    OR r.state = 'skipped' AND r.class = 'skipped_reconfirm' AND r.created_at > ?2 AND r.created_at <= ?3)
UNION ALL
SELECT i.id, i.project, i.app, '', '', p.id, p.ends_at, i.confirmed_needs, i.schedule_hhmm
  FROM instances i CROSS JOIN permission_requests p ON p.rowid =
    (SELECT MAX(n.rowid) FROM permission_requests n WHERE n.instance_id = i.id AND n.mode = 'reusable')
  WHERE i.enabled = 1 AND p.state IN ('approved', 'ended') AND p.ends_at > ?4 AND p.ends_at <= ?5
UNION ALL
SELECT i.id, i.project, i.app, '', '', '', 0, i.confirmed_needs, i.schedule_hhmm FROM instances i WHERE i.enabled = 1
ORDER BY 7, 4, 6`

// The questions below are asked for apps with notify: needs_you only.
const (
	// newsBeforeQuery is the state, class and failed step of the run ?1 and of the
	// row just before it. Left out are trials, and the missed and overlap slots:
	// nothing was tried there, and every catch-up has a missed slot before it. A
	// run that the checks of its findings failed has no failed step. Never the
	// reason: it can hold a program's output.
	newsBeforeQuery = `SELECT r.state, p.state, r.class,
    COALESCE((SELECT s.step FROM steps s WHERE s.run_id = r.id AND s.state = 'failed' ORDER BY s.rowid DESC LIMIT 1), ''),
    p.class,
    COALESCE((SELECT s.step FROM steps s WHERE s.run_id = p.id AND s.state = 'failed' ORDER BY s.rowid DESC LIMIT 1), ''),
    COALESCE(p.ended_at, p.created_at)
  FROM runs r CROSS JOIN runs p ON p.instance_id = r.instance_id AND (p.created_at, p.rowid) < (r.created_at, r.rowid)
  WHERE r.id = ?1 AND p.trigger <> 'trial' AND p.class NOT IN ('skipped_missed', 'skipped_overlap')
  ORDER BY p.created_at DESC, p.rowid DESC LIMIT 1`
	// newsApprovalsQuery is the instance's approval records, newest first.
	newsApprovalsQuery = `SELECT state, approved_at, created_at FROM permission_requests
  WHERE instance_id = ? AND mode = 'reusable' ORDER BY rowid DESC`
	newsNewestQuery = `SELECT class FROM runs WHERE instance_id = ? AND created_at >= ? AND trigger <> 'trial'
  ORDER BY created_at DESC, rowid DESC LIMIT 1`
	// newsRunningQuery finds a run that is going on and started after ?2: one
	// whose end could not be written stays running until CuliBox starts again.
	newsRunningQuery = `SELECT 1 FROM runs WHERE instance_id = ? AND state = 'running' AND created_at > ? LIMIT 1`
	// newsOffQuery is when the instance was last turned off (markOff).
	newsOffQuery     = `SELECT CAST(value AS INTEGER) FROM meta WHERE key = 'off:' || ?`
	newsSuccessQuery = `SELECT COALESCE(ended_at, created_at) FROM runs
  WHERE instance_id = ? AND created_at >= ? AND state = 'succeeded' AND trigger <> 'trial'
  ORDER BY created_at DESC, rowid DESC LIMIT 1`
	// newsFailingQuery finds a failure or a wait in (?3, ?4]: the rows ListNews
	// tells on their own. ?2 only bounds the index.
	newsFailingQuery = `SELECT 1 FROM runs WHERE instance_id = ?1 AND created_at > ?2 AND trigger <> 'trial'
  AND (state = 'failed' OR class = 'skipped_reconfirm')
  AND COALESCE(ended_at, created_at) > ?3 AND COALESCE(ended_at, created_at) <= ?4 LIMIT 1`
)

// ListNews returns what happened after since, up to now, in the apps that are
// on, oldest first: the runs that ended, but no trial and no skipped slot, and
// the approvals whose end passed. An approval that was replaced or that the
// person stopped is not one of them, and one is told as soon as its end is
// past, also before its record is moved to ended. It is asked every few seconds:
// one query over indexes for all apps, and more of them only for an app with
// notify: needs_you.
//
// An app with notify: needs_you also gets what silence would hide: its slots
// that wait for a confirm, and that no run succeeded for 24 hours (Silent). Days
// are the calendar days of now's time zone. Silent is the state as the store has
// it now: whether its schedule had a slot since, and whether that has lasted, is
// the caller's to ask.
func (s *Store) ListNews(since, now time.Time) ([]News, error) {
	rows, err := s.newsRows(since, now)
	if err != nil {
		return nil, err
	}
	var out []News
	for _, r := range rows {
		n := r.News
		app := s.confirmedSays(r)
		speaks := app.needsYou
		switch {
		case n.RunID == "" && n.RequestID == "": // the app itself
			if !speaks {
				continue
			}
			quiet, ok, err := s.silent(n, since, now)
			if err != nil {
				return nil, err
			}
			if ok {
				quiet.Schedule, quiet.TimeOfDay = app.schedule, r.hhmm
				out = append(out, quiet)
			}
			continue
		case n.State == StateSkipped:
			if !speaks {
				continue
			}
			// Before the first approval the person is still setting the app up.
			approved, _, err := s.approvedSince(n.InstanceID)
			if err != nil {
				return nil, err
			}
			if approved.IsZero() {
				continue
			}
			if n.Again, err = s.toldToday(n, now.Location()); err != nil {
				return nil, err
			}
		case speaks && n.State == StateFailed:
			if n.Again, err = s.toldToday(n, now.Location()); err != nil {
				return nil, err
			}
		case speaks && n.State == StateSucceeded:
			if n.NeedsYou, err = s.NewNeedsYou(n.RunID); err != nil {
				return nil, err
			}
		}
		out = append(out, n)
	}
	slices.SortStableFunc(out, func(a, b News) int { return a.At.Compare(b.At) })
	return out, nil
}

// newsRow is one row of newsQuery, with the instance's stored manifest and time
// of day.
type newsRow struct {
	News
	needs, hhmm string
}

// newsRows reads newsQuery whole, so no connection is held while the rows are
// looked at.
func (s *Store) newsRows(since, now time.Time) ([]newsRow, error) {
	from, to := since.Unix(), now.Unix()
	rows, err := s.db.Query(newsQuery, since.Add(-newsRunAge).Unix(), from, to, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []newsRow
	for rows.Next() {
		var n newsRow
		var at int64
		if err := rows.Scan(&n.InstanceID, &n.Project, &n.App, &n.RunID, &n.State, &n.RequestID, &at, &n.needs, &n.hhmm); err != nil {
			return nil, err
		}
		n.At = time.Unix(at, 0)
		out = append(out, n)
	}
	return out, rows.Err()
}

// confirmedKey names one instance's stored manifest by its text.
type confirmedKey struct {
	instance string
	needs    [sha256.Size]byte
}

// confirmedApp is what ListNews needs of a confirmed version's manifest.
type confirmedApp struct {
	needsYou bool // notify: needs_you
	schedule manifest.Schedule
}

// confirmedSays reads the manifest the person confirmed, once for each
// instance and text of it. One that cannot be read is an app like any other.
func (s *Store) confirmedSays(r newsRow) confirmedApp {
	k := confirmedKey{r.InstanceID, sha256.Sum256([]byte(r.needs))}
	if v, ok := s.saidByConfirmed.Load(k); ok {
		return v.(confirmedApp)
	}
	var m struct {
		Notify   string
		Schedule manifest.Schedule
	}
	var c confirmedApp
	if json.Unmarshal([]byte(r.needs), &m) == nil {
		c = confirmedApp{needsYou: m.Notify == manifest.NotifyNeedsYou, schedule: m.Schedule}
	}
	s.saidByConfirmed.Store(k, c)
	return c
}

// toldToday reports whether the row just before this failure or wait is the same
// one, on the same calendar day: then it was told.
func (s *Store) toldToday(n News, zone *time.Location) (bool, error) {
	var state, beforeState, class, step, beforeClass, beforeStep string
	var at int64
	err := s.db.QueryRow(newsBeforeQuery, n.RunID).Scan(&state, &beforeState, &class, &step, &beforeClass, &beforeStep, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	y, m, d := n.At.In(zone).Date()
	by, bm, bd := time.Unix(at, 0).In(zone).Date()
	return state == beforeState && class == beforeClass && step == beforeStep && y == by && m == bm && d == bd, nil
}

// markOff keeps when the instance was turned off, also when no approval record
// is live then to say so. It is a row of meta, which an older CuliBox leaves
// alone.
func (s *Store) markOff(tx *sql.Tx, instanceID string) error {
	_, err := tx.Exec(`INSERT OR REPLACE INTO meta (key, value) VALUES ('off:' || ?, ?)`, instanceID, s.now().Unix())
	return err
}

// markAllOff is markOff for the apps that are off when the store is opened: an
// older CuliBox turns one off and leaves no time of it, so the time is now.
func (s *Store) markAllOff() error {
	return s.tx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO meta (key, value) SELECT 'off:' || id, ? FROM instances WHERE enabled = 0`, s.now().Unix())
		return err
	})
}

// approvedSince is when the instance was last approved, zero when it never was
// or not since the person turned it off. on is the earliest time anything counts
// from after such a turn-off, zero without one.
func (s *Store) approvedSince(instanceID string) (approved, on time.Time, err error) {
	var off int64
	if err := s.db.QueryRow(newsOffQuery, instanceID).Scan(&off); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return approved, on, err
	}
	rows, err := s.db.Query(newsApprovalsQuery, instanceID)
	if err != nil {
		return approved, on, err
	}
	defer rows.Close()
	var first int64 // the oldest record since the stop
	for rows.Next() {
		var state permission.State
		var at, created int64
		if err := rows.Scan(&state, &at, &created); err != nil {
			return approved, on, err
		}
		// A stopped record is what an older CuliBox leaves of a turn-off.
		if state == permission.Stopped {
			on = fromSec(first)
			break
		}
		first = created
		if approved.IsZero() && at > off {
			approved = fromSec(at)
		}
	}
	if off > 0 && off >= toSec(on) {
		on = fromSec(off + 1)
	}
	return approved, on, rows.Err()
}

// silent is the news that no normal run of the app succeeded for one or more full
// 24 hours since the last that did, or since its approval when none did. Not
// while the box VM is off by the person's hand, nor while a run of the last 24
// hours is going on. It is Again when a failure or a wait was told in the 24 hours of this news.
func (s *Store) silent(n News, since, now time.Time) (News, bool, error) {
	approved, on, err := s.approvedSince(n.InstanceID)
	if err != nil || approved.IsZero() {
		return News{}, false, err
	}
	var class string
	err = s.db.QueryRow(newsNewestQuery, n.InstanceID, toSec(on)).Scan(&class)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return News{}, false, err
	}
	if class == ClassSkippedVMOff {
		return News{}, false, nil
	}
	var one int
	switch err := s.db.QueryRow(newsRunningQuery, n.InstanceID, now.Add(-silentFor).Unix()).Scan(&one); {
	case err == nil:
		return News{}, false, nil
	case !errors.Is(err, sql.ErrNoRows):
		return News{}, false, err
	}
	last := approved
	var ok int64
	switch err := s.db.QueryRow(newsSuccessQuery, n.InstanceID, toSec(on)).Scan(&ok); {
	case err == nil:
		last = time.Unix(ok, 0)
	case !errors.Is(err, sql.ErrNoRows):
		return News{}, false, err
	}
	full := now.Sub(last) / silentFor
	at := last.Add(full * silentFor)
	if full < 1 || !at.After(since) {
		return News{}, false, nil
	}
	// From 24 hours before at, up to now: this news is told some time after at,
	// and a failure told before that counts. Rows only come, so the answer never
	// turns back from Again while this is the news.
	from := at.Add(-silentFor)
	switch err := s.db.QueryRow(newsFailingQuery, n.InstanceID, from.Add(-newsRunAge).Unix(), from.Unix(), now.Unix()).Scan(&one); {
	case err == nil:
		n.Again = true
	case !errors.Is(err, sql.ErrNoRows):
		return News{}, false, err
	}
	n.At, n.Silent, n.LastLook = at, true, last
	return n, true, nil
}

// CutOff reports whether the run ended because CuliBox stopped during it.
func (r Run) CutOff() bool { return r.Class == ClassCrash && r.Reason == crashReason }

// AppsOn returns the names of the apps that are on in the project, sorted.
func (s *Store) AppsOn(project string) ([]string, error) {
	rows, err := s.db.Query(`SELECT app FROM instances WHERE project = ? AND enabled = 1 ORDER BY app`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var app string
		if err := rows.Scan(&app); err != nil {
			return nil, err
		}
		out = append(out, app)
	}
	return out, rows.Err()
}
