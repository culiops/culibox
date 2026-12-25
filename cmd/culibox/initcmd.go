package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/culiops/culibox/internal/abduco"
	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/desk"
	"github.com/culiops/culibox/internal/doctor"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/upgradebackup"
)

// initSteps is the number of steps `culibox init` prints in "step N/8".
const initSteps = 8

// initDeps are the seams `culibox init` is tested through: everything that
// looks at the machine, runs a program, reads a secret or reaches into another
// command. realInitDeps wires the real ones.
type initDeps struct {
	goos     string
	getenv   func(string) string // CULIBOX_HOME, AGENT_BOX_HOME, XDG_CONFIG_HOME
	lookPath func(string) (string, error)
	// dockerPing asks the Docker daemon whether it answers (Linux step 1); an
	// error from box.CLIClient.Ping keeps its class for box.DaemonFix.
	dockerPing func(cfg config.Config) error
	// dockerSeccomp asks a daemon that answered whether it confines containers
	// with a seccomp profile (Linux step 1; box.CLIClient.SeccompActive).
	dockerSeccomp func(cfg config.Config) (bool, error)
	self          func() string // this binary's own path (exePath); "" or "culibox" when unknown
	// resolveAbduco is serve's abduco lookup (next to culibox, then PATH); nil
	// means a plain lookPath, as for every other dependency.
	resolveAbduco func(configured string) (abduco.Resolved, error)
	run           func(name string, args ...string) error                         // terminal attached (brew, claude setup-token)
	readSecret    func() ([]byte, error)                                          // no-echo line read
	hostSize      func() (cpus int, memBytes uint64)                              // boxvm.HostSize
	macOSMajor    func() int                                                      // 0 = unknown/not darwin
	colimaVersion func(cfg config.Config) string                                  // `colima version` ("" = no answer); darwin only
	osRelease     func() string                                                   // /etc/os-release ID ("" if none)
	vmSetUp       func(cfg config.Config, dataDir string) bool                    // never starts the VM
	boxReady      func(cfg config.Config, cfgFiles []string, dataDir string) bool // see initBoxReady
	boxSetup      func(cfg config.Config, cfgFiles []string, w io.Writer) int     // `culibox box setup`
	shareAdd      func(cfg config.Config, cfgFiles []string, dataDir, path string) (coveredBy string, err error)
	shareState    func(cfg config.Config, cfgFiles []string, dataDir, workspace string) (string, error)             // "applied" when the VM has the workspace, else `box share list`'s state
	vmStopped     func(cfg config.Config, dataDir string) bool                                                      // set up and provably not running; never starts it
	shareApply    func(cfg config.Config, cfgFiles []string, dataDir string, force bool, w io.Writer) int           // `culibox box share apply [-force]`
	doctor        func(cfg config.Config, src config.Source, cfgFiles []string, w io.Writer) (int, []doctor.Result) // the FAIL rows too, redacted as printed
	newKeeper     func(dataDir string) secretstore.Keeper
	stamp         func(dataDir string) error // records this build in a data root init created

	// copyParent is the folder private copies go in by default (the copy
	// dialog's <home>/box-clones), made 0700 when missing; copyAdd lists it
	// read & write in the box VM's folders (vmShareSvc.AddCopyParent). darwin only.
	copyParent func() (string, error)
	copyAdd    func(cfg config.Config, cfgFiles []string, dataDir, path string) (coveredBy string, err error)

	// Step 8's offer to run CuliBox as a service (#389). serviceInstalled is
	// true when the unit file is ours; serviceInstall is `culibox service
	// install` for this config (src.Path rides along when -config was given),
	// printing its own refusals to w, exit code as the command's; linger is the
	// user and whether systemd keeps their manager running with no login
	// (known=false off Linux); enableLinger runs `loginctl enable-linger user`
	// with the terminal attached, so polkit can ask for a password.
	serviceInstalled func() bool
	serviceInstall   func(cfg config.Config, src config.Source, dataDir string, w io.Writer) int
	linger           func() (user string, on, known bool)
	enableLinger     func(user string, w io.Writer) error
}

// realInitDeps wires init to this machine; home is the user's home, xdg
// main's XDG_CONFIG_HOME (the service unit's place), and
// explicitConfig says -config was given (it picks Desk's folder), as main
// resolved it. allowUnverified is -allow-unverified-image: init's box step
// passes it on to box setup.
func realInitDeps(home, xdg string, explicitConfig, allowUnverified bool) initDeps {
	return initDeps{
		goos:     runtime.GOOS,
		getenv:   os.Getenv,
		lookPath: exec.LookPath,
		self:     exePath,
		dockerPing: func(cfg config.Config) error {
			bin, err := box.LookDocker(cfg.DockerBin)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), box.ProbeTimeout)
			defer cancel()
			return box.CLIClient{Bin: bin}.Ping(ctx)
		},
		dockerSeccomp: func(cfg config.Config) (bool, error) {
			bin, err := box.LookDocker(cfg.DockerBin)
			if err != nil {
				return false, err
			}
			ctx, cancel := context.WithTimeout(context.Background(), box.ProbeTimeout)
			defer cancel()
			return box.CLIClient{Bin: bin}.SeccompActive(ctx)
		},
		resolveAbduco: abduco.DefaultLookup().Resolve,
		run: func(name string, args ...string) error {
			c := exec.Command(name, args...)
			c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
			return c.Run()
		},
		readSecret: func() ([]byte, error) { return term.ReadPassword(int(os.Stdin.Fd())) },
		hostSize:   boxvm.HostSize,
		macOSMajor: func() int {
			if runtime.GOOS != "darwin" {
				return 0
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return boxvm.MacOSMajor(ctx) // sw_vers -productVersion; 0 on error
		},
		osRelease: osReleaseID,
		colimaVersion: func(cfg config.Config) string {
			return initColimaVersion(cfg, home)
		},
		vmSetUp: func(cfg config.Config, dataDir string) bool {
			return initVMSetUp(cfg, dataDir, home, runtime.GOOS)
		},
		boxReady: func(cfg config.Config, cfgFiles []string, dataDir string) bool {
			return initBoxReady(cfg, cfgFiles, dataDir, home, runtime.GOOS)
		},
		boxSetup: func(cfg config.Config, cfgFiles []string, w io.Writer) int {
			return initBoxSetup(cfg, cfgFiles, home, allowUnverified, w)
		},
		shareAdd: func(cfg config.Config, cfgFiles []string, dataDir, path string) (string, error) {
			return initShareAdd(cfg, cfgFiles, dataDir, path, home, runtime.GOOS)
		},
		copyParent: func() (string, error) { return initCopyParentDir(home) },
		copyAdd: func(cfg config.Config, cfgFiles []string, dataDir, path string) (string, error) {
			return initCopyAdd(cfg, cfgFiles, dataDir, path, home, runtime.GOOS)
		},
		shareState: func(cfg config.Config, cfgFiles []string, dataDir, workspace string) (string, error) {
			return initShareState(cfg, cfgFiles, dataDir, workspace, home, runtime.GOOS)
		},
		vmStopped: func(cfg config.Config, dataDir string) bool {
			return initVMStopped(cfg, dataDir, home, runtime.GOOS)
		},
		shareApply: func(cfg config.Config, cfgFiles []string, _ string, force bool, w io.Writer) int {
			return initShareApply(cfg, cfgFiles, home, force, w)
		},
		doctor: func(cfg config.Config, src config.Source, cfgFiles []string, w io.Writer) (int, []doctor.Result) {
			return initDoctor(cfg, src, cfgFiles, home, explicitConfig, w)
		},
		newKeeper:        func(dataDir string) secretstore.Keeper { return newKeeper(dataDir) },
		stamp:            func(dir string) error { return upgradebackup.WriteStamp(dir, version, buildCommit()) },
		serviceInstalled: func() bool { return initServiceInstalled(home, xdg) },
		serviceInstall: func(cfg config.Config, src config.Source, dataDir string, w io.Writer) int {
			return initServiceInstall(cfg, src, dataDir, explicitConfig, home, xdg, w)
		},
		linger:       func() (string, bool, bool) { return initLinger(home, xdg) },
		enableLinger: initEnableLinger,
	}
}

// osReleaseID is the ID= of /etc/os-release, unquoted; "" when unreadable.
func osReleaseID() string {
	b, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "ID="); ok {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

// initUI prints the step lines and reads the answers. The reader is shared by
// every step so one buffered reader never loses input to another.
type initUI struct {
	br          *bufio.Reader
	out         io.Writer
	step, total int
	// noConfig is true while no config file exists, so a stop also says not to
	// start serve (it would run sessions on the host). cmd is how a stop line
	// names this binary; empty means "culibox".
	noConfig bool
	cmd      string
	// desk is set only on a fresh install (see initDesk); nil on an existing
	// config, where init never creates Desk.
	desk *initDesk
	// noBoxes is why this machine cannot run boxes, once the user chose in step 1
	// to go on without them; "" otherwise. The steps that set boxes up are then
	// skipped.
	noBoxes string
}

// initDesk is Desk as init sees it on a fresh install (#397): the folder
// object, the path once step 3 created it ("" until then), and failed once
// creating it was refused (said once, never retried).
type initDesk struct {
	d      *desk.Desk
	made   string
	failed bool
}

// initNoConfigStop is the line every stop prints while there is no config file.
const initNoConfigStop = "Do not start `culibox serve` yet: with no config file it runs sessions on your host, not in a box."

// deskExtra is the folders init made besides the workspace that the box VM must
// see too: Desk, when this run created it.
func (u *initUI) deskExtra() []string {
	if u.desk == nil || u.desk.made == "" {
		return nil
	}
	return []string{u.desk.made}
}

// cmdName is what a stop line calls this binary.
func (u *initUI) cmdName() string {
	if u.cmd == "" {
		return "culibox"
	}
	return u.cmd
}

// initCmdName is how to type this binary: "culibox" when the shell would run
// this very file, otherwise its quoted absolute path (a tarball run from
// Downloads, or another culibox earlier on PATH).
func initCmdName(d initDeps) string {
	self := d.self()
	if self == "" || self == "culibox" {
		return "culibox"
	}
	if p, err := d.lookPath("culibox"); err == nil {
		a, errA := filepath.EvalSymlinks(p)
		b, errB := filepath.EvalSymlinks(self)
		if errA == nil && errB == nil && a == b {
			return "culibox"
		}
	}
	return shellQuote(self)
}

// ask prints q with "[Y/n]" (def true) or "[y/N]" and returns the answer. An
// empty line is the default; anything but yes/no asks again. End of input or a
// read error is "no", so a closed terminal never installs or writes anything.
func (u *initUI) ask(q string, def bool) bool {
	hint := "[y/N]"
	if def {
		hint = "[Y/n]"
	}
	for {
		fmt.Fprintf(u.out, "  %s %s ", q, hint)
		s, ok := u.readLine()
		if !ok {
			fmt.Fprintln(u.out)
			return false
		}
		switch strings.ToLower(s) {
		case "":
			return def
		case "y", "yes":
			return true
		case "n", "no":
			return false
		}
		fmt.Fprintln(u.out, "  please answer y or n")
	}
}

// line prints q (with the default in brackets when there is one) and returns
// the trimmed answer, or def when the answer is empty. ok is false at end of
// input.
func (u *initUI) line(q, def string) (string, bool) {
	if def != "" {
		fmt.Fprintf(u.out, "  %s [%s] ", q, def)
	} else {
		fmt.Fprintf(u.out, "  %s ", q)
	}
	s, ok := u.readLine()
	if !ok {
		fmt.Fprintln(u.out)
		return "", false
	}
	if s == "" {
		return def, true
	}
	return s, true
}

// readLine reads one line, trimmed. A last line without a newline still counts;
// ok is false only when there is nothing to read.
func (u *initUI) readLine() (string, bool) {
	s, err := u.br.ReadString('\n')
	if err != nil && s == "" {
		return "", false
	}
	return strings.TrimSpace(s), true
}

// begin starts the next step.
func (u *initUI) begin(what string) {
	u.step++
	fmt.Fprintf(u.out, "== step %d/%d: %s\n", u.step, u.total, what)
}

// say prints a detail line inside a step; the step's one result line follows.
func (u *initUI) say(format string, args ...any) {
	fmt.Fprintf(u.out, "  "+format+"\n", args...)
}

func (u *initUI) done()              { fmt.Fprintln(u.out, "  done") }
func (u *initUI) already(why string) { fmt.Fprintf(u.out, "  already done: %s\n", why) }
func (u *initUI) skipped(why string) { fmt.Fprintf(u.out, "  skipped: %s\n", u.named(why)) }

// named makes "culibox init" in s say how to type this binary (see cmdName).
func (u *initUI) named(s string) string {
	if n := u.cmdName(); n != "culibox" {
		return strings.ReplaceAll(s, "culibox init", n+" init")
	}
	return s
}

// stopped ends the run: next is what to do by hand. Later lines of a multi-line
// next are indented under the first.
func (u *initUI) stopped(next string) {
	next = u.named(next)
	if u.noConfig {
		next = strings.TrimRight(next, "\n") + "\n" + initNoConfigStop
	}
	lines := strings.Split(strings.TrimRight(next, "\n"), "\n")
	fmt.Fprintf(u.out, "  stopped: %s\n", lines[0])
	for _, l := range lines[1:] {
		fmt.Fprintf(u.out, "           %s\n", l)
	}
}

// runInitCheck is `culibox init -check`: it says whether a config file exists
// and asks nothing, so a script (setup.sh) can tell a first install from an
// upgrade with the same lookup serve uses. Exit 0 and `config: <path>` when a
// file is found, 3 when CuliBox would run on built-in defaults, 1 when the
// lookup itself fails.
func runInitCheck(a cliArgs, home string, getenv func(string) string, out io.Writer) int {
	// main normally catches HomeEnv and Resolve errors first (exit 1 via log.Fatalf), so these error branches cover direct calls.
	envHome, _, err := config.HomeEnv(getenv)
	if err != nil {
		fmt.Fprintf(out, "culibox init -check: %v\n", err)
		return 1
	}
	_, src, err := config.Resolve(a.ConfigPath, a.ConfigSet, home, getenv("XDG_CONFIG_HOME"), envHome)
	if err != nil {
		fmt.Fprintf(out, "culibox init -check: config: %v\n", err)
		return 1
	}
	if src.Default {
		fmt.Fprintln(out, "no config file: CuliBox runs on built-in defaults, so sessions run on the host tier (not contained). Run culibox init.")
		return 3
	}
	fmt.Fprintf(out, "config: %s\n", src.Path)
	return 0
}

// runInit serves `culibox init`: a guided first-time setup, one step at a time,
// each printing one result line. Re-running continues from where the machine
// is. It needs a terminal on stdin (it asks questions): without one it says
// what it would check and exits 2. A step that stops exits 1 with the command
// to finish by hand. A run that gets through all eight steps exits 0 when no
// doctor check failed, and also when the only FAILs are AWS connection or
// binding rows (the login URL is printed and those rows are listed as needing
// attention); any other FAIL, or a login that cannot be prepared, exits 1.
func runInit(a cliArgs, home string, in io.Reader, inTTY bool, out io.Writer, d initDeps) int {
	if a.Check {
		return runInitCheck(a, home, d.getenv, out)
	}
	if !inTTY {
		fmt.Fprintln(out, "culibox init checks, in order: the programs it needs (abduco, docker, colima on macOS, claude),")
		fmt.Fprintln(out, "the data folder, your workspace folder, the box VM size (macOS), the config file, the Claude token, the box, and doctor.")
		fmt.Fprintln(out, "culibox init needs a terminal: it asks questions. Run it in an interactive shell.")
		return 2
	}
	envHome, notice, err := config.HomeEnv(d.getenv)
	if err != nil {
		fmt.Fprintf(out, "culibox init: %v\n", err)
		return 1
	}
	if notice != "" {
		fmt.Fprintf(out, "culibox: %s\n", notice)
	}
	cfg, src, err := config.Resolve(a.ConfigPath, a.ConfigSet, home, d.getenv("XDG_CONFIG_HOME"), envHome)
	if err != nil {
		fmt.Fprintf(out, "culibox init: config: %v\n", err)
		return 1
	}
	u := &initUI{br: bufio.NewReader(in), out: out, total: initSteps, noConfig: src.Default, cmd: initCmdName(d)}

	if !initDepsStep(u, cfg, d) {
		return 1
	}
	dataDir, ok := initDataRootStep(u, cfg, src, home, d)
	if !ok {
		return 1
	}
	cfgFiles, err := config.ConfigFiles(a.ConfigPath, a.ConfigSet, home, d.getenv("XDG_CONFIG_HOME"), envHome)
	if cfgFiles, err = boxConfigFiles(d.goos, cfgFiles, err); err != nil {
		fmt.Fprintf(out, "culibox init: config: %v\n", err)
		return 1
	}
	if u.noConfig {
		protected, _ := initProtected(cfg, dataDir, cfgFiles) // the workspace step says what it cannot read
		u.desk = &initDesk{d: newInitDesk(home, dataDir, src.Root.Kind, a.ConfigSet, protected, version, buildCommit())}
	}
	workspace, ok := initWorkspaceStep(u, cfg, dataDir, home, cfgFiles, d)
	if !ok {
		return 1
	}
	cpus, gib, ok := initVMSizeStep(u, cfg, dataDir, d)
	if !ok {
		return 1
	}
	// The config goes to disk before the token step, so a stop there keeps the
	// workspace answer. claude gets no account here: only an install that still
	// has claude-box links it below, once the token is in the store.
	target := initConfigTarget(a, src)
	edit := config.InitEdit{DefaultCwd: workspace, VMCPUs: cpus, VMMemoryGiB: gib, HostOnly: u.noBoxes != ""}
	if !initConfigStep(u, target, edit) {
		return 1
	}
	u.noConfig = false
	if u.noBoxes != "" {
		u.begin("Claude token")
		u.skipped("the token is for boxes, and this machine cannot run them yet. Sessions on Host use the login of your terminal's claude.")
	} else {
		acct, storedNow, ok := initTokenStep(u, cfg, dataDir, d)
		if !ok {
			return 1
		}
		if acct != "" && !initLinkAccount(u, target, acct, storedNow) {
			return 1
		}
	}
	// Box setup and doctor run with the config as it is on disk now.
	cfg, src, err = config.Resolve(a.ConfigPath, a.ConfigSet, home, d.getenv("XDG_CONFIG_HOME"), envHome)
	if err != nil {
		fmt.Fprintf(out, "culibox init: config: %v\n", err)
		return 1
	}
	if u.noBoxes != "" {
		u.begin("box setup")
		if cfg.DefaultRuntime == config.RuntimeBox {
			u.say("%s keeps \"default_runtime\": \"box\", so New session starts on Box; pick Host there until boxes work", target)
		}
		u.skipped(u.noBoxes + ". Once that is fixed, run culibox init again to set up boxes.")
	} else if !initBoxStep(u, cfg, cfgFiles, dataDir, workspace, u.deskExtra(), d) {
		return 1
	}
	return initFinishStep(u, cfg, src, cfgFiles, dataDir, d)
}

// initDataRootStep is step 2: the data root, resolved exactly as the other
// commands do (config.Resolve picked it; cfg.DataDir is where it points),
// created 0700 when absent and then stamped with this build, so the first serve
// makes no upgrade backup of an empty root. It returns the absolute data dir.
func initDataRootStep(u *initUI, cfg config.Config, src config.Source, home string, d initDeps) (string, bool) {
	u.begin("data root")
	dataDir, err := filepath.Abs(cfg.ResolvedDataDir(home))
	if err != nil {
		u.stopped(fmt.Sprintf("the data root cannot be resolved (%v); set CULIBOX_HOME to an absolute path, then run culibox init again", err))
		return "", false
	}
	why := dataRootWhy(cfg, src, dataDir)
	fi, err := os.Stat(dataDir)
	switch {
	case err == nil && fi.IsDir():
		u.already(fmt.Sprintf("%s (%s)", dataDir, why))
		return dataDir, true
	case err == nil:
		u.stopped(fmt.Sprintf("%s is not a folder; move it aside or set CULIBOX_HOME elsewhere, then run culibox init again", dataDir))
		return "", false
	case !errors.Is(err, os.ErrNotExist):
		u.stopped(fmt.Sprintf("%s cannot be checked (%v); fix that, then run culibox init again", dataDir, err))
		return "", false
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		u.stopped(fmt.Sprintf("%s cannot be created (%v); create it with `mkdir -p -m 700 %s`, then run culibox init again", dataDir, err, dataDir))
		return "", false
	}
	if err := d.stamp(dataDir); err != nil {
		u.say("could not record this version in %s (%v); the first culibox serve then saves a backup copy of the data root, which is harmless", dataDir, err)
	}
	// A fresh install starts with the default account's "bring my own config"
	// tick off (Library slice 2): written here, where init knows the data root
	// is new, so an install already in use (no file: on) is never changed.
	if _, err := account.WriteDefaultInherit(dataDir, false); err != nil {
		u.say("could not record the default account's setting in %s (%v); it starts on, and Settings, Agent accounts can turn it off", dataDir, err)
	}
	u.say("created %s (%s)", dataDir, why)
	u.done()
	return dataDir, true
}

// dataRootWhy says why dataDir is the data dir: the config's data_dir, or how
// the root was picked.
func dataRootWhy(cfg config.Config, src config.Source, dataDir string) string {
	if !src.Default && cfg.DataDir != "" && filepath.Clean(cfg.DataDir) != filepath.Clean(src.Root.Path) {
		return "data_dir in " + src.Path
	}
	switch src.Root.Kind {
	case config.RootEnv:
		return "from $CULIBOX_HOME (or the older $AGENT_BOX_HOME)"
	case config.RootLegacy:
		return "the folder from before the rename to culibox; serve moves it later"
	case config.RootLinked:
		return "the default location; the old agent-box path links to it"
	}
	return "the default location"
}
