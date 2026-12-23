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
