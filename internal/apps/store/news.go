package store

import "time"

// News is one thing an app that is on has to tell its person: a run that
// ended, or an approval whose time is over. It holds no word of an app's.
type News struct {
	InstanceID, Project, App string
	// RunID and State (succeeded or failed) are the run's, RequestID is the
	// approval's. One of the two ids is "".
	RunID, State string
	RequestID    string
	At           time.Time // when the run ended, or when the approval did
}

// newsRunAge is how long before since a run may have started and still be
// looked at. A run takes less than a day, but one that a stopped CuliBox cut
// off ends only when CuliBox starts again.
const newsRunAge = 30 * 24 * time.Hour

// newsQuery reads the few instances first (CROSS JOIN keeps that order), then
// for each only the newest runs and the newest approval, both by an index.
const newsQuery = `SELECT i.id, i.project, i.app, r.id, r.state, '', r.ended_at
  FROM instances i CROSS JOIN runs r ON r.instance_id = i.id AND r.created_at >= ?
  WHERE i.enabled = 1 AND r.trigger <> 'trial' AND r.state IN ('succeeded', 'failed') AND r.ended_at > ? AND r.ended_at <= ?
UNION ALL
SELECT i.id, i.project, i.app, '', '', p.id, p.ends_at
  FROM instances i CROSS JOIN permission_requests p ON p.rowid =
    (SELECT MAX(n.rowid) FROM permission_requests n WHERE n.instance_id = i.id AND n.mode = 'reusable')
  WHERE i.enabled = 1 AND p.state IN ('approved', 'ended') AND p.ends_at > ? AND p.ends_at <= ?
ORDER BY 7, 4, 6`

// ListNews returns what happened after since, up to now, in the apps that are
// on, oldest first: the runs that ended, but no trial and no skipped slot, and
// the approvals whose end passed. An approval that was replaced or that the
// person stopped is not one of them, and one is told as soon as its end is
// past, also before its record is moved to ended. It is one query over
// indexes, made to be asked every few seconds.
func (s *Store) ListNews(since, now time.Time) ([]News, error) {
	from, to := since.Unix(), now.Unix()
	rows, err := s.db.Query(newsQuery, since.Add(-newsRunAge).Unix(), from, to, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []News
	for rows.Next() {
		var n News
		var at int64
		if err := rows.Scan(&n.InstanceID, &n.Project, &n.App, &n.RunID, &n.State, &n.RequestID, &at); err != nil {
			return nil, err
		}
		n.At = time.Unix(at, 0)
		out = append(out, n)
	}
	return out, rows.Err()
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
