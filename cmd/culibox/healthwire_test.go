package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/store"
	"github.com/culiops/culibox/internal/web"
)

// TestNewHealthServiceNoLayer: without the box layer the service still
// answers (no docker, no VM), and its disk report has the data folder.
func TestNewHealthServiceNoLayer(t *testing.T) {
	agents := []config.AgentConfig{{Name: "c", DefaultCwd: t.TempDir(), CloneOf: "/x/repo"}}
	st, err := store.Open(filepath.Join(t.TempDir(), "profiles.json"))
	if err != nil {
		t.Fatal(err)
	}
	pm := web.NewProfileManager(agents, nil, "", nil, st, func([]config.AgentConfig) {})
	data := t.TempDir()
	svc := newHealthService(config.Config{}, data, "v0", nil, pm, func(context.Context) string { return "running" }, nil, time.Now())
	if svc == nil {
		t.Fatal("nil service")
	}
	rep := svc.Disk()
	if len(rep.Disks) == 0 {
		t.Errorf("no disks in %+v", rep)
	}
	if got := svc.Paths()["data"]; got == "" {
		t.Errorf("no data path: %v", svc.Paths())
	}
}
