package store

import (
	"database/sql"
	"strings"
	"time"
)

// MaxKeptRuns is how many runs of one instance keep their folder (runs.kept):
// a year of weekly runs. Provisional (spec §7.1: "up to a cap").
const MaxKeptRuns = 52

// feedbackTime is the stored form of Feedback.At: UTC, seconds, fixed width,
// so ORDER BY at sorts by time.
const feedbackTime = "2006-01-02T15:04:05Z"

// Feedback is the person's current answer about one finding of an instance
// (apps phase 2). The finding id is the app's own; the store does not
// interpret Group, Answer or FindingID.
type Feedback struct {
	InstanceID, RunID, FindingID, Group, Answer, Actor string
	At                                                 time.Time
}

// SetFeedback records f as the current answer for (InstanceID, FindingID):
// an earlier answer for the same finding is replaced, so there is one answer
// per finding.
func (s *Store) SetFeedback(f Feedback) error {
	return s.tx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO feedback (instance_id, finding_id, grp, answer, actor, run_id, at)
  VALUES (?, ?, ?, ?, ?, ?, ?)
  ON CONFLICT(instance_id, finding_id) DO UPDATE SET grp = excluded.grp, answer = excluded.answer,
    actor = excluded.actor, run_id = excluded.run_id, at = excluded.at`,
			f.InstanceID, f.FindingID, f.Group, f.Answer, f.Actor, f.RunID, f.At.UTC().Format(feedbackTime))
		return err
	})
}

// FeedbackFor returns up to limit answers of an instance, newest At first
// (ties by finding id, so the order is stable). limit <= 0 returns none.
func (s *Store) FeedbackFor(instanceID string, limit int) ([]Feedback, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT instance_id, finding_id, grp, answer, actor, run_id, at FROM feedback
  WHERE instance_id = ? ORDER BY at DESC, finding_id LIMIT ?`, instanceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Feedback
	for rows.Next() {
		var f Feedback
		var at string
		if err := rows.Scan(&f.InstanceID, &f.FindingID, &f.Group, &f.Answer, &f.Actor, &f.RunID, &at); err != nil {
			return nil, err
		}
		if f.At, err = time.Parse(feedbackTime, at); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Unanswered is how many of these findings of an instance have no answer. ids are
// those of one report: each once, and no more than a report may list.
func (s *Store) Unanswered(instanceID string, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	args := []any{instanceID}
	for _, id := range ids {
		args = append(args, id)
	}
	var answered int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM feedback WHERE instance_id = ? AND finding_id IN (?`+
		strings.Repeat(",?", len(ids)-1)+`)`, args...).Scan(&answered)
	return len(ids) - answered, err
}

// KeepRun marks a run of the instance kept: retention never removes a kept
// run (its folder stays for the report and the feedback buttons). When more
// than max runs of the instance are then kept, the oldest ones (by created_at,
// then id) lose the mark and retention may remove them again. ErrNotFound when
// the instance has no such run.
func (s *Store) KeepRun(instanceID, runID string, max int) error {
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE runs SET kept = 1 WHERE id = ? AND instance_id = ?`, runID, instanceID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrNotFound
		}
		if max < 0 {
			max = 0
		}
		_, err = tx.Exec(`UPDATE runs SET kept = 0 WHERE instance_id = ? AND kept = 1 AND id IN (
  SELECT id FROM runs WHERE instance_id = ? AND kept = 1 ORDER BY created_at DESC, id DESC LIMIT -1 OFFSET ?)`,
			instanceID, instanceID, max)
		return err
	})
}
