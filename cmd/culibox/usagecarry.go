package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/analytics"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/doctor"
)

// usageMoves is what everything that moves a transcript tells the usage data.
type usageMoves interface {
	Paused(context.Context, func(move func(from, to string) error) error) error
	// Adoption is a box.AdoptHook.
	Adoption() (carry func(from, to string) error, done func())
}

// liveUsage is the usage data serve has open. An adoption does not wait for a
// running pass: a box start waits for the adoption.
type liveUsage struct{ *analytics.Service }

func (u liveUsage) Adoption() (func(from, to string) error, func()) {
	return u.CarryOffsets, func() {}
}

// openUsage opens the usage data for serve. svc is nil when it is off or cannot
// be opened; moves then is a usageCarry, so that a chat that moves meanwhile is
// not counted again once usage data is back.
func openUsage(cfg config.Config, home, dataDir string) (svc *analytics.Service, moves usageMoves) {
	dbPath := usageDBPath(cfg, dataDir)
	roots := cfg.Analytics.Roots
	if len(roots) == 0 {
		// Glob patterns, expanded on every ingest (not at boot) so boxes,
		// conversations folders and agent accounts created while the daemon
		// runs are picked up.
		roots = analytics.DefaultRoots(home, dataDir)
	}
	set := func(svc *analytics.Service) {
		// Everything under boxstate/ is written by a contained agent: its
		// transcript roots are walked through os.Root, never followed out.
		svc.SetBoxState(filepath.Join(dataDir, "boxstate"))
		svc.SetHome(home)
	}
	carry := &usageCarry{path: dbPath, slot: make(chan struct{}, 1), open: func() (*analytics.Service, error) {
		svc, err := analytics.OpenCarrier(dbPath, roots)
		if err == nil {
			set(svc)
		}
		return svc, err
	}}
	if !cfg.Analytics.On() {
		return nil, carry
	}
	interval := 2 * time.Minute
	if cfg.Analytics.IngestInterval != "" {
		if d, err := time.ParseDuration(cfg.Analytics.IngestInterval); err == nil && d > 0 {
			interval = d
		}
	}
	svc, err := analytics.New(dbPath, roots, interval)
	if err != nil {
		log.Printf("analytics disabled: %v", err)
		return nil, carry
	}
	set(svc)
	log.Printf("analytics: db %s, %d root(s), ingest every %s", dbPath, len(roots), interval)
	return svc, liveUsage{svc}
}

func usageDBPath(cfg config.Config, dataDir string) string {
	if cfg.Analytics.DBPath != "" {
		return cfg.Analytics.DBPath
	}
	return filepath.Join(dataDir, "analytics.db")
}

// usageCarryWait bounds the opening for an adoption, which a box start waits for
// (a variable so a test can lower it).
var usageCarryWait = 5 * time.Second

// usageCarry carries read offsets while no usage data is open. Each batch of
// moves opens the database, if there is one, and closes it again; there is
// nothing to pause.
// One that is there and does not open stops the move with account.ErrUsageData.
type usageCarry struct {
	path string
	open func() (*analytics.Service, error)
	slot chan struct{} // one opening at a time: the first can migrate

	mu   sync.Mutex
	said string // the last cause logged
}

func (u *usageCarry) Paused(ctx context.Context, fn func(move func(from, to string) error) error) error {
	svc, err := u.get(ctx)
	if err != nil {
		return err
	}
	if svc == nil {
		return fn(func(string, string) error { return nil })
	}
	defer svc.Close()
	return svc.Paused(ctx, func(move func(from, to string) error) error {
		return fn(func(from, to string) error { return u.failed(move(from, to)) })
	})
}

// Adoption opens the database at the first move: most adoptions have none.
func (u *usageCarry) Adoption() (carry func(from, to string) error, done func()) {
	var svc *analytics.Service // nil after looked: there is no database
	looked := false
	carry = func(from, to string) error {
		if !looked {
			ctx, cancel := context.WithTimeout(context.Background(), usageCarryWait)
			defer cancel()
			var err error
			if svc, err = u.get(ctx); err != nil {
				return err
			}
			looked = true
		}
		if svc == nil {
			return nil
		}
		return u.failed(svc.CarryOffsets(from, to))
	}
	return carry, func() {
		if svc != nil {
			svc.Close()
		}
	}
}

// get opens the database, nil when there is none. When ctx ends first the
// opening goes on by itself, and what it opened is closed.
func (u *usageCarry) get(ctx context.Context) (*analytics.Service, error) {
	if there, err := usageDBThere(u.path); err != nil {
		return nil, u.failed(err)
	} else if !there {
		return nil, nil
	}
	select {
	case u.slot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	type opened struct {
		svc *analytics.Service
		err error
	}
	got := make(chan opened)
	go func() {
		defer func() { <-u.slot }()
		svc, err := u.open()
		select {
		case got <- opened{svc, err}:
		case <-ctx.Done():
			if err == nil {
				svc.Close()
			}
		}
	}()
	select {
	case o := <-got:
		if o.err != nil {
			return nil, u.failed(o.err)
		}
		return o.svc, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// failed makes err an ErrUsageData and logs its cause, once until a move went
// through or the cause changes. nil is a move that went through.
func (u *usageCarry) failed(err error) error {
	cause := ""
	if err != nil {
		cause = err.Error()
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if cause != "" && cause != u.said {
		log.Printf("analytics: %s cannot be opened, so no chat moves to another folder for now: %v", u.path, err)
	}
	u.said = cause
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", account.ErrUsageData, err)
}

// usageDBThere reports whether there is a usage database at path. A link that
// leads nowhere, or a folder that is missing (a disk that is not mounted), is an
// error: what was counted there may come back.
func usageDBThere(path string) (bool, error) {
	_, err := os.Stat(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return err == nil, err
	}
	if _, lerr := os.Lstat(path); lerr == nil {
		return false, err
	}
	_, err = os.Stat(filepath.Dir(path))
	return false, err
}

// usageDoctorRows is one WARN row when the usage database is there and cannot
// be opened, or when serve said so: chats then stay where they are. Else none.
func usageDoctorRows(cfg config.Config, dataDir string) []doctor.Result {
	if _, err := os.Stat(dataDir); errors.Is(err, fs.ErrNotExist) {
		return nil // CuliBox has not run yet
	}
	path := usageDBPath(cfg, dataDir)
	there, err := usageDBThere(path)
	if there {
		err = analytics.Check(path)
	}
	why := "CuliBox's log says why"
	if err != nil {
		why = err.Error()
	} else if account.ReadPersonal(dataDir).Result.Blocked != account.BlockedUsageData {
		return nil
	}
	what := fmt.Sprintf("the usage database %s cannot be opened: %s", path, why)
	fix := "If the file cannot be repaired, stop CuliBox, move it and the files next to it that end in -wal and -shm " +
		"to another folder, and start CuliBox: usage is then counted anew from the chats that are still on disk"
	if _, err := os.Stat(filepath.Dir(path)); errors.Is(err, fs.ErrNotExist) {
		what = fmt.Sprintf("the usage database is set to %s, and the folder %s does not exist", path, filepath.Dir(path))
		fix = "If the folder is on a disk that is not mounted, mount it. Else create the folder, or correct analytics.db_path in the config, and restart CuliBox"
	}
	return []doctor.Result{{Status: doctor.Warn, Check: "usage-data",
		Detail: what + ". Sessions start as usual, but chats that belong in another folder now " +
			"(after Combine, or from an old box) stay where they are: moved without it, their usage would be counted twice. " +
			"CuliBox tries again by itself. " + fix}}
}
