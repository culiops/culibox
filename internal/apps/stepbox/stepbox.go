// Package stepbox runs one app step in one throwaway box (D13): `docker run
// --rm` with the session box's hardening, the step's folder (D14) mounted piece
// by piece, the egress network, and env by name only. It knows nothing of
// manifests, classes or state: the runner (internal/apps/runner) prepares a
// folder here, copies the state in, runs the step, judges the result and moves
// the outputs out.
//
// The step folder is <data>/boxstate/.appsteps/<run>/<step>/ (R3): boxstate is
// the one data folder the box VM shares read-write on macOS, so the same path
// works on both OSes and nothing new has to be shared. On macOS the VM can
// write there, so everything a caller reads back from a step folder is
// untrusted (R11).
package stepbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/state"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/extraca"
)

const (
	// shareDir is the data folder the box layer keeps box homes in and the VM
	// shares read-write (boxvm.DataMounts); stepsDir holds the step folders in
	// it. stepsDir is not a box name, so the box reclaim never considers it.
	shareDir = "boxstate"
	stepsDir = ".appsteps"

	// MaxStdout is how much of a step's stdout is kept. One byte more stops the
	// step (crash); a Live reader sees every byte up to the stop.
	MaxStdout = 32 << 20
	// StdoutMarker ends a kept stdout that was cut at MaxStdout.
	StdoutMarker = "\n[culibox: the step printed more than 32 MiB; the rest was not kept]\n"
	// maxStderr bounds the stderr kept (its last bytes, see tailWriter).
	maxStderr = 64 << 10

	// MaxStepTime is the longest a step may run: the 60 minute ceiling of a
	// step's limits.minutes (manifest, A2). A step with no time limit gets it.
	MaxStepTime = 60 * time.Minute

	// DefaultDiskCap is what a step's folder may hold before the step is
	// stopped (the writable folders are on the host data disk). DefaultDiskPoll
	// is how often it is measured.
	DefaultDiskCap  int64 = 4 << 30
	DefaultDiskPoll       = 5 * time.Second
	// DefaultDiskEntries is how many files, folders and links together a
	// step's folder may hold: bytes are not the only way to fill the data disk
	// (empty files use inodes, and a walk over millions of them costs the host
	// every poll). It is far past any real step (an agent step's conversation
	// is capped at 500 entries, a library plugin at 4000 files) and about 40%
	// of the ~260 000 inodes a 4 GiB cap would leave at ext4's 16 KiB per inode.
	DefaultDiskEntries = 100_000
	// DefaultDiskDepth is how deep a step's folders may nest while it runs.
	// Real outputs are shallow (a node_modules tree is about 15 to 30 levels
	// deep, a Python site-packages fewer), and the walk opens each folder by
	// its path from the top, so a chain of d folders costs more than d squared
	// (measured: 14 s at 1000 deep, 103 s at 2100, long enough to blind both
	// caps). 128 is far past any real output and well under PATH_MAX (4096).
	DefaultDiskDepth = 128
	// DefaultStartWait is Options.StartWait's default.
	DefaultStartWait = 2 * time.Minute
	// removeTimeout bounds the rm -f of a box whose run was cut short.
	removeTimeout = 30 * time.Second
	// waitDelay is how long the docker CLI's pipes may outlive it (a helper
	// child holding them) before the call returns anyway.
	waitDelay = 5 * time.Second
)

// Fail is what the step box runner alone can tell about a step. Its values
// are runner.Class values (a test pins it); "" leaves the verdict to the
// success rule (exit code, outputs).
type Fail string

const (
	FailTimeout Fail = "timeout"
	FailCrash   Fail = "crash"
)

// ErrNoNetwork: the step has no egress network, so it does not run (R23): a
// step box is never started on the default bridge.
var ErrNoNetwork = errors.New("the box layer's egress network is not available")

// ErrBusy: what Run waits for before docker starts (the trust bundle, the
// memory limit) did not answer within StartWait; no box was started.
var ErrBusy = errors.New("the box layer is busy")

// ErrNoTime: the same wait, ended by the step's own time limit (WaitInTimeout),
// which was nearer than StartWait; no box was started.
var ErrNoTime = errors.New("the step ran past its time limit")

// ErrNotStarted is what a Docker returns when the docker CLI was not started:
// the context was already done, or the process could not be started. Nothing
// else may claim it: Result.NeverStarted comes only from this error, so a CLI
// that ran (and was cancelled as it ended) is never taken for one that did not.
var ErrNotStarted = errors.New("the docker CLI was not started")

// Docker runs one docker CLI call: args after the binary (global flags
// first), env added to the CLI's own environment (the values the box gets by
// name), stdin (nil = none), stdout and stderr. An error that carries the
// CLI's exit status has an ExitCode() int method (*exec.ExitError does).
type Docker interface {
	Run(ctx context.Context, args, env []string, stdin io.Reader, stdout, stderr io.Writer) error
}

// Exec is the real Docker: the docker CLI at Bin, through os/exec (R6).
type Exec struct{ Bin string }

// Run runs Bin with args. The context's end kills the CLI; the box it started
// keeps running until someone removes it by name (Runner.Run does).
func (e Exec) Run(ctx context.Context, args, env []string, stdin io.Reader, stdout, stderr io.Writer) error {
	// Start and Wait are apart so that ErrNotStarted is said only when no
	// process was made: a done context before Start, or Start failing. From
	// the moment Start succeeds the CLI counts as started, whatever Wait says
	// (os/exec returns the context's error, with no exit status, when the CLI
	// exits 0 as the context is cancelled).
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrNotStarted, err)
	}
	cmd := exec.CommandContext(ctx, e.Bin, args...)
	cmd.Env = append(cmd.Environ(), env...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	cmd.WaitDelay = waitDelay
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%w: %w", ErrNotStarted, err)
	}
	err := cmd.Wait()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // the CLI exited 0; a child kept a pipe
	}
	return err
}

// Options configure a Runner.
type Options struct {
	// Docker runs the docker CLI; nil = Exec{Bin: DockerBin}.
	Docker    Docker
	DockerBin string
	// DockerArgs are global docker flags put before every call (on macOS
	// `--host unix://<VM>/docker.sock --config <dir>`, boxvm.Config.DockerArgs),
	// the box layer's own (box.Options.DockerArgs).
	DockerArgs []string
	Image      string
	// Instance is this CuliBox's instance (box.Options.Instance), on LabelOwner.
	Instance string
	// DataDir is the data root. Step folders live in <DataDir>/boxstate, and
	// every mount source must lie in a folder the box VM shares
	// (boxvm.DataMounts), on both OSes.
	DataDir string
	// AddHosts are --add-host values, the session boxes' own
	// (box.Egress.AddHosts, none today). The network a box joins, its proxy
	// env and its principal come per step (Step.Network, Step.Egress, from
	// internal/apps/runner's egress seam).
	AddHosts []string
	// PidsLimit, TmpSize and CPUs are the session boxes' caps (box_pids_limit,
	// box_tmp_size, box_cpus; zero values take the box defaults), checked by
	// New as the box layer checks them.
	PidsLimit int
	TmpSize   string
	CPUs      float64
	// MemoryCap resolves --memory for each step: the box layer's own value
	// (box.Manager.MemoryCap: box_memory, or half of docker's memory, or all of
	// it for "max"), so a step box gets the session limit. Its answer must be a
	// size of at least 1g; anything else ("max", "") refuses the step. nil =
	// box.DefaultMemory.
	MemoryCap func(ctx context.Context) (string, error)
	// Runtime is the session layer's isolation runtime (box.Manager.Runtime);
	// sysbox there means sysbox here. nil = runc.
	Runtime func() string
	// CABundle returns the host path of the trust bundle session boxes mount
	// ("" = extra CAs off). An error refuses the step, as it refuses a boxed
	// spawn. nil = off.
	CABundle func(ctx context.Context) (string, error)
	// Now is the clock of the sweep; nil = time.Now.
	Now func() time.Time
	// DiskCap is how many bytes a step's folder may hold while it runs (0 =
	// DefaultDiskCap), checked every DiskPoll (0 = DefaultDiskPoll). Tests set
	// both small.
	DiskCap  int64
	DiskPoll time.Duration
	// DiskEntries is how many files, folders and links a step's folder may
	// hold while it runs (0 = DefaultDiskEntries).
	DiskEntries int
	// StartWait bounds what Run waits for before docker starts the box: the
	// trust bundle (box.Manager.CABundle waits for the box layer's own
	// operations) and the memory limit. Past it the step is refused with
	// ErrBusy. It keeps the time between the runner registering the step's
	// egress principal and the start of the step's own limit bounded, so the
	// principal's TTL covers it. 0 = DefaultStartWait.
	StartWait time.Duration
}

// Runner prepares step folders and runs step boxes.
type Runner struct {
	opts Options
}

// New checks o and returns a Runner.
func New(o Options) (*Runner, error) {
	if o.DataDir == "" || !filepath.IsAbs(o.DataDir) || filepath.Clean(o.DataDir) != o.DataDir {
		return nil, fmt.Errorf("stepbox: data folder %q must be a clean absolute path", o.DataDir)
	}
	if o.Image == "" || strings.HasPrefix(o.Image, "-") {
		return nil, fmt.Errorf("stepbox: bad image %q", o.Image)
	}
	if o.Instance == "" {
		return nil, errors.New("stepbox: no instance")
	}
	// TmpSize is spliced into the --tmpfs option list: the box layer's check.
	if err := box.ValidateLimits(o.PidsLimit, o.TmpSize, ""); err != nil {
		return nil, fmt.Errorf("stepbox: %w", err)
	}
	if err := box.ValidateCPUs(o.CPUs); err != nil {
		return nil, fmt.Errorf("stepbox: %w", err)
	}
	if o.Docker == nil {
		if !filepath.IsAbs(o.DockerBin) {
			return nil, fmt.Errorf("stepbox: docker binary %q must be an absolute path", o.DockerBin)
		}
		o.Docker = Exec{Bin: o.DockerBin}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	o.DockerArgs = slices.Clone(o.DockerArgs)
	o.AddHosts = slices.Clone(o.AddHosts)
	return &Runner{opts: o}, nil
}

// Spec is what a step folder holds.
type Spec struct {
	// RunID is the run's id: 16 lowercase hex. StepID is the manifest step id.
	// AppInstance is the app instance id (16 hex), on LabelStep.
	RunID, StepID, AppInstance string
	// App is the app's files, copied into app/ (mounted read-only at AppDir).
	App fs.FS
	// Inputs are earlier steps' outputs by step id, each copied into in/<id>
	// (mounted read-only at InDir/<id>), the run's feedback snapshot as
	// FeedbackInput, the list of repositories as GitHubInput and the records of
	// past skill runs as SkillRunsInput, the names that are not step ids.
	// Regular files and folders only.
	Inputs map[string]fs.FS
	// State makes state/ (mounted read-write at StateDir). The caller fills it
	// with state.CopyIn(instanceDir, Folder.Base(), Folder.StateRel()).
	State bool
	// Agent makes conv/, the step's conversations folder, mounted at convBox
	// (agent_claude.go), and agent/, the pinned config CuliBox writes
	// (WriteAgentFile) and the box sees read-only at AgentDir; it allows
	// Step.Mounts.
	Agent bool
}

// Folder is one prepared step folder.
type Folder struct {
	spec   Spec
	base   string // <data>/boxstate
	rel    string // .appsteps/<run>/<step>
	inputs []string
}

// Dir is the step folder's host path.
func (f *Folder) Dir() string { return filepath.Join(f.base, f.rel) }

// Base is the share root the step folder lies in, <data>/boxstate: the base
// state.CopyIn and state.Commit descend from.
func (f *Folder) Base() string { return f.base }

// StateRel is the state folder below Base, for state.CopyIn and state.Commit.
func (f *Folder) StateRel() string { return filepath.Join(f.rel, "state") }

// OutDir is the host path of out/; ConvDir of conv/ (agent steps).
func (f *Folder) OutDir() string  { return filepath.Join(f.Dir(), "out") }
func (f *Folder) ConvDir() string { return filepath.Join(f.Dir(), "conv") }

var (
	// networkRE is a docker network name; it can never read as a flag.
	networkRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	hex16RE   = regexp.MustCompile(`^[0-9a-f]{16}$`)
	idRE      = regexp.MustCompile(manifest.NamePattern)
)

// FeedbackInput is the input name of the run's feedback snapshot
// (in/_feedback/feedback.json), GitHubInput that of the list of repositories
// (in/_github/repos.json) and SkillRunsInput that of the records of past skill
// runs (in/_skill_runs/index.json). A step id starts with [a-z0-9], so none can
// collide with one; Prepare allows exactly these names besides step ids.
const (
	FeedbackInput  = "_feedback"
	GitHubInput    = "_github"
	SkillRunsInput = "_skill_runs"
)

// Prepare makes the step folder <data>/boxstate/.appsteps/<run>/<step>/ with
// app/, in/<dep>/..., out/, home/ and, as asked, state/ and conv/. Folders are
// 0700 and files 0600, owned by this process's user: the box runs as that same
// user (box.BoxUser), so it can read and write them with no chown and no
// wider mode, as it does its session home under boxstate. A step folder is
// made once: an existing one is an error (Remove it before a retry).
func (r *Runner) Prepare(s Spec) (*Folder, error) {
	if !hex16RE.MatchString(s.RunID) {
		return nil, fmt.Errorf("stepbox: bad run id %q", s.RunID)
	}
	if !idRE.MatchString(s.StepID) {
		return nil, fmt.Errorf("stepbox: bad step id %q", s.StepID)
	}
	if !hex16RE.MatchString(s.AppInstance) {
		return nil, fmt.Errorf("stepbox: bad app instance id %q", s.AppInstance)
	}
	if s.App == nil {
		return nil, errors.New("stepbox: no app files")
	}
	var inputs []string
	for dep := range s.Inputs {
		if !idRE.MatchString(dep) && dep != FeedbackInput && dep != GitHubInput && dep != SkillRunsInput {
			return nil, fmt.Errorf("stepbox: bad input step id %q", dep)
		}
		inputs = append(inputs, dep)
	}
	sort.Strings(inputs)

	base := filepath.Join(r.opts.DataDir, shareDir)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Join(stepsDir, s.RunID), 0o700); err != nil {
		return nil, fmt.Errorf("stepbox: making the run folder: %w", err)
	}
	rel := filepath.Join(stepsDir, s.RunID, s.StepID)
	if err := root.Mkdir(rel, 0o700); err != nil {
		return nil, fmt.Errorf("stepbox: making the step folder: %w", err)
	}
	f := &Folder{spec: s, base: base, rel: rel, inputs: inputs}
	if err := f.fill(); err != nil {
		if rerr := r.Remove(f); rerr != nil {
			log.Printf("stepbox: removing a half-made step folder: %v", rerr)
		}
		return nil, err
	}
	return f, nil
}

// fill makes the folders and copies the files, through the step folder opened
// by state's checked descent (no component followed as a link).
func (f *Folder) fill() error {
	dir, err := state.OpenStepRoot(f.base, f.rel)
	if err != nil {
		return err
	}
	defer dir.Close()
	mk := []string{"app", "in", "out", "home"}
	if f.spec.State {
		mk = append(mk, "state")
	}
	if f.spec.Agent {
		mk = append(mk, "conv", "agent")
	}
	for _, n := range mk {
		if err := dir.Mkdir(n, 0o700); err != nil {
			return err
		}
	}
	if err := copyFS(dir, "app", f.spec.App); err != nil {
		return fmt.Errorf("stepbox: copying the app files: %w", err)
	}
	for _, dep := range f.inputs {
		into := filepath.Join("in", dep)
		if err := dir.Mkdir(into, 0o700); err != nil {
			return err
		}
		if err := copyFS(dir, into, f.spec.Inputs[dep]); err != nil {
			return fmt.Errorf("stepbox: copying the outputs of %s: %w", dep, err)
		}
	}
	return nil
}

// WriteAgentFile writes name (a plain file name) into an agent step's agent/
// folder, which the box sees read-only at AgentDir. It is written once, 0600,
// through the checked descent and O_NOFOLLOW, so a link planted there (the VM
// shares the folder on macOS) is never followed.
func (f *Folder) WriteAgentFile(name string, data []byte) error {
	if !f.spec.Agent {
		return errors.New("stepbox: only an agent step has an agent folder")
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, "-") {
		return fmt.Errorf("stepbox: bad agent file name %q", name)
	}
	dir, err := state.OpenStepRoot(f.base, filepath.Join(f.rel, "agent"))
	if err != nil {
		return err
	}
	defer dir.Close()
	out, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("stepbox: writing %s: %w", name, err)
	}
	if _, err := out.Write(data); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// copyFS copies src into the folder into of dst: folders 0700, regular files
// 0600, created exclusively. Anything else (a link, a device) is an error.
func copyFS(dst *os.Root, into string, src fs.FS) error {
	return fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		target := filepath.Join(into, filepath.FromSlash(p))
		switch {
		case d.IsDir():
			return dst.Mkdir(target, 0o700)
		case d.Type().IsRegular():
			return copyFile(dst, target, src, p)
		default:
			return fmt.Errorf("%s is not a regular file or folder", p)
		}
	})
}

func copyFile(dst *os.Root, target string, src fs.FS, p string) error {
	in, err := src.Open(p)
	if err != nil {
		return err
	}
	defer in.Close()
	if st, err := in.Stat(); err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", p)
	}
	out, err := dst.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// Remove removes the step folder. RemoveRun removes a whole run folder
// (.appsteps/<run>), for the runner's end of run and a leftover after a crash.
func (r *Runner) Remove(f *Folder) error { return r.removeRel(f.rel) }

// RemoveRun: see Remove.
func (r *Runner) RemoveRun(runID string) error {
	if !hex16RE.MatchString(runID) {
		return fmt.Errorf("stepbox: bad run id %q", runID)
	}
	return r.removeRel(filepath.Join(stepsDir, runID))
}

// removeRel removes rel (always under .appsteps, built from checked ids) under
// the share root, through an os.Root, so a link a box or the VM planted in the
// folder is removed, never followed.
func (r *Runner) removeRel(rel string) error { return removeRelUnder(r.opts.DataDir, rel) }

func removeRelUnder(dataDir, rel string) error {
	root, err := os.OpenRoot(filepath.Join(dataDir, shareDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	openFolders(root, rel)
	return root.RemoveAll(rel)
}

// openFolders gives every real folder at and under rel mode 0700, so a step
// that ran chmod 000 on a folder it wrote cannot stop the removal. It never
// follows a link (each entry is Lstat-ed first, a link is left alone) and
// stays inside root. Best effort: what it cannot open, RemoveAll reports.
func openFolders(root *os.Root, rel string) {
	st, err := root.Lstat(rel)
	if err != nil || !st.IsDir() {
		return
	}
	if st.Mode().Perm() != 0o700 {
		if root.Chmod(rel, 0o700) != nil {
			return
		}
	}
	d, err := openDir(root, rel)
	if err != nil {
		return
	}
	// Only the folder names are kept, and the handle is closed before the
	// descent, so a deep tree holds one open file at a time.
	var dirs []string
	for {
		ents, err := d.ReadDir(256)
		for _, e := range ents {
			if e.IsDir() { // from the entry's own type: a link is not a folder here
				dirs = append(dirs, e.Name())
			}
		}
		if err != nil {
			break
		}
	}
	d.Close()
	for _, n := range dirs {
		openFolders(root, filepath.Join(rel, n))
	}
}

// Step is what to run in a prepared folder.
type Step struct {
	// Network is the egress network the box joins: the egress layer's own
	// name (StepEgress.Network), passed per step so the network the egress
	// layer made ready and checked is the one the box joins. "" refuses the
	// step (ErrNoNetwork): a step box never starts on the default bridge.
	// box.NoNetwork is a box without a network (Linux).
	Network string
	// EgressDir is the folder with the box's own socket to the egress proxy, its
	// only way out without a network; "" = none. Only with box.NoNetwork, and only
	// a folder the egress layer made (box.EgressDirRel).
	EgressDir string
	// Name is the step box's name, made by NewName before the run so the
	// step's egress principal can be bound to it first (D2); "" = a fresh one.
	// Anything that is not a step box name refuses the step.
	Name string
	// Egress is the egress layer's env for the step's own principal
	// (egress.Service.StepEnv): passed to the box whole, whatever names it
	// holds, so a switch the proxy layer adds (NODE_USE_ENV_PROXY) needs no
	// list here; EnvAllow binds only Env. It comes after Env, so its value of
	// a name wins. Like Env, names go into argv and values into the docker
	// CLI's env, so a name that steers the CLI or the trust bundle refuses the
	// step (egressEnvRefused). nil = the step reaches nothing outside its box.
	// The docker CLI sees these names too: over a unix socket (Linux, the
	// box VM's socket on macOS) it ignores them; a tcp+TLS DOCKER_HOST not in
	// NO_PROXY would take the CLI through the proxy, which refuses the step's
	// credential from the host's address (it is bound to the box), so the step
	// fails, never leaks.
	Egress []string
	// Argv is the command in the box: an absolute image path, then its words
	// (CommandArgv for a code step).
	Argv []string
	// Env is NAME=VALUE. Names go into argv (-e NAME), values only into the
	// docker CLI's env. Code-loading and host-only names are dropped.
	Env []string
	// Stdin feeds the step (an agent's prompt, R9); nil = none.
	Stdin io.Reader
	// Live, when set, reads the step's whole stdout as it comes, to EOF, in its
	// own goroutine (the agent stream parser); Run returns after it does. What
	// it leaves unread is drained, so it may stop early.
	Live func(io.Reader)
	// Mounts are extra read-only binds (an agent step's pinned config, C4).
	// Code steps may have none.
	Mounts []box.Mount
	// Timeout is the step's limit; 0 or more than MaxStepTime = MaxStepTime.
	Timeout time.Duration
	// WaitInTimeout counts the waits before docker starts in Timeout, for a box
	// that is one of many under one limit: the waits stop with it, and the box
	// gets what they left.
	WaitInTimeout bool
	// Broker is a code step's way to the credential broker (D4), what the
	// broker's StepAccess gave the step's own principal; nil = none. An agent
	// step never takes one.
	Broker *BrokerAccess
}

// BrokerAccess is a code step's way to the credential broker (D4).
type BrokerAccess struct {
	// Mounts are read-only binds from inside the data root's broker folder
	// (which the macOS VM shares read-only), each to one of BrokerTargets:
	// the connections' binding dir at broker.BoxDir and, on Linux, the box's
	// own socket dir at broker.SockBoxDir. Anything else refuses the step.
	Mounts []box.Mount
	// Env points the AWS tools at the broker with the step's token. Only
	// BrokerEnvNames pass; like Env, the values travel only in the docker
	// CLI's env, never in argv.
	Env []string
}

// BrokerTargets are the only in-box paths a BrokerAccess mount may land on.
var BrokerTargets = []string{broker.BoxDir, broker.SockBoxDir}

// BrokerEnvNames are the only names a BrokerAccess env may set: what
// broker.BoxEnv sets for AWS connections, and the token.
var BrokerEnvNames = []string{"AWS_CONFIG_FILE", "AWS_PROFILE", "AWS_REGION", "AWS_DEFAULT_REGION",
	"AGENTBOX_BROKER", broker.TokenEnv, "TF_CLI_ARGS_plan"}

// brokerMounts checks a BrokerAccess's binds: each from inside
// <data>/broker/ (never the folder itself), clean and absolute, each to its
// own one of BrokerTargets.
func (r *Runner) brokerMounts(ba *BrokerAccess) ([]mount, error) {
	if ba == nil {
		return nil, nil
	}
	src := filepath.Join(r.opts.DataDir, "broker") + string(filepath.Separator)
	var out []mount
	seen := map[string]bool{}
	for _, m := range ba.Mounts {
		if !filepath.IsAbs(m.Host) || filepath.Clean(m.Host) != m.Host || !strings.HasPrefix(m.Host, src) {
			return nil, fmt.Errorf("stepbox: broker mount %s must come from inside the broker data folder", m.Host)
		}
		if !slices.Contains(BrokerTargets, m.Box) || seen[m.Box] {
			return nil, fmt.Errorf("stepbox: broker mount target %q is not one of %q, once each", m.Box, BrokerTargets)
		}
		seen[m.Box] = true
		out = append(out, mount{m.Host, m.Box, true})
	}
	return out, nil
}

// Result is how one step box ended.
type Result struct {
	// Name is the step box's name.
	Name string
	// ExitCode is the docker CLI's exit status, which is the command's (125 to
	// 127 are docker's own failures); -1 when there is none (killed, never
	// started).
	ExitCode int
	// Fail: FailTimeout (the limit was reached), FailCrash (stopped by the
	// caller, never ran, or stdout over MaxStdout, which stops the step at
	// once), or "" (the box ended on its own; the success rule judges).
	Fail   Fail
	Reason string
	// Stopped: the caller's context ended the step (CuliBox stopping, R19).
	Stopped bool
	// NeverStarted: the docker CLI was not started (its Docker returned
	// ErrNotStarted: the context was already done, or the process could not be
	// made), so no box ran and the step did nothing. Anything else counts as
	// started, a cancelled CLI included.
	NeverStarted bool
	// Stdout is the kept stdout, cut at MaxStdout and then ending in
	// StdoutMarker when Truncated.
	Stdout    []byte
	Truncated bool
	// Stderr is the attached step's own stderr (docker run passes the box's
	// stderr through) plus the docker CLI's messages, capped. It is app or agent
	// output, as untrusted as stdout: never log it raw and never show it as
	// CuliBox's words. Err is the CLI's error, for the log. Stderr holds the
	// LAST maxStderr bytes (the cause of an exit is at the end) and StderrCut
	// says earlier bytes were dropped, so it can start mid-line or mid-rune.
	Stderr    string
	StderrCut bool
	Err       error
}

// Run runs one step box in f and waits for it. The error is set only when no
// box was started (the step is refused); everything after the start is in
// the Result. Stdout past MaxStdout stops the step at once. The box is removed
// by name, on a fresh bounded context, whenever the run did not end cleanly
// (timeout, cancel, the output cap, any non-zero exit: 125 is docker's own
// failure, which can leave a created box behind).
func (r *Runner) Run(ctx context.Context, f *Folder, s Step) (Result, error) {
	if f == nil {
		return Result{}, errors.New("stepbox: no step folder")
	}
	if err := r.checkNetwork(s.Network, s.EgressDir, s.Egress); err != nil {
		return Result{}, err
	}
	if len(s.Argv) == 0 || !strings.HasPrefix(s.Argv[0], "/") {
		return Result{}, errors.New("stepbox: the command must start with an absolute image path")
	}
	if len(s.Mounts) > 0 && !f.spec.Agent {
		return Result{}, errors.New("stepbox: only an agent step takes extra mounts")
	}
	if s.Broker != nil && f.spec.Agent {
		return Result{}, errors.New("stepbox: an agent step never gets the credential broker")
	}
	brokerMs, err := r.brokerMounts(s.Broker)
	if err != nil {
		return Result{}, err
	}
	name := s.Name
	if name == "" {
		name = newName()
	} else if !IsName(name) {
		return Result{}, fmt.Errorf("stepbox: %q is not a step box name", name)
	}
	var brokerEnv []string
	if s.Broker != nil {
		brokerEnv = s.Broker.Env
	}
	timeout := s.Timeout
	if timeout <= 0 || timeout > MaxStepTime {
		timeout = MaxStepTime
	}
	var within time.Duration
	if s.WaitInTimeout {
		within = timeout
	}
	began := time.Now()
	pl, err := r.plan(ctx, f, planInput{
		within: within,
		env:    s.Env, egress: s.Egress, brokerEnv: brokerEnv, homeExtra: s.Mounts,
		mounts: func(caPath string) ([]mount, error) { return r.mounts(f, s.Mounts, brokerMs, caPath) },
	})
	if err != nil {
		return Result{}, err
	}
	args := append(slices.Clone(r.opts.DockerArgs),
		r.runArgs(name, s.Network, s.EgressDir, f.spec.AppInstance, pl.memory, pl.mounts, pl.names, s.Stdin != nil, pl.runtime, s.Argv)...)

	if s.WaitInTimeout {
		timeout -= time.Since(began) // nothing left: the limit has passed at once
	}
	limitCtx, cancelLimit := context.WithTimeout(ctx, timeout)
	defer cancelLimit()
	// runCtx also ends at the output cap: a runaway printer is stopped at
	// once, not at its time limit.
	runCtx, stop := context.WithCancel(limitCtx)
	defer stop()

	kept := &capWriter{max: MaxStdout, onCut: stop}
	var stdout io.Writer = kept
	var pw *io.PipeWriter
	var liveDone chan struct{}
	if s.Live != nil {
		var pr *io.PipeReader
		pr, pw = io.Pipe()
		liveDone = make(chan struct{})
		go func() {
			defer close(liveDone)
			s.Live(pr)
			_, _ = io.Copy(io.Discard, pr) // whatever Live left, so the step never blocks
		}()
		stdout = io.MultiWriter(kept, pw)
	}
	stderr := &tailWriter{max: maxStderr}
	// The disk poller ends with the step on every way out (pollCtx is cancelled
	// below, and by runCtx), and Run waits for it.
	diskCap, diskPoll := r.opts.DiskCap, r.opts.DiskPoll
	if diskCap <= 0 {
		diskCap = DefaultDiskCap
	}
	if diskPoll <= 0 {
		diskPoll = DefaultDiskPoll
	}
	diskEntries := r.opts.DiskEntries
	if diskEntries <= 0 {
		diskEntries = DefaultDiskEntries
	}
	var diskHit atomic.Int32
	pollCtx, pollStop := context.WithCancel(runCtx)
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		watchDisk(pollCtx, f.base, f.rel, diskCap, diskEntries, DefaultDiskDepth, diskPoll, func(v diskOver) { diskHit.Store(int32(v)); stop() })
	}()
	runErr := r.opts.Docker.Run(runCtx, args, pl.env, s.Stdin, stdout, stderr)
	pollStop()
	<-pollDone
	if pw != nil {
		pw.Close()
		<-liveDone
	}

	// NeverStarted only from the typed error, never from "context done and no
	// exit status": every other path counts as started (fail closed).
	res := Result{Name: name, NeverStarted: errors.Is(runErr, ErrNotStarted), ExitCode: exitCode(runErr), Stdout: kept.bytes(), Truncated: kept.cut,
		Stderr: string(stderr.tail()), StderrCut: stderr.wasCut(), Err: runErr}
	switch {
	case diskOver(diskHit.Load()) == overBytes:
		res.Fail, res.Reason = FailCrash, "the step wrote more than "+sizeWords(diskCap)
	case diskOver(diskHit.Load()) == overEntries:
		res.Fail, res.Reason = FailCrash, fmt.Sprintf("the step made more than %d files and folders", diskEntries)
	case diskOver(diskHit.Load()) == overDepth:
		res.Fail, res.Reason = FailCrash, fmt.Sprintf("the step nested folders more than %d deep", DefaultDiskDepth)
	case errors.Is(limitCtx.Err(), context.DeadlineExceeded): // the step's limit or the caller's deadline
		res.Fail, res.Reason = FailTimeout, "the step ran past its time limit"
	case ctx.Err() != nil:
		res.Fail, res.Reason, res.Stopped = FailCrash, "CuliBox stopped the step", true
	case kept.cut:
		res.Fail, res.Reason = FailCrash, "the step's output was over 32 MiB"
	case res.ExitCode == -1:
		res.Fail, res.Reason = FailCrash, "the step box did not run to its end"
	}
	if runCtx.Err() != nil || res.ExitCode != 0 || kept.cut || diskHit.Load() != 0 {
		r.removeFresh(ctx, name)
	}
	return res, nil
}

// checkNetwork refuses a box with no egress network (ErrNoNetwork) or a network
// name that could read as a flag, and a socket folder (dir) that is not the
// egress layer's or is given to a box that has a network. Without a network and
// without a folder nothing leads out, so a proxy env (env) is a mistake too: the
// step would only see every request fail.
func (r *Runner) checkNetwork(n, dir string, env []string) error {
	if n == "" {
		return ErrNoNetwork
	}
	if !networkRE.MatchString(n) {
		return fmt.Errorf("stepbox: %q is not a docker network name", n)
	}
	if dir == "" {
		if n == box.NoNetwork && len(env) > 0 {
			return errors.New("stepbox: the step has a proxy but no way to reach it")
		}
		return nil
	}
	if n != box.NoNetwork {
		return fmt.Errorf("stepbox: a box on network %q takes no socket folder", n)
	}
	if why := box.MountUnsafe(dir); why != "" {
		return fmt.Errorf("stepbox: mount %q: %s", dir, why)
	}
	if filepath.Clean(dir) != dir || filepath.Dir(dir) != filepath.Join(r.opts.DataDir, filepath.FromSlash(box.EgressDirRel)) {
		return fmt.Errorf("stepbox: %q is not a folder the egress layer made", dir)
	}
	return nil
}

// planInput is what differs between the boxes that share plan: Run's step box
// and OpenArgs' interactive box.
type planInput struct {
	// within, when set, bounds the waits too, when it is nearer than StartWait.
	within time.Duration
	// env, egress and brokerEnv go through stepEnv as they are.
	env, egress, brokerEnv []string
	// homeExtra are the extra binds whose mountpoints are made in the box home
	// (the conversations folder's is always made for an agent folder).
	homeExtra []box.Mount
	// mounts lists the box's binds once the trust bundle path is known ("" =
	// none), already checked against the VM's shares.
	mounts func(caPath string) ([]mount, error)
}

// startPlan is what a box needs from the layers below before docker runs.
type startPlan struct {
	names, env []string
	memory     string
	mounts     []mount
	runtime    string
}

// plan is the part of Run before the docker CLI starts, shared by every box
// this package makes: the waits (bounded by StartWait), the trust bundle, the
// env (names for -e, values for the CLI), the memory limit, the binds, the
// mountpoints in the box home and the runtime.
func (r *Runner) plan(ctx context.Context, f *Folder, in planInput) (startPlan, error) {
	// The waits before docker starts are bounded (StartWait): ErrBusy past
	// the bound, the caller's own error when it stopped first.
	wait := r.opts.StartWait
	if wait <= 0 {
		wait = DefaultStartWait
	}
	over := ErrBusy
	if in.within > 0 && in.within < wait {
		wait, over = in.within, ErrNoTime
	}
	wctx, wcancel := context.WithTimeout(ctx, wait)
	defer wcancel()
	busy := func(err error) error {
		if ctx.Err() == nil && errors.Is(wctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("stepbox: %w (%v)", over, err)
		}
		return err
	}
	caPath := ""
	if r.opts.CABundle != nil {
		p, err := r.opts.CABundle(wctx)
		if err != nil {
			return startPlan{}, busy(fmt.Errorf("stepbox: the trust bundle: %w", err))
		}
		caPath = p
	}
	names, env, err := stepEnv(in.env, in.egress, in.brokerEnv, caPath != "")
	if err != nil {
		return startPlan{}, err
	}
	memory := box.DefaultMemory
	if r.opts.MemoryCap != nil {
		if memory, err = r.opts.MemoryCap(wctx); err != nil {
			return startPlan{}, busy(fmt.Errorf("stepbox: the memory limit: %w", err))
		}
	}
	if memory == "" || memory == box.MemoryMax || box.ValidateLimits(0, "", memory) != nil {
		return startPlan{}, fmt.Errorf("stepbox: memory limit %q is not a size of at least 1g", memory)
	}
	mounts, err := in.mounts(caPath)
	if err != nil {
		return startPlan{}, err
	}
	if err := f.homeMountpoints(in.homeExtra); err != nil {
		return startPlan{}, err
	}
	runtime := ""
	if r.opts.Runtime != nil {
		runtime = r.opts.Runtime()
	}
	return startPlan{names: names, env: env, memory: memory, mounts: mounts, runtime: runtime}, nil
}

// sizeWords writes a cap in whole GiB or MiB when it is one, else in bytes.
func sizeWords(n int64) string {
	switch {
	case n >= 1<<30 && n%(1<<30) == 0:
		return fmt.Sprintf("%d GiB", n>>30)
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%d bytes", n)
}

// diskOver says which limit a folder crossed.
type diskOver int

const (
	overNone diskOver = iota
	overBytes
	overEntries
	overDepth
)

// watchDisk measures the folder at rel (in base) every poll until ctx ends,
// and calls over once, then returns, when it holds more than limit bytes or
// more than entries files, folders and links, or nests folders deeper than
// depth.
func watchDisk(ctx context.Context, base, rel string, limit int64, entries, depth int, poll time.Duration, over func(diskOver)) {
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if v := folderOver(ctx, base, rel, limit, entries, depth); v != overNone {
			over(v)
			return
		}
	}
}

// folderOver reports which limit the folder at rel (in base) is over, if any:
// the regular files add up to more than limit bytes, or it holds more than
// entries files, folders and links together (every directory entry counts,
// empty files and links too, which cost no bytes but use up inodes). It walks
// through an os.Root on base and never follows a link (a link is counted as an
// entry, not for its target), and stops walking once either limit is passed,
// so a tree of millions of entries costs a bounded walk. A folder the step
// made unreadable is opened to 0700 first: its content counts. Whatever
// cannot be read is not counted. A folder nested more than maxDepth levels
// below rel is over the limit at once, unopened (the walk would stall on a deep
// chain, so stopping early counts as over).
func folderOver(ctx context.Context, base, rel string, limit int64, entries, maxDepth int) diskOver {
	root, err := os.OpenRoot(base)
	if err != nil {
		return overNone
	}
	defer root.Close()
	var total int64
	var count int
	var verdict diskOver
	var walk func(dir string, depth int) bool
	walk = func(dir string, depth int) bool {
		if ctx.Err() != nil {
			return false
		}
		if depth > maxDepth {
			verdict = overDepth
			return true
		}
		d, err := openDir(root, dir)
		if errors.Is(err, fs.ErrPermission) {
			if st, serr := root.Lstat(dir); serr == nil && st.IsDir() && root.Chmod(dir, 0o700) == nil {
				d, err = openDir(root, dir)
			}
		}
		if err != nil {
			return false
		}
		var subs []string
		for {
			ents, rerr := d.ReadDir(256)
			for _, e := range ents {
				if count++; count > entries {
					d.Close()
					verdict = overEntries
					return true
				}
				switch {
				case e.IsDir():
					subs = append(subs, e.Name())
				case e.Type().IsRegular():
					if info, ierr := e.Info(); ierr == nil {
						if total += info.Size(); total > limit {
							d.Close()
							verdict = overBytes
							return true
						}
					}
				}
			}
			if rerr != nil {
				break
			}
		}
		d.Close() // before the descent: a deep tree holds one handle at a time
		for _, n := range subs {
			if walk(filepath.Join(dir, n), depth+1) {
				return true
			}
		}
		return false
	}
	if walk(rel, 0) {
		return verdict
	}
	return overNone
}

// mounts lists the step box's binds: the step folder's pieces, then the extra
// read-only ones, then the trust bundle. Every source must lie in a folder the
// box VM shares (on macOS nothing else exists in the VM; on Linux it keeps a
// step from ever mounting a host folder outside the data root), and every
// path must be safe in docker's --mount CSV.
func (r *Runner) mounts(f *Folder, extra []box.Mount, brokerMs []mount, caPath string) ([]mount, error) {
	dir := f.Dir()
	ms := []mount{{filepath.Join(dir, "app"), AppDir, true}}
	for _, dep := range f.inputs {
		ms = append(ms, mount{filepath.Join(dir, "in", dep), InDir + "/" + dep, true})
	}
	if f.spec.State {
		ms = append(ms, mount{filepath.Join(dir, "state"), StateDir, false})
	}
	ms = append(ms, mount{filepath.Join(dir, "out"), OutDir, false}, mount{filepath.Join(dir, "home"), HomeDir, false})
	if f.spec.Agent {
		ms = append(ms, mount{filepath.Join(dir, "conv"), convBox, false}, mount{filepath.Join(dir, "agent"), AgentDir, true})
	}
	// Extra mounts come only from the data folders the box layer composes
	// read-only for sessions (bundle/, library-sessions/), never from boxstate
	// (other boxes' homes, other steps) or ca/, and land inside the step home,
	// never on or under its conversations folder.
	extraSrc := []boxvm.Mount{
		{Location: filepath.Join(r.opts.DataDir, "bundle")},
		{Location: filepath.Join(r.opts.DataDir, "library-sessions")},
	}
	for _, m := range extra {
		if filepath.Clean(m.Box) != m.Box || !strings.HasPrefix(m.Box, HomeDir+"/") ||
			m.Box == convBox || strings.HasPrefix(m.Box, convBox+"/") {
			return nil, fmt.Errorf("stepbox: extra mount target %q must be inside %s and not in its conversations folder", m.Box, HomeDir)
		}
		if filepath.Clean(m.Host) != m.Host || !underShare(m.Host, extraSrc) {
			return nil, fmt.Errorf("stepbox: extra mount %s must come from the bundle or library-sessions data folder", m.Host)
		}
		ms = append(ms, mount{m.Host, m.Box, true})
	}
	ms = append(ms, brokerMs...) // checked by brokerMounts: read-only, from the broker folder
	if caPath != "" {
		ms = append(ms, mount{caPath, extraca.ContainerBundle, true})
	}
	if err := r.checkMounts(ms); err != nil {
		return nil, err
	}
	return ms, nil
}

// checkMounts refuses a bind whose paths are not safe in docker's --mount CSV,
// or whose source is not in a folder the box VM shares (boxvm.DataMounts).
func (r *Runner) checkMounts(ms []mount) error {
	shares := boxvm.DataMounts(r.opts.DataDir)
	for _, m := range ms {
		if why := box.MountUnsafe(m.host); why != "" {
			return fmt.Errorf("stepbox: mount %s: %s", m.host, why)
		}
		if why := box.MountUnsafe(m.box); why != "" {
			return fmt.Errorf("stepbox: mount target %s: %s", m.box, why)
		}
		if !filepath.IsAbs(m.host) || filepath.Clean(m.host) != m.host || !underShare(m.host, shares) {
			return fmt.Errorf("stepbox: mount %s is not in a folder the box VM shares", m.host)
		}
	}
	return nil
}

func underShare(p string, shares []boxvm.Mount) bool {
	for _, s := range shares {
		if p == s.Location || strings.HasPrefix(p, s.Location+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// homeMountpoints makes, in the step home, the mountpoints of the binds that
// land inside it (conv at convBox, extra mounts under HomeDir), so the docker
// daemon does not create them as root: a root-owned folder in the home would
// leave the agent unable to write its own config there. A folder for a
// folder source, an empty file for a file source.
func (f *Folder) homeMountpoints(extra []box.Mount) error {
	type point struct {
		rel string
		dir bool
	}
	var pts []point
	if f.spec.Agent {
		pts = append(pts, point{strings.TrimPrefix(convBox, HomeDir+"/"), true})
	}
	for _, m := range extra {
		if !strings.HasPrefix(m.Box, HomeDir+"/") {
			continue
		}
		st, err := os.Stat(m.Host)
		if err != nil {
			return fmt.Errorf("stepbox: mount %s: %w", m.Host, err)
		}
		pts = append(pts, point{strings.TrimPrefix(m.Box, HomeDir+"/"), st.IsDir()})
	}
	if len(pts) == 0 {
		return nil
	}
	home, err := state.OpenStepRoot(f.base, filepath.Join(f.rel, "home"))
	if err != nil {
		return err
	}
	defer home.Close()
	for _, p := range pts {
		rel := filepath.FromSlash(p.rel)
		if p.dir {
			if err := home.MkdirAll(rel, 0o700); err != nil {
				return fmt.Errorf("stepbox: making mountpoint %s: %w", p.rel, err)
			}
			continue
		}
		if parent := filepath.Dir(rel); parent != "." {
			if err := home.MkdirAll(parent, 0o700); err != nil {
				return fmt.Errorf("stepbox: making mountpoint %s: %w", p.rel, err)
			}
		}
		fh, err := home.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("stepbox: making mountpoint %s: %w", p.rel, err)
		}
		if err := fh.Close(); err != nil {
			return err
		}
	}
	return nil
}

// removeFresh force-removes a step box by name on a fresh context bounded by
// removeTimeout (the step's own is done). A failure is logged; the sweep
// catches what this misses.
func (r *Runner) removeFresh(ctx context.Context, name string) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	if err := r.remove(rctx, name); err != nil {
		log.Printf("stepbox: removing %s: %v", name, err)
	}
}

// remove is docker rm -f <name> under ctx. docker rm -f of a box that is gone
// is not an error.
func (r *Runner) remove(ctx context.Context, name string) error {
	args := append(slices.Clone(r.opts.DockerArgs), "rm", "-f", name)
	return r.opts.Docker.Run(ctx, args, nil, nil, io.Discard, io.Discard)
}

// NewName returns a fresh step box name, ab-step-<16 hex> (IsName), for a
// caller that must bind something to the box before it runs (Step.Name).
func NewName() string { return newName() }

func newName() string {
	var b [8]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			panic("stepbox: crypto/rand: " + err.Error())
		}
		// The leading byte of an Open session's id is reserved to it
		// (OpenIDMark): a step never takes it.
		if b[0] != openIDByte {
			return NamePrefix + hex.EncodeToString(b[:])
		}
	}
}

// exitCode is the exit status err carries: 0 for nil, -1 when there is none
// (the gitview pattern, through the ExitCode method *exec.ExitError has).
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ec interface{ ExitCode() int }
	if errors.As(err, &ec) {
		return ec.ExitCode()
	}
	return -1
}

// capWriter keeps the first max bytes and accepts (drops) the rest, so the
// writer before it never stops and a tee beside it sees everything that came.
// onCut, when set, runs once, at the first byte over max.
type capWriter struct {
	max   int
	b     []byte
	cut   bool
	onCut func()
}

func (w *capWriter) Write(p []byte) (int, error) {
	room := w.max - len(w.b)
	if len(p) > room {
		w.b = append(w.b, p[:max(room, 0)]...)
		if !w.cut && w.onCut != nil {
			w.onCut()
		}
		w.cut = true
		return len(p), nil
	}
	w.b = append(w.b, p...)
	return len(p), nil
}

// tailWriter keeps the last max bytes and accepts (drops) the rest: for
// stderr, whose last lines hold the cause of an exit. The window can start in
// the middle of a line or a rune. The buffer grows to 2*max and is shifted
// once then, so a step that writes a byte at a time does not copy the window
// on every write. Read the kept bytes with tail and the cut with wasCut.
type tailWriter struct {
	max int
	buf []byte
	cut bool // bytes were dropped by a shift or a window-sized write
}

func (w *tailWriter) Write(p []byte) (int, error) {
	n := len(p)
	if n >= w.max {
		// The write alone fills the window: whatever was kept is dropped.
		if n > w.max || len(w.buf) > 0 {
			w.cut = true
		}
		w.buf = append(w.buf[:0], p[n-max(w.max, 0):]...)
		return n, nil
	}
	w.buf = append(w.buf, p...)
	if len(w.buf) > 2*w.max {
		w.cut = true
		w.buf = w.buf[:copy(w.buf, w.buf[len(w.buf)-w.max:])]
	}
	return n, nil
}

// tail is the last max bytes written (all of them when fewer came). It is
// valid until the next Write.
func (w *tailWriter) tail() []byte {
	if len(w.buf) > w.max {
		return w.buf[len(w.buf)-w.max:]
	}
	return w.buf
}

// wasCut says bytes before tail were dropped.
func (w *tailWriter) wasCut() bool { return w.cut || len(w.buf) > w.max }

// bytes is the kept output, with StdoutMarker after a cut.
func (w *capWriter) bytes() []byte {
	if w.cut {
		return append(w.b, StdoutMarker...)
	}
	return w.b
}

// openDir opens rel (in root) as a folder to read its entries. The box can
// swap a folder for a FIFO or a link between the listing that named it and
// this open. O_DIRECTORY refuses a FIFO (a plain open of one waits for a
// writer, for ever) and O_NONBLOCK keeps any other special file from waiting.
// os.Root follows a link below root whatever O_NOFOLLOW says, so a link is
// refused by comparing what was opened with what Lstat sees at that name.
func openDir(root *os.Root, rel string) (*os.File, error) {
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	got, gerr := f.Stat()
	want, werr := root.Lstat(rel)
	if gerr != nil || werr != nil || !os.SameFile(got, want) {
		f.Close()
		return nil, &fs.PathError{Op: "open", Path: rel, Err: errors.New("not the real folder it was listed as")}
	}
	return f, nil
}

// openPrefix names the per-open folders of F6 under .appsteps. It is never a
// run id (16 hex), so LeftoverRuns does not list one and the boot sweep never
// removes one whose session may be live.
const openPrefix = "open-"

// OpenIDMark is the two hex digits every Open session id starts with, and no
// step box name ever does. The Open session's egress principal is
// step-<its id> like a step's, so the leading byte is how the Audit page
// words its rows as an Open session's rather than an unattended step's (the
// page repeats the mark; a test pins both). 7 random bytes remain: 56 bits.
const OpenIDMark = "0f"

const openIDByte = 0x0f

// NewOpenFolder makes the folder one "Open session" gets its copy of a run's
// conversation in: <data>/boxstate/.appsteps/open-<id>/ (0700), beside the step
// folders (R3, D14). On macOS that is the one data folder the box VM shares
// read-write (boxvm.DataMounts), so the same path serves both systems; the VM
// can write it, so a caller reads nothing back from it. id is 16 random hex.
// The caller owns the folder and ends it with RemoveOpenFolder.
func NewOpenFolder(dataDir string) (id, dir string, err error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", err
	}
	b[0] = openIDByte
	id = hex.EncodeToString(b[:])
	base := filepath.Join(dataDir, shareDir)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", "", err
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return "", "", err
	}
	defer root.Close()
	if err := root.MkdirAll(stepsDir, 0o700); err != nil {
		return "", "", fmt.Errorf("stepbox: making the steps folder: %w", err)
	}
	rel := filepath.Join(stepsDir, openPrefix+id)
	if err := root.Mkdir(rel, 0o700); err != nil {
		return "", "", fmt.Errorf("stepbox: making the open folder: %w", err)
	}
	return id, filepath.Join(base, rel), nil
}

// RemoveOpenFolder removes the folder NewOpenFolder made for id, the way a step
// folder is removed (a link inside is removed, never followed; a folder the
// session made unreadable does not stop it). An id that is not 16 hex is
// refused; a folder that is not there is not an error.
func RemoveOpenFolder(dataDir, id string) error {
	if !hex16RE.MatchString(id) {
		return fmt.Errorf("stepbox: bad open folder id %q", id)
	}
	return removeRelUnder(dataDir, filepath.Join(stepsDir, openPrefix+id))
}

// LeftoverRuns lists the run folders under .appsteps (<data>/boxstate), for
// the boot sweep that removes the ones whose run is not running (RemoveRun):
// the names that are a run id (16 lowercase hex) and a real folder. A link,
// a file or any other name is never listed, so it never becomes a removal. A
// missing folder is none; a .appsteps that is not a real folder is an error.
func (r *Runner) LeftoverRuns() ([]string, error) {
	return listSteps(r.opts.DataDir, func(name string) (string, bool) { return name, hex16RE.MatchString(name) })
}

// OpenFolders lists the per-open folders under .appsteps (<data>/boxstate), by
// id: the names open-<16 lowercase hex> that are real folders. It is for the
// boot sweep that removes the ones no session holds (RemoveOpenFolder). A link,
// a file or any other name is never listed. A missing folder is none; a
// .appsteps that is not a real folder is an error.
func OpenFolders(dataDir string) ([]string, error) {
	return listSteps(dataDir, func(name string) (string, bool) {
		id, ok := strings.CutPrefix(name, openPrefix)
		return id, ok && hex16RE.MatchString(id)
	})
}

// listSteps lists the real folders of .appsteps that pick accepts, as the
// string pick gives, sorted.
func listSteps(dataDir string, pick func(name string) (string, bool)) ([]string, error) {
	root, err := os.OpenRoot(filepath.Join(dataDir, shareDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	d, err := openDir(root, stepsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer d.Close()
	var out []string
	for {
		ents, err := d.ReadDir(256)
		for _, e := range ents {
			// The entry's own type: a link is not a folder here.
			if !e.IsDir() {
				continue
			}
			if id, ok := pick(e.Name()); ok {
				out = append(out, id)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(out)
	return out, nil
}
