package stepbox

import (
	"errors"
	"fmt"
	"regexp"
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
// HomeDir is a fresh writable home per step (the image's HOME), and an agent
// step's conversations folder is mounted inside it at the session layout's
// path (convBox, conv_claude.go), so a run's conversation can later be opened
// as a session (F6). Nothing in a step home outlives the step.
const (
	Workdir  = "/work"
	AppDir   = Workdir + "/app"
	InDir    = Workdir + "/in"
	StateDir = Workdir + "/state"
	OutDir   = Workdir + "/out"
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
	NamePrefix = "ab-step-"
	LabelStep  = "culibox.app-step"
	LabelOwner = "culibox.app-step.instance"
)

var nameRE = regexp.MustCompile(`^` + NamePrefix + `[0-9a-f]{16}$`)

// IsName reports whether s is a step box name this package makes.
func IsName(s string) bool { return nameRE.MatchString(s) }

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
// network (never the default bridge), only the step folder's pieces and the
// read-only extras mounted, and env by name only (values reach the docker CLI
// through its env, never argv, which ps shows to every user of the host).
// --rm removes the box when it ends; a box whose client was cut off is removed
// by name (Run) or by the sweep.
func (r *Runner) runArgs(name, appInstance string, mounts []mount, envNames []string, stdin bool, runtime string, argv []string) []string {
	args := []string{"run", "--rm", "--init", "--pull=never"}
	if stdin {
		args = append(args, "-i")
	}
	args = append(args,
		"--name", name,
		"--label", LabelStep+"="+appInstance,
		"--label", LabelOwner+"="+r.opts.Instance,
		"--network", r.opts.Network,
	)
	for _, h := range r.opts.AddHosts {
		args = append(args, "--add-host", h)
	}
	args = append(args, box.HardeningArgs(box.Hardening{
		PidsLimit: r.opts.PidsLimit, TmpSize: r.opts.TmpSize, Memory: r.opts.Memory,
	})...)
	if runtime == box.RuntimeSysbox {
		args = append(args, "--runtime="+box.RuntimeSysbox)
	}
	args = append(args, "-w", Workdir)
	for _, m := range mounts {
		args = append(args, "--mount", mountArg(m))
	}
	for _, n := range envNames {
		args = append(args, "-e", n)
	}
	args = append(args, r.opts.Image)
	return append(args, argv...)
}

// droppedEnv are names a step never gets. Host-only names would point the box
// at host paths or (DOCKER_*, HOME, PATH) steer the docker CLI that carries the
// env; the rest make an interpreter or the shell load code the app did not
// ship before its script runs (carry-C). The CA names are set by Run alone.
var droppedEnv = map[string]bool{
	"PATH": true, "HOME": true, "SHELL": true, "USER": true, "LOGNAME": true, "PWD": true, "OLDPWD": true,
	"TMPDIR": true, "ABDUCO_SOCKET_DIR": true, "CLAUDE_CONFIG_DIR": true, "CODEX_HOME": true,
	"BASH_ENV": true, "ENV": true, "SHELLOPTS": true, "BASHOPTS": true, "PS4": true, "PROMPT_COMMAND": true,
	"CDPATH": true, "GLOBIGNORE": true, "IFS": true, "GCONV_PATH": true,
	"NODE_OPTIONS": true, "NODE_PATH": true, "NODE_REPL_EXTERNAL_MODULE": true,
}

// droppedEnvPrefixes: every PYTHON* (PYTHONSTARTUP, PYTHONPATH, PYTHONHOME,
// PYTHONWARNINGS and PYTHONBREAKPOINT import modules), Perl and Ruby load
// paths and options, the dynamic loader's, exported bash functions and the
// docker CLI's own settings.
var droppedEnvPrefixes = []string{"PYTHON", "PERL", "RUBY", "LD_", "DYLD_", "BASH_FUNC_", "DOCKER_"}

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// stepEnv filters env (NAME=VALUE) for a step: dropped names go, the CA names
// are dropped and then set to the mounted bundle when ca is on, and every
// other name must be a plain shell name. It returns the sorted unique names
// (for -e) and the NAME=VALUE list for the docker CLI's env (a later value of
// a name wins, as in exec).
func stepEnv(env []string, ca bool) (names, values []string, err error) {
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
		if droppedEnv[n] || denied[n] || hasAnyPrefix(n, droppedEnvPrefixes) {
			continue
		}
		if !envNameRE.MatchString(n) {
			return nil, nil, fmt.Errorf("step env name %q is not a plain name", n)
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

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
