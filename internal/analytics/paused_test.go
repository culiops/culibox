package analytics

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// pausedFixture is a service over a home and an account root, with one account
// transcript of which a pass has counted the first line only.
func pausedFixture(t *testing.T) (svc *Service, from, to string) {
	t.Helper()
	home, data := t.TempDir(), t.TempDir()
	svc, err := New(filepath.Join(t.TempDir(), "a.db"), DefaultRoots(home, data), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	svc.SetHome(home)
	svc.SetBoxState(filepath.Join(data, "boxstate"))
	from = filepath.Join(data, "accounts", "claude-box", "claude", "projects", "-p", "S1.jsonl")
	to = filepath.Join(home, ".claude", "projects", "-p", "S1.jsonl")
	writeFile(t, from, line1)
	if _, err := svc.Ingest(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, from, line1+line2)
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Fatal(err)
	}
	return svc, from, to
}

func wantUsage(t *testing.T, svc *Service, in, out int64) {
	t.Helper()
	rows, err := svc.ByDayModel("2026-08-01", "2026-08-31", Where{})
	if err != nil {
		t.Fatal(err)
	}
	var gi, go_ int64
	for _, r := range rows {
		gi += int64(r.Input)
		go_ += int64(r.Output)
	}
	if gi != in || go_ != out {
		t.Fatalf("usage = %d in, %d out; want %d, %d", gi, go_, in, out)
	}
}

// A move that stops while the transcript has both names must not count the
// bytes no pass had read yet once under each name.
func TestPausedMoveStoppedHalfWayCountsOnce(t *testing.T) {
	svc, from, to := pausedFixture(t)
	stop := errors.New("stopped")
	err := svc.Paused(context.Background(), func(move func(from, to string) error) error {
		if err := move(from, to); err != nil {
			return err
		}
		if err := os.Link(from, to); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatalf("Paused = %v, want fn's error", err)
	}
	for range 2 {
		if _, err := svc.Ingest(); err != nil {
			t.Fatal(err)
		}
	}
	wantUsage(t, svc, 100, 20)
}

func TestPausedWaitsForARunningPass(t *testing.T) {
	svc, _, _ := pausedFixture(t)
	svc.pass <- struct{}{} // a pass
	ran := make(chan error, 1)
	go func() {
		ran <- svc.Paused(context.Background(), func(func(from, to string) error) error {
			if _, err := svc.Ingest(); !errors.Is(err, ErrIngestBusy) {
				return errors.New("a pass could start while paused")
			}
			return nil
		})
	}()
	select {
	case err := <-ran:
		t.Fatalf("Paused did not wait for the pass: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	<-svc.pass
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Ingest(); err != nil {
		t.Fatalf("the pass lock was not given back: %v", err)
	}
}

func TestPausedGivesUpWithItsContext(t *testing.T) {
	svc, _, _ := pausedFixture(t)
	svc.pass <- struct{}{}
	defer func() { <-svc.pass }()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	err := svc.Paused(ctx, func(func(from, to string) error) error {
		t.Error("fn ran beside a pass")
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
}

// Passes started one after the other do not keep Paused waiting for ever.
func TestPausedIsNotStarved(t *testing.T) {
	svc, _, _ := pausedFixture(t)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				_, _ = svc.Ingest()
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for range 20 {
		if err := svc.Paused(ctx, func(func(from, to string) error) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	<-done
}

// Until the unfinished Combine of an earlier run is over, no pass may run: not
// the first one, and not one the page asks for.
func TestHeldServiceRunsNoPass(t *testing.T) {
	svc, from, to := pausedFixture(t) // line 2 is not counted yet
	free := make(chan struct{})
	svc.HoldUntil(free)
	if _, err := svc.Ingest(); !errors.Is(err, ErrIngestBusy) {
		t.Fatalf("a pass while held: %v, want ErrIngestBusy", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	go func() { defer close(started); svc.Start(ctx) }()
	// The move does not wait for what the passes wait for.
	err := svc.Paused(ctx, func(move func(from, to string) error) error {
		if err := move(from, to); err != nil {
			return err
		}
		return os.Rename(from, to)
	})
	if err != nil {
		t.Fatal(err)
	}
	wantUsage(t, svc, 100, 20)
	writeFile(t, to, line1+line2+line3)
	close(free)
	deadline := time.Now().Add(5 * time.Second)
	for {
		rows, _ := svc.ByDayModel("2026-08-01", "2026-08-31", Where{})
		var in int64
		for _, r := range rows {
			in += int64(r.Input)
		}
		if in == 150 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Start did not run its first pass once the hold was over")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-started
}

// A service stopped while it is held ends without a pass.
func TestHeldServiceStops(t *testing.T) {
	svc, _, _ := pausedFixture(t)
	svc.HoldUntil(make(chan struct{}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.Start(ctx)
	wantUsage(t, svc, 0, 0)
}

// The carrier moves the offsets and counts nothing: what no pass has read yet
// counts once at the new name when a pass runs again.
func TestCarrierCarriesAndCountsNothing(t *testing.T) {
	svc, from, to := pausedFixture(t)
	db, roots := "", svc.roots
	if err := svc.store.db.QueryRow(`SELECT file FROM pragma_database_list`).Scan(&db); err != nil {
		t.Fatal(err)
	}
	if err := Check(db); err != nil { // serve can have it open
		t.Fatalf("Check next to an open one: %v", err)
	}
	home := svc.home
	svc.Close()
	if err := Check(db); err != nil {
		t.Fatalf("Check: %v", err)
	}
	c, err := OpenCarrier(db, roots)
	if err != nil {
		t.Fatal(err)
	}
	c.SetHome(home)
	err = c.Paused(context.Background(), func(move func(from, to string) error) error {
		if err := move(from, to); err != nil {
			return err
		}
		return os.Rename(from, to)
	})
	if err != nil {
		t.Fatal(err)
	}
	wantUsage(t, c, 0, 0) // line2 is not counted here
	c.Close()
	svc, err = New(db, roots, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	svc.SetHome(home)
	if _, err := svc.Ingest(); err != nil {
		t.Fatal(err)
	}
	wantUsage(t, svc, 100, 20)
}

func TestCheckSaysWhatIsNoDatabase(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.db")
	if err := os.WriteFile(p, []byte("this is not a database, but it is long enough to be looked at as one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if Check(p) == nil || Check(p+"x") == nil {
		t.Fatal("no error")
	}
	if _, err := os.Lstat(p + "x"); err == nil {
		t.Fatal("Check made a file")
	}
}
