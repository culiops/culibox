package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/config"
)

// The reason is a sentence for the profile page. It names the missing tool or
// points at `agent-box doctor`; it never carries the error's own text, which can
// hold a path.
func TestBoxUnavailableReason(t *testing.T) {
	const doctor = "run `culibox doctor` for details"
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"docker missing", fmt.Errorf("box: docker binary %q not found on PATH: %w", "docker", &exec.Error{Name: "docker", Err: exec.ErrNotFound}), "Docker is not installed"},
		{"docker missing, bare sentinel", exec.ErrNotFound, "Docker is not installed"},
		{"colima missing", fmt.Errorf("layer: %w", boxvm.ErrColimaNotFound), "colima is not installed"},
		{"anything else", errors.New("box: no image /x/y"), doctor},
	} {
		got := boxUnavailableReason(tc.err)
		if got != tc.want {
			t.Errorf("%s: reason = %q, want %q", tc.name, got, tc.want)
		}
		if strings.Contains(got, "/") && tc.want == doctor {
			t.Errorf("%s: reason %q carries a path", tc.name, got)
		}
	}
	if got := boxUnavailableReason(errors.New("box: no image /x/y")); strings.Contains(got, "/") || strings.Contains(got, "x/y") {
		t.Errorf("the generic reason leaks the error text: %q", got)
	}
}

// The real producers of the two errors map to their sentences: a missing docker
// from LookDocker, and (OS-neutral: LookColima is called with a name that is on
// no PATH) a missing colima from LookColima. The darwin branch of the layer
// builder returns that error unchanged.
func TestBoxUnavailableReasonFromTheLookups(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := box.LookDocker("no-such-docker-xyz"); boxUnavailableReason(err) != "Docker is not installed" {
		t.Errorf("LookDocker error %v maps to %q", err, boxUnavailableReason(err))
	}
	_, err := boxvm.LookColima("no-such-colima-xyz")
	if err == nil {
		t.Fatal("LookColima found a binary that does not exist")
	}
	if boxUnavailableReason(err) != "colima is not installed" {
		t.Errorf("LookColima error %v maps to %q", err, boxUnavailableReason(err))
	}
	if !strings.Contains(err.Error(), "brew install colima") {
		t.Errorf("LookColima message lost its install hint: %v", err)
	}
}

func TestBoxUnavailableLogLine(t *testing.T) {
	got := boxUnavailableLogLine(errors.New("docker: not found"))
	for _, w := range []string{"containment unavailable (docker: not found)", "boxed sessions are refused", "culibox doctor", "host tier still start"} {
		if !strings.Contains(got, w) {
			t.Errorf("want %q in %q", w, got)
		}
	}
	if strings.Contains(got, "every session will run on the host tier") {
		t.Errorf("old claim: %q", got)
	}
}

// Design 2026-11-29 contract 4: the page matches these four short reasons word for word
// (profileview.js pfvUnavailable and pfvDaemonRefuses, spawnpreview.js spawnBoxRefusalLine).
// They never change. New words go in /api/meta box_next_step, which sits beside them.
func TestShortBoxReasonsNeverChange(t *testing.T) {
	for _, tc := range []struct{ got, want string }{
		{boxUnavailableReason(&exec.Error{Name: "docker", Err: exec.ErrNotFound}), "Docker is not installed"},
		{boxUnavailableReason(fmt.Errorf("layer: %w", boxvm.ErrColimaNotFound)), "colima is not installed"},
		{box.DaemonReason(fmt.Errorf("%w: x", box.ErrDockerNotRunning)), "Docker is not running"},
		{box.DaemonReason(fmt.Errorf("%w: x", box.ErrDockerDenied)), "no permission to use Docker"},
	} {
		if tc.got != tc.want {
			t.Errorf("short reason = %q, want %q (the UI matches it exactly)", tc.got, tc.want)
		}
	}
}

func TestBoxNextStepSentences(t *testing.T) {
	const fg = "stop `culibox serve` (Ctrl+C) and start it again"
	const svc = "`culibox service restart`"
	note := func(tool string) string {
		return " If this stays after a restart, run `culibox service install` again from a shell where `" + tool + "` works: the service keeps the PATH it was installed with."
	}
	for _, tc := range []struct {
		name, goos, missing string
		service, found      bool
		want, url           string
	}{
		{"linux not found", "linux", "docker", false, false,
			"Docker was not found when CuliBox started. Install Docker Engine, run `culibox box setup`, then restart CuliBox: " + fg + ".", dockerInstallURL},
		{"linux not found, service", "linux", "docker", true, false,
			"Docker was not found when CuliBox started. Install Docker Engine, run `culibox box setup`, then restart CuliBox: " + svc + "." + note("docker"), dockerInstallURL},
		{"linux found since boot", "linux", "docker", false, true,
			"Docker was installed after CuliBox started. Run `culibox box setup` if you have not yet (it sets up the box image, about 4 GB), then restart CuliBox: " + fg + ".", ""},
		{"linux found since boot, service", "linux", "docker", true, true,
			"Docker was installed after CuliBox started. Run `culibox box setup` if you have not yet (it sets up the box image, about 4 GB), then restart CuliBox: " + svc + ".", ""},
		{"darwin docker not found", "darwin", "docker", false, false,
			"Docker was not found when CuliBox started. Install colima and docker (`brew install colima docker`), run `culibox box setup`, then restart CuliBox: " + fg + ".", ""},
		{"darwin colima not found, service", "darwin", "colima", true, false,
			"colima was not found when CuliBox started. Install colima and docker (`brew install colima docker`), run `culibox box setup`, then restart CuliBox: " + svc + "." + note("colima"), ""},
		{"darwin found since boot", "darwin", "colima", false, true,
			"colima and docker were installed after CuliBox started. Run `culibox box setup` if you have not yet (it sets up the box VM and the box image, about 4 GB), then restart CuliBox: " + fg + ".", ""},
	} {
		t0 := time.Unix(1000, 0)
		now := t0
		n := newBoxNextStepFor(tc.missing, tc.goos, tc.service, func() bool { return tc.found }, func() time.Time { return now })
		now = t0.Add(daemonTTL)
		step, url := n.Step()
		if step != tc.want || url != tc.url {
			t.Errorf("%s:\n got %q %q\nwant %q %q", tc.name, step, url, tc.want, tc.url)
		}
		if strings.Contains(step, "—") {
			t.Errorf("%s: em dash in %q", tc.name, step)
		}
	}
	if restartLine(true) != svc || restartLine(false) != fg {
		t.Errorf("restartLine = %q / %q", restartLine(true), restartLine(false))
	}
	if nextStepFunc(nil) != nil {
		t.Error("no next step: the meta field must not be wired")
	}
}

func TestBoxNextStepReprobesAtMostOncePerTTL(t *testing.T) {
	t0 := time.Unix(1000, 0)
	now, looks, found := t0, 0, false
	n := newBoxNextStepFor("docker", "linux", false, func() bool { looks++; return found }, func() time.Time { return now })
	if s, _ := n.Step(); !strings.HasPrefix(s, "Docker was not found") || looks != 0 {
		t.Fatalf("the boot's lookup is fresh: %q, %d looks", s, looks)
	}
	found = true
	now = t0.Add(daemonTTL - time.Second)
	if s, _ := n.Step(); !strings.HasPrefix(s, "Docker was not found") || looks != 0 {
		t.Fatalf("re-probed inside the window: %q, %d looks", s, looks)
	}
	now = t0.Add(daemonTTL)
	if s, url := n.Step(); !strings.HasPrefix(s, "Docker was installed after CuliBox started.") || url != "" || looks != 1 {
		t.Fatalf("after the window: %q %q, %d looks", s, url, looks)
	}
	n.Step()
	n.Step()
	if looks != 1 {
		t.Fatalf("reads in one window probe once, got %d", looks)
	}
	found, now = false, now.Add(daemonTTL)
	if s, _ := n.Step(); !strings.HasPrefix(s, "Docker was not found") || looks != 2 {
		t.Fatalf("a docker that went away again: %q, %d looks", s, looks)
	}
}

// Review Focus 3: every tab reads /api/meta; one lookup per window, no race (Task 9 runs -race).
func TestBoxNextStepConcurrentReads(t *testing.T) {
	var looks atomic.Int32
	later := time.Unix(1000, 0).Add(daemonTTL)
	n := newBoxNextStepFor("docker", "linux", false, func() bool { looks.Add(1); return true }, func() time.Time { return later })
	n.at = time.Unix(1000, 0)
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() { defer wg.Done(); n.Step() }()
	}
	wg.Wait()
	if looks.Load() != 1 {
		t.Fatalf("%d lookups for one window", looks.Load())
	}
}

// Review Focus 1 and 2: the real lookups, on PATH, with the configured names.
func TestBoxNextStepFindsADockerInstalledAfterBoot(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	exe := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{DockerBin: "culibox-test-docker", ColimaBin: "culibox-test-colima"}
	_, derr := box.LookDocker(cfg.DockerBin)
	n := newBoxNextStep(derr, cfg, "linux", false)
	if n == nil {
		t.Fatal("docker not found must have a next step")
	}
	later := time.Now().Add(daemonTTL + time.Second)
	n.now = func() time.Time { return later }
	exe("docker") // not the configured binary
	if s, _ := n.Step(); !strings.HasPrefix(s, "Docker was not found") {
		t.Fatalf("a plain docker is not docker_bin: %q", s)
	}
	exe(cfg.DockerBin)
	later = later.Add(daemonTTL)
	if s, _ := n.Step(); !strings.HasPrefix(s, "Docker was installed after CuliBox started.") {
		t.Fatalf("docker_bin on PATH now: %q", s)
	}
	_, cerr := boxvm.LookColima(cfg.ColimaBin)
	d := newBoxNextStep(cerr, cfg, "darwin", false)
	d.now = func() time.Time { return later }
	later = later.Add(daemonTTL)
	if s, _ := d.Step(); !strings.HasPrefix(s, "colima was not found") {
		t.Fatalf("docker alone is not enough on a Mac: %q", s)
	}
	exe(cfg.ColimaBin)
	later = later.Add(daemonTTL)
	if s, _ := d.Step(); !strings.HasPrefix(s, "colima and docker were installed after CuliBox started.") {
		t.Fatalf("both found: %q", s)
	}
	if newBoxNextStep(errors.New("box: a state root is required"), cfg, "linux", false) != nil || newBoxNextStep(nil, cfg, "linux", false) != nil {
		t.Fatal("only a missing tool has a next step")
	}
}

// Controller ruling P5: on a Mac, docker missing at boot and found now while
// colima is still missing is not "installed": it keeps naming docker.
func TestBoxNextStepDarwinDockerFoundColimaStillMissing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	cfg := config.Config{DockerBin: "culibox-test-docker", ColimaBin: "culibox-test-colima"}
	_, derr := box.LookDocker(cfg.DockerBin)
	n := newBoxNextStep(derr, cfg, "darwin", false)
	if n == nil {
		t.Fatal("docker not found must have a next step")
	}
	later := time.Now().Add(daemonTTL + time.Second)
	n.now = func() time.Time { return later }
	if err := os.WriteFile(filepath.Join(dir, cfg.DockerBin), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if s, url := n.Step(); !strings.HasPrefix(s, "Docker was not found when CuliBox started.") || url != "" {
		t.Fatalf("docker found but colima still missing: %q %q", s, url)
	}
}
