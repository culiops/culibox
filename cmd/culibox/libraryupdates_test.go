package main

import (
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
)

// The check starts with the Library and stops within the shutdown bound.
func TestLibraryUpdatesStartStop(t *testing.T) {
	data, state := t.TempDir(), t.TempDir()
	st, svc, _, err := newLibrary(data, state, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	stop := startLibraryUpdates(config.Config{}, st, svc.Fetcher(), t.Logf)
	done := make(chan struct{})
	start := time.Now()
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(retentionStopWait + 5*time.Second):
		t.Fatal("stop did not return")
	}
	if took := time.Since(start); took > retentionStopWait {
		t.Fatalf("stop took %v, more than retentionStopWait", took)
	}
	stop() // twice is harmless
	if libraryUpdatesFirst < time.Minute || libraryUpdatesTick != time.Hour {
		t.Fatalf("first %v, tick %v", libraryUpdatesFirst, libraryUpdatesTick)
	}
}

// awaitShutdown runs StopLibraryUpdates before StopLibrary.
func TestAwaitShutdownStopsLibraryUpdates(t *testing.T) {
	var steps []string
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	awaitShutdown(stop, shutdownSteps{
		DetachAll:          func() int { return 0 },
		StopAnalytics:      func() {},
		StopLibraryUpdates: func() { steps = append(steps, "updates") },
		StopLibrary:        func() { steps = append(steps, "library") },
		ShutdownHTTP:       func(context.Context) error { steps = append(steps, "http"); return nil },
	}, func(string, ...any) {})
	if got := strings.Join(steps, ","); got != "updates,library,http" {
		t.Errorf("steps = %s", got)
	}
}
