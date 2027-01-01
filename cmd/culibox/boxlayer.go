package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	boximage "github.com/culiops/culibox/docker/culibox"
	"github.com/culiops/culibox/internal/auth"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxaddr"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/datacompat"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/proxyline"
	"github.com/culiops/culibox/internal/vmshares"
)

// verifyTimeout bounds the containment probe of a new box. The spawn holds the
// box manager's operation lock while it runs, so a hung exec must not hold it
// (and every other spawn) indefinitely. A var so a test can shorten it.
var verifyTimeout = 30 * time.Second

// prepareVMTimeout bounds a boxed spawn's wait for the VM. The session layer
// calls prepare with a context that never ends, and EnsureRunning holds the
// VM's single-slot lock while `colima status` runs, so a wedged hostagent
// would otherwise block this spawn and every later boxed spawn until restart.
// It bounds only the wait: a VM start is detached and has its own cap (120 s).
// A var so a test can shorten it.
var prepareVMTimeout = 3 * time.Minute

// imageCheckTimeout bounds Prepare's image check (two quick docker calls).
const imageCheckTimeout = 30 * time.Second

// vmStartPassTimeout bounds one reconcile+reclaim pass (at boot, or after
// prepare starts the VM), as sweepBoxes bounds the sweep: both docker listings
// and the reclaim's per-box re-check run under the operation lock.
const vmStartPassTimeout = 2 * time.Minute

// boxLayer is the containment layer and how to reach its docker daemon.
//
// dockerArgs is the ONE slice of global docker flags (on darwin: the VM's
// socket and docker config dir). Every docker caller takes it from here — the
// box client, execArgv, the bundle prober and the image commands — because a
// caller without it reaches the user's own daemon, outside the VM's loopback
// block. Empty on Linux.
type boxLayer struct {
	boxes      *box.Manager
	vm         *boxvm.VM // nil off darwin
	dockerBin  string
	dockerArgs []string
	cli        box.CLIClient
	img        boximage.Docker
	image      string             // the fallback box image (box_image)
	adoptable  bool               // box_image is unset: a legacy default image may be adopted (adoptImage)
	goos       string             // runtime.GOOS as the layer was built
	dataDir    string             // the absolute data dir, for the store doctor and box setup read
	pins       pinSource          // where `box setup` looks for the images instances pin (set by runBoxDarwin)
	protected  []box.ProtectedDir // CuliBox's own host dirs (config, profiles, bundle); no VM share may overlap them
	stateRoot  string             // where box homes and the bundle live; resolved on darwin
	// onStop is the box-stop hook, installed after the box manager exists
	// (setOnStop): the hook needs the clone hooks, which need this layer.
	onStop atomic.Pointer[func(name, workspace string)]
	// audit is the audit store's sink for the box manager's keep-pass rows,
	// installed once the store exists (setAudit); nil until then, and the rows
	// are then not written (the pass logs that and goes on).
	audit atomic.Pointer[func(broker.CredEvent) error]
	// liveProtected lists the Library's program folders (setLiveProtected); nil =
	// none. Never part of protected, which the VM folder rules read too: a box
	// only reads a program folder, so a VM share may hold one.
	liveProtected atomic.Pointer[func() []box.ProtectedDir]
	// daemon is the local docker daemon's state (nil on darwin: the box VM starts
	// on the first boxed spawn, and prepare reports what stops it). See boxdaemon.go.
	daemon *daemonWatch
	// addrs is the one box-address cache the egress proxy and the credential
	// broker share (both OSes). One instance on purpose: the proxy drops a box's
	// entry when its session ends or a probe re-verifies a recreated box, and a
	// second cache would never be cleared. nil only for a layer built by hand in
	// a test.
	addrs *boxaddr.Cache
	// relayKey is the secret CuliBox's relay and the broker and egress
	// listeners prove to each other before the relay's PROXY line is read
	// (#114, #118: it never crosses the wire). One per data directory, loaded
	// once per daemon start by loadRelayKey. Zero off darwin (Linux has no
	// relay) and zero when relay2.secret could not be read, in which case the
	// darwin listeners and the relay refuse to start.
	relayKey proxyline.Key
	// reclaimErr remembers the last reclaim error that was logged, so one that
	// is still there on the next pass is not logged again.
	reclaimErr logOnChange
	// reclaimKept remembers the kept box homes last logged (#330), so the same
	// set is not logged on every pass.
	reclaimKept logOnChange
	// reclaimHeld is the same for the homes reclaim keeps because a folder to
	// keep for their profile could not be moved out of them yet.
	reclaimHeld logOnChange
	// egressProbe is egress.Probe; a test replaces it.
	egressProbe func(ctx context.Context, p *egress.Proxy, box string, t egress.ProbeTarget, exec egress.ExecInput) error
	// ctl is the VM folder control (macOS, set by the daemon): while it reports
	// an apply, spawns are refused instead of racing the VM restart.
	ctl vmControl
	// foldersOK is the VM folder check's verdict: the colima.yaml (mtime, size)
	// a passing check ran against, nil = unverified. Every layer starts
	// unverified (a failure in another process or before a restart is in no
	// memory here), and any change to colima.yaml (an apply, from any process)
	// makes it unverified again. Until verified, every spawn runs the check.
	foldersOK atomic.Pointer[yamlStamp]
	// appRuns names the app runs in progress (the apps engine sets it): a VM
	// restart ends their step boxes, so the folder apply names them.
	appRuns atomic.Pointer[func() []string]
	// sweepLocksNoBoxes is boxes.SweepGuardLocksNoBoxes; a test replaces it.
	sweepLocksNoBoxes func()
	// adoptMu guards adoptDone: set once the daemon has given a definitive
	// answer, after which adoptImage does nothing. adoptErr keeps the retried
	// failure from filling the log.
	adoptMu   sync.Mutex
	adoptDone bool
	adoptErr  logOnChange
}

// yamlStamp identifies one written colima.yaml.
type yamlStamp struct {
	mtime time.Time
	size  int64
}

// relaySecretFile is the relay key's file in the data directory. The name pairs
// with the AGENTBOX-RELAY2 hello: it is the key of the challenge-response
// handshake, where the key never crosses the wire (#118).
const relaySecretFile = "relay2.secret"

// retiredRelaySecretFile is the v1 relay key's file. v1 sent that key in clear
// on every connection, so whatever held a port while CuliBox did not, or read
// the loopback interface, may have learned it. It is never loaded again:
// loadRelayKey deletes it. A new file name, not a stamp inside the old file,
// because auth.NewCookieAuth owns the 32-byte format and refuses anything that
// is not exactly that.
const retiredRelaySecretFile = "relay.secret"

// loadRelayKey reads, or creates, the relay key for this data directory and
// sets l.relayKey. Off darwin (no VM, so no relay) it does nothing, and leaves
// any relay.secret there alone. On darwin it first deletes the retired v1 key
// file (best effort: a failure is logged, without any key, and the load goes
// on). It uses the same helper and protection as broker.secret and
// cookie.secret: 32 random bytes, mode 0600 in the 0700 data directory, an
// unreadable existing file is an error and is never overwritten. An error
// leaves the key zero, and a zero key fails closed everywhere it is used.
func (l *boxLayer) loadRelayKey() error {
	if l.vm == nil {
		return nil
	}
	retired := filepath.Join(l.dataDir, retiredRelaySecretFile)
	if err := os.Remove(retired); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("relay: could not remove the retired %s (%v); it is no longer used", retired, err)
	}
	path := filepath.Join(l.dataDir, relaySecretFile)
	sec, err := auth.NewCookieAuth(path)
	if err != nil {
		// A wrong-length file is a newer CuliBox's: the helper's message already
		// names the path and the way out, and no permission fix applies.
		if errors.Is(err, datacompat.ErrNewer) {
			return fmt.Errorf("relay secret: %w", err)
		}
		// The helper words its error for the cookie secret and repeats the path.
		// Keep only the OS error and say what this file is and what fixes it.
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return fmt.Errorf("relay secret %s cannot be read or created (%w); delete it (CuliBox creates a new one and replaces the relay once); fixing its permissions keeps the old key", path, err)
	}
	k, err := proxyline.KeyFromBytes(sec.Secret())
	if err != nil {
		// The helper only returns 32 bytes, so what KeyFromBytes refuses is an
		// all-zero file, which no listener accepts as a key. It is readable, so
		// the fix is a new file.
		return fmt.Errorf("relay secret %s is all zero, which is not a key; delete it and restart CuliBox to create a new one", path)
	}
	l.relayKey = k
	return nil
}

// newBoxLayer builds the containment layer, or reports why it is unavailable.
// On darwin the layer exists whenever colima and docker resolve. Whether the
// VM is set up, running and has a fitting image is decided per spawn (prepare),
// and reaches the user as ErrBoxUnavailable with its remedy. Nothing here
// starts the VM (D3). protected are the directories besides the state root a
// workspace must not overlap (config, profiles); nil off the serve path.
func newBoxLayer(cfg config.Config, dataDir, home, goos string, runner boxvm.Runner, protected []box.ProtectedDir) (*boxLayer, error) {
	return newBoxLayerFor(cfg, dataDir, home, goos, runner, protected, false)
}

// hostSize reads the machine's CPUs and RAM for sizing the box VM; a test replaces it.
var hostSize = boxvm.HostSize

// newBoxLayerFor is newBoxLayer with fresh: true for `box setup -recreate`, which
// sizes the new VM from the host instead of keeping the one it is deleting. Every
// other caller (serve, doctor, status, stop, plain setup) keeps an existing VM's
// size, so they all agree with what is on disk.
func newBoxLayerFor(cfg config.Config, dataDir, home, goos string, runner boxvm.Runner, protected []box.ProtectedDir, fresh bool) (*boxLayer, error) {
	bin, err := box.LookDocker(cfg.DockerBin)
	if err != nil {
		return nil, err
	}
	l := &boxLayer{protected: protected, goos: goos, dockerBin: bin, image: cfg.BoxImageOrDefault(), adoptable: cfg.BoxImage == "", stateRoot: dataDir, dataDir: dataDir}
	if goos == "darwin" {
		colima, err := boxvm.LookColima(cfg.ColimaBin)
		if err != nil {
			return nil, err
		}
		hostCPUs, hostMem := hostSize()
		configFor := boxvm.ConfigFor
		if fresh {
			configFor = boxvm.ConfigForFresh
		}
		vcfg := configFor(cfg, dataDir, home, colima, bin, hostCPUs, hostMem)
		vcfg.Fold = true // goos == "darwin" here: APFS compares case-insensitively
		l.vm = boxvm.NewVM(vcfg, runner)
		l.vm.SetShares(bootShares(dataDir, l.vm.Config(), protected))
		// Symlink-resolved: the VM mounts these paths, so every path a box
		// mounts or a workspace is checked against must be spelled the same way.
		vc := l.vm.Config()
		l.stateRoot = vc.Root
		l.dockerArgs = vc.DockerArgs()
	}
	l.cli = box.CLIClient{Bin: bin, Args: l.dockerArgs}
	if l.vm == nil {
		l.daemon = newDaemonWatch(l.cli.Ping, daemonTTL)
	}
	l.addrs = newBoxAddrs(l.cli, cfg.BoxInstance())
	l.img = boximage.Docker{Bin: bin, Args: l.dockerArgs}
	o := l.options(cfg)
	o.Protected = protected
	// The image build trusts the same CAs as the boxes; with a load error it
	// gets none, and the manager refuses every boxed spawn (ExtraCAErr).
	l.img.ExtraCA = o.ExtraCA.PEM()
	m, err := box.New(o)
	if err != nil {
		return nil, err
	}
	l.boxes = m
	return l, nil
}

// bootRuntimeNote is serve's log line for a boot probe that could not read
// docker's runtimes, "" when it could. Only serve logs it: the one-shot
// commands build a layer only to ask questions (#385).
func (l *boxLayer) bootRuntimeNote() string {
	err := l.boxes.BootRuntimeErr()
	if err == nil {
		return ""
	}
	return fmt.Sprintf("box: could not read docker's runtimes (%v); they are read again before the first box is created", err)
}

// setOnStop installs the hook the box manager calls after it stops a box (see
// box.Options.OnStop). Call once at boot; nil removes it.
func (l *boxLayer) setOnStop(f func(name, workspace string)) {
	if f == nil {
		l.onStop.Store(nil)
		return
	}
	l.onStop.Store(&f)
}

// setAudit installs the audit store the box manager's keep-pass rows go to
// (box.Options.Audit). Call once at boot; nil removes it.
func (l *boxLayer) setAudit(f func(broker.CredEvent) error) {
	if f == nil {
		l.audit.Store(nil)
		return
	}
	l.audit.Store(&f)
}

// setLiveProtected installs the list of the Library's program folders, which
// every workspace check asks (box.Options.LiveProtected). Call once at boot,
// before the first check.
func (l *boxLayer) setLiveProtected(f func() []box.ProtectedDir) { l.liveProtected.Store(&f) }

// options is what the box manager is built with. Off darwin there are no hooks:
// Linux behaves exactly as before the VM existed.
func (l *boxLayer) options(cfg config.Config) box.Options {
	// Loaded once. The daemon refuses to boot on a bad extra_ca_certs, but a
	// layer built any other way must still fail closed: ExtraCAErr refuses
	// every boxed spawn.
	extra, extraErr := cfg.ExtraCA()
	o := box.Options{
		DockerBin:  l.dockerBin,
		DockerArgs: l.dockerArgs,
		Image:      l.image,
		Instance:   cfg.BoxInstance(),
		IdleTTL:    cfg.BoxIdleTTL(),
		StateRoot:  l.stateRoot,
		Client:     l.cli,
		PidsLimit:  cfg.BoxPidsLimit,
		TmpSize:    cfg.BoxTmpSize,
		Memory:     cfg.BoxMemory,
		CPUs:       cfg.BoxCPUs,
		ExtraCA:    extra,
		ExtraCAErr: extraErr,
		// Both OSes: every box sits on the egress network (darwin through the
		// option (c) relay, since #69) and has its guard files read-only in
		// place (darwin since #68: the full read-only self-bind of .git held
		// through colima virtiofs on a Mac, the partial overlay did not).
		EgressAll:    true,
		GuardInPlace: true,
		OnStop: func(name, workspace string) {
			if f := l.onStop.Load(); f != nil {
				(*f)(name, workspace)
			}
		},
		LiveProtected: func() []box.ProtectedDir {
			if f := l.liveProtected.Load(); f != nil {
				return (*f)()
			}
			return nil
		},
		// The kept stores' rows, for the store's profile: the keep pass's
		// (box_kept, box_kept_held) with the actor "culibox", like the clone
		// merge's (cloneHooks.mergeAudit), and a forget's (box_kept_forget)
		// with the person the web layer names.
		Audit: func(actor, action, name, detail string) error {
			f := l.audit.Load()
			if f == nil {
				return errors.New("no audit store")
			}
			return (*f)(broker.CredEvent{Action: action, Kind: "box", Name: name, Actor: actor, Detail: detail})
		},
	}
	o.Prepare = l.prepareHook()
	if l.vm != nil {
		// EgressAll (above) fences every box, so the manager checks them with
		// Egress.Verify and Egress.Recheck instead; this hook is not reached for a
		// box today, which is why Options.Recheck has no implementation here (#441).
		o.Verify = l.verify
		// #72: the context-path identity, read in the VM (Linux records it on the
		// host and needs no hook).
		o.VMIDs = l.vmIDs
		// #442: a reused box's mount table, read in the VM where dockerd and the
		// box's pids are (Linux reads its own /proc and needs no hook).
		o.MountTables = l.vmMountTables
		o.Shares = l.shareView
		// #96: on a case-insensitive Mac volume the read-only bind of a guarded
		// file covers one spelling of its name; the file is also locked on the
		// Mac (uchg) while a box spawned in place runs. Only where the OS has
		// the flags: a darwin layer built on Linux (tests) has none.
		o.LockGuards = box.GuardLocksSupported()
		// Reachable only asks; it never starts the VM. The sweep skips while it
		// is stopped instead of reaping on a failed listing.
		o.Reachable = l.vm.Running
	}
	return o
}

// setAppRuns hands the layer the apps engine's names of its runs in progress.
func (l *boxLayer) setAppRuns(f func() []string) { l.appRuns.Store(&f) }

// runningAppRuns names the app runs in progress; none before the engine set
// its reader.
func (l *boxLayer) runningAppRuns() []string {
	if f := l.appRuns.Load(); f != nil {
		return (*f)()
	}
	return nil
}

// appsPrepare is prepareHook for an app run (appsReady): the same checks, and
// whether this call started the box VM (never on Linux, which has none).
func (l *boxLayer) appsPrepare(ctx context.Context) (bool, error) {
	if l.vm == nil {
		return false, l.prepareLinux(ctx)
	}
	return l.prepareVM(ctx)
}

// prepareHook is the layer's Prepare for a boxed spawn (box.Options.Prepare).
// darwin: prepare starts the VM, adopts the legacy default, then checks the
// image. Linux: prepareLinux, the daemon and image checks. An app run uses
// the same through appsPrepare.
func (l *boxLayer) prepareHook() func(context.Context) error {
	if l.vm == nil {
		return l.prepareLinux
	}
	return l.prepare
}

// prober is the config bundle's MCP probe, on the same daemon as the boxes.
func (l *boxLayer) prober(image string) bundle.ImageProber {
	return bundle.ImageProber{Docker: l.dockerBin, Args: l.dockerArgs, Image: image}
}

// adoptImage gives an upgraded install's pre-rename default image
// (config.LegacyDefaultBoxImage) the new default name, by docker tag, when
// box_image is unset and the new name is missing. The old tag is never deleted.
// It never fails a caller: a daemon that does not answer is logged once per
// distinct error and tried again on the next call, and after any definitive
// answer (adopted, already there, or neither image present) it does nothing.
func (l *boxLayer) adoptImage(ctx context.Context) {
	if l == nil || !l.adoptable {
		return
	}
	l.adoptMu.Lock()
	defer l.adoptMu.Unlock()
	if l.adoptDone {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, imageCheckTimeout)
	defer cancel()
	adopted, err := boximage.AdoptLegacyDefault(ctx, l.img, config.DefaultBoxImage, config.LegacyDefaultBoxImage)
	if err != nil {
		if l.adoptErr.changed(err.Error()) {
			log.Printf("box image: could not adopt %s as %s: %v (tried again before the next spawn)", config.LegacyDefaultBoxImage, config.DefaultBoxImage, err)
		}
		return
	}
	l.adoptDone = true
	if adopted {
		log.Print(adoptedImageMsg)
	}
}

// prepareLinux is the Linux boxed spawn's Prepare hook (#154, DC19), in order:
//  1. a stopped or not-permitted daemon is refused with its reason and fix;
//  2. the legacy default image is adopted under the new name (box_image unset);
//  3. a box image that is missing is refused with the command that gets it.
//
// The image check refuses only a MISSING image, which `docker run --pull=never`
// fails on anyway, so what is refused does not change; the spawn just says so
// sooner and names the fix. A wrong-architecture or older image still runs on
// Linux, as before, and an inspect that fails for another reason passes: the
// spawn's own docker calls report what is wrong, and a refusal here would be a
// guess. Darwin's prepare replaces this hook.
func (l *boxLayer) prepareLinux(ctx context.Context) error {
	if l.daemon != nil {
		if err := l.refuseUnusableDaemon(ctx); err != nil {
			return err
		}
	}
	l.adoptImage(ctx)
	ictx, cancel := context.WithTimeout(ctx, imageCheckTimeout)
	defer cancel()
	st, err := l.img.Inspect(ictx, l.image)
	if err != nil {
		return nil
	}
	if msg := linuxImageRefusal(l.image, st); msg != "" {
		return imageNext(fmt.Errorf("%w: %s", box.ErrBoxUnavailable, msg), l.image)
	}
	return nil
}

// linuxImageRefusal is the sentence for a box image that is not on this
// machine, or "" when it is present (any architecture or age). A remote or
// dated image gets ImageState.CheckFor's own sentence (for a missing image it
// never reads the architecture). Any other name is a local one, which `box
// setup` builds or pulls, so the sentence does not say which.
func linuxImageRefusal(image string, st boximage.ImageState) string {
	if st.Present {
		return ""
	}
	if boximage.IsRemote(image) || boximage.IsDated(image) {
		_, msg := st.CheckFor(image, "")
		return msg
	}
	return "The box image is not on this machine: run `culibox box setup` (the box image is about 4 GB)."
}

// imageNext tags an image refusal with the setup step, except for a local
// pinned (dated) box_image: CuliBox never builds, rebuilds or pulls it, so its
// refusal keeps its config line and has no setup button. A remote ref is
// checked as remote even when its tag is dated (CheckFor says `box setup` pulls
// it), so it keeps the setup step.
func imageNext(err error, image string) error {
	if boximage.IsDated(image) && !boximage.IsRemote(image) {
		return err
	}
	return box.WithNext(err, box.NextSetupImage)
}

// prepare readies the VM for a boxed spawn: started (lazily), and holding an
// image this daemon can run. It runs outside the manager's operation lock.
//
// The first boxed spawn after boot waits here while the VM starts (20–30 s;
// colima start is capped at 120 s). Nothing in between times that out:
// main.go's http.Server sets no WriteTimeout and the UI's spawn POST has no
// deadline, so the spawn simply takes longer and no "starting the box VM"
// state is needed in the UI (spec §3.6).
//
// A boxed spawn is the person's: when it starts the VM, the "stopped by
// hand" mark is cleared (F5; an app run's appsPrepare leaves it).
func (l *boxLayer) prepare(ctx context.Context) error {
	started, err := l.prepareVM(ctx)
	if started {
		l.vmStartedByHand()
	}
	return err
}

// prepareVM is prepare, and also says whether this call started the box VM
// (an app run logs it).
func (l *boxLayer) prepareVM(ctx context.Context) (started bool, err error) {
	if l.ctl != nil && l.ctl.Applying() {
		return started, box.ErrVMRestarting
	}
	vctx, vcancel := context.WithTimeout(ctx, prepareVMTimeout)
	started, err = l.vm.EnsureRunning(vctx)
	vcancel()
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return started, box.WithNext(fmt.Errorf("%w: the box VM did not answer within %s; check `culibox box status`",
				box.ErrBoxUnavailable, prepareVMTimeout), box.NextRetry)
		}
		if errors.Is(err, boxvm.ErrStartFailed) {
			// colima's own lines go to the log only; the browser gets a CuliBox
			// sentence (#235). The disk-shrink refusal names its fix (#368). The
			// reason may also be CuliBox's own (keeping the disk size), so the
			// sentence does not say it is colima's.
			log.Printf("box VM: %v", err)
			if errors.Is(err, boxvm.ErrVMDiskShrink) {
				// A destructive fix CuliBox never runs for the user (#389).
				return started, box.WithNextCommand(fmt.Errorf("%w: %w", box.ErrBoxUnavailable, boxvm.ErrVMDiskShrink), "culibox box setup -recreate -force")
			}
			return started, box.WithNext(fmt.Errorf("%w: the box VM did not start (CuliBox's log has the reason); check `culibox box status` and `culibox doctor`", box.ErrBoxUnavailable), box.NextRetry)
		}
		refusal := fmt.Errorf("%w: %v", box.ErrBoxUnavailable, err)
		if errors.Is(err, boxvm.ErrNotSetUp) {
			return started, box.WithNext(refusal, box.NextSetupImage)
		}
		return started, refusal
	}
	if started {
		// Every box in a freshly started VM is a leftover from before it
		// stopped, and the boot pass skipped them while the VM was down.
		l.reconcileAndReclaim(context.WithoutCancel(ctx))
	}
	if started || !l.foldersVerified() {
		mctx, mcancel := context.WithTimeout(ctx, imageCheckTimeout)
		err := l.verifyMounts(mctx, started)
		mcancel()
		if errors.Is(err, boxvm.ErrColimaCacheMount) {
			// The error carries its own fix (upgrade colima, recreate); doctor
			// would only repeat it (#368).
			log.Printf("box VM folders: %v", err)
			return started, box.WithNextCommand(fmt.Errorf("%w: %w", box.ErrBoxUnavailable, boxvm.ErrColimaCacheMount), "brew upgrade colima")
		}
		if err != nil {
			return started, box.WithNext(fmt.Errorf("%w: the box VM's folders do not match its folder list (%v); run `culibox doctor`", box.ErrBoxUnavailable, err), box.NextVMFolders)
		}
	}
	ictx, cancel := context.WithTimeout(ctx, imageCheckTimeout)
	defer cancel()
	arch, err := l.img.ServerArch(ictx)
	if err != nil {
		return started, fmt.Errorf("%w: %v", box.ErrBoxUnavailable, err)
	}
	l.adoptImage(ictx)
	st, err := l.img.Inspect(ictx, l.image)
	if err != nil {
		return started, fmt.Errorf("%w: %v", box.ErrBoxUnavailable, err)
	}
	// A stale image (older Dockerfile) only warns in doctor and still runs.
	if fatal, msg := st.CheckFor(l.image, arch); fatal {
		return started, imageNext(fmt.Errorf("%w: %s", box.ErrBoxUnavailable, msg), l.image)
	}
	return started, nil
}

// verify proves a new box cannot reach the Mac's loopback services, by running
// the probe inside the real container. Fail closed: a probe that cannot run is
// a refusal.
func (l *boxLayer) verify(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	err := boxvm.ProbeLoopback(ctx, l.execNode(name))
	if err != nil {
		return fmt.Errorf("%w: %v", box.ErrBoxUnavailable, err)
	}
	return nil
}

// vmIDsTimeout bounds the VM identity read of a boxed spawn: the workspace, its
// guards and the context paths, in one `colima ssh`. The box manager runs it
// under its operation lock, so a wedged `colima ssh` holds every other spawn up
// to this long. Measured on a Mac (M2 mini, colima 0.10.3, 2026-11-10, #122) the
// whole read-and-compare added a median of 0.32 s to a spawn whose slowest run
// took 4.1 s in total, so 10 s is about thirty times the median and more than
// twice the slowest whole spawn; the earlier 30 s only lengthened a stall. A read
// that does take longer is refused, never let through (spawn again). A var so a
// test can shorten it.
var vmIDsTimeout = 10 * time.Second

// vmIDs is box.Options.VMIDs on macOS: the identity of each path as the VM
// sees it, which is the one the box's bind mount shows (a Mac inode number is
// not). It only asks; a stopped VM is an error, never a start.
func (l *boxLayer) vmIDs(ctx context.Context, paths []string) ([]box.FileID, error) {
	ctx, cancel := context.WithTimeout(ctx, vmIDsTimeout)
	defer cancel()
	ids, err := l.vm.PathIDs(ctx, paths)
	if err != nil {
		return nil, err
	}
	out := make([]box.FileID, len(ids))
	for i, id := range ids {
		out[i] = box.FileID{Dev: id.Dev, Ino: id.Ino, Birth: id.Birth}
	}
	return out, nil
}

// vmMountTables is box.Options.MountTables on macOS: the VM's own mount table
// and the one of a box's first process pid there, read in the VM, where dockerd
// makes the binds and numbers the pids, for the mount check of a reused box
// (#442), once the same script has looked up each path of look in the VM (so
// virtiofs drops the bind of a path replaced on the Mac before the table is
// read). One `colima ssh` under the box manager's operation lock, like vmIDs,
// which a reuse makes just before it: bounded by the same vmIDsTimeout, whose
// measured basis is one such ssh. It only asks; a stopped VM is an error.
func (l *boxLayer) vmMountTables(ctx context.Context, pid int, look []string) ([]byte, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, vmIDsTimeout)
	defer cancel()
	return l.vm.MountTables(ctx, pid, look)
}

// execNode runs `node -e <script>` in the named box and returns its stdout. Node
// is named by absolute path (box.InBoxNode), never through the box PATH: the
// loopback check's answer is trusted, and an agent can plant a `node` in its
// writable ~/go/bin (#430). It runs as box.ProbeUser from the read-only root
// (-u, -w /), not as the box's own user from a folder the agent writes (#441).
// Only for a box this process has just created: a box found running is checked
// by egressRecheck, which never execs into it.
func (l *boxLayer) execNode(name string) boxvm.ExecFunc {
	return func(ctx context.Context, script string) (string, error) {
		return l.cli.Run(ctx, []string{"exec", "-u", box.ProbeUser(), "-w", "/", name, box.InBoxNode, "-e", script})
	}
}

// egressExec runs the egress probe's script in the named box. The credential
// goes to `node -e` on stdin only (docker exec -i), never in argv or env. Node is
// named by absolute path for the same reason as in execNode (#430), and it runs
// as box.ProbeUser from / for the same reason too (#441). For a box this process
// has just created only (see execNode).
func (l *boxLayer) egressExec(name string) egress.ExecInput {
	return func(ctx context.Context, script, stdin string) (string, error) {
		return l.cli.RunInput(ctx, []string{"exec", "-i", "-u", box.ProbeUser(), "-w", "/", name, box.InBoxNode, "-e", script}, stdin)
	}
}

// boxEgress is the box.Egress serve hands the box manager: the fresh check of a
// new box (egressVerify) and the check of a box found already running
// (egressRecheck). Recheck is never left out: without it the manager falls back
// to Verify, which runs inside the box, next to whatever the agent left running
// there (#441); a test pins that this Recheck never execs into the box. On Linux
// a box gets a socket of its own and no network; on macOS the egress network.
func (l *boxLayer) boxEgress(svc *egress.Service) box.Egress {
	eg := box.Egress{Verify: l.egressVerify(svc)}
	if svc.HasSockets() {
		eg.Sockets, eg.Port = svc, svc.Port()
	} else {
		eg.Network = svc.Network()
	}
	eg.Recheck = l.egressRecheck(svc, eg.AddHosts)
	return eg
}

// egressVerify is box.Egress.Verify: it proves a box this process has just
// created is contained by the egress network and allowlist, by running the probe
// inside the real container against the live proxy. A box found already running
// is checked by egressRecheck instead (#441). Fail closed: a proxy that cannot
// start or a probe that cannot run is a refusal.
func (l *boxLayer) egressVerify(svc *egress.Service) func(ctx context.Context, name string) error {
	return func(ctx context.Context, name string) error {
		ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
		defer cancel()
		if err := l.egressCheck(ctx, svc, name, l.egressExec(name), l.execNode(name)); err != nil || !svc.HasSockets() {
			return err
		}
		// What the probe saw from inside, read once from outside: no network at all.
		if err := l.checkBoxNetwork(ctx, name, box.NoNetwork); err != nil {
			return l.refusal(err)
		}
		return nil
	}
}

// egressCheck is the pass/fail logic both checks share. probeName is the
// principal the proxy's credential is minted for: the box whose socket the probe
// uses, or else the probe's own container, whose address the source check then
// expects. With sockets the probe first waits for the forwarder to listen. exec runs the egress probe's script (credential on
// stdin) and execNode the darwin loopback script, each in whatever container the
// caller chose.
//
// darwin adds the loopback check after the egress probe. The network is
// --internal there too, but its gateway is the relay's address inside the VM, so
// the probe's DIRECT/DNS legs prove the VM rules only for the paths they try;
// the loopback check proves the Mac's loopback services stay unreachable
// through the gateway. It runs second because the probe's
// ALLOW 200 is its positive control (a fenced box's DNS is closed, so the plain
// check's DNS control cannot be used); a probe that fails never reaches it.
func (l *boxLayer) egressCheck(ctx context.Context, svc *egress.Service, probeName string, exec egress.ExecInput, execNode boxvm.ExecFunc) error {
	ep, err := svc.Ready(ctx)
	if err != nil {
		return fmt.Errorf("%w: %v", box.ErrBoxUnavailable, err)
	}
	probe := l.egressProbe
	if probe == nil {
		probe = egress.Probe
	}
	err = probe(ctx, svc.Proxy(), probeName, egress.ProbeTarget{ProxyHost: ep.ProxyHost, Port: ep.Port,
		Wait: svc.HasSockets()}, exec)
	if err == nil && l.goos == "darwin" {
		err = boxvm.ProbeLoopbackBound(ctx, execNode)
	}
	if err != nil {
		return l.refusal(err)
	}
	return nil
}

// refusal is a failed check as the box manager gets it: ErrBoxUnavailable, with
// the darwin hint (and its copy-only command) when the VM's provision config has
// drifted.
func (l *boxLayer) refusal(err error) error {
	hint := l.recreateHint()
	refusal := fmt.Errorf("%w: %v%s", box.ErrBoxUnavailable, err, hint)
	if hint != "" {
		// A destructive fix CuliBox never runs for the user (#389).
		return box.WithNextCommand(refusal, "culibox box setup -recreate")
	}
	return refusal
}

// stepCheckBase is the name the throwaway containers of stepVerify are named
// after (recheckName adds "-recheck-<8 hex>"). It is not a box name, so no
// CuliBox pass that selects by name (the step sweep's ab-step-<16 hex>, the box
// names) ever matches it, and the containers carry no label.
const stepCheckBase = "ab-stepcheck"

// stepVerify is the containment check of app step boxes (apps D2, I1), handed
// to runner.NewServiceEgress (E3 wiring): the check every new session box
// passes (egressCheck: the egress probe, and on darwin the loopback check),
// run before a run's first step box joins the egress network. A step box runs
// one command and exits, so nothing is exec'd into it: as in egressRecheck,
// each check runs in its own throwaway container of the box image on the
// egress network step boxes join, with the --add-host entries they get; with
// sockets, through the step's own folder, which must be open. A
// refusal is the session path's (refusal: ErrBoxUnavailable and the darwin
// recreate hint).
func (l *boxLayer) stepVerify(svc *egress.Service, addHosts []string) func(ctx context.Context, step string) error {
	return func(ctx context.Context, step string) error {
		ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
		defer cancel()
		return l.throwawayCheck(ctx, svc, stepCheckBase, step, addHosts)
	}
}

// throwawayCheck runs egressCheck with the probe and (darwin) the loopback
// check each in a fresh throwaway container of the box image on the egress
// network, named after base (recheckName), as the probe user from /. The
// proxy's probe principal is minted for the probe container's name.
//
// With sockets there is no network to join: the container mounts the folder of
// boxName (a session's box or a step's), as that box's user, because the socket
// is its owner's alone, and the principal is minted for boxName, because its
// socket takes no other. What the agent runs in its box cannot answer for it:
// the folder is the host's, read-only, and nothing else is shared.
func (l *boxLayer) throwawayCheck(ctx context.Context, svc *egress.Service, base, boxName string, addHosts []string) error {
	opts := func(stdin bool) (boxvm.ThrowawayOpts, error) {
		tn, err := recheckName(base)
		if err != nil {
			return boxvm.ThrowawayOpts{}, err
		}
		o := boxvm.ThrowawayOpts{Name: tn, AddHosts: addHosts, User: box.ProbeUser(), Stdin: stdin}
		if svc.HasSockets() {
			o.EgressDir, o.User = svc.BoxDir(boxName), box.BoxUser()
		} else {
			o.Network = svc.Network()
		}
		return o, nil
	}
	po, err := opts(true)
	if err != nil {
		return l.refusal(err)
	}
	exec := boxvm.ThrowawayRun(l.cli, l.image, po)
	node := func(ctx context.Context, script string) (string, error) {
		no, err := opts(false) // a fresh container for the loopback check
		if err != nil {
			return "", err
		}
		return boxvm.ThrowawayRun(l.cli, l.image, no)(ctx, script, "")
	}
	principal := po.Name
	if svc.HasSockets() {
		principal = boxName
	}
	return l.egressCheck(ctx, svc, principal, exec, node)
}

// egressRecheck is box.Egress.Recheck: the check of a box that is found already
// running and was not checked by this process (after a CuliBox restart, or a
// failed removal). The agent's own processes may be alive in it, and they share
// the box's network namespace, memory and user, so nothing that runs in the box,
// or beside it in that namespace, can be trusted (#441): the agent could use up
// the UDP ephemeral ports so the probe's lookup fails with EAI_AGAIN, which is
// what a blocked DNS answers, and a box whose DNS resolves would pass.
//
// So two things change from the fresh check. The host first reads the box's own
// network settings (checkBoxNetwork): the egress network only, no DNS of its
// own. Then the probe, and on darwin the loopback check, each run in a fresh
// container of the box image on that same network (a throwaway, named after the
// box), whose namespaces the agent does not share. The container sees the same
// network policy the box does, and the proxy's source check binds the probe's
// credential to that container's address. A flood of the shared network that
// makes the probe time out is not removed by this: a timeout still reads as a
// block. With sockets the box has no network, and the fresh container goes
// through the box's own socket (throwawayCheck). addHosts are the --add-host
// entries a box is created with.
func (l *boxLayer) egressRecheck(svc *egress.Service, addHosts []string) func(ctx context.Context, name string) error {
	return func(ctx context.Context, name string) error {
		ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
		defer cancel()
		network := svc.Network()
		if svc.HasSockets() {
			network = box.NoNetwork
		}
		if err := l.checkBoxNetwork(ctx, name, network); err != nil {
			return l.refusal(err)
		}
		return l.throwawayCheck(ctx, svc, name, name, addHosts)
	}
}

// recheckName is the name of one throwaway check container: the box's name, then
// "-recheck-" and 8 random hex digits. It is a valid docker name and passes
// egress.BoxAddr's rules (the proxy looks it up by name on the egress network).
// No CuliBox pass lists containers by name: they select by label (the box
// instance label), which a throwaway never has, and the one that matches a name
// prefix (the git runner's sweep) wants "agent-box-git-" plus a label.
func recheckName(box string) (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("could not name the check container: %w", err)
	}
	return box + "-recheck-" + hex.EncodeToString(b[:]), nil
}

// boxNetworkFormat prints the settings checkBoxNetwork reads, as one JSON object.
const boxNetworkFormat = `{"nets":{{json .NetworkSettings.Networks}},"mode":{{json .HostConfig.NetworkMode}},` +
	`"dns":{{json .HostConfig.Dns}},"search":{{json .HostConfig.DnsSearch}},"opts":{{json .HostConfig.DnsOptions}}}`

// checkBoxNetwork refuses a running box that is not on network (the egress
// network, or box.NoNetwork) and nothing else, or that has DNS settings of its own. A box CuliBox creates has
// exactly that, so anything else was not made by it, or was changed since (a
// second network, `docker network connect`, a resolver of its own). It is read
// from the host through docker, never from inside the box.
func (l *boxLayer) checkBoxNetwork(ctx context.Context, name, network string) error {
	out, err := l.cli.Stdout(ctx, []string{"inspect", "--type", "container", "--format", boxNetworkFormat, name})
	if err != nil {
		return fmt.Errorf("could not read the network settings of box %s: %v", name, err)
	}
	var st struct {
		Nets   map[string]json.RawMessage `json:"nets"`
		Mode   string                     `json:"mode"`
		DNS    []string                   `json:"dns"`
		Search []string                   `json:"search"`
		Opts   []string                   `json:"opts"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &st); err != nil {
		return fmt.Errorf("could not read the network settings of box %s: unreadable inspect output", name)
	}
	_, ok := st.Nets[network]
	if network == box.NoNetwork && (!ok || len(st.Nets) != 1 || st.Mode != network) {
		return fmt.Errorf("box %s has a network (mode %q), and it must have none", name, st.Mode)
	}
	if !ok || len(st.Nets) != 1 {
		return fmt.Errorf("box %s is not on the egress network %s alone (it has %d networks)", name, network, len(st.Nets))
	}
	if st.Mode != network {
		return fmt.Errorf("box %s has network mode %q, not the egress network %s", name, st.Mode, network)
	}
	if len(st.DNS) > 0 || len(st.Search) > 0 || len(st.Opts) > 0 {
		return fmt.Errorf("box %s has DNS settings of its own", name)
	}
	return nil
}

// recreateHint is appended to a darwin refusal of a boxed spawn when the VM's
// provision config has drifted: a VM provisioned before the egress subnet rules
// existed fails the probe with a message that does not say what to do. Only the
// text changes; the refusal itself is unchanged. Empty off darwin and when the
// config has not drifted.
func (l *boxLayer) recreateHint() string {
	// Only a drift a recreate fixes: a folder-list difference alone (a VM that
	// still lacks a data folder of a newer build) is applied, never recreated.
	if l.vm == nil {
		return ""
	}
	// DriftKind answers DriftOther with its error when the VM's files cannot be
	// read (as Drifted always did), so an unreadable VM keeps its hint.
	if kind, _ := l.vm.DriftKind(); kind != boxvm.DriftOther {
		return ""
	}
	return " (the box VM's provision config is out of date, so its firewall rules may be too; run `culibox box setup -recreate`)"
}

// vmStopped reports a darwin VM that is not running. Background passes check it
// first: they must never start the VM, and docker is unreachable while it is
// down, which must not read as "no boxes" (and reap) or fill the log.
func (l *boxLayer) vmStopped(ctx context.Context) bool {
	stopped, _ := l.vmState(ctx)
	return stopped
}

// vmState is vmStopped, plus whether colima answered: confirmed is true only
// when colima itself said the VM is not running (Status.Stopped). A status that
// could not be read (a timeout, unreadable output, any other failed exit) is
// stopped for the background passes (they never start the VM) but not
// confirmed: a box may still run.
func (l *boxLayer) vmState(ctx context.Context) (stopped, confirmed bool) {
	if l.vm == nil {
		return false, false
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	st, err := l.vm.Status(ctx)
	return err != nil || !st.Running, err == nil && st.Stopped
}

// vmStateWord maps vmState to the word GET /api/vm-state serves. "stopped" is
// said only on colima's own word (confirmed): a status that could not be read
// is "", never a guess. No VM (Linux, or no colima) is "".
func vmStateWord(hasVM, stopped, confirmed bool) string {
	switch {
	case !hasVM:
		return ""
	case !stopped:
		return "running"
	case confirmed:
		return "stopped"
	}
	return ""
}

// vmStateAnswer is the layer's VM state word. Reading it never starts the VM.
func (l *boxLayer) vmStateAnswer(ctx context.Context) string {
	stopped, confirmed := l.vmState(ctx)
	return vmStateWord(l.vm != nil, stopped, confirmed)
}

// bootReconcile reaps this instance's orphaned boxes and their stale homes at
// boot. With the VM stopped no box can be alive, so it waits for the first
// boxed spawn, whose VM start runs the same pass (prepare). It reports whether
// it ran: false only while the VM is stopped and its docker unreachable.
func (l *boxLayer) bootReconcile(ctx context.Context) bool {
	if stopped, confirmed := l.vmState(ctx); stopped {
		log.Printf("box VM stopped: box reconcile and reclaim wait for the first boxed spawn")
		// No box can run while the VM is down, so the guard locks a crash or a
		// Mac restart left are lifted now, not at the next boxed spawn. Only on
		// colima's word: a status that failed may hide a running box, whose
		// locks then wait for the next Reconcile or Sweep.
		if confirmed {
			if l.sweepLocksNoBoxes != nil {
				l.sweepLocksNoBoxes()
			} else {
				l.boxes.SweepGuardLocksNoBoxes()
			}
		}
		return false
	}
	l.reconcileAndReclaim(ctx)
	return true
}

// reclaimEvery is how often the ticker runs a reclaim pass. Hourly because the
// caches of a dead box go an hour after its last use (box.DefaultCacheTTL), so a
// longer period would only delay them; a pass with nothing to do costs a
// directory listing and one docker call.
const reclaimEvery = time.Hour

// periodicReclaim is the reclaim ticker's pass. Silent while the VM is stopped:
// that is a normal state and must not log once an hour.
func (l *boxLayer) periodicReclaim(ctx context.Context) {
	if l.vmStopped(ctx) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, vmStartPassTimeout)
	defer cancel()
	l.reclaimBoxState(ctx)
}

// reconcileAndReclaim runs AFTER session reconcile (at boot) or right after a
// VM start: reconcile removes the orphaned containers, so what is left on disk
// belongs to boxes that are genuinely gone. The whole pass shares one deadline.
func (l *boxLayer) reconcileAndReclaim(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, vmStartPassTimeout)
	defer cancel()
	if err := l.boxes.Reconcile(ctx); err != nil {
		log.Printf("box reconcile: %v (continuing; an orphaned box may be left running)", err)
	}
	// The homes of boxes stopped while the daemon was down: their app folders
	// move into their profile's kept store, in the background, so the boot and
	// a spawn's VM start never wait on it. Reclaim below runs its own pass on a
	// home before it removes it.
	l.boxes.StartKeepStoppedHomes(ctx)
	l.reclaimBoxState(ctx)
}

// reclaimBoxState removes the host homes of boxes that are gone and unused, and
// the caches of those unused for an hour, and reports what it freed.
// internal/box returns results rather than logging so its decisions stay
// testable without a daemon; the printing belongs here.
func (l *boxLayer) reclaimBoxState(ctx context.Context) {
	done, err := l.boxes.ReclaimState(ctx, box.DefaultStateTTL, box.DefaultCacheTTL)
	var kept, keptNames, held []string
	for _, r := range done {
		mib := r.Bytes / (1024 * 1024)
		switch {
		case r.Kept && r.KeptWhy != "":
			// KeptWhy quotes every path it names: they are box-chosen. Its ages
			// stay out, like the kept set's, so a stuck folder logs once.
			held = append(held, r.Box+": "+r.KeptWhy)
		case r.Kept:
			kept = append(kept, fmt.Sprintf("%s (unused %d days)", r.Box, int(r.Age.Hours()/24)))
			keptNames = append(keptNames, r.Box)
		}
		if r.Caches {
			log.Printf("pruned caches of box state %s: unused for %s, %d MiB freed",
				r.Box, r.Age.Round(time.Minute), mib)
			continue
		}
		if r.Kept {
			continue
		}
		log.Printf("reclaimed box state %s: unused for %d days, %d MiB freed",
			r.Box, int(r.Age.Hours()/24), mib)
	}
	// A clean pass reports the whole kept set; it is logged when the set changes,
	// not hourly. The ages are left out of the comparison: they change daily. A
	// pass with an error that reports no kept home most likely stopped before any
	// (the boxes could not be listed), so it is not read as "none kept". A stuck
	// home elsewhere errs on every pass and must not hide the set.
	if (err == nil || len(keptNames) > 0) && l.reclaimKept.changed(strings.Join(keptNames, " ")) {
		log.Printf("kept box state %s: unused for over %d days, but each holds Claude Code conversations, "+
			"so reclaim keeps it (its caches still go). `culibox doctor` lists their sizes and how to remove one.",
			strings.Join(kept, ", "), int(box.DefaultStateTTL.Hours()/24))
	}
	// Logged on change too: a folder that cannot move says the same every hour.
	if (err == nil || len(held) > 0) && l.reclaimHeld.changed(strings.Join(held, "; ")) {
		log.Printf("kept box state past %d days unused, because a folder to keep for its profile is still in it "+
			"(reclaim tries again every pass): %s", int(box.DefaultStateTTL.Hours()/24), strings.Join(held, "; "))
	}
	if err == nil {
		l.reclaimErr.changed("") // a clean pass: the same error later is news again
		return
	}
	// The same failure comes back every hour until someone fixes it, and says
	// the same thing each time.
	if l.reclaimErr.changed(err.Error()) {
		log.Printf("box state reclaim: %v. What it names stays (a whole home, its output dir, or a "+
			"cache path inside a home); usually a directory a box left unwritable (chmod it back), "+
			"otherwise a file owned by another uid or an old root-owned stub, which has to be "+
			"removed as its owner. New boxes create neither. Logged once while it stays the "+
			"same.", err)
	}
}

// logOnChange tells a periodic pass whether to log an error: the first time it
// appears, and again when it changes, but not while the same one repeats. The
// hourly reclaim would otherwise log a stuck directory 24 times a day.
type logOnChange struct {
	mu   sync.Mutex
	last string
}

// changed reports whether msg differs from the last one seen and remembers it.
// The empty message stands for a clean pass: it resets, so the same error
// coming back later is logged again, and it is never itself worth logging.
func (l *logOnChange) changed(msg string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if msg == l.last {
		return false
	}
	l.last = msg
	return msg != ""
}

// bootShares is the folder list the VM is built with: vm-shares.json, normalised
// (every Load consumer does). A missing or damaged file gives an empty list for
// now; skips are logged.
func bootShares(dataDir string, vc boxvm.Config, protected []box.ProtectedDir) []vmshares.Share {
	list, _, err := vmshares.Load(dataDir)
	if err != nil {
		log.Printf("box VM folders: %v; starting with none listed", err)
		return nil
	}
	out, skipped := vmshares.Normalize(list, vmshares.Env{Home: vc.Home, DataRoot: vc.Root, Fold: vc.Fold, Protected: protected})
	for _, s := range skipped {
		log.Printf("box VM folders: skipping %s: %s", s.Path, s.Reason)
	}
	return out
}

// shareView is the live view of the box VM's folders: Applied is what its
// written colima.yaml mounts (the only folders docker can see) minus the four
// data-root mounts, Listed is the user's list (vm-shares.json, resolved) whether
// applied yet or not. A mounts block that cannot be read fails closed. A VM
// with no colima.yaml yet has nothing applied and is no error: the spawn meets
// ErrNotSetUp in Prepare first.
func (l *boxLayer) shareView() (box.ShareView, error) {
	cfg := l.vm.Config()
	v := box.ShareView{Home: cfg.Home, Fold: l.goos == "darwin"}
	ms, err := l.vm.AppliedMounts()
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return box.ShareView{}, err
	default:
		for _, m := range ms {
			// A data folder is CuliBox's own only at its own mode: at another
			// mode it is a share like any other, and shows as one.
			if !boxvm.IsDataMount(cfg.Root, m, cfg.Fold) {
				v.Applied = append(v.Applied, box.VMShare{Path: m.Location, Writable: m.Writable})
			}
		}
	}
	for _, s := range cfg.Shares {
		v.Listed = append(v.Listed, box.VMShare{Path: s.Path, Writable: s.Mode == vmshares.RW})
	}
	return v, nil
}

// dataShared is the answer to "does the box VM see this host folder": true when
// the VM's applied colima.yaml holds a mount that covers it (the data-root
// folders the VM always shares, a user share, or the whole home of an older VM).
// It reads the written file, which a spawn's mount check holds equal to the
// running VM. nil without a VM (Linux: docker binds a host folder directly, so
// there is nothing to ask).
//
// The answer is nil when the list covers host, library.ErrNotShared when the
// list was read and lacks it (an apply fixes that), and another error when the
// list cannot be read (a damaged or hand-edited file: an apply would refuse, so
// the session is not told to apply). Either error keeps the mount out.
func (l *boxLayer) dataShared() func(host string) error {
	if l == nil || l.vm == nil {
		return nil
	}
	return func(host string) error {
		ms, err := l.vm.AppliedMounts()
		if err != nil {
			return fmt.Errorf("the box VM's folder list cannot be read: %w", err)
		}
		fold := l.vm.Config().Fold
		for _, m := range ms {
			if vmshares.Within(host, m.Location, fold) {
				return nil
			}
		}
		return library.ErrNotShared
	}
}

// sharesFunc is shareView as a box.SharesFunc, nil without a VM (Linux: every
// path is visible).
func (l *boxLayer) sharesFunc() box.SharesFunc {
	if l == nil || l.vm == nil {
		return nil
	}
	return l.shareView
}
