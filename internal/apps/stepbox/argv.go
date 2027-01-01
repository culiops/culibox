package stepbox

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/extraca"
)

// The layout inside a step box (D14 and the working-folder ruling of slice C).
// Two rules of the app format must both hold:
//
//   - the words of a manifest command name app files relative to the app
//     folder (`scripts/collect.py`, `-f scripts/q.sql`), and
//   - an app's scripts find the run's folders relative to their working folder
//     (`state/state.db`, `in/<step>/output.json`, `out/output.json`).
//
// So the working folder is Workdir (-w /work), which holds the run's folders,
// each its own mount: AppDir (/work/app, the app files, read-only), InDir/<dep>
// (/work/in/<dep>, each earlier step's outputs, read-only), StateDir
// (/work/state, the state copy, read-write, only when the step uses state) and
// OutDir (/work/out, read-write). The app files sit one level down, under app/,
// so CommandArgv rewrites the one word of a command that names an app file
// (manifest.ScriptIndex) to app/<word>; every other word is data and is passed
// as written. A script that opens another app file must name it app/<path>
// (none of the fixture's do; scripts take their data from in/, state/ and the
// APP_PARAM_* env). /work itself is on the read-only root, so a step can write
// only out/, state/, its home and /tmp.
//
// AgentDir (/work/agent, read-only) is an agent step's pinned config, which
// CuliBox writes into the step folder's agent/ before the box starts
// (Folder.WriteAgentFile, R8). Read-only keeps the files as the engine wrote
// them; it is not a fence: --setting-sources user still reads
// ~/.claude/settings.json from the writable step home, so the agent can add
// settings there. The box is the fence (no credentials, API-only egress).
//
// HomeDir is a fresh writable home per step (the image's HOME), and an agent
// step's conversations folder is mounted inside it at the session layout's
// path (convBox, agent_claude.go), so a run's conversation can later be opened
// as a session (F6). Nothing in a step home outlives the step.
const (
	Workdir  = "/work"
	AppDir   = Workdir + "/app"
	InDir    = Workdir + "/in"
	StateDir = Workdir + "/state"
	OutDir   = Workdir + "/out"
	AgentDir = Workdir + "/agent"
	HomeDir  = "/home/agent"
)

// Names and labels of step boxes (D13, R5).
//
// LabelStep carries the app instance id. LabelOwner carries this CuliBox's
// instance (box.Options.Instance, DEV/PROD), so the sweep of one CuliBox never
// touches another's step boxes on a shared docker daemon. It is deliberately
// not box.LabelInstance: the session layer's sweep, boot reconcile and
// workspace claim check select boxes by that key, and would stop a running step
// box as an idle session box or read it as a box holding every folder (the same
// reason box.LabelCAScratch is its own key).
const (
	NamePrefix = box.StepNamePrefix
	LabelStep  = "culibox.app-step"
	LabelOwner = "culibox.app-step.instance"
)

// IsName reports whether s is a step box name this package makes: the box
// layer's own check (box.IsStepName), so the broker's per-box socket takes
// the same names (R2).
func IsName(s string) bool { return box.IsStepName(s) }

// CommandArgv is a code step's (or a migrate) command as the step box runs it:
// the tool by its image path (manifest.ResolveArgv) and its one app file under
// app/ (see the layout above). A command with no app file word is refused.
func CommandArgv(command []string) ([]string, error) {
	out, err := manifest.ResolveArgv(command)
	if err != nil {
		return nil, err
	}
	i := manifest.ScriptIndex(command)
	if i < 1 {
		return nil, errors.New("the command names no script file of the app")
	}
	out[i] = "app/" + out[i]
	return out, nil
}

// mount is one bind of a step box.
type mount struct {
	host, box string
	ro        bool
}

// mountArg renders one --mount value, the session box's format. --mount, unlike
// -v, refuses a source that does not exist (on macOS -v would make an empty
// folder in the VM). Every path passed box.MountUnsafe before it gets here.
func mountArg(m mount) string {
	s := "type=bind,src=" + m.host + ",dst=" + m.box
	if m.ro {
		s += ",readonly"
	}
	return s
}

// runArgs is the `docker run` argv of one step box, without the global docker
// flags. Deny by default, like a session box: the session hardening from
// box.HardeningArgs (no capabilities, no new privileges, read-only root,
// capped /tmp, pids and memory caps, the host user), always on the egress
// network or without one (never the default bridge), only the step folder's pieces and the
// read-only extras mounted, and env by name only (values reach the docker CLI
// through its env, never argv, which ps shows to every user of the host).
// --rm removes the box when it ends; a box that did not end cleanly is removed
// by name (Run) or by the sweep.
func (r *Runner) runArgs(name, network, egressDir, appInstance, memory string, mounts []mount, envNames []string, stdin bool, runtime string, argv []string) []string {
	var tty []string
	if stdin {
		tty = []string{"-i"}
	}
	return r.boxArgs(boxRun{
		name: name, network: network, egressDir: egressDir, memory: memory, mounts: mounts, envNames: envNames, runtime: runtime, argv: argv,
		attach: tty, labelKey: LabelStep, appInstance: appInstance,
	})
}

// boxRun is what one `docker run` of this package differs by: the step box's
// (runArgs) and the interactive open box's (OpenArgs). Everything else, the
// hardening included, is built once in boxArgs, so the two cannot drift.
type boxRun struct {
	name, network, memory, runtime string
	egressDir                      string // Step.EgressDir
	mounts                         []mount
	envNames                       []string
	argv                           []string
	// attach is the CLI's stdin and terminal flags: -i for a step that is fed,
	// -i -t for an open session.
	attach []string
	// labelKey is the label that carries appInstance: LabelStep for a step box
	// (what the step sweep selects), LabelOpen for an open box.
	labelKey, appInstance string
}

// boxArgs is the `docker run` argv of one box, without the global docker flags.
func (r *Runner) boxArgs(b boxRun) []string {
	// --log-driver none: the daemon keeps no copy of the step's output (a
	// json-file log would grow on the docker disk, shared with every box,
	// while a runaway step prints); the runner reads it from the CLI.
	args := []string{"run", "--rm", "--init", "--pull=never", "--log-driver", "none"}
	args = append(args, b.attach...)
	args = append(args,
		"--name", b.name,
		"--label", b.labelKey+"="+b.appInstance,
		"--label", LabelOwner+"="+r.opts.Instance,
	)
	if b.network == box.NoNetwork {
		args = append(args, box.NoNetworkArgs(b.name)...)
	} else {
		args = append(args, "--network", b.network)
	}
	for _, h := range r.opts.AddHosts {
		args = append(args, "--add-host", h)
	}
	args = append(args, box.HardeningArgs(box.Hardening{
		PidsLimit: r.opts.PidsLimit, TmpSize: r.opts.TmpSize, Memory: b.memory, CPUs: r.opts.CPUs,
	})...)
	if b.runtime == box.RuntimeSysbox {
		args = append(args, "--runtime="+box.RuntimeSysbox)
	}
	args = append(args, "-w", Workdir)
	for _, m := range b.mounts {
		args = append(args, "--mount", mountArg(m))
	}
	argv := b.argv
	if b.egressDir != "" {
		args = append(args, "--mount", mountArg(mount{b.egressDir, box.EgressMountDest, true}))
		argv = box.ThroughEgress(argv...)
	}
	for _, n := range b.envNames {
		args = append(args, "-e", n)
	}
	args = append(args, r.opts.Image)
	return append(args, argv...)
}

// EnvAllow is every env name a step may get: an exact name, or a prefix
// ending in "*" (the name must be longer than the prefix). It is an
// allow-list, not a strip list: the engine sets a step's env itself, so a
// name not on it is a mistake and refuses the step. Tasks that hand a step a
// new name add it here (C3/C4). Proxy settings are deliberately absent: the
// egress layer's env, the proxy of the step's own principal, comes only
// through Step.Egress (D2). HOME and PATH are deliberately absent: the
// image sets both, and in the docker CLI's env (where the values travel) they
// would steer the CLI itself (its contexts under $HOME/.docker, its helpers on
// PATH). The CA names are absent too: Run alone sets them, to the mounted
// bundle, and drops a caller's.
var EnvAllow = append([]string{
	"APP_PARAM_*", "APP_PAID_*", "APP_RUN_ID",
	"LANG", "LC_*", "TZ",
}, claudeEnv...)

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// envAllowed reports whether n is on EnvAllow.
func envAllowed(n string) bool {
	if !envNameRE.MatchString(n) {
		return false
	}
	for _, a := range EnvAllow {
		if p, ok := strings.CutSuffix(a, "*"); ok {
			if len(n) > len(p) && strings.HasPrefix(n, p) {
				return true
			}
		} else if n == a {
			return true
		}
	}
	return false
}

// egressEnvRefused reports why a name of Step.Egress is refused, or "". The
// egress list is not bound by EnvAllow (the egress layer decides its names),
// but its values reach the docker CLI's env like every other: HOME, PATH and
// DOCKER_* would steer the CLI itself (its daemon, contexts and helpers), and
// the trust names are Run's alone.
func egressEnvRefused(n string) string {
	switch {
	case !envNameRE.MatchString(n):
		return "is not an env name"
	case n == "HOME" || n == "PATH" || strings.HasPrefix(n, "DOCKER_"):
		return "would steer the docker CLI"
	case slices.Contains(extraca.DeniedEnvNames, n):
		return "is a trust bundle name"
	}
	return ""
}

// stepEnv checks env (NAME=VALUE) for a step: the CA names are dropped and
// then set to the mounted bundle when ca is on; every other name must be on
// EnvAllow, or the step is refused. The egress entries follow, each name
// checked by egressEnvRefused only. It returns the sorted unique names (for
// -e) and the NAME=VALUE list for the docker CLI's env (a later value of a name
// wins, as in exec, so an egress value wins over a step one).
func stepEnv(env, egress, brokerEnv []string, ca bool) (names, values []string, err error) {
	denied := map[string]bool{}
	for _, n := range extraca.DeniedEnvNames {
		denied[n] = true
	}
	seen := map[string]bool{}
	for _, kv := range env {
		n, _, ok := strings.Cut(kv, "=")
		if !ok || n == "" {
			return nil, nil, fmt.Errorf("step env entry is not NAME=VALUE")
		}
		if denied[n] {
			continue
		}
		if !envAllowed(n) {
			return nil, nil, fmt.Errorf("step env name %q is not on the step allow-list", n)
		}
		values = append(values, kv)
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	for _, kv := range egress {
		n, _, ok := strings.Cut(kv, "=")
		if !ok {
			return nil, nil, fmt.Errorf("step egress env entry is not NAME=VALUE")
		}
		if why := egressEnvRefused(n); why != "" {
			return nil, nil, fmt.Errorf("step egress env name %q %s", n, why)
		}
		values = append(values, kv)
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	for _, kv := range brokerEnv {
		n, _, ok := strings.Cut(kv, "=")
		if !ok || !slices.Contains(BrokerEnvNames, n) {
			return nil, nil, fmt.Errorf("step broker env entry %q is not one of %q", n, BrokerEnvNames)
		}
		values = append(values, kv)
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	if ca {
		for _, n := range extraca.EnvNames {
			values = append(values, n+"="+extraca.ContainerBundle)
			if !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
	}
	sort.Strings(names)
	return names, values, nil
}
