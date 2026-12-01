package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/health"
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
	svc := newHealthService(config.Config{}, data, "v0", nil, pm, func(context.Context) string { return "running" }, nil, nil, time.Now())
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

// The box reader: Linux (no VM) reads the kernel's own files; macOS reads
// inside the VM, behind a gate on the web API's cached vm-state answer. Never a
// nil gate (it would read as "always running" or "unknown", not the real state).
func TestHealthBoxReader(t *testing.T) {
	if _, ok := healthBoxReader(nil, nil).(health.LinuxCgroups); !ok {
		t.Errorf("no VM: reader is %T, want health.LinuxCgroups", healthBoxReader(nil, nil))
	}
	vm := boxvm.NewVM(boxvm.Config{MemoryGiB: 6}, boxvm.ExecRunner{})
	state := "stopped"
	r, ok := healthBoxReader(vm, func(context.Context) string { return state }).(health.VMCgroups)
	if !ok {
		t.Fatal("VM: reader is not health.VMCgroups")
	}
	if r.Script != vm || r.MemConfigured != 6<<30 {
		t.Errorf("VMCgroups = %+v, want the layer's VM and 6 GiB", r)
	}
	if r.Gate == nil {
		t.Fatal("VMCgroups has no gate")
	}
	if running, known := r.Gate.Running(context.Background()); running || !known {
		t.Errorf("gate on a stopped VM = running %v known %v", running, known)
	}
	state = "running"
	if running, known := r.Gate.Running(context.Background()); !running || !known {
		t.Errorf("gate on a running VM = running %v known %v", running, known)
	}
}

// The live sessions' boxes reach the sampler: a session the callback names
// shows up in the per-session numbers.
func TestNewHealthServiceSessionBoxes(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "profiles.json"))
	if err != nil {
		t.Fatal(err)
	}
	pm := web.NewProfileManager(nil, nil, "", nil, st, func([]config.AgentConfig) {})
	svc := newHealthService(config.Config{}, t.TempDir(), "v0", nil, pm, nil,
		func() map[string]int { return map[string]int{"s-1": os.Getpid()} },
		func() map[string]string { return map[string]string{"s-1": ""} }, time.Now())
	svc.Resources() // the slow lease starts the sampler
	deadline := time.Now().Add(3 * time.Second)
	for {
		r := svc.Resources()
		if len(r.Sessions) == 1 && r.Sessions[0].ID == "s-1" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("Resources = %+v, want session s-1", r)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
