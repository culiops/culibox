package store

import (
	"database/sql"
	"time"
)

// toldFor is how long a finding that no run reports is still remembered.
const toldFor = 90 * 24 * time.Hour

// NoteNeedsYou records the findings run runID of the instance says need the
// person. An id is already known when the run that noted it succeeded or was a
// trial: then only the time it was seen moves. Otherwise this run takes it over,
// so a run that was cut off in between hides nothing. An id not seen for 90 days
// is forgotten.
func (s *Store) NoteNeedsYou(instanceID, runID string, ids []string, now time.Time) error {
	return s.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM told_findings WHERE instance_id = ? AND seen_at <= ?`,
			instanceID, now.Add(-toldFor).Unix()); err != nil {
			return err
		}
		for _, id := range ids {
			if _, err := tx.Exec(`INSERT INTO told_findings (instance_id, finding_id, run_id, seen_at) VALUES (?,?,?,?)
  ON CONFLICT(instance_id, finding_id) DO UPDATE SET seen_at = excluded.seen_at,
  run_id = CASE WHEN EXISTS (SELECT 1 FROM runs r WHERE r.id = told_findings.run_id AND (r.state = ? OR r.trigger = ?))
    THEN told_findings.run_id ELSE excluded.run_id END`,
				instanceID, id, runID, now.Unix(), StateSucceeded, TriggerTrial); err != nil {
				return err
			}
		}
		return nil
	})
}

// NewNeedsYou is how many findings run runID was the first to report as needing
// the person.
func (s *Store) NewNeedsYou(runID string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM told_findings WHERE run_id = ?`, runID).Scan(&n)
	return n, err
}
