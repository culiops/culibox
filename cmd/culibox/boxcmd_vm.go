package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/doctor"
	"github.com/culiops/culibox/internal/storerefs"
)

// setupProbeTimeout bounds box setup's containment probe (a throwaway box).
const setupProbeTimeout = 2 * time.Minute

// runBoxDarwin serves `agent-box box …` on macOS, where boxes run in agent-box's
// own colima VM. Untagged (runBox gates it on GOOS) so its logic is tested on
// Linux against fakes.
func runBoxDarwin(a cliArgs, cfg config.Config, home string, cfgFiles []string, w io.Writer) int {
	// Absolute and clean, as serve and doctor derive it: the VM's paths are
	// built from this string.
	dataDir, err := filepath.Abs(cfg.ResolvedDataDir(home))
	if err != nil {
		fmt.Fprintf(w, "FAIL data dir: %v\n", err)
		return 1
	}
	l, err := newBoxLayerFor(cfg, dataDir, home, "darwin", boxvm.ExecRunner{},
		protectedDirsOf(cfg, dataDir, cfgFiles), a.Sub == "setup" && a.Recreate)
	if err != nil {
		fmt.Fprintf(w, "FAIL box VM: %v\n", err)
		return 1
	}
	l.pins = pinSource{cfg: cfg, home: home, dataDir: dataDir, xdg: xdgConfigHome(), cfgFiles: cfgFiles}
	return runBoxVM(context.Background(), a, cfg, l, w)
}

// runBoxVM is `box setup|stop|status` against the layer's VM. Only setup ever
// starts the VM.
func runBoxVM(ctx context.Context, a cliArgs, cfg config.Config, l *boxLayer, w io.Writer) int {
	switch a.Sub {
	case "status":
		return boxStatusVM(ctx, l, w)
	case "stop":
		return boxStopVM(ctx, a.Force, l, w)
	case "share":
		return boxShareVM(ctx, a, cfg, l, w)
	}
	return boxSetupVM(ctx, a, cfg, l, w)
}

func boxStatusVM(ctx context.Context, l *boxLayer, w io.Writer) int {
	st, err := l.vm.Status(ctx)
	switch {
	case err != nil:
		fmt.Fprintf(w, "FAIL box VM: %v\n", err)
		return 1
	case !l.vm.SetUp():
		fmt.Fprintln(w, "box VM: not set up (run `culibox box setup`)")
		return 0
	case !st.Running:
		fmt.Fprintln(w, "box VM: stopped (starts on the first boxed spawn)")
		return 0
	}
	fmt.Fprintf(w, "box VM: running, %s, mount %s, arch %s\n", st.Driver, st.MountType, st.Arch)
	l.adoptImage(ctx)
	rc := boxImageStatus(ctx, l.img, l.image, w)
	return max(rc, boxListStatus(ctx, l.cli, w))
}

// liveBoxes reads the box VM's running boxes: an idle box counts, since its
// session ends with the VM. Fail closed: a VM whose state cannot be read, or
// whose boxes cannot be listed, is an error, never "no boxes". vmRunning is
// false when colima reports the VM not running; that reading also covers other
// non-zero exits of `colima status`, so a caller must not act on the VM on that
// reading alone: stopped says colima itself confirmed the VM is stopped
// (boxvm.Status.Stopped). vmRunning is true when listing failed.
func liveBoxes(ctx context.Context, l *boxLayer) (vmRunning, stopped bool, running []box.BoxInfo, err error) {
	st, err := l.vm.Status(ctx)
	if err != nil {
		return false, false, nil, fmt.Errorf("cannot read the box VM's state (%v)", err)
	}
	if !st.Running {
		return false, st.Stopped, nil, nil
	}
	running, err = runningBoxes(ctx, l.cli)
	if err != nil {
		return true, false, nil, fmt.Errorf("listing boxes failed (%v)", err)
	}
	return true, false, running, nil
}

// runningBoxes lists the running boxes of the VM: the session boxes, and the
// app step boxes (stepbox.LabelStep), every CuliBox instance's, since a VM
// restart ends them all. Either listing failing is an error.
func runningBoxes(ctx context.Context, cli box.CLIClient) ([]box.BoxInfo, error) {
	var running []box.BoxInfo
	for _, label := range []string{box.LabelInstance, stepbox.LabelStep} {
		bs, err := cli.ListBoxes(ctx, label)
		if err != nil {
			return nil, err
		}
		for _, b := range bs {
			if b.State == "running" {
				running = append(running, b)
			}
		}
	}
	return running, nil
}

// liveBoxFolders names the workspace folders of the boxes a VM restart would
// end, each once (a box whose workspace label is empty by its name). Unlike
// noLiveBoxes, which
// leaves the "not running" reading to its callers, it is the whole answer, so it
// is stricter: a VM that is not running and not confirmed stopped (colima exited
// non-zero without saying "not running", or its socket still answers) is an
// error, because a box may still run. Errors mean "cannot be ruled out".
func liveBoxFolders(ctx context.Context, l *boxLayer) ([]string, error) {
	vmRunning, stopped, running, err := liveBoxes(ctx, l)
	if err != nil {
		return nil, err
	}
	if !vmRunning && !stopped {
		return nil, errors.New("the box VM's state is unclear (colima did not say it is stopped)")
	}
	folders := make([]string, 0, len(running))
	for _, b := range running {
		f := b.Workspace
		if f == "" {
			f = b.Name
		}
		if !slices.Contains(folders, f) {
			folders = append(folders, f)
		}
	}
	return folders, nil
}

// noLiveBoxes is the guard for an operation that ends every session in the VM
// (stop, setup -recreate) without -force: an idle box counts, since its session
// ends too. Fail closed (see liveBoxes). vmRunning is false when colima reports
// the VM not running; a caller must not act on the VM on that reading alone.
func noLiveBoxes(ctx context.Context, l *boxLayer, w io.Writer) (vmRunning, ok bool) {
	vmRunning, _, running, err := liveBoxes(ctx, l)
	if err != nil {
		fmt.Fprintf(w, "refusing: %v, so running boxes cannot be ruled out. Use -force.\n", err)
		return vmRunning, false
	}
	for _, b := range running {
		fmt.Fprintf(w, "running: %s %s\n", b.Name, b.Workspace)
	}
	if len(running) > 0 {
		fmt.Fprintf(w, "refusing: %d box(es) running (idle boxes count; their sessions would end). Use -force.\n", len(running))
		return true, false
	}
	return vmRunning, true
}

// boxStopVM stops the VM, refusing while any box runs (noLiveBoxes). Without
// -force, a VM that reads as not running is left alone: colima status exits
// non-zero for more than a stopped VM, and stopping on that reading could end
// live sessions with nothing checked.
//
// Past its guard, a stop is the person's word that the VM stays off: it marks
// the VM stopped by hand (F5), before colima stops it, so scheduled app runs
// do not start it again; a VM already stopped is marked too. Starting the VM
// by hand clears the mark.
func boxStopVM(ctx context.Context, force bool, l *boxLayer, w io.Writer) int {
	if !force {
		running, ok := noLiveBoxes(ctx, l, w)
		if !ok {
			return 1
		}
		if !running {
			markStoppedByHand(l, w)
			fmt.Fprintln(w, "box VM is not running; nothing to stop (use -force to stop it anyway)")
			return 0
		}
	}
	markStoppedByHand(l, w)
	if err := l.vm.Stop(ctx); err != nil {
		fmt.Fprintf(w, "FAIL box VM stop: %v\n", err)
		return 1
	}
	fmt.Fprintln(w, "box VM stopped")
	return 0
}

// markStoppedByHand marks the VM stopped by hand for box stop; a mark that
// cannot be written is a warning (the VM still stops; scheduled app runs may
// then start it).
func markStoppedByHand(l *boxLayer, w io.Writer) {
	if err := l.setVMStoppedByHand(true); err != nil {
		fmt.Fprintf(w, "WARN %v: scheduled app runs may start the box VM again\n", err)
	}
}

// boxSetupVM provisions and starts the VM, builds the image, proves the
// loopback block, and checks that the user's docker context is still theirs.
// The colima flags it starts with (boxvm.Config.StartArgs) keep the user's
// docker context and ~/.ssh/config untouched; the context check confirms it.
func boxSetupVM(ctx context.Context, a cliArgs, cfg config.Config, l *boxLayer, w io.Writer) int {
	set, err := cfg.ExtraCA()
	if err != nil {
		fmt.Fprintf(w, "FAIL extra-ca: %v\n", err)
		return 1
	}
	printExtraCA(w, set, time.Now())
	if major := boxvm.MacOSMajor(ctx); major != 0 && major < 13 {
		fmt.Fprintf(w, "FAIL macOS %d: the box VM needs macOS 13+ (vz + virtiofs)\n", major)
		return 1
	}
	vctx, vcancel := context.WithTimeout(ctx, 10*time.Second)
	ver := boxvm.ColimaVersion(vctx, l.vm.Config())
	vcancel()
	if !boxSetupColimaFloor(ver, l.vm.SetUp(), w) {
		return 1
	}
	// -recreate deletes the VM, which ends every session in it. A "not running"
	// reading is not enough to go ahead: Status returns it for any non-zero
	// `colima status` exit, even while the VM runs, and then no box can be
	// listed. So, as with stop, only -force deletes on that reading.
	if a.Recreate && !a.Force {
		running, ok := noLiveBoxes(ctx, l, w)
		if !ok {
			return 1
		}
		if !running {
			fmt.Fprintln(w, "refusing: the box VM reads as not running, so running boxes cannot be ruled out, "+
				"and -recreate deletes it. Use -recreate -force.")
			return 1
		}
	}
	// The folder list is read (or derived, on a first setup) before the VM is
	// provisioned, so a new VM starts with it. A list that only differs from
	// what a set-up VM has applied is a stop and start, never a recreate.
	svc, err := newCLIShareSvc(ctx, cfg, l)
	if err != nil {
		fmt.Fprintf(w, "FAIL box VM folders: %v\n", err)
		return 1
	}
	defer svc.Close()
	if svc.corrupt != nil {
		fmt.Fprintf(w, "FAIL box VM folders: %v\n", svc.corrupt)
		return 1
	}
	if l.vm.SetUp() && !a.Recreate {
		if kind, err := l.vm.DriftKind(); err == nil && kind == boxvm.DriftMountsOnly {
			fmt.Fprintln(w, "the box VM's folder list changed; applying it (a VM stop and start)")
			if rc := applyShares(ctx, a.Force, svc, l, w); rc != 0 {
				return rc
			}
		}
	}
	if err := l.vm.Provision(ctx, a.Recreate, w); err != nil {
		fmt.Fprintf(w, "FAIL box VM: %v\n", err)
		return 1
	}
	// The person started the VM: scheduled app runs may start it again (F5).
	l.vmStartedByHand()
	st, err := l.vm.Status(ctx)
	if err != nil || !st.Running {
		fmt.Fprintf(w, "FAIL box VM: not running after start (%v)\n", err)
		return 1
	}
	if want := l.vm.Config().DockerSocket(); st.DockerSocket != want {
		fmt.Fprintf(w, "FAIL box VM: docker socket is %q, CuliBox expects %q\n", st.DockerSocket, want)
		return 1
	}
	if st.MountType != "virtiofs" {
		fmt.Fprintf(w, "WARN box VM: mount type %s (virtiofs is about 3.5x faster); run `culibox box setup -recreate`\n", st.MountType)
	}
	fmt.Fprintf(w, "PASS box VM: running (%s, %s)\n", st.Driver, st.MountType)
	l.adoptImage(ctx)
	// The VM's one Docker store serves every CuliBox on this Mac, so the prune
	// asks l.img (the VM's docker) and reads the same config places as on Linux.
	l.pins.cfg = cfg
	if rc := boxSetupAndPrune(ctx, l.img, l.image, a, l.pins, time.Now(), l.goos, w); rc != 0 {
		return rc
	}
	pctx, cancel := context.WithTimeout(ctx, setupProbeTimeout)
	defer cancel()
	if err := boxvm.ProbeLoopback(pctx, boxvm.ThrowawayProbe(l.cli, l.image)); err != nil {
		fmt.Fprintf(w, "FAIL containment: %v\n", err)
		return 1
	}
	fmt.Fprintln(w, "PASS containment: a box cannot reach the Mac's loopback services")
	switch err := boxvm.CheckUserDockerContext(ctx, l.dockerBin); {
	case errors.Is(err, boxvm.ErrContextUnchecked):
		fmt.Fprintf(w, "WARN docker context: %v\n", err)
	case err != nil:
		fmt.Fprintf(w, "FAIL docker context: %v\n", err)
		return 1
	default:
		fmt.Fprintln(w, "PASS docker context: yours is untouched")
	}
	r := doctor.ClaudeBoxToken(cfg, doctor.StoreFor(cfg, l.dataDir),
		doctor.AccountStoreFor(cfg, l.dataDir), storerefs.ReadAccounts(l.dataDir), account.ReadPersonal(l.dataDir))
	fmt.Fprintf(w, "%s %s: %s\n", r.Status, r.Check, r.Detail)
	return 0
}
