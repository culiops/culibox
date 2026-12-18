package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/culiops/culibox/internal/boxvm"
)

// The box VM "stopped by hand" mark (founder decision F5, 2026-12-18): a box
// VM the person stopped is not started by a scheduled app run. The slot is
// skipped (runner.ErrVMOff, store.ClassSkippedVMOff) and the card says so
// (appsEngine.VMOffByHand). A VM that is down for any other reason (a
// reboot, never started, a failed start) is still started, and so is a VM a
// Run now or Run trial needs: the person pressed the button.
//
// The mark is a small file in the VM's folder under the data root, so the
// `culibox box stop` process and serve agree on it. One helper writes and
// removes it (setVMStoppedByHand):
//   - set: `culibox box stop` (boxStopVM), the only way CuliBox stops the VM
//     at the person's word. A folder apply's stop is a restart, not a stop.
//   - cleared: the person starting the VM: a boxed spawn that starts it
//     (prepare), `box setup` (boxSetupVM) and a folder apply
//     (layerVMControl.Apply). An app run that starts it (appsPrepare) leaves
//     it: a manual run is not the person starting the VM.
//
// Linux has no box VM (l.vm is nil): the same code is a no-op there.

// vmHandStopFile is the mark's name in the VM's folder (boxvm.Config.ColimaHome,
// under the data root, next to the apply lock).
const vmHandStopFile = "culibox-stopped-by-hand"

// vmHandStopPath is where the mark lives.
func vmHandStopPath(vc boxvm.Config) string { return filepath.Join(vc.ColimaHome(), vmHandStopFile) }

// setVMStoppedByHand writes (on) or removes (off) the mark. A VM that is not
// set up gets no mark: no run can start it, and box setup starts it anyway.
// No VM (Linux): nothing.
func (l *boxLayer) setVMStoppedByHand(on bool) error {
	if l == nil || l.vm == nil {
		return nil
	}
	p := vmHandStopPath(l.vm.Config())
	if !on {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("clearing the box VM's stopped-by-hand mark: %w", err)
		}
		return nil
	}
	if !l.vm.SetUp() {
		return nil
	}
	line := "the box VM was stopped by hand (culibox box stop) at " + time.Now().UTC().Format(time.RFC3339) + "\n"
	if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
		return fmt.Errorf("marking the box VM stopped by hand: %w", err)
	}
	return nil
}

// vmStartedByHand clears the mark after the person started the VM; a failure
// is logged (a stale mark only keeps scheduled runs off while the VM is down).
func (l *boxLayer) vmStartedByHand() {
	if err := l.setVMStoppedByHand(false); err != nil {
		log.Printf("box VM: %v", err)
	}
}

// vmStoppedByHand is whether the mark is there. No VM: false.
func (l *boxLayer) vmStoppedByHand() bool {
	if l == nil || l.vm == nil {
		return false
	}
	_, err := os.Lstat(vmHandStopPath(l.vm.Config()))
	return err == nil
}

// vmOffByHand is what a scheduled run and the card ask: the person stopped
// the VM by hand and it is still down. The mark is read first, so colima is
// asked only when it is set. A VM that runs (a Run now started it; the mark
// stays) is not off; a VM whose state cannot be read counts as down, as for
// the background passes (vmStopped).
func (l *boxLayer) vmOffByHand(ctx context.Context) bool {
	return l.vmStoppedByHand() && l.vmStopped(ctx)
}

// VMOffByHand is the card's "Box VM is off: scheduled runs are skipped" (F5):
// the person stopped the box VM by hand and it is still down, so scheduled
// runs are recorded skipped_vm_off and Run now still starts it. Always false
// on Linux, without a box layer, and on a nil engine.
func (e *appsEngine) VMOffByHand(ctx context.Context) bool {
	if e == nil || e.vmOff == nil {
		return false
	}
	return e.vmOff(ctx)
}
