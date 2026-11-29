package main

import (
	"errors"
	"fmt"
	"os/exec"

	"github.com/culiops/culibox/internal/boxvm"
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
