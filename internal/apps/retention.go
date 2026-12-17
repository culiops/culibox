package apps

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/culiops/culibox/internal/apps/store"
)

// Run retention (spec §7): an app instance keeps its run outputs under
// <data>/apps/<id>/runs/<run-id>/. Past the retention the folder goes; the run
// row stays in apps.db, so the history, the cost and the paid-request ledger
// are never lost. The instance's state files and its newest state copy live in
// the instance folder itself, never under runs/, and are not touched here.

const (
	// DefaultRetentionBatch is how many run folders one batch removes.
	DefaultRetentionBatch = 50
	// retentionGap is the pause between batches, so a large backlog does not
	// hold the disk back to back (the audit prune does the same).
	retentionGap = 50 * time.Millisecond
)

// RetentionConfig is one sweep.
type RetentionConfig struct {
	Store   *store.Store
	DataDir string // an instance's folder is <DataDir>/apps/<id>/
	// Days is how long a run keeps its folder, counted from when the run ended
	// (config.AppsRetentionDays). 0 keeps every folder forever.
	Days int
	Now  func() time.Time // nil = time.Now
	// Batch is how many folders go before a pause; <= 0 = DefaultRetentionBatch.
	Batch int
	// Pause runs between two batches; it returns ctx's error when the sweep
	// should stop. nil = a short sleep that wakes at once on cancel.
	Pause func(ctx context.Context) error
}

// RetentionResult is what a sweep did.
type RetentionResult struct {
	Folders int // run folders removed
	Refused int // rows whose id is not one this build made: never turned into a path
}

// SweepRetention removes the folder of every run that ended more than Days ago.
// Never touched: a run that is running, a run with kept set (phase 2 sets it
// for a run that has feedback), a skipped slot (it has no folder) and every
// row. A folder goes through an os.Root on the instance folder, so a link
// planted where a run folder belongs is removed and never followed. A broken
// instance or folder is reported in the returned error (joined) and does not
// stop the others; a cancelled ctx stops the sweep at the next folder and
// returns ctx's error with what was done so far. The daemon calls it once a day
// (slice E3, with the retention days from config).
func SweepRetention(ctx context.Context, cfg RetentionConfig) (RetentionResult, error) {
	var res RetentionResult
	if cfg.Days <= 0 || cfg.Store == nil {
		return res, nil
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	batch := cfg.Batch
	if batch <= 0 {
		batch = DefaultRetentionBatch
	}
	pause := cfg.Pause
	if pause == nil {
		pause = sleepCtx
	}
	cutoff := now().Add(-time.Duration(cfg.Days) * 24 * time.Hour)

	instances, err := cfg.Store.ListInstances()
	if err != nil {
		return res, fmt.Errorf("apps: run retention: %w", err)
	}
	var errs []error
	inBatch := 0
	for _, in := range instances {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		dir, err := InstanceDir(cfg.DataDir, in.ID)
		if err != nil {
			res.Refused++
			continue
		}
		runs, err := cfg.Store.ListRuns(in.ID, 0)
		if err != nil {
			errs = append(errs, fmt.Errorf("apps: run retention: runs of %s: %w", in.ID, err))
			continue
		}
		root, err := os.OpenRoot(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue // no folder, nothing to remove
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("apps: run retention: instance folder %s: %w", in.ID, err))
			continue
		}
		for _, r := range runs {
			if !expired(r, cutoff) {
				continue
			}
			if !idRE.MatchString(r.ID) {
				res.Refused++
				continue
			}
			rel := filepath.Join("runs", r.ID)
			if _, err := root.Lstat(rel); err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					errs = append(errs, fmt.Errorf("apps: run retention: %s/%s: %w", in.ID, r.ID, err))
				}
				continue // already gone
			}
			if err := ctx.Err(); err != nil {
				root.Close()
				return res, err
			}
			if inBatch == batch {
				if err := pause(ctx); err != nil {
					root.Close()
					return res, err
				}
				inBatch = 0
			}
			if err := root.RemoveAll(rel); err != nil {
				errs = append(errs, fmt.Errorf("apps: run retention: %s/%s: %w", in.ID, r.ID, err))
				continue
			}
			res.Folders++
			inBatch++
		}
		root.Close()
	}
	return res, errors.Join(errs...)
}

// expired reports whether a run's folder is due to go: the run is over (never
// running), is not kept, and ended before cutoff (a row with no end time falls
// back to its start, then its creation).
func expired(r store.Run, cutoff time.Time) bool {
	if r.State == store.StateRunning || r.Kept {
		return false
	}
	t := r.EndedAt
	if t.IsZero() {
		t = r.StartedAt
	}
	if t.IsZero() {
		t = r.CreatedAt
	}
	return t.Before(cutoff)
}

// sleepCtx waits retentionGap, or returns ctx's error as soon as it ends.
func sleepCtx(ctx context.Context) error {
	t := time.NewTimer(retentionGap)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
