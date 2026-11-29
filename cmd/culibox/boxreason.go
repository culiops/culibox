package main

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/config"
)

// The two short reasons the page matches word for word. They never change.
const (
	reasonDockerNotInstalled = "Docker is not installed"
	reasonColimaNotInstalled = "colima is not installed"
)

// boxUnavailableReason is the sentence the profile page shows when the
// containment layer could not be built ("Boxes are unavailable on this machine:
// <reason>"). It maps only what the build error identifies: docker not found,
// and (macOS) colima not found. Anything else points at `agent-box doctor`.
// It never returns err.Error(): that text can hold a path, and this one goes
// to the browser.
//
// A stopped colima VM is not an error here (the layer builds, and the first
// boxed spawn starts the VM). A docker that is installed but whose daemon is
// not running or not permitted does not fail the build either, because it can
// change while CuliBox runs: it is reported live as /api/meta box_daemon_reason
// and as the refusal of a boxed spawn (boxdaemon.go, #154).
//
// The reason is only the short cause. What to do about it lives in
// boxNextStep, never here: the page matches these sentences word for word.
func boxUnavailableReason(err error) string {
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return reasonDockerNotInstalled
	case errors.Is(err, boxvm.ErrColimaNotFound):
		return reasonColimaNotInstalled
	}
	return "run `culibox doctor` for details"
}

// boxUnavailableLogLine is the boot log line when the containment layer could
// not be built. It goes to the log, not the browser, so it carries err. A session
// that asks for a box (its profile or default_runtime) is refused until this is
// fixed; only one that asks for none runs on the host tier (session.go).
func boxUnavailableLogLine(err error) string {
	return fmt.Sprintf("containment unavailable (%v): boxed sessions are refused until it is fixed (run culibox doctor); sessions on the host tier still start", err)
}

// dockerInstallURL is where Linux users install Docker Engine. It is the one
// link /api/meta offers beside a "Docker is not installed" next step.
const dockerInstallURL = "https://docs.docker.com/engine/install/"

// restartLine says how to restart CuliBox: the service command when it runs as
// the background service, else stop and start the foreground `culibox serve`.
func restartLine(service bool) string {
	if service {
		return "`culibox service restart`"
	}
	return "stop `culibox serve` (Ctrl+C) and start it again"
}

// boxNextStep is the next-step sentence for a box layer that failed to build
// because docker (or, on macOS, colima) was not found. The layer is built once
// at boot and about 25 consumers capture it, so it is never rebuilt: only a
// restart picks up a new install. To tell the user that, Step re-runs the
// lookup (LookPath only, no state changes) at most once per daemonTTL and says
// "installed after CuliBox started" once the tools are found. It is not sticky:
// a tool that goes away again reads "not found" at the next probe. Step is safe
// for concurrent use, since every browser tab reads /api/meta.
//
// Every sentence is fixed text: no error text, env value or path reaches the
// browser.
type boxNextStep struct {
	goos    string
	service bool
	missing string // "docker" or "colima": what the boot lookup did not find
	look    func() bool
	ttl     time.Duration
	now     func() time.Time

	mu    sync.Mutex
	at    time.Time // when look last ran, or the boot lookup
	found bool
}

// newBoxNextStep returns nil unless buildErr says docker or colima was not
// found. The re-probe looks up the configured binaries (docker_bin, colima_bin),
// and on darwin needs both before it reports them installed.
func newBoxNextStep(buildErr error, cfg config.Config, goos string, service bool) *boxNextStep {
	var missing string
	switch {
	case errors.Is(buildErr, exec.ErrNotFound):
		missing = "docker"
	case errors.Is(buildErr, boxvm.ErrColimaNotFound):
		missing = "colima"
	default:
		return nil
	}
	look := func() bool {
		if _, err := box.LookDocker(cfg.DockerBin); err != nil {
			return false
		}
		if goos == "darwin" {
			if _, err := boxvm.LookColima(cfg.ColimaBin); err != nil {
				return false
			}
		}
		return true
	}
	return newBoxNextStepFor(missing, goos, service, look, time.Now)
}

// newBoxNextStepFor is newBoxNextStep with the lookup and the clock injected.
// The boot's lookup has just failed, so it starts as "not found, probed now".
func newBoxNextStepFor(missing, goos string, service bool, look func() bool, now func() time.Time) *boxNextStep {
	return &boxNextStep{goos: goos, service: service, missing: missing, look: look, ttl: daemonTTL, now: now, at: now()}
}

// Step returns the next-step sentence and, on Linux while docker is still not
// found, the install link ("" otherwise).
func (n *boxNextStep) Step() (step, installURL string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if t := n.now(); t.Sub(n.at) >= n.ttl {
		n.found = n.look()
		n.at = t
	}
	darwin := n.goos == "darwin"
	restart := restartLine(n.service)
	if n.found {
		if darwin {
			return "colima and docker were installed after CuliBox started. Run `culibox box setup` if you have not yet (it sets up the box VM and the box image, about 4 GB), then restart CuliBox: " + restart + ".", ""
		}
		return "Docker was installed after CuliBox started. Run `culibox box setup` if you have not yet (it sets up the box image, about 4 GB), then restart CuliBox: " + restart + ".", ""
	}
	tool := "Docker"
	if n.missing == "colima" {
		tool = "colima"
	}
	if darwin {
		step = tool + " was not found when CuliBox started. Install colima and docker (`brew install colima docker`), run `culibox box setup`, then restart CuliBox: " + restart + "."
	} else {
		step = "Docker was not found when CuliBox started. Install Docker Engine, run `culibox box setup`, then restart CuliBox: " + restart + "."
		installURL = dockerInstallURL
	}
	if n.service {
		step += " If this stays after a restart, run `culibox service install` again from a shell where `" + n.missing + "` works: the service keeps the PATH it was installed with."
	}
	return step, installURL
}

// nextStepFunc wires a boxNextStep into a consumer: nil when there is none, so
// the consumer publishes no next step.
func nextStepFunc(n *boxNextStep) func() (string, string) {
	if n == nil {
		return nil
	}
	return n.Step
}

// daemonFailLine is the CLI line for a Docker daemon that cannot be used: "FAIL
// docker: <reason>. <fix>" when it is stopped or not permitted, "" for any other
// answer (the caller goes on, and the step that fails says why).
func daemonFailLine(err error) string {
	fix := box.DaemonFix(err)
	if fix == "" {
		return ""
	}
	return "FAIL docker: " + box.DaemonReason(err) + ". " + fix
}
