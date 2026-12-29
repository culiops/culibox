package store

import (
	"database/sql"
	"errors"
	"time"
)

// MaxKeptChanges is how many writes of one instance that were not undone keep the old copy, the newest first: apps.db
// would else grow by up to 256 KiB with every click. An older one is deleted and can no longer be undone. An undone change
// needs its old copy no more, so it keeps the row alone, and as many of those are kept.
const MaxKeptChanges = 50

// SkillChange is one write of a skill's file that CuliBox made on the person's click. The row is stored before the write,
// so it says that a write was about to be made, not that it was: that is told from the file's digest.
type SkillChange struct {
	ID, InstanceID, RunID, FindingID string
	// Group is the finding's, for the answer an Undo stores: the run's report may be gone by then.
	Group string
	// Skill is its name, and Whose "project" or "person"; Place is where the file was, as a person is shown it.
	Skill, Whose, Place string
	// PathSHA is the SHA-256 of the written file's path, links resolved: what tells it from another file, as two folders
	// can be shown by the same words. It goes to no page, app, log or audit row.
	PathSHA             string
	BeforeSHA, AfterSHA string
	Actor               string
	Before              string // the old file, whole
	At, UndoneAt        time.Time
	// Undoing: an Undo of this change was about to write, and no write of CuliBox's came after. See SetUndoing.
	Undoing bool
}

const skillChangeCols = `id, instance_id, run_id, finding_id, grp, skill, whose, place, path_sha, before_sha, after_sha,
  actor, at, undone_at, undoing`

func scanSkillChange(r scanner, more ...any) (SkillChange, error) {
	var c SkillChange
	var at, undone int64
	dest := append([]any{&c.ID, &c.InstanceID, &c.RunID, &c.FindingID, &c.Group, &c.Skill, &c.Whose, &c.Place,
		&c.PathSHA, &c.BeforeSHA, &c.AfterSHA, &c.Actor, &at, &undone, &c.Undoing}, more...)
	if err := r.Scan(dest...); err != nil {
		return SkillChange{}, err
	}
	c.At = time.Unix(at, 0)
	if undone != 0 {
		c.UndoneAt = time.Unix(undone, 0)
	}
	return c, nil
}

// AddSkillChange stores c, not undone and not being undone, and takes the instance's Undoing mark away: a new write is
// about to be made. ErrNotFound when its instance is gone: no copy of a skill outlives its app.
func (s *Store) AddSkillChange(c SkillChange) error {
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO skill_changes (`+skillChangeCols+`, before_text)
  SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ? WHERE EXISTS (SELECT 1 FROM instances WHERE id = ?)`,
			c.ID, c.InstanceID, c.RunID, c.FindingID, c.Group, c.Skill, c.Whose, c.Place, c.PathSHA, c.BeforeSHA, c.AfterSHA, c.Actor,
			c.At.Unix(), []byte(c.Before), c.InstanceID)
		if err != nil {
			return mapWrite(err)
		}
		if err := needOne(res); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE skill_changes SET undoing = 0 WHERE instance_id = ? AND undoing <> 0`, c.InstanceID)
		return err
	})
}

// SetUndoing marks change id as the one whose Undo is about to write, and no other of the instance; "" for none.
func (s *Store) SetUndoing(instanceID, id string) error {
	return s.tx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE skill_changes SET undoing = (id = ?) WHERE instance_id = ? AND (undoing <> 0 OR id = ?)`,
			id, instanceID, id)
		return err
	})
}

// TrimSkillChanges drops what is over MaxKeptChanges. It is apart from AddSkillChange, so that a write that fails
// takes no older copy with it.
func (s *Store) TrimSkillChanges(instanceID string) error {
	return s.tx(func(tx *sql.Tx) error {
		for _, undone := range []string{"= 0", "<> 0"} {
			if _, err := tx.Exec(`DELETE FROM skill_changes WHERE rowid IN (SELECT rowid FROM skill_changes
  WHERE instance_id = ? AND undone_at `+undone+` ORDER BY rowid DESC LIMIT -1 OFFSET ?)`, instanceID, MaxKeptChanges); err != nil {
				return err
			}
		}
		return nil
	})
}

// dropOrphanedSkillChanges removes the changes of apps that are gone: an older CuliBox deletes an app and leaves them.
func (s *Store) dropOrphanedSkillChanges() error {
	return s.tx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM skill_changes WHERE instance_id NOT IN (SELECT id FROM instances)`)
		return err
	})
}

// SkillChanges returns the changes of an instance, newest first, without Before.
func (s *Store) SkillChanges(instanceID string) ([]SkillChange, error) {
	rows, err := s.db.Query(`SELECT `+skillChangeCols+` FROM skill_changes WHERE instance_id = ? ORDER BY rowid DESC`, instanceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SkillChange
	for rows.Next() {
		c, err := scanSkillChange(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SkillChange returns one change of an instance with its old file, or ErrNotFound.
func (s *Store) SkillChange(instanceID, id string) (SkillChange, error) {
	var before []byte
	c, err := scanSkillChange(s.db.QueryRow(`SELECT `+skillChangeCols+`, before_text FROM skill_changes
  WHERE instance_id = ? AND id = ?`, instanceID, id), &before)
	if errors.Is(err, sql.ErrNoRows) {
		return SkillChange{}, ErrNotFound
	}
	c.Before = string(before)
	return c, err
}

// DropSkillChange removes a change whose write was not made. A change that is not there is no error.
func (s *Store) DropSkillChange(instanceID, id string) error {
	return s.tx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM skill_changes WHERE instance_id = ? AND id = ?`, instanceID, id)
		return err
	})
}

// MarkUndone marks a change undone and lets its old copy go. ErrNotFound when the instance has no such change.
func (s *Store) MarkUndone(instanceID, id string, at time.Time) error {
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE skill_changes SET undone_at = ?, before_text = x'' WHERE instance_id = ? AND id = ?`,
			at.Unix(), instanceID, id)
		if err != nil {
			return err
		}
		return needOne(res)
	})
}
