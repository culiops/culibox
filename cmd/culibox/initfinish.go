package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	boximage "github.com/culiops/culibox/docker/culibox"
	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/auth"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/doctor"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/service"
	"github.com/culiops/culibox/internal/storerefs"
	"github.com/culiops/culibox/internal/vmshares"
	"github.com/culiops/culibox/internal/web"
)

// initConfigTarget is the file step 5 writes: -config when given, else the
// file config.Resolve read, else config.json in the data root.
func initConfigTarget(a cliArgs, src config.Source) string {
	if a.ConfigSet {
		if p, err := filepath.Abs(a.ConfigPath); err == nil {
			return p
		}
		return a.ConfigPath
	}
	if src.Path != "" {
		return src.Path
	}
	return filepath.Join(src.Root.Path, "config.json")
}

// initConfigStep is step 5: the config keys steps 3-4 settled, written once,
// before the token step, so a stop there still leaves the workspace answer on
// disk. A new file is shown in full and written on a yes (the default); an
// existing one is shown as a diff of its normalized form and changed only on an
// explicit yes. Nothing to change is "already done" with no write. The Claude
// token is not in e, so it can never reach the file or the output; the claude
// agent's account is linked later, by initLinkAccount, once the token is stored.
func initConfigStep(u *initUI, target string, e config.InitEdit) bool {
	u.begin("config")
	existing, err := os.ReadFile(target)
	switch {
	case errors.Is(err, os.ErrNotExist):
		existing = nil // PlanInitWrite: nil is "no file yet"
	case err != nil:
		u.stopped(fmt.Sprintf("%s cannot be read (%v); fix that, then run culibox init again", target, err))
		return false
	}
	out, skipped, err := config.PlanInitWrite(existing, e)
	if err != nil {
		u.stopped(fmt.Sprintf("init cannot edit %s: %v; fix the file by hand, then run culibox init again", target, err))
		return false
	}
	initSayOtherAccount(u, skipped)
	var before []byte
	if existing != nil {
		if before, err = config.NormalizeJSON(existing); err != nil {
			u.stopped(fmt.Sprintf("init cannot read %s as JSON (%v); fix the file by hand, then run culibox init again", target, err))
			return false
		}
		if bytes.Equal(before, out) {
			u.already(target + " has these settings")
			return true
		}
	}
	if fi, err := os.Lstat(target); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		u.stopped(fmt.Sprintf("%s is a symlink and init never writes through one; run culibox init -config <the real file>, or make these changes by hand:\n%s", target, indentLines(lineDiff(before, out), "  ")))
		return false
	}
	if existing == nil {
		u.say("%s does not exist; init writes:", target)
		fmt.Fprint(u.out, indentLines(string(out), "    "))
		if !u.ask(fmt.Sprintf("Write %s?", target), true) {
			u.stopped(fmt.Sprintf("no config was written; create %s with the content above, then run culibox init again", target))
			return false
		}
	} else {
		u.say("changes to %s (init writes the keys sorted, two-space indented, so the left side is your file in that form):", target)
		fmt.Fprint(u.out, indentLines(lineDiff(before, out), "    "))
		if !u.ask("Apply?", false) {
			u.stopped(fmt.Sprintf("%s was left as it is; make the changes above by hand, then run culibox init again", target))
			return false
		}
	}
	if err := config.WriteFileAtomic(target, out); err != nil {
		// The last step, the directory sync, runs after the rename: then the new
		// file is in place and only its durability is in doubt.
		if b, rerr := os.ReadFile(target); rerr == nil && bytes.Equal(b, out) {
			u.say("wrote %s, but syncing its folder failed (%v); the file is in place", target, err)
			u.done()
			return true
		}
		u.stopped(fmt.Sprintf("writing %s failed (%v); fix that, then run culibox init again", target, err))
		return false
	}
	u.say("wrote %s", target)
	u.done()
	return true
}

// initSayOtherAccount names each claude agent init leaves on another account.
// Step 5 and the link after step 6 say it the same way.
func initSayOtherAccount(u *initUI, names []string) {
	for _, name := range names {
		u.say("agent %s is linked to another account; init leaves it as it is", name)
	}
}

// initLinkAccount is the second, account-only config write, after step 6 has
// the token: every claude agent with no account gets "account": acct, and
// nothing else in target changes. It runs only with a token in the store, so
// claude is never pinned to an account with no token. storedNow says the token
// was stored in this run: then the link is what the user just set up and is
// written with no question. A token kept from an earlier run links only on an
// explicit yes (default no); a no leaves the file and goes on. An agent already
// on acct, or a file with nothing to change, is a silent no-op. It returns
// false when it stopped.
func initLinkAccount(u *initUI, target, acct string, storedNow bool) bool {
	fail := func(err error) bool {
		u.stopped(fmt.Sprintf("the token is stored as account %s, but %s could not be updated (%v); run culibox init again", acct, target, err))
		return false
	}
	existing, err := os.ReadFile(target)
	if err != nil {
		return fail(err)
	}
	out, linked, skipped, found, err := config.PlanAccountLink(existing, acct)
	if err != nil {
		return fail(err)
	}
	initSayOtherAccount(u, skipped)
	before, err := config.NormalizeJSON(existing)
	if err != nil {
		return fail(err)
	}
	if bytes.Equal(before, out) {
		if len(skipped) == 0 && !found {
			u.say("%s has no claude agent; in New session, pick the %s account", target, acct)
		}
		return true
	}
	// A symlinked config is never written through (WriteFileAtomic refuses it),
	// and running init again would stop the same way, so say step 5's way out
	// before asking anything.
	if fi, lerr := os.Lstat(target); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		u.stopped(fmt.Sprintf("the token is stored as account %s, but %s is a symlink and init never writes through one; run culibox init -config <the real file>, or add \"account\": %q to the claude agent by hand", acct, target, acct))
		return false
	}
	if !storedNow {
		u.say("in %s, %s gets \"account\": %q", target, initAgentsPhrase(linked), acct)
		if !u.ask(initLinkQuestion(acct, linked), false) {
			u.say("init leaves %s as it is; in New session, pick the %s account to use the token", target, acct)
			return true
		}
	}
	if err := config.WriteFileAtomic(target, out); err != nil {
		// As in step 5: a failed directory sync after the rename leaves the new
		// file in place.
		if b, rerr := os.ReadFile(target); rerr != nil || !bytes.Equal(b, out) {
			return fail(err)
		}
	}
	u.say("%s", initLinkedLine(acct, linked))
	return true
}

// initAgentsPhrase is "agent claude" or "agents a, b".
func initAgentsPhrase(names []string) string {
	if len(names) == 1 {
		return "agent " + names[0]
	}
	return "agents " + strings.Join(names, ", ")
}

// initLinkQuestion asks before a kept token's account is linked.
func initLinkQuestion(acct string, linked []string) string {
	if len(linked) == 1 {
		return fmt.Sprintf("Link the %s profile to account %s?", linked[0], acct)
	}
	return fmt.Sprintf("Link the profiles %s to account %s?", strings.Join(linked, ", "), acct)
}

// initLinkedLine is the line printed once the link is written.
func initLinkedLine(acct string, linked []string) string {
	if len(linked) == 1 {
		return fmt.Sprintf("account %s holds the token; the %s profile now signs in with it (on Host too)", acct, linked[0])
	}
	return fmt.Sprintf("account %s holds the token; the profiles %s now sign in with it (on Host too)", acct, strings.Join(linked, ", "))
}

// indentLines puts prefix before every line of s.
func indentLines(s, prefix string) string {
	if s == "" {
		return ""
	}
	lines := strings.SplitAfter(s, "\n")
	var sb strings.Builder
	for _, l := range lines {
		if l != "" {
			sb.WriteString(prefix + l)
		}
	}
	if !strings.HasSuffix(s, "\n") {
		sb.WriteByte('\n')
	}
	return sb.String()
}

// initBoxStep is step 7. On macOS the order depends on the VM.
//
// No VM yet: the workspace goes into the VM's folder list first, then `box
// setup` (VM, image, containment probe, token row) starts the VM with that list
// (setup reads it before it provisions), so the first boot already has the
// workspace and nothing is pending.
//
// A VM that is set up but STOPPED (a reboot, `box stop`): `box setup` cannot
// apply a changed folder list to a VM that is not running (its guard refuses
// without -force, because "not running" may hide a running box), so init does
// it: it adds the folder, asks, and applies with -force, which is safe because
// the VM is provably down (colima says so and nothing answers on its docker
// socket) and which starts it with the list. Then setup runs against a running
// VM.
//
// A running VM: box setup runs first (it also restarts the VM itself when only
// the folder list differs, unless a box runs), then the folder is added and,
// when the VM does not have it yet, init asks and applies it.
//
// Either way init reads back whether the VM has the workspace and stops unless
// it does. A box that is already ready is "already done" unless the user asks
// for setup again.
func initBoxStep(u *initUI, cfg config.Config, cfgFiles []string, dataDir, workspace string, extra []string, d initDeps) bool {
	u.begin("box setup")
	darwin := d.goos == "darwin"
	runSetup := true
	if d.boxReady(cfg, cfgFiles, dataDir) {
		if darwin {
			u.say("the box is ready: the VM runs, the image is current and doctor's box rows pass")
		} else {
			u.say("the box is ready: the image is current and the boxed claude token resolves")
		}
		if !u.ask("Run box setup again?", false) {
			if !darwin {
				u.say(initNoVMLine)
				u.already("the box is ready")
				return true
			}
			runSetup = false
		}
	}
	existing := darwin && d.vmSetUp(cfg, dataDir)
	fresh := darwin && runSetup && !existing
	stoppedVM := existing && runSetup && d.vmStopped(cfg, dataDir)
	covered, applied := "", false
	// copied: the copy folder joined a start or restart of this step (see initCopyParent).
	copied := false
	// missing: the folders the last readState found not applied, as the prompt
	// and the stop lines name them (the project, Desk, or both).
	var missing []string
	readState := func() (string, bool) {
		// The state of the workspace and of every extra folder (Desk): the
		// first one that is not applied, so a restart is asked for when any
		// of them is missing from the VM.
		state := ""
		missing = nil
		for _, f := range append([]string{workspace}, extra...) {
			st, err := d.shareState(cfg, cfgFiles, dataDir, f)
			if err != nil {
				u.stopped(fmt.Sprintf("the box VM's folder state could not be read (%v); run `culibox box share list`, then culibox init again", err))
				return "", false
			}
			if state == "" || state == "applied" {
				state = st
			}
			if st != "applied" && !slices.ContainsFunc(missing, func(m string) bool { return sameFolder(m, f) }) {
				missing = append(missing, f)
			}
		}
		return state, true
	}
	if fresh || stoppedVM {
		var ok bool
		if covered, ok = initVMFolder(u, cfg, cfgFiles, dataDir, workspace, d, fresh); !ok {
			return false
		}
		if !initVMExtras(u, cfg, cfgFiles, dataDir, workspace, extra, d, fresh) {
			return false
		}
	}
	if fresh {
		initCopyParent(u, cfg, cfgFiles, dataDir, d, true)
		copied = true
	}
	if stoppedVM {
		state, ok := readState()
		if !ok {
			return false
		}
		if state != "applied" {
			initCopyParent(u, cfg, cfgFiles, dataDir, d, false)
			copied = true
			if !initApplyShares(u, cfg, cfgFiles, dataDir, missing, d, true) {
				return false
			}
			applied = true
		}
	}
	if runSetup {
		if rc := d.boxSetup(cfg, cfgFiles, u.out); rc != 0 {
			if existing {
				u.stopped("box setup failed (see the lines above); fix that. When it says boxes run or the VM state is unknown, stop the boxes or run `culibox box setup -force` (ends the running boxes and their sessions). Then culibox init again")
			} else {
				u.stopped("box setup failed (see the lines above); fix that, run `culibox box setup`, then culibox init again")
			}
			return false
		}
	}
	if !darwin {
		u.say(initNoVMLine)
		u.done()
		return true
	}
	if !fresh && !stoppedVM {
		var ok bool
		if covered, ok = initVMFolder(u, cfg, cfgFiles, dataDir, workspace, d, false); !ok {
			return false
		}
		if !initVMExtras(u, cfg, cfgFiles, dataDir, workspace, extra, d, false) {
			return false
		}
	}
	state, ok := readState()
	if !ok {
		return false
	}
	if state == "pending" && !fresh && !stoppedVM {
		initCopyParent(u, cfg, cfgFiles, dataDir, d, false)
		copied = true
		if !initApplyShares(u, cfg, cfgFiles, dataDir, missing, d, false) {
			return false
		}
		applied = true
		if state, ok = readState(); !ok {
			return false
		}
	}
	if state != "applied" {
		u.stopped(fmt.Sprintf("the box VM does not have %s yet (state: %s); run `culibox box share apply` (restarts the box VM), then culibox init again", folderList(missing), state))
		return false
	}
	if !copied {
		initCopyParentHint(u, cfg, cfgFiles, dataDir, d)
	}
	if !runSetup && !applied && covered != "" {
		u.already("the box is ready and the VM sees " + workspace)
		return true
	}
	u.say("the box VM has %s: its folder list is applied", workspace)
	u.done()
	return true
}

// initApplyShares has the VM take its saved folder list, after saying so and
// asking. missing is the folders the VM does not have yet (the project, Desk,
// or both), named in what it says. force is only for a VM that is provably stopped (nothing can run in
// it, so nothing ends): `box share apply` then starts it with the list. It
// reports false, with a stopped line naming a command that works from that
// state, when the user declines or the apply fails.
func initApplyShares(u *initUI, cfg config.Config, cfgFiles []string, dataDir string, missing []string, d initDeps, force bool) bool {
	folders, them := folderList(missing), "it"
	if len(missing) > 1 {
		them = "them"
	}
	if force {
		u.say("the box VM is stopped and does not have %s yet; applying the saved folder list starts it with the list", folders)
	} else {
		u.say("the box VM does not have %s yet; taking %s needs a restart of the box VM, which ends the sessions in it, and applies the whole saved folder list", folders, them)
	}
	if !u.ask("Apply it now?", true) {
		if force {
			// Not "run apply -force": by the time the user does, the VM may run boxes.
			u.stopped(fmt.Sprintf("the box VM does not have %s yet; run culibox init again, which checks the VM first (`culibox box share apply -force` is only safe while the VM is still stopped)", folders))
		} else {
			u.stopped(fmt.Sprintf("the box VM does not have %s yet; run `culibox box share apply`, then culibox init again", folders))
		}
		return false
	}
	// The prompt can wait for minutes, and `culibox serve` may start the VM for a
	// boxed spawn meanwhile. -force skips the live-box guard and would stop that
	// VM, so check again right before it and fall back to the guarded apply.
	if force && !d.vmStopped(cfg, dataDir) {
		force = false
		u.say("the box VM has started since the check; applying with the guard that refuses while a box runs")
	}
	if rc := d.shareApply(cfg, cfgFiles, dataDir, force, u.out); rc != 0 {
		if force {
			u.stopped("`culibox box share apply -force` did not finish (see the lines above); fix that, then run culibox init again, which checks the VM first")
		} else {
			u.stopped("`culibox box share apply` did not finish (see the lines above); with boxes running, stop them or use `culibox box share apply -force` (ends the running boxes and their sessions), then culibox init again")
		}
		return false
	}
	return true
}

// folderList names folders for a sentence: "a", "a and b", "a, b and c".
func folderList(fs []string) string {
	switch len(fs) {
	case 0:
		return ""
	case 1:
		return fs[0]
	}
	return strings.Join(fs[:len(fs)-1], ", ") + " and " + fs[len(fs)-1]
}

const initNoVMLine = "no VM folders to set: the box VM is macOS only; on Linux boxes run on this machine's docker and mount the workspace directly"

// initVMFolder makes sure the box VM's folder list covers the workspace. It
// returns the folder that already covered it ("" when it was added).
// beforeSetup is true when there is no VM yet: `box setup` then starts it with
// the list, so nothing is left to apply.
func initVMFolder(u *initUI, cfg config.Config, cfgFiles []string, dataDir, workspace string, d initDeps, beforeSetup bool) (string, bool) {
	covered, err := d.shareAdd(cfg, cfgFiles, dataDir, workspace)
	if err != nil {
		u.stopped(fmt.Sprintf("%s could not be added to the box VM's folders (%v); fix that, run `culibox box share add %s`, then culibox init again", workspace, err, shellQuote(workspace)))
		return "", false
	}
	if covered != "" {
		if !sameFolder(covered, workspace) {
			u.say("the box VM sees %s through %s", workspace, covered)
		}
		return covered, true
	}
	if beforeSetup {
		u.say("added %s to the box VM's folders; box setup below starts the VM with it", workspace)
	} else {
		u.say("added %s to the box VM's folders", workspace)
	}
	return "", true
}

// initVMExtras adds the extra folders (Desk, on a fresh install) to the box
// VM's folder list, in the same step and so the same apply as the workspace: no
// restart of its own. A folder the list already covers is left alone. It stops
// like the workspace does when one cannot be added. beforeSetup is as in
// initVMFolder.
func initVMExtras(u *initUI, cfg config.Config, cfgFiles []string, dataDir, workspace string, extra []string, d initDeps, beforeSetup bool) bool {
	for _, f := range extra {
		if sameFolder(f, workspace) {
			continue
		}
		if _, ok := initVMFolder(u, cfg, cfgFiles, dataDir, f, d, beforeSetup); !ok {
			return false
		}
	}
	return true
}

// initCopyParent puts the folder private copies of git repos go in by default
// (the copy dialog's <home>/box-clones) on the box VM's folder list read &
// write, made 0700 when missing (#383): without it the dialog's default
// location is refused on a Mac. initBoxStep calls it only where the VM starts
// or restarts with the list in this step anyway (no VM yet, or the workspace's
// own apply), so it never costs a restart of its own. beforeSetup is true when
// box setup below boots a new VM with the list. A failure is said and init goes
// on: the workspace is what boxes need, and the copy dialog names the fix for a
// location the VM cannot write.
func initCopyParent(u *initUI, cfg config.Config, cfgFiles []string, dataDir string, d initDeps, beforeSetup bool) {
	dir, err := d.copyParent()
	if err == nil {
		var covered string
		if covered, err = d.copyAdd(cfg, cfgFiles, dataDir, dir); err == nil {
			switch {
			case covered != "":
			case beforeSetup:
				u.say("added %s to the box VM's folders for private copies of git repos; box setup below starts the VM with it", dir)
			default:
				u.say("added %s to the box VM's folders for private copies of git repos", dir)
			}
			return
		}
	}
	u.say("%s, where private copies of git repos go by default, was not added to the box VM's folders: %v", dir, err)
}

// initCopyParentHint is for a VM that already has the workspace, which this
// step does not restart: the copy folder alone never restarts it, and it is
// not listed either (a pending entry would make the next `box setup` restart
// the VM by itself). When the VM lacks it, init names the commands that add it;
// the folder is made (0700) so they work as given, since a VM folder must
// exist when the VM starts.
func initCopyParentHint(u *initUI, cfg config.Config, cfgFiles []string, dataDir string, d initDeps) {
	dir, _ := d.copyParent()
	if state, err := d.shareState(cfg, cfgFiles, dataDir, dir); err != nil || state == "applied" {
		return
	}
	u.say("private copies of git repos go in %s by default, and the box VM does not have it yet; to add it, run `culibox box share add %s`, then `culibox box share apply` (restarts the box VM)", dir, shellQuote(dir))
}

// initCopyParentDir is <home>/box-clones (web.DefaultCopyParent), made 0700
// when missing; an existing folder is left as it is. The path comes back with
// an error too, for the line that names it.
func initCopyParentDir(home string) (string, error) {
	dir := web.DefaultCopyParent(home)
	return dir, os.MkdirAll(dir, 0o700)
}

// initCopyAdd lists dir (the copy folder) read & write in the box VM's folder
// list, as `box share add` does, but never by taking in a folder the list
// shares read-only (vmShareSvc.AddCopyParent). It returns the folder that
// already covered it ("" = added).
func initCopyAdd(cfg config.Config, cfgFiles []string, dataDir, dir, home, goos string) (string, error) {
	if goos != "darwin" {
		return "", errors.New("the box VM exists only on macOS")
	}
	l, err := newBoxLayer(cfg, dataDir, home, goos, boxvm.ExecRunner{}, protectedDirsOf(cfg, dataDir, cfgFiles))
	if err != nil {
		return "", err
	}
	svc, err := newCLIShareSvc(context.Background(), cfg, l)
	if err != nil {
		return "", err
	}
	defer svc.Close()
	return svc.AddCopyParent(dir, vmActorCLI)
}

// sameFolder is true for two spellings of one folder: the same path, a case
// difference (APFS), or a symlink. shareAdd answers with the listed spelling.
func sameFolder(a, b string) bool {
	return strings.EqualFold(a, b) || vmshares.Resolve(a) == vmshares.Resolve(b) ||
		strings.EqualFold(vmshares.Resolve(a), vmshares.Resolve(b))
}

// initFinishStep is step 8: doctor, then (when init will exit 0) the offer to
// run CuliBox as a service, then how to start CuliBox and the URL to open
// (creating login.token when absent, as serve would). It exits 0 when no
// doctor row failed, and also when every failed row is an AWS connection or
// binding row and the login was prepared: those are listed under "needs
// attention" with their fix, since CuliBox itself is ready (#366). Once the user
// went on without boxes in step 1, the seccomp row does not count: only boxes need
// it. Any other FAIL, or a login that cannot be prepared, stops with exit 1 and offers
// nothing.
func initFinishStep(u *initUI, cfg config.Config, src config.Source, cfgFiles []string, dataDir string, d initDeps) int {
	u.begin("doctor and login URL")
	rc, failed := d.doctor(cfg, src, cfgFiles, u.out)
	if u.noBoxes != "" && slices.ContainsFunc(failed, seccompRow) {
		failed = slices.DeleteFunc(slices.Clone(failed), seccompRow)
		if len(failed) == 0 {
			rc = 0
		}
		u.say("the FAIL line about Docker seccomp is about boxes only; sessions on Host start")
	}
	login, err := auth.ResolveLogin(cfg, dataDir)
	loginReady := err == nil
	exitsZero := loginReady && (rc == 0 || onlyCredentialRows(failed))
	if err != nil {
		u.say("the login cannot be prepared: %v", err)
		rc = 1
	} else {
		switch {
		case !exitsZero:
			u.say("Start CuliBox: %s serve", u.cmdName())
		default:
			switch initServiceOffer(u, cfg, src, dataDir, d) {
			case serviceInstalledNow:
				u.say("CuliBox runs as a service now (%s service status shows it).", u.cmdName())
			case serviceWasInstalled:
				u.say("CuliBox is set up as a service (%s service status shows whether it is running).", u.cmdName())
			default:
				u.say("Start CuliBox: %s serve", u.cmdName())
			}
		}
		if login.Mode == auth.ModePassword {
			// The token-mode URL without a token is the login page itself.
			url, hint := loginURLFor(cfg, "")
			u.say("Then open: %s and log in with your password (from $%s)", strings.TrimSuffix(url, "#token="), cfg.PasswordEnv)
			initHint(u, hint)
		} else {
			url, hint := loginURLFor(cfg, login.Secret)
			u.say("Then open: %s", url)
			initHint(u, hint)
		}
		if fwd := initForwardLine(cfg.BindAddr); fwd != "" {
			u.say("%s", fwd)
		}
	}
	if rc != 0 {
		if !loginReady || !onlyCredentialRows(failed) {
			u.stopped(fmt.Sprintf("doctor found a problem (the FAIL lines above); fix it, check with `%s doctor`, then start CuliBox with %s serve", u.cmdName(), u.cmdName()))
			return 1
		}
		u.say("needs attention (CuliBox is ready; these credentials are not):")
		for _, r := range failed {
			u.say("  %s: %s", r.Check, r.Detail)
		}
	}
	u.done()
	return 0
}

// serviceOutcome is how step 8's service offer ended.
type serviceOutcome int

const (
	serviceNotRunning   serviceOutcome = iota // declined or refused: start CuliBox by hand
	serviceInstalledNow                       // this run installed it
	serviceWasInstalled                       // the unit was already ours; nothing here says it runs
)

// initServiceOffer asks whether to run CuliBox as a service (unless the unit
// file is already ours), installs it on a yes, then, on Linux while linger is
// off, asks whether to turn it on: without linger, logging out kills the
// service and every agent session in it. A declined or refused install (its
// own output says why) is serviceNotRunning, and init goes on with the
// hand-run instructions: the offer never changes init's exit code. End of
// input answers no to every question.
func initServiceOffer(u *initUI, cfg config.Config, src config.Source, dataDir string, d initDeps) serviceOutcome {
	out := serviceWasInstalled
	if !d.serviceInstalled() {
		if !u.ask("Run CuliBox as a service, so it starts when you log in and keeps running?", false) {
			return serviceNotRunning
		}
		if d.serviceInstall(cfg, src, dataDir, u.out) != 0 {
			return serviceNotRunning
		}
		out = serviceInstalledNow
	}
	if user, on, known := d.linger(); known && !on {
		if out == serviceWasInstalled {
			// No install ran just now to explain it, so the question needs its why.
			writeLingerState(u.out, on, known, user)
		}
		if u.ask(fmt.Sprintf("Turn on linger for %s now (runs loginctl enable-linger %s; it may ask for your password)?", user, user), false) {
			if err := d.enableLinger(user, u.out); err != nil {
				u.say("could not turn on linger (%v); run it yourself: loginctl enable-linger %s", err, user)
			} else {
				u.say("%s", lingerOnLine)
			}
		}
	}
	return out
}

// The real seams behind initDeps' service fields. They only read the unit
// file and linger state; the one thing that changes the machine is a yes.

// initServiceInstalled is true when the unit file is ours (service.Inspect is
// the file test service.Platform.Status makes, without asking the supervisor).
func initServiceInstalled(home, xdg string) bool {
	st, err := service.Inspect(service.Real(home, xdg).UnitPath())
	return err == nil && st == service.Ours
}

// initServiceInstall is `culibox service install` for init's config: the data
// dir init resolved, and the config path when -config was given (so the unit
// reads the file init wrote).
func initServiceInstall(cfg config.Config, src config.Source, dataDir string, explicitConfig bool, home, xdg string, w io.Writer) int {
	if cfg.DataDir == "" {
		cfg.DataDir = dataDir
	}
	a := serviceInstallArgs(src, explicitConfig)
	envHome, _, _ := config.HomeEnv(os.Getenv) // init resolved it already
	return runService(a, cfg, home, envHome, realServiceDeps(home, xdg), w)
}

// serviceInstallArgs is the `service install` command line for init's config:
// -config only when init was given one, so a unit never pins the default file.
func serviceInstallArgs(src config.Source, explicitConfig bool) cliArgs {
	a := cliArgs{Cmd: "service", Sub: "install"}
	if explicitConfig && src.Path != "" {
		a.ConfigPath, a.ConfigSet = src.Path, true
	}
	return a
}

// initLinger is the user and their linger state; known is false off Linux.
func initLinger(home, xdg string) (user string, on, known bool) {
	p := service.Real(home, xdg)
	on, known = p.Linger()
	return p.User, on, known
}

// initEnableLinger runs loginctl with the terminal attached, so polkit can ask
// for a password.
func initEnableLinger(user string, w io.Writer) error {
	c := exec.Command("loginctl", "enable-linger", user)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, w, w
	return c.Run()
}

// initForwardLine tells how to reach a loopback-only CuliBox from another
// machine: an ssh port forward, then the same URL. It is "" for any other bind
// (the URL already works from elsewhere, or there is no port to forward).
// "<this host>" is literal text: no hostname is ever printed.
func initForwardLine(bindAddr string) string {
	if !config.LoopbackBind(bindAddr) {
		return ""
	}
	host, port, err := net.SplitHostPort(bindAddr)
	if err != nil {
		return ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return fmt.Sprintf("On another machine? Forward the port: `ssh -L %s:%s:%s <this host>`, then open the same URL there (docs/REMOTE-ACCESS.md).", port, host, port)
}

// credentialRow is true for a doctor row about an AWS connection or a profile
// binding (its sign-in, role or read-only gate): a problem with one cloud
// account's access, not with CuliBox.
func credentialRow(check string) bool {
	return strings.HasPrefix(check, "aws-connection ") || strings.HasPrefix(check, "aws-binding ")
}

// seccompRow is doctor's FAIL for a Docker with no seccomp profile.
func seccompRow(r doctor.Result) bool { return r.Detail == box.SeccompOffText }

// onlyCredentialRows is true when there is at least one failed row and every
// one is a credential row. An empty list is not "all credential rows".
func onlyCredentialRows(failed []doctor.Result) bool {
	for _, r := range failed {
		if !credentialRow(r.Check) {
			return false
		}
	}
	return len(failed) > 0
}

func initHint(u *initUI, hint string) {
	if hint != "" {
		u.say("(%s)", hint)
	}
}

// The real seams behind initDeps' box fields. None of them starts the VM.

// initBoxTimeout bounds init's own docker questions (image presence).
const initBoxTimeout = 30 * time.Second

// initVMSetUp is the box VM's "set up" state, as `box status` reads it: on
// macOS only, false when colima (or docker) is not installed, else the setup
// stamp.
func initVMSetUp(cfg config.Config, dataDir, home, goos string) bool {
	if goos != "darwin" {
		return false
	}
	if _, err := boxvm.LookColima(cfg.ColimaBin); err != nil {
		return false
	}
	l, err := newBoxLayer(cfg, dataDir, home, goos, boxvm.ExecRunner{}, nil)
	if err != nil {
		return false
	}
	return l.vm.SetUp()
}

// initBoxReady says whether box setup has nothing left to do (see
// initBoxReadyFrom). macOS also needs the VM set up, checked first because it
// is cheap.
func initBoxReady(cfg config.Config, cfgFiles []string, dataDir, home, goos string) bool {
	if goos == "darwin" && !initVMSetUp(cfg, dataDir, home, goos) {
		return false
	}
	rep := doctor.BoxTier(doctor.Input{Config: cfg, Home: home, ConfigFiles: cfgFiles})
	return initBoxReadyFrom(goos, rep,
		func() bool { return initTokenStored(dataDir, newKeeper(dataDir)) },
		func() bool { return initImageCurrent(cfg) })
}

// initBoxReadyFrom reads doctor's box-tier report: every row PASS, and the
// boxed claude token row PASS too (doctor's rows carry it on both OSes unless the
// tier ended early; Linux adds it, see below). The one
// exception is a token row that is a WARN only because the store is locked
// while a box token is in it (tokenStored, which never decrypts): a
// Linux store's unlock expires, and a locked store is no reason to rebuild. The
// image must be current: macOS reads doctor's "box image" row (present only
// while the VM runs), Linux asks the host's docker (imageCurrent).
func initBoxReadyFrom(goos string, rep doctor.BoxTierReport, tokenStored, imageCurrent func() bool) bool {
	rows := rep.Rows
	if goos != "darwin" {
		// A report that ended early lacks the token row; one that has it holds it a
		// second time, which changes nothing: the same row gets the same verdict.
		rows = append(slices.Clone(rows), rep.Token)
	}
	image := false
	for _, r := range rows {
		switch {
		case r.Status == doctor.Pass:
			image = image || r.Check == "box image"
		case r.Check == rep.Token.Check && rep.TokenLockedOnly && tokenStored():
		default:
			return false
		}
	}
	if goos == "darwin" {
		return image
	}
	return imageCurrent()
}

// initTokenStored says whether the store holds a token boxes can use: the one
// default points at, or claude-box's while that account is as init made it and
// not combined. Only the store's list is read (no passphrase, no decryption).
func initTokenStored(dataDir string, k secretstore.Keeper) bool {
	st := secretstore.Open(dataDir, k, nil)
	for _, a := range storerefs.ReadAccounts(dataDir) {
		if (a.Name != account.Default && a.Name != initAccountName) || a.Provider != account.ProviderClaude || !a.OwnsStoreToken() {
			continue
		}
		if ok, err := storeHasID(st, a.TokenSecret); err == nil && ok {
			return true
		}
	}
	return false
}

// initImageCurrent says whether the box image is present, built for the
// daemon's architecture and from this binary's Dockerfile (Linux: the host's
// docker).
func initImageCurrent(cfg config.Config) bool {
	bin, err := box.LookDocker(cfg.DockerBin)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), initBoxTimeout)
	defer cancel()
	d := boximage.Docker{Bin: bin}
	arch, err := d.ServerArch(ctx)
	if err != nil {
		return false
	}
	image := cfg.BoxImageOrDefault()
	st, err := d.Inspect(ctx, image)
	if err != nil {
		return false
	}
	fatal, msg := st.CheckFor(image, arch)
	return !fatal && msg == ""
}

// initShareAdd adds path to the box VM's folder list read-write, as `box share
// add` does, and returns the folder that already covered it ("" = added).
func initShareAdd(cfg config.Config, cfgFiles []string, dataDir, path, home, goos string) (string, error) {
	if goos != "darwin" {
		return "", errors.New("the box VM exists only on macOS")
	}
	l, err := newBoxLayer(cfg, dataDir, home, goos, boxvm.ExecRunner{}, protectedDirsOf(cfg, dataDir, cfgFiles))
	if err != nil {
		return "", err
	}
	svc, err := newCLIShareSvc(context.Background(), cfg, l)
	if err != nil {
		return "", err
	}
	defer svc.Close()
	return svc.AddWorkspace(path, vmActorCLI)
}

// initShareState is whether the box VM has the workspace: "applied" when a
// folder the VM's written colima.yaml mounts read & write covers it, else
// "pending" (the VM is set up but lacks it) or "not_set_up". Only the
// workspace's own row counts: another unapplied change does not make it
// pending. It never starts the VM.
func initShareState(cfg config.Config, cfgFiles []string, dataDir, workspace, home, goos string) (string, error) {
	if goos != "darwin" {
		return "", errors.New("the box VM exists only on macOS")
	}
	l, err := newBoxLayer(cfg, dataDir, home, goos, boxvm.ExecRunner{}, protectedDirsOf(cfg, dataDir, cfgFiles))
	if err != nil {
		return "", err
	}
	svc, err := newCLIShareSvc(context.Background(), cfg, l)
	if err != nil {
		return "", err
	}
	defer svc.Close()
	if svc.corrupt != nil {
		return "", svc.corrupt
	}
	applied, _, setUp, err := svc.ctl.Applied()
	if err != nil {
		return "", err
	}
	return workspaceShareState(setUp, workspace, applied, svc.env.Fold), nil
}

// workspaceShareState is initShareState's answer from what it read: not set up,
// applied (a read & write mount holds the workspace) or pending.
func workspaceShareState(setUp bool, workspace string, applied []vmshares.Share, fold bool) string {
	switch {
	case !setUp:
		return "not_set_up"
	case workspaceApplied(workspace, applied, fold):
		return "applied"
	}
	return "pending"
}

// workspaceApplied is true when a folder the VM applied read & write holds the
// workspace (a whole-home VM applies the home folder, so it holds one under
// home). A read-only folder does not: a workspace needs to be written.
func workspaceApplied(workspace string, applied []vmshares.Share, fold bool) bool {
	ws := vmshares.Resolve(workspace)
	for _, a := range applied {
		if a.Mode == vmshares.RW && vmshares.Within(ws, vmshares.Resolve(a.Path), fold) {
			return true
		}
	}
	return false
}

// initVMStopped is true when the box VM is set up and provably not running
// (Status.Stopped needs colima's answer and a dead docker socket). A status
// that failed any other way is false: a box may still run.
func initVMStopped(cfg config.Config, dataDir, home, goos string) bool {
	if goos != "darwin" {
		return false
	}
	if _, err := boxvm.LookColima(cfg.ColimaBin); err != nil {
		return false
	}
	l, err := newBoxLayer(cfg, dataDir, home, goos, boxvm.ExecRunner{}, nil)
	if err != nil || !l.vm.SetUp() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), initBoxTimeout)
	defer cancel()
	return vmIsStopped(ctx, l.vm.Status)
}

// vmIsStopped is true only when status says the VM is stopped: a failed read, a
// running VM, and a status that is neither (colima said "not running" but the
// docker socket still answers) are all "a box may still run".
func vmIsStopped(ctx context.Context, status func(context.Context) (boxvm.Status, error)) bool {
	st, err := status(ctx)
	return err == nil && st.Stopped
}

// initShareApply is `culibox box share apply [-force]`, in-process. Without
// -force it refuses while a box runs. The output is the apply's own step lines.
func initShareApply(cfg config.Config, cfgFiles []string, home string, force bool, w io.Writer) int {
	merged, _ := mergeCredentials(cfg, home)
	return runBox(cliArgs{Cmd: "box", Sub: "share", ShareAction: "apply", Force: force}, merged, home, cfgFiles, w)
}

// initBoxSetupArgs is the `box setup` command line for init's box step:
// -allow-unverified-image only when this init run was given it.
func initBoxSetupArgs(allowUnverified bool) cliArgs {
	return cliArgs{Cmd: "box", Sub: "setup", AllowUnverifiedImage: allowUnverified}
}

// boxRunner is runBox for init's box step; a variable so a test can see the
// cliArgs init hands it.
var boxRunner = runBox

// initBoxSetup is `culibox box setup`, in-process, with the config main would
// give it (web-defined credentials merged in).
func initBoxSetup(cfg config.Config, cfgFiles []string, home string, allowUnverified bool, w io.Writer) int {
	merged, _ := mergeCredentials(cfg, home)
	return boxRunner(initBoxSetupArgs(allowUnverified), merged, home, cfgFiles, w)
}

// initDoctor is `culibox doctor` with the Input main builds for it.
func initDoctor(cfg config.Config, src config.Source, cfgFiles []string, home string, explicitConfig bool, w io.Writer) (int, []doctor.Result) {
	_, notice, envErr := config.HomeEnv(os.Getenv)
	merged, cred := mergeCredentials(cfg, home)
	return doctor.RunFailed(w, doctor.Input{Config: merged, Source: src, Home: home, XDGConfig: xdgConfigHome(), Commit: buildCommit(), Version: version, ExplicitConfig: explicitConfig,
		CredErrors: cred.Problems(), ConfigFiles: cfgFiles, EnvNotice: notice, EnvErr: envErr})
}
