package stepbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/apps/state"
	"github.com/culiops/culibox/internal/extraca"
)

// An "Open session" (slice 1g) runs a finished agent step's conversation in an
// interactive box: the step box's hardening, network and egress principal, with
// a terminal, in a fresh home, and no run folder at all. It is a session kind
// of the session layer (a prebuilt argv, no profile, no credentials).

const (
	// LabelOpen carries the app instance id on an open box. An open box never
	// carries LabelStep, so the step sweep (which selects by LabelStep) never
	// lists one; SweepOpen is the open box's own sweep. LabelOwner is shared:
	// it is the CuliBox instance, the key neither the session layer nor the
	// box reclaim selects by.
	LabelOpen = "culibox.app-open"

	// OpenMaxTime is how long an open session may run. The code forces a cap:
	// the egress principal's grant needs a TTL, and its tunnels close at it
	// (slice 1g design §0). One number for the session's own limit and for
	// SweepOpen (twice it). It equals MaxStepTime today (a test pins that);
	// the founder may change the value.
	OpenMaxTime = 60 * time.Minute
)

// OpenBox is what the interactive box needs, the session layer's and the
// runner's work done: the egress network and principal's env, the account's
// token env, and the agent's argv.
type OpenBox struct {
	// ID is the open folder's id (NewOpenFolder): 16 lowercase hex. It names the
	// folder (open-<id>), the box (ab-step-<id>, the shape the egress layer's
	// step principal and IsName require) and the principal (step-<id>).
	ID string
	// AppInstance is the app instance id (16 hex), on LabelOpen.
	AppInstance string
	// Network, Egress, Env, Argv are Step's: the egress layer's network and env
	// for the principal, NAME=VALUE for the box (EnvAllow applies), and the
	// command (an absolute image path first).
	Network string
	Egress  []string
	Env     []string
	Argv    []string
}

// OpenConfig is what PrepareOpen writes into the open folder.
type OpenConfig struct {
	// Agent is the pinned config by file name, written into agent/ (mounted
	// read-only at AgentDir): the same files an agent step gets (R8).
	Agent map[string][]byte
}

// openRel is the open folder below the share root, <data>/boxstate.
func openRel(id string) string { return filepath.Join(stepsDir, openPrefix+id) }

// openFolder is the open folder seen as the agent folder it is: the pieces
// (home/, agent/) are made and filled with the step folder's own code.
func openFolder(dataDir, id string) *Folder {
	return &Folder{
		spec: Spec{Agent: true, AppInstance: id},
		base: filepath.Join(dataDir, shareDir),
		rel:  openRel(id),
	}
}

// PrepareOpen makes home/ and agent/ in the folder NewOpenFolder made for id,
// which must already hold conv/, the copy of the conversation (the runner's
// CopyKeptConv). agent/ gets cfg.Agent (0600, created once, no link followed)
// and home/ gets .claude.json: onboarding done, a theme, and /work trusted.
// Without those a fresh home shows the onboarding wizard and then the trust
// dialog, whose default is "No, exit". Trusting /work is safe because the
// pinned command line uses --setting-sources user, which keeps the folder's own
// settings and hooks from loading (the box layer's own reasoning, box.trust).
// Everything goes through the checked descent; the VM can write the folder on
// macOS, so nothing is read back.
func PrepareOpen(dataDir, id string, cfg OpenConfig) error {
	if !hex16RE.MatchString(id) {
		return fmt.Errorf("stepbox: bad open folder id %q", id)
	}
	f := openFolder(dataDir, id)
	dir, err := state.OpenStepRoot(f.base, f.rel)
	if err != nil {
		return err
	}
	defer dir.Close()
	if st, err := dir.Lstat("conv"); err != nil {
		return fmt.Errorf("stepbox: the open folder has no conversation copy to mount: %w", err)
	} else if !st.IsDir() {
		return fmt.Errorf("stepbox: the conversation copy is not a real folder: %w", state.ErrNotRegular)
	}
	for _, n := range []string{"home", "agent"} {
		if err := dir.Mkdir(n, 0o700); err != nil {
			return err
		}
	}
	names := make([]string, 0, len(cfg.Agent))
	for n := range cfg.Agent {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := f.WriteAgentFile(n, cfg.Agent[n]); err != nil {
			return err
		}
	}
	return f.writeHomeState()
}

// writeHomeState writes the first-run state of Claude Code into the home.
func (f *Folder) writeHomeState() error {
	body, err := json.Marshal(map[string]any{
		"hasCompletedOnboarding": true,
		"theme":                  "dark",
		"projects":               map[string]any{Workdir: map[string]any{"hasTrustDialogAccepted": true}},
	})
	if err != nil {
		return err
	}
	home, err := state.OpenStepRoot(f.base, filepath.Join(f.rel, "home"))
	if err != nil {
		return err
	}
	defer home.Close()
	out, err := home.OpenFile(".claude.json", os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("stepbox: seeding the agent state: %w", err)
	}
	if _, err := out.Write(append(body, '\n')); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// OpenArgs is the whole docker CLI argv of an open box, and the env of that CLI:
// argv[0] is the absolute docker binary, then the global flags (on macOS
// `--host unix://<VM>/docker.sock --config <dir>`, boxvm.Config.DockerArgs), then `run` as the step box makes it (boxArgs: the same
// hardening call, network, hosts and runtime) with -i -t, LabelOpen instead of
// LabelStep, and only these binds: the open folder's home/ (the box's home,
// fresh), conv/ (the conversation copy, at the session layout's path), agent/
// (the pinned config, read-only) and the trust bundle. No app, in, state, out
// or broker bind exists. The values of Env and Egress go only into the returned
// env, which is those values and nothing else; argv has names. The session layer
// runs the CLI under the curated base a boxed session gets (launcher.CuratedEnv)
// plus this env, so the daemon's own environment never sits in the long-lived
// abduco server and CLI. The CLI reaches the daemon through the global flags
// in argv, never through its env (no DOCKER_HOST, DOCKER_CONTEXT or HOME needed).
//
// It makes the mountpoints in the home (so docker does not make them as root).
// The folder must have been through PrepareOpen. The caller runs the argv under
// the session layer and removes the box by name (ab-step-<ID>) when it ends:
// killing the CLI does not end the box.
func (r *Runner) OpenArgs(ctx context.Context, o OpenBox) (argv, env []string, err error) {
	if !hex16RE.MatchString(o.ID) {
		return nil, nil, fmt.Errorf("stepbox: bad open folder id %q", o.ID)
	}
	if !hex16RE.MatchString(o.AppInstance) {
		return nil, nil, fmt.Errorf("stepbox: bad app instance id %q", o.AppInstance)
	}
	if err := checkNetwork(o.Network); err != nil {
		return nil, nil, err
	}
	if len(o.Argv) == 0 || o.Argv[0] == "" || o.Argv[0][0] != '/' {
		return nil, nil, errors.New("stepbox: the command must start with an absolute image path")
	}
	if !filepath.IsAbs(r.opts.DockerBin) {
		return nil, nil, fmt.Errorf("stepbox: docker binary %q must be an absolute path", r.opts.DockerBin)
	}
	f := openFolder(r.opts.DataDir, o.ID)
	pl, err := r.plan(ctx, f, planInput{
		env: o.Env, egress: o.Egress,
		mounts: func(caPath string) ([]mount, error) {
			dir := f.Dir()
			ms := []mount{
				{filepath.Join(dir, "home"), HomeDir, false},
				{filepath.Join(dir, "conv"), convBox, false},
				{filepath.Join(dir, "agent"), AgentDir, true},
			}
			if caPath != "" {
				ms = append(ms, mount{caPath, extraca.ContainerBundle, true})
			}
			if err := r.checkMounts(ms); err != nil {
				return nil, err
			}
			return ms, nil
		},
	})
	if err != nil {
		return nil, nil, err
	}
	argv = slices.Concat([]string{r.opts.DockerBin}, r.opts.DockerArgs, r.boxArgs(boxRun{
		name: NamePrefix + o.ID, network: o.Network, memory: pl.memory, runtime: pl.runtime,
		mounts: pl.mounts, envNames: pl.names, argv: o.Argv,
		attach: []string{"-i", "-t"}, labelKey: LabelOpen, appInstance: o.AppInstance,
	}))
	return argv, slices.Clone(pl.env), nil
}

// RemoveBox force-removes the open box called name (docker rm -f) on a fresh
// context bounded by 30 s: the session's own is done by then, and killing the
// docker CLI does not end the box. A box that is already gone is not an error.
// Only a step box's name (IsName) is accepted, so this can never take a session
// box or a name that reads as a flag. DEV and PROD share one docker daemon, so
// the name is not enough: docker is asked for the box by name and by this
// instance's LabelOwner (the filters the sweeps use), and only a box it lists is
// removed. One that is another owner's is left alone and is not an error (there
// is nothing of ours to remove); a listing that fails removes nothing and is
// the error. The error is docker's, for a caller that must know
// (OpenBox.Close reports it); the sweep catches what a failure leaves.
func (r *Runner) RemoveBox(ctx context.Context, name string) error {
	if !IsName(name) {
		return fmt.Errorf("stepbox: %q is not an open box's name", name)
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	mine, err := r.ownsBox(rctx, name)
	if err != nil {
		return fmt.Errorf("stepbox: asking docker who owns box %s: %w", name, err)
	}
	if !mine {
		return nil
	}
	return r.remove(rctx, name)
}

// ownsBox is whether docker lists a box called name that carries this
// instance's LabelOwner (any state).
func (r *Runner) ownsBox(ctx context.Context, name string) (bool, error) {
	out := &capWriter{max: 4096}
	args := append(slices.Clone(r.opts.DockerArgs), "ps", "-a",
		"--filter", "label="+LabelOwner+"="+r.opts.Instance,
		"--filter", "name=^"+name,
		"--format", "{{.Names}}")
	if err := r.opts.Docker.Run(ctx, args, nil, nil, out, io.Discard); err != nil {
		return false, err
	}
	return slices.Contains(strings.Fields(string(out.b)), name), nil
}

// LeftoverOpens lists the open folders of this runner's data root (OpenFolders),
// for the boot sweep.
func (r *Runner) LeftoverOpens() ([]string, error) { return OpenFolders(r.opts.DataDir) }

// RemoveOpen removes the open folder of id under this runner's data root
// (RemoveOpenFolder: through an os.Root, never following a link).
func (r *Runner) RemoveOpen(id string) error { return RemoveOpenFolder(r.opts.DataDir, id) }

// WatchOpenDisk measures the open folder of id every poll (Options.DiskPoll)
// until ctx ends, and calls over once, then returns, when it holds more than
// Options.DiskCap bytes: the cap a step's folder is held to, because a person's
// session can fill the folder as an agent step can. It blocks; the caller runs
// it in a goroutine and cancels ctx when the session ends. A bad id is not
// watched.
func (r *Runner) WatchOpenDisk(ctx context.Context, id string, over func()) {
	if !hex16RE.MatchString(id) {
		return
	}
	capBytes, poll := r.opts.DiskCap, r.opts.DiskPoll
	if capBytes <= 0 {
		capBytes = DefaultDiskCap
	}
	if poll <= 0 {
		poll = DefaultDiskPoll
	}
	entries := r.opts.DiskEntries
	if entries <= 0 {
		entries = DefaultDiskEntries
	}
	f := openFolder(r.opts.DataDir, id)
	watchDisk(ctx, f.base, f.rel, capBytes, entries, poll, func(diskOver) { over() })
}
