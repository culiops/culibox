package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
)

func TestAwaitShutdownStopsUpdateCheck(t *testing.T) {
	stopped := false
	sig := make(chan os.Signal, 1)
	sig <- syscall.SIGTERM
	awaitShutdown(sig, shutdownSteps{
		DetachAll:       func() int { return 0 },
		StopAnalytics:   func() {},
		StopUpdateCheck: func() { stopped = true },
		ShutdownHTTP:    func(context.Context) error { return nil },
	}, func(string, ...any) {})
	if !stopped {
		t.Fatal("shutdown left the update check running")
	}
}

func TestStartUpdateCheckOnlyOnAReleaseBuildWithTheKeyOn(t *testing.T) {
	oldChannel, oldVersion := channel, version
	t.Cleanup(func() { channel, version = oldChannel, oldVersion })
	off := false
	for _, tc := range []struct {
		name    string
		channel string
		version string
		cfg     config.Config
		want    bool
	}{
		{"release, key absent", "release", "v1.2.0", config.Config{}, true},
		{"release, update_check false", "release", "v1.2.0", config.Config{UpdateCheck: &off}, false},
		{"source build", "", "v1.2.0", config.Config{}, false},
		{"release channel, dev version", "release", "dev", config.Config{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel, version = tc.channel, tc.version
			dir := t.TempDir()
			// A fresh cache keeps the test off the network: the first lookup is not due.
			cache := fmt.Sprintf(`{"latest":"v1.3.0","checked_ms":%d}`, time.Now().UnixMilli())
			if err := os.WriteFile(filepath.Join(dir, "upgrade-check.json"), []byte(cache), 0o600); err != nil {
				t.Fatal(err)
			}
			c, stop := startUpdateCheck(tc.cfg, dir, func(string, ...any) {})
			if (c != nil) != tc.want || (stop != nil) != tc.want {
				t.Fatalf("checker nil=%v stop nil=%v, want running=%v", c == nil, stop == nil, tc.want)
			}
			if !tc.want {
				return
			}
			if r := c.Report(); r.Current != "v1.2.0" || r.Latest != "v1.3.0" || !r.Newer {
				t.Errorf("Report = %+v", r)
			}
			stop()
		})
	}
}
