package boxvm

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/vmshares"
)

// ErrNeedsRecreate means the VM differs from the config by more than its folder
// list; only `box setup -recreate` can fix that.
var ErrNeedsRecreate = errors.New("the box VM has other changes (VM size, extra_ca_certs or the provision script) that need `culibox box setup -recreate`")

// ErrStartTimeout means the VM did not come back after an apply.
var ErrStartTimeout = errors.New("The VM did not start within 2 minutes.")

// ErrMountsMismatch means the running VM's mounts differ from its colima.yaml.
var ErrMountsMismatch = errors.New("the box VM's folders do not match what was applied")

// ErrColimaCacheMount is a mismatch whose only difference is the cache folder
// colima before MinColima adds to the VM (#368). It always comes wrapped with
// ErrMountsMismatch: the check stays strict, only the advice differs, since
// `box share apply` writes the same list and the old colima adds it again. The
// recreate is in the advice because an upgraded colima refused to start a VM
// an older one made (measured on a Mac, colima 0.8.1 to 0.10.3).
var ErrColimaCacheMount = errors.New("colima older than " + MinColima + " adds its own cache folder to the box VM, which CuliBox refuses; " +
	"upgrade colima (`brew upgrade colima`), then run `culibox box setup -recreate`")

// Drift is how the VM differs from the config agent-box would write now.
type Drift int

const (
	DriftNone       Drift = iota
	DriftMountsOnly       // only the folder list differs: a stop and start applies it
	DriftOther            // size, extra_ca_certs or the provision script: needs a recreate
)

// DriftKind classifies the drift. A VM provisioned by v0.32 (whole home) whose
// only difference is the mount list reads as DriftMountsOnly: re-rendering the
// config with the VM's own applied mounts reproduces its stamp.
func (v *VM) DriftKind() (Drift, error) {
	b, err := os.ReadFile(v.Config().StampPath())
	if err != nil {
		return DriftOther, ErrNotSetUp
	}
	stamp := strings.TrimSpace(string(b))
	cfg := v.Config()
	y, err := cfg.YAML()
	if err != nil {
		return DriftOther, err
	}
	if yamlHash(y) == stamp {
		return DriftNone, nil
	}
	applied, err := v.AppliedMounts()
	if err != nil {
		return DriftOther, err
	}
	y2, err := renderYAML(cfg, applied)
	if err != nil {
		return DriftOther, err
	}
	if yamlHash(y2) == stamp {
		return DriftMountsOnly, nil
	}
	return DriftOther, nil
}

// AppliedMounts are the mounts in the VM's written colima.yaml (what the VM has
// or will have at its next start), cached by the file's mtime and size. A file
// that lacks the four core data mounts and does not share the home folder is an
// error (ErrMountsIncomplete), never an applied list.
func (v *VM) AppliedMounts() ([]Mount, error) {
	cfg := v.Config()
	path := cfg.YAMLPath()
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	v.flagMu.Lock()
	defer v.flagMu.Unlock()
	if v.mountsCache != nil && v.mountsCache.mtime.Equal(fi.ModTime()) && v.mountsCache.size == fi.Size() {
		return append([]Mount(nil), v.mountsCache.mounts...), nil
	}
	ms, err := ReadMounts(path)
	if err != nil {
		return nil, err
	}
	if err := checkApplied(cfg, ms); err != nil {
		return nil, err
	}
	v.mountsCache = &mountsCache{fi.ModTime(), fi.Size(), ms}
	return append([]Mount(nil), ms...), nil
}

type mountsCache struct {
	mtime  time.Time
	size   int64
	mounts []Mount
}

// WholeHome reports whether the VM shares the home folder or a folder above it.
func (v *VM) WholeHome() (bool, error) {
	ms, err := v.AppliedMounts()
	if err != nil {
		return false, err
	}
	cfg := v.Config()
	for _, m := range ms {
		if vmshares.Within(cfg.Home, m.Location, cfg.Fold) {
			return true, nil
		}
	}
	return false, nil
}

// SetShares replaces the folder list the next apply writes.
func (v *VM) SetShares(s []vmshares.Share) {
	rs := make([]vmshares.Share, len(s))
	for i, sh := range s {
		rs[i] = vmshares.Share{Path: vmshares.Resolve(sh.Path), Mode: sh.Mode}
	}
	v.flagMu.Lock()
	v.cfg.Shares = rs
	v.flagMu.Unlock()
}

// SetResolvedShares is SetShares for paths the caller has already resolved and
// checked: they are stored as given, never resolved a second time.
func (v *VM) SetResolvedShares(s []vmshares.Share) {
	v.flagMu.Lock()
	v.cfg.Shares = append([]vmshares.Share(nil), s...)
	v.flagMu.Unlock()
}

// ApplyStep names a slow step of ApplyMounts.
type ApplyStep int

const (
	StepStop ApplyStep = iota
	StepStart
)

// StepEvent reports a step's end (Done) and its error, if any.
type StepEvent struct {
	Done bool
	Err  error
}

// ApplyHooks lets a caller show progress. Step is called with Done=false when a
// step begins and Done=true when it ends.
type ApplyHooks struct {
	Step func(ApplyStep, StepEvent)
}

func (h ApplyHooks) step(s ApplyStep, e StepEvent) {
	if h.Step != nil {
		h.Step(s, e)
	}
}

const stopTimeout = 30 * time.Second

// ApplyMounts makes the VM share the current folder list: stop, rewrite
// colima.yaml, start. It never deletes the VM. The yaml and its stamp are
// written before the start, so a failed or timed-out start is retried with the
// new list by calling ApplyMounts again.
func (v *VM) ApplyMounts(ctx context.Context, h ApplyHooks) error {
	if !v.SetUp() {
		return ErrNotSetUp
	}
	if err := v.preflight(); err != nil {
		return err
	}
	if err := v.lock(ctx); err != nil {
		return err
	}
	defer v.unlock()
	unlockApply, err := lockApply(v.Config().ApplyLockPath())
	if err != nil {
		return err
	}
	defer unlockApply()
	kind, err := v.DriftKind()
	if err != nil {
		return err
	}
	if kind == DriftOther {
		return ErrNeedsRecreate
	}
	cfg := v.Config()
	y, err := cfg.YAML()
	if err != nil {
		return err
	}
	// Before the stop: a list colima would refuse must not take the VM down.
	if err := checkMountsDisjoint(cfg.Mounts(), cfg.Fold); err != nil {
		return err
	}
	// Also before the stop: a linked tool store is refused and the VM stays up.
	if err := EnsureDataMountDirs(cfg.Root); err != nil {
		return err
	}
	st, err := v.Status(ctx)
	if err != nil {
		return err
	}
	h.step(StepStop, StepEvent{})
	if st.Running {
		sctx, cancel := context.WithTimeout(ctx, stopTimeout)
		_, err := v.r.Run(sctx, v.env(), cfg.ColimaBin, "stop", "--profile", Profile)
		cancel()
		if err != nil {
			err = fmt.Errorf("stopping the box VM: %w", err)
			h.step(StepStop, StepEvent{Done: true, Err: err})
			return err
		}
	}
	h.step(StepStop, StepEvent{Done: true})
	if err := writeOwnerOnly(cfg.YAMLPath(), y); err != nil {
		return err
	}
	// The stamp is the hash of the YAML agent-box wrote for the VM, which colima
	// uses at its next start. Writing it before the start means a failed start
	// is retried by another ApplyMounts, not read as other drift.
	if err := writeOwnerOnly(cfg.StampPath(), []byte(yamlHash(y)+"\n")); err != nil {
		return err
	}
	h.step(StepStart, StepEvent{})
	args, err := cfg.startArgsKeepingDisk()
	if err != nil {
		err = fmt.Errorf("starting the box VM: %w", err)
		h.step(StepStart, StepEvent{Done: true, Err: err})
		return err
	}
	v.markReconcile()
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), v.startTimeout)
	defer cancel()
	_, err = v.r.Run(sctx, v.env(), cfg.ColimaBin, args...)
	if err != nil {
		if errors.Is(sctx.Err(), context.DeadlineExceeded) {
			err = ErrStartTimeout
		} else {
			err = fmt.Errorf("starting the box VM: %w", err)
		}
		h.step(StepStart, StepEvent{Done: true, Err: err})
		return err
	}
	h.step(StepStart, StepEvent{Done: true})
	return nil
}

// VerifyMounts checks the running VM's real virtiofs mounts against its
// colima.yaml: the same paths, the same modes, nothing more.
func (v *VM) VerifyMounts(ctx context.Context) error {
	d, err := v.diffMounts(ctx)
	if err != nil {
		return err
	}
	return d.err()
}

// mountDiff is how the VM's real virtiofs mounts differ from colima.yaml.
type mountDiff struct {
	problems []string
	// modeOnly are the folders the VM has at the wrong mode (Writable is the
	// wanted one); other is true when anything is missing or extra.
	modeOnly []Mount
	other    bool
	// cacheOnly: every problem is the one extra folder colima before
	// MinColima adds (its cache folder).
	cacheOnly bool
}

func (d mountDiff) err() error {
	if len(d.problems) == 0 {
		return nil
	}
	p := append([]string(nil), d.problems...)
	sort.Strings(p)
	if d.cacheOnly {
		return fmt.Errorf("%w (%s): %w", ErrMountsMismatch, strings.Join(p, "; "), ErrColimaCacheMount)
	}
	return fmt.Errorf("%w: %s", ErrMountsMismatch, strings.Join(p, "; "))
}

// colimaCacheDirs are the folders colima before MinColima may mount
// read-only as its cache: its config.CacheDir(), which is $COLIMA_CACHE_HOME,
// else $XDG_CACHE_HOME/colima, else os.UserCacheDir()/colima, on macOS
// ~/Library/Caches/colima (sourced: colima config/files.go; measured on a Mac
// with colima 0.8.1). colima reads them from the environment CuliBox passes
// through (Config.Env keeps them), and mounts the home as $HOME gives it, so
// the unresolved home counts as well as the resolved one.
func (c Config) colimaCacheDirs() []string {
	var out []string
	if d := os.Getenv("COLIMA_CACHE_HOME"); d != "" {
		out = append(out, d)
	}
	if d := os.Getenv("XDG_CACHE_HOME"); d != "" {
		out = append(out, filepath.Join(d, "colima"))
	}
	for _, h := range []string{c.Home, os.Getenv("HOME")} {
		if h != "" {
			out = append(out, filepath.Join(h, "Library", "Caches", "colima"))
		}
	}
	return out
}

func (v *VM) diffMounts(ctx context.Context) (mountDiff, error) {
	var d mountDiff
	want, err := v.AppliedMounts()
	if err != nil {
		return d, err
	}
	cfg := v.Config()
	out, err := v.r.Run(ctx, v.env(), cfg.ColimaBin, "ssh", "--profile", Profile, "--", "cat", "/proc/self/mounts")
	if err != nil {
		return d, fmt.Errorf("reading the box VM's mounts: %w", err)
	}
	got := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 4 || f[2] != "virtiofs" {
			continue
		}
		opt, _, _ := strings.Cut(f[3], ",")
		got[unescapeMount(f[1])] = opt == "rw"
	}
	seen := map[string]bool{}
	for _, m := range want {
		seen[m.Location] = true
		w, ok := got[m.Location]
		switch {
		case !ok:
			d.problems = append(d.problems, "missing "+m.Location)
			d.other = true
		case w != m.Writable:
			d.problems = append(d.problems, fmt.Sprintf("%s is %s, expected %s", m.Location, modeName(w), modeName(m.Writable)))
			d.modeOnly = append(d.modeOnly, m)
		}
	}
	caches, cacheExtra := cfg.colimaCacheDirs(), false
	for p := range got {
		if !seen[p] {
			d.problems = append(d.problems, "extra "+p)
			d.other = true
			for _, c := range caches {
				if p == filepath.Clean(c) || (cfg.Fold && strings.EqualFold(p, filepath.Clean(c))) {
					cacheExtra = true
				}
			}
		}
	}
	d.cacheOnly = cacheExtra && len(d.problems) == 1
	return d, nil
}

// ReconcileMounts is VerifyMounts for a VM that was just started. After a mode
// switch (rw to ro or back) the guest still mounts a folder at its old mode:
// it mounts from the /etc/fstab the previous boot left, cloud-init rewrites
// that file a moment later, and lima's `mount -a` skips a folder that is
// already mounted (#236). The Mac side already has the new mode, so when the
// mode is the ONLY difference this remounts each such folder in the guest and
// verifies again. A missing or extra folder is never touched: it fails as
// VerifyMounts does, and so does a remount that fails or does not hold.
func (v *VM) ReconcileMounts(ctx context.Context) error {
	d, err := v.diffMounts(ctx)
	if err != nil {
		v.markReconcile() // no verdict yet: the next spawn gets the chance
		return err
	}
	if len(d.problems) == 0 {
		return nil
	}
	if d.other || len(d.modeOnly) == 0 {
		return d.err()
	}
	// Only one caller per start is handed started=true, so a remount that is
	// cut off (the spawn's request ends) or fails is re-armed for the next
	// spawn; the remount itself outlives the request, bounded by its own timeout.
	err = v.remountModes(context.WithoutCancel(ctx), d)
	if err != nil {
		v.markReconcile()
	}
	return err
}

// reconcileTimeout bounds the remount and the check after it.
var reconcileTimeout = 60 * time.Second

// remountModes remounts the mode-only mismatches under the apply lock (an
// apply that is stopping or starting the VM must not be raced). A lock held
// elsewhere skips the remount and fails closed with the mismatch the check
// found, plus the reason; the folders are never trusted unverified.
func (v *VM) remountModes(ctx context.Context, d mountDiff) error {
	ctx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	defer cancel()
	unlock, err := lockApply(v.Config().ApplyLockPath())
	if err != nil {
		if errors.Is(err, ErrApplyLocked) {
			return fmt.Errorf("%w (not fixing the folder modes: %v)", d.err(), err)
		}
		return fmt.Errorf("%w (fixing the folder modes in the VM failed: %v)", d.err(), err)
	}
	defer unlock()
	if _, err := v.r.Run(ctx, v.env(), v.Config().ColimaBin, "ssh", "--profile", Profile, "--", "sh", "-c", remountScript(d.modeOnly)); err != nil {
		return fmt.Errorf("%w (fixing the folder modes in the VM failed: %v)", d.err(), err)
	}
	if err := v.VerifyMounts(ctx); err != nil {
		return fmt.Errorf("%w (after fixing the folder modes in the VM)", err)
	}
	return nil
}

// remountScript builds the guest command that remounts each folder at its
// wanted mode. A path travels base64-encoded (an alphabet a shell reads as
// plain text, so no quote or space in it can be interpreted, however lima
// joins the argv), the same way PathIDs sends paths; the mode is the literal
// ro or rw chosen here, never input. `sudo -n` never prompts: lima's guest
// user has passwordless sudo. `--` ends options for a path that starts with -.
func remountScript(ms []Mount) string {
	var b strings.Builder
	b.WriteString("set -e\n")
	for _, m := range ms {
		mode := "ro"
		if m.Writable {
			mode = "rw"
		}
		enc := base64.StdEncoding.EncodeToString([]byte(m.Location))
		fmt.Fprintf(&b, "p=$(printf %%s %s | base64 -d; echo x); p=${p%%x}\nsudo -n mount -o remount,%s -- \"$p\"\n", enc, mode)
	}
	return b.String()
}

func modeName(w bool) string {
	if w {
		return "rw"
	}
	return "ro"
}

// unescapeMount decodes the octal escapes (\040 for a space) /proc/mounts uses.
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// ErrApplyLocked means another process (the daemon, or a `box share apply`
// from a terminal) is applying the folder list now.
var ErrApplyLocked = errors.New("another CuliBox is applying the box VM's folder list; try again when it finishes")

// ApplyLockPath is the advisory lock every process holds for an apply's whole
// stop, write and start. v.lock is per process; this one spans processes.
func (c Config) ApplyLockPath() string { return filepath.Join(c.ColimaHome(), "agent-box.apply.lock") }

// lockApply takes the cross-process apply lock without waiting: an flock on
// the lock file, released when unlock runs or the process dies.
func lockApply(path string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	fd := int(f.Fd())
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrApplyLocked
		}
		return nil, fmt.Errorf("locking %s: %w", path, err)
	}
	return func() {
		_ = syscall.Flock(fd, syscall.LOCK_UN)
		f.Close()
	}, nil
}

// ApplyLockHeld reports whether an apply holds the cross-process lock now
// (this process's own included: the caller checks its own job first).
func (v *VM) ApplyLockHeld() bool {
	unlock, err := lockApply(v.Config().ApplyLockPath())
	if err != nil {
		return errors.Is(err, ErrApplyLocked)
	}
	unlock()
	return false
}

// ErrMountsOverlap means two of the VM's mounts would nest or repeat once links
// are followed: colima refuses to start with that, so the apply stops first.
var ErrMountsOverlap = errors.New("two of the box VM's folders overlap once links are followed, and colima cannot start with one inside another; the VM was not touched. Remove one of them in Settings › VM folders (or `culibox box share rm`)")

// ErrStoreNotFolder means the tool store, or the folder above it, is a link or a
// file. The VM would share whatever a link points at, and a box runs what it
// finds in the store.
var ErrStoreNotFolder = errors.New("tools or tools/store in CuliBox's data folder is a link or a file, not a real folder, so it is not shared with the box VM; the VM was not touched. Move it aside and try again")

// checkMountsDisjoint refuses a mount list where one location (resolved now)
// equals or lies inside another.
func checkMountsDisjoint(ms []Mount, fold bool) error {
	locs := make([]string, len(ms))
	for i, m := range ms {
		locs[i] = vmshares.Resolve(m.Location)
	}
	for i := range locs {
		for j := range locs {
			if i != j && vmshares.Within(locs[i], locs[j], fold) {
				return fmt.Errorf("%w: %s is inside %s", ErrMountsOverlap, ms[i].Location, ms[j].Location)
			}
		}
	}
	return nil
}

// SetDataMountsHook sets what addMissingDataMounts calls before it rewrites the
// folder list, with the data mounts it is adding (the caller records an audit
// row there). An error from it leaves the list as it was.
func (v *VM) SetDataMountsHook(f func(missing []Mount) error) {
	v.flagMu.Lock()
	v.dataHook = f
	v.flagMu.Unlock()
}

// addMissingDataMounts is the part of ApplyMounts a stopped VM needs for a data
// folder an older CuliBox did not share: it writes colima.yaml and its stamp
// with the full list before the start that follows, the same validation and
// files as an apply. It does something only when the VM's applied list differs
// from the list CuliBox would write by missing data mounts and nothing else: any
// user edit pending (a share added, removed or at another mode), any other drift
// (size, extra CA, provision script), a hand edit of the file outside its mounts
// (the file no longer hashes to its stamp), a whole-home VM, an apply running
// elsewhere, a VM that turns out to be running, or a list that cannot be read
// leaves everything as it is, and Settings keeps its Apply. Without a hook
// (the caller's audit row) it does nothing either: no write without a record.
// The caller holds the VM lock and has seen the VM stopped. It never fails the
// start: a problem is logged and the VM starts with the list it had.
func (v *VM) addMissingDataMounts(ctx context.Context) {
	v.flagMu.Lock()
	hook := v.dataHook
	v.flagMu.Unlock()
	if hook == nil {
		return
	}
	cfg := v.Config()
	applied, err := v.AppliedMounts()
	if err != nil {
		return
	}
	missing := MissingDataMounts(cfg, applied)
	if len(missing) == 0 {
		return
	}
	if kind, err := v.DriftKind(); err != nil || kind != DriftMountsOnly {
		return
	}
	// DriftKind sees only the mounts block: a hand edit anywhere else (cpu:, an
	// added key) would be overwritten by the rewrite below. The file must still
	// be exactly what its stamp says CuliBox wrote.
	old, err := os.ReadFile(cfg.YAMLPath())
	if err != nil {
		return
	}
	stamp, err := os.ReadFile(cfg.StampPath())
	if err != nil || yamlHash(old) != strings.TrimSpace(string(stamp)) {
		return
	}
	// Compared without case folding: a spelling that only differs by case is
	// left for the user's apply, never rewritten here.
	want := cfg.Mounts()
	for _, a := range applied {
		if !hasMount(want, a, false) {
			return // the user's list differs: Settings offers that apply
		}
	}
	for _, w := range want {
		if !hasMount(applied, w, false) && !hasMount(missing, w, false) {
			return
		}
	}
	unlock, err := lockApply(cfg.ApplyLockPath())
	if err != nil {
		if !errors.Is(err, ErrApplyLocked) {
			log.Printf("box VM: not adding the new CuliBox folder before the start: %v", err)
		}
		return
	}
	defer unlock()
	// The lock was taken after the look at the VM: look again.
	if st, err := v.Status(ctx); err != nil || st.Running {
		return
	}
	y, err := cfg.YAML()
	if err == nil {
		err = checkMountsDisjoint(want, cfg.Fold)
	}
	if err == nil {
		err = EnsureDataMountDirs(cfg.Root)
	}
	if err == nil {
		err = hook(missing)
	}
	if err == nil {
		err = writeOwnerOnly(cfg.YAMLPath(), y)
	}
	if err == nil {
		if serr := writeOwnerOnly(cfg.StampPath(), []byte(yamlHash(y)+"\n")); serr != nil {
			// The new file with the old stamp would read as a hand edit: put back what was there.
			err = serr
			if rerr := writeOwnerOnly(cfg.YAMLPath(), old); rerr != nil {
				err = fmt.Errorf("%w (and the previous colima.yaml could not be put back: %v)", serr, rerr)
			}
		}
	}
	if err != nil {
		log.Printf("box VM: not adding the new CuliBox folder before the start: %v", err)
		return
	}
	names := make([]string, len(missing))
	for i, m := range missing {
		names[i] = DataMountName(cfg.Root, m)
	}
	what := "folder"
	if len(names) > 1 {
		what = "folders"
	}
	log.Printf("box VM: it was stopped and your folder list is unchanged, so CuliBox added its own %s (%s) to the VM's folders before this start; nothing to apply", what, strings.Join(names, ", "))
}
