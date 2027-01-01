package box

import (
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/extraca"
)

// hostOnlyEnv names that must never cross into a box. PATH/HOME/SHELL would
// break in-container binary resolution and leak host layout; PWD/OLDPWD are
// stale the moment we set -w; ABDUCO_SOCKET_DIR points at a host path the box
// cannot and must not reach.
var hostOnlyEnv = map[string]bool{
	"PATH":              true,
	"HOME":              true,
	"SHELL":             true,
	"USER":              true,
	"LOGNAME":           true,
	"PWD":               true,
	"OLDPWD":            true,
	"ABDUCO_SOCKET_DIR": true,
	// host paths; inside a box the per-account box home's .claude is the config dir
	"CLAUDE_CONFIG_DIR": true,
	"CODEX_HOME":        true,
}

// runArgs builds `docker run -d` for a box. Deny by default: the only writable
// mounts are the workspace, the box home, the out dir (PlaywrightOutBox), when
// conv is not "" the profile's conversations folder over the home's projects
// dir (#330), and the profile's kept folders (kept, from keptMounts, each over
// its own path in the home); never the docker socket, the host home, or ~/.ssh.
// Every extra bind, the in-place guards and a clone's mounts included, is read-only. The workspace mounts at
// its identical host path so the file tree, viewer, upload/download and terminal
// link tokenizing keep working untouched, and agent-printed paths stay clickable.
// fenced (an AWS binding, or any box when EgressAll is on) adds the egress
// network flags; fenced=false output is unchanged by it, except for the claims
// label every box carries.
// claims=1 tells other agent-box instances on this docker daemon that this build
// enforces exclusive workspaces; exclusive=1 marks a box another spawn must not
// share a folder with. caBundle != "" adds the extra-CA label and bundle mount;
// "" leaves the output exactly as it was before extra CAs existed.
// memory is the resolved --memory value (see memoryCap), never "" or "max".
// No kept folders (nil) leaves the output exactly as it was before them.
func (m *Manager) runArgs(boxName, cwd string, extraRO []Mount, fenced, exclusive bool, caBundle, memory, conv string, kept []Mount) []string {
	args := []string{
		// --pull=never: a missing (e.g. deleted pinned) image must fail the spawn,
		// not be fetched from Docker Hub under the same repo name.
		"run", "-d", "--init", "--pull=never",
		"--name", boxName,
		"--label", LabelWorkspace + "=" + cwd,
		"--label", LabelInstance + "=" + m.opts.Instance,
		"--label", LabelClaims + "=1",
		"--label", LabelIdentity + "=1",
	}
	args = append(args, HardeningArgs(Hardening{PidsLimit: m.opts.PidsLimit, TmpSize: m.opts.TmpSize, Memory: memory, CPUs: m.opts.CPUs})...)
	args = append(args,
		"--mount", bindMount(cwd, cwd, false),
		// The WHOLE home, not just ~/.claude. Claude Code's primary state file is
		// $HOME/.claude.json, which sits beside that directory — with only
		// ~/.claude mounted it lands on the read-only rootfs, so every boxed
		// session starts un-onboarded and unresumable while writes report success.
		"--mount", bindMount(m.stateDir(boxName), boxHome, false),
		// Where the boxed Playwright MCP saves screenshots (its --output-dir in
		// the image's mcp.json). Writable, and outside the home on purpose: the
		// host serves this one directory to the UI, never the home.
		"--mount", bindMount(OutputDir(m.opts.StateRoot, boxName), PlaywrightOutBox, false),
	)
	if conv != "" {
		// Nested in the home's mount: docker mounts the shallower destination
		// first, so this one covers the home's projects dir. Writable: Claude Code
		// writes its conversations there.
		args = append(args, "--mount", bindMount(conv, ConversationsBox, false))
	}
	// The same way, each over its path in the home. Writable: the agent keeps
	// writing in them, and its next stop's keep pass screens them again.
	for _, mt := range kept {
		args = append(args, "--mount", bindMount(mt.Host, mt.Box, false))
	}
	// The identity each checked mount has now, which is the file its bind will
	// hold (#400); extraRO is already after fillMountIDs. Always, "[]" with none:
	// a box without it is an older CuliBox's.
	args = append(args, "--label", LabelFileIDs+"="+encodeFileIDs(extraRO))
	if exclusive {
		args = append(args, "--label", LabelExclusive+"=1")
	}
	// Extra binds are always read-only. The caller chooses what, never whether.
	// That includes a clone-mode box's mounts (BoxKey.Clone): none is writable.
	for _, mt := range extraRO {
		args = append(args, "--mount", bindMount(mt.Host, mt.Box, true))
	}
	// The trust bundle (host path from caBundle, "" = CAs off) replaces the
	// image's own, read-only like every extra bind. The label is how ensure
	// tells a box started with another CA set from this one.
	if caBundle != "" {
		args = append(args, "--label", extraca.Label+"="+m.opts.ExtraCA.Hash(),
			"--mount", bindMount(caBundle, extraca.ContainerBundle, true))
	}
	// A fenced box has no network and its egress folder (Linux), or joins the
	// egress network instead of the default bridge (macOS). All values come from
	// constants and validated config, never from a session, and none is a secret.
	// An unfenced box gets none of these flags.
	cmd := []string{"/bin/sleep", "infinity"}
	if fenced {
		e := m.egressConfig()
		if e.Sockets != nil {
			args = append(args, NoNetworkArgs(boxName)...)
			args = append(args, "--mount", bindMount(e.Sockets.BoxDir(boxName), EgressMountDest, true))
			cmd = ThroughEgress(cmd...)
		} else {
			args = append(args, "--network", e.Network)
		}
		for _, h := range e.AddHosts {
			args = append(args, "--add-host", h)
		}
	}
	if m.Runtime() == runtimeSysbox {
		args = append(args, "--runtime="+runtimeSysbox)
	}
	// /bin/sleep by absolute path: the entrypoint hands over with exec, and a bare
	// sleep is looked up through the image PATH, whose agent-writable ~/go/bin
	// comes first, so a program left there by an earlier session (the home survives
	// a recreate) would run as the box's first process while the egress probe runs
	// (#430). No hash or reuse check reads this argv: ensure compares names, labels
	// and mounts, so no existing box is recreated by it.
	return append(append(args, m.opts.Image), cmd...)
}

// Hardening is the resource caps of a container that runs agent or app code.
// Zero values take the defaults (DefaultPidsLimit, DefaultTmpSize,
// DefaultMemory).
type Hardening struct {
	PidsLimit int
	TmpSize   string
	Memory    string  // a resolved --memory value (see memoryCap), never "max"
	CPUs      float64 // --cpus; 0 = no cap, no flag
}

// HardeningArgs is the hardening every container that runs agent or app code
// gets: no capabilities and no way to gain privileges, a read-only root with a
// size-capped /tmp, a process cap, a memory cap with no swap beyond it, and the
// host user (BoxUser). Session boxes (runArgs) and app step boxes
// (internal/apps/stepbox) both take it from here, so a step box is never
// weaker than a session box (R4). The flags come out in this fixed order,
// --cpus last (box_cpus; none at 0).
func HardeningArgs(h Hardening) []string {
	pids, tmpSize, memory := h.PidsLimit, h.TmpSize, h.Memory
	if pids == 0 {
		pids = DefaultPidsLimit
	}
	if tmpSize == "" {
		tmpSize = DefaultTmpSize
	}
	if memory == "" {
		memory = DefaultMemory
	}
	args := []string{
		"--cap-drop=ALL",
		"--security-opt", "no-new-privileges",
		"--read-only",
		"--tmpfs", "/tmp:rw,nosuid,nodev,exec,size=" + tmpSize,
		"--pids-limit", strconv.Itoa(pids),
		// --memory-swap equal to --memory: no swap beyond the cap, so a box over
		// it is OOM-killed rather than swapping the host.
		"--memory", memory, "--memory-swap", memory,
		"--user", BoxUser(),
	}
	// No box_cpus, no flag: the box can use every core docker has.
	if h.CPUs > 0 {
		args = append(args, "--cpus", strconv.FormatFloat(h.CPUs, 'f', -1, 64))
	}
	return args
}

// BoxUser is the uid:gid every box runs as: the host user's own. On Linux the
// box then reads and writes the host folders it mounts as their owner, so they
// stay 0700/0600. On macOS the box VM's user carries the same uid, and the
// virtiofs shares show the Mac files with it (the box homes under boxstate are
// 0700 and work there).
func BoxUser() string { return strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid()) }

// InBoxNode is the box image's node, by absolute path. CuliBox runs it inside a
// box for the egress probe and the darwin loopback check, and trusts what it
// prints, so it must never be looked up through the box PATH: that PATH puts the
// agent-writable /home/agent/go/bin ahead of /usr/local/bin, and the box home
// survives a recreate, so a planted `node` would decide the containment proof
// (#430). The node base image installs it here (measured in the box image; a
// test pins that the Dockerfile leaves it alone). Same class as /usr/bin/stat in
// checkMountIDs.
//
// It is run as ProbeUser, from the read-only root (`-u <ProbeUser> -w /`), never
// as the box's own user and never from a folder the agent can write (#441), so a
// custom image's node must be runnable by any user.
const InBoxNode = "/usr/local/bin/node"

// ProbeUser is the user:group the containment checks run as (#441). The box
// itself runs as the host user. The check of a box this process has just created
// execs into it as this user; the check of a box that is already running (after a
// CuliBox restart, or a failed removal) does not exec into it at all: it runs in
// a fresh container beside it, as this user, because the agent's own processes
// can be alive in that box and share its network namespace. A process of the same
// user can ptrace or signal the probe, read its stdin (the single-use proxy
// credential) through /proc/<pid>/fd/0 and write into its stdout through
// /proc/<pid>/fd/1; a process of another user can do none of that, because the
// agent has no capabilities and can gain none (--cap-drop=ALL, no-new-privileges).
// So the probe runs as the unprivileged "nobody" user, 65534, or 65533 when the
// box user is 65534 itself. The root filesystem node runs from is read-only, so
// the agent cannot swap the program under it either.
func ProbeUser() string { return probeUserFor(os.Getuid()) }

// probeUserFor is ProbeUser for a given box uid: any id but that one.
func probeUserFor(boxUID int) string {
	if boxUID == 65534 {
		return "65533:65533"
	}
	return "65534:65534"
}

// execArgv builds the argv a session actually runs. Environment is forwarded BY
// NAME (`-e NAME`), never by value: argv is world-readable through `ps` on the
// host, so a value here would undo the secret handling the launcher does.
//
// The command is wrapped so the in-container process records its own pid.
// Signals do NOT cross `docker exec`: killing the host-side client leaves the
// agent running inside the box, which is the same orphan class as the
// `abduco -a` clients that once pegged a core here. KillSession needs that pid
// to reach the real process.
func (m *Manager) execArgv(boxName, cwd, sessionID string, argv, env []string) []string {
	out := append([]string{m.opts.DockerBin}, m.opts.DockerArgs...)
	out = append(out, "exec", "-it", "-w", cwd)
	for _, name := range forwardableEnvNames(env) {
		out = append(out, "-e", name)
	}
	// /bin/sh by absolute path, for the same reason as the box's /bin/sleep: a
	// planted sh in the agent-writable ~/go/bin would otherwise be the wrapper.
	out = append(out, boxName, "/bin/sh", "-c", inContainerWrap, pidFile(sessionID), homePidArg(sessionID))
	return append(out, argv...)
}

// inContainerWrap records the shell's pid ($$, preserved across exec) into two
// files, then becomes the agent. $0 is the /tmp pidfile KillSession reads from
// inside the box. $1 is the home pidfile (see HomePidRel), which the host reads
// to find the agent's live registry file; the box owns it, so the host treats it
// as untrusted. Its write is best effort and silent: a missing directory, a
// read-only mount or the /dev/null a refused id gets must not stop the agent.
// Only shell builtins, so it works in a minimal image. Then the process's start
// time, best effort too, goes beside each (startFile): exec keeps it, and with it
// EndSession can tell the agent from a later process with its pid. That runs in a
// subshell, so nothing of it reaches the agent.
//
// In between it adds the folders of CULIBOX_TOOL_PATH (config.ToolPathEnv, set
// by CuliBox alone) to the end of the PATH the image gave the box: after it, so
// a program there never takes the place of one the box has. CuliBox checked the
// value (config.ValidToolPathEntry); what matters most is checked again here,
// because an empty or relative entry would run programs from the folder the
// agent works in: an entry that is empty, not absolute or has a . or .. part is
// skipped without a word, and at most 32 are taken (config.MaxToolPathEntries).
// set -f keeps an entry such as /* from being expanded to file names.
const inContainerWrap = `echo $$ > "$0"; { echo $$ > "$1"; } 2>/dev/null
(h=$1; read -r l < /proc/$$/stat; set -- ${l##*") "}; shift 19; echo "$1" > "$0.start"; [ -f "$h" ] && echo "$1" > "$h.start") 2>/dev/null
shift
if [ -n "${CULIBOX_TOOL_PATH-}" ]; then
	set -f
	IFS=:
	culibox_add= culibox_n=0
	for culibox_e in $CULIBOX_TOOL_PATH; do
		case $culibox_e in
		/*) ;;
		*) continue ;;
		esac
		case $culibox_e/ in
		*/./*|*/../*) continue ;;
		esac
		[ "$culibox_n" -lt 32 ] || break
		culibox_add=$culibox_add:$culibox_e
		culibox_n=$((culibox_n+1))
	done
	unset IFS
	set +f
	[ -z "$culibox_add" ] || { PATH=$PATH$culibox_add; export PATH; }
fi
exec "$@"`

// pidFile is where a session's in-container pid lives. /tmp is the box's tmpfs,
// so it is writable even with a read-only rootfs and vanishes with the box.
func pidFile(sessionID string) string { return "/tmp/ac-session-" + sessionID + ".pid" }

// forwardableEnvNames extracts sorted variable names from a KEY=VALUE slice,
// dropping the values entirely and skipping host-only names.
func forwardableEnvNames(env []string) []string {
	names := make([]string, 0, len(env))
	for _, kv := range env {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			continue
		}
		name := kv[:i]
		if hostOnlyEnv[name] {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// bindMount renders one --mount value. --mount, unlike -v, refuses a source that
// does not exist: inside a colima VM, -v on an unshared path silently creates an
// empty root-owned directory and starts the agent there. Callers guarantee both
// paths passed MountUnsafe, because docker reads this value as CSV.
func bindMount(src, dst string, ro bool) string {
	s := "type=bind,src=" + src + ",dst=" + dst
	if ro {
		s += ",readonly"
	}
	return s
}

// MountUnsafe names why docker's --mount CSV parser (or a reader of the same
// path elsewhere, such as the VM's YAML) would misread p, or "" when it is safe.
// A comma starts a new option and a quote opens a CSV field, so either one in a
// workspace name could rewrite the mount. Invalid UTF-8, every control character
// (C0, DEL, C1 including U+0085 NEL) and the U+2028/U+2029 separators are refused
// too: a YAML reader folds some of them into a space or a line break, so the VM
// would share a different directory than the one docker is told to mount.
// Refused, not escaped.
func MountUnsafe(p string) string {
	if !utf8.ValidString(p) {
		return "its path is not valid UTF-8"
	}
	for _, r := range p {
		switch {
		case r == ',':
			return "its path contains a comma, which docker --mount cannot carry safely"
		case r == '"':
			return "its path contains a double quote, which docker --mount cannot carry safely"
		case unicode.IsControl(r) || r == '\u2028' || r == '\u2029':
			return "its path contains a control or line-separator character"
		}
	}
	return ""
}
