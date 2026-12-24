// Package abduco isolates every abduco specific behind one small, testable
// surface. abduco holds an agent's PTY in a daemonized "server" process, so the
// agent survives the daemon (this app) restarting. The daemon connects to a
// session with a replaceable `abduco -a` attach process whose PTY it pumps. The
// first client of a shell is the `abduco -c` that also made it (CreateAttached).
//
// Two hard-won rules from POC (both encoded here):
//   - Discovery is by a deterministic PIDFILE, never pgrep: a `pgrep -f` match
//     can hit our own wrapper shell's command line and kill the wrong group.
//   - Tearing a session down needs TWO kills: the inner agent's PROCESS GROUP
//     (agent + its children, no orphans) AND the abduco SERVER (a separate
//     process group that does not die with the inner; killing it unlinks the
//     socket and delists the session).
package abduco

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/creack/pty"

	"github.com/culiops/culibox/internal/ptyrun"
)

// ErrNotFound means the session was never created / has no usable pidfile.
var ErrNotFound = errors.New("abduco: session not found")

// Adapter runs abduco against a dedicated socket dir (isolation) and a pidfile
// dir. The socket dir is set on EVERY abduco exec — List/adopt correctness and
// isolation both depend on that invariant.
type Adapter struct {
	Bin       string // "abduco"
	SocketDir string
	PidDir    string
	DetachKey string // caret form, e.g. "^^" = Ctrl-^
	host      string
	user      string
	// CheckDir: when set, every Create re-runs PrepareSocketDir on SocketDir
	// instead of trusting MkdirAll; serve sets it where it prepared the dir at
	// startup.
	CheckDir bool
	// procs is the only way this package looks for processes and signals them,
	// so that a test hands in its own and none of its mistakes can reach a
	// process it did not start. New sets the host's.
	procs processes
}

// New creates the adapter and ensures its dirs exist (0700).
func New(bin, socketDir, pidDir string) (*Adapter, error) {
	if bin == "" {
		bin = "abduco"
	}
	host, _ := os.Hostname()
	a := &Adapter{Bin: bin, SocketDir: socketDir, PidDir: pidDir, DetachKey: "^^", host: host, user: CurrentUser(), procs: hostProcesses()}
	if err := a.ensureDirs(); err != nil {
		return nil, err
	}
	return a, nil
}

// User and Host are the values abduco puts in this adapter's socket paths.
func (a *Adapter) User() string { return a.user }
func (a *Adapter) Host() string { return a.host }

func (a *Adapter) ensureDirs() error {
	if a.CheckDir {
		// The socket dir may sit in a shared /tmp: if it vanished, MkdirAll would
		// quietly accept a dir another local user pre-created at the same path.
		if err := PrepareSocketDir(a.SocketDir, os.Getuid()); err != nil {
			return err
		}
	} else if err := os.MkdirAll(a.SocketDir, 0700); err != nil {
		return err
	}
	return os.MkdirAll(a.PidDir, 0700)
}

func (a *Adapter) pidfile(id string) string { return filepath.Join(a.PidDir, id+".pid") }

// withSocketDir forces ABDUCO_SOCKET_DIR onto env (dedupe any inherited one).
func (a *Adapter) withSocketDir(env []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, e := range env {
		if strings.HasPrefix(e, "ABDUCO_SOCKET_DIR=") {
			continue
		}
		out = append(out, e)
	}
	return append(out, "ABDUCO_SOCKET_DIR="+a.SocketDir)
}

// wrap records the inner (agent) pid and the server pid deterministically, then
// becomes the program. argv is passed as POSITIONAL PARAMETERS ("$@") — never
// string-interpolated (launcher.Build already quotes argv, e.g. for base=login);
// $0 is the pidfile. The wrapper uses only shell builtins (printf, exec) so a
// base=clean agent with no PATH still spawns — a deliberate choice over tmp+mv,
// which needs external `mv`.
const wrap = `printf 'inner=%s srv=%s' "$$" "$PPID" > "$0"; exec "$@"`

// wrapped is the command abduco is given to run argv under the wrapper.
func wrapped(pidfile string, argv []string) []string {
	return append([]string{"sh", "-c", wrap, pidfile}, argv...)
}

// checkCreate is what Create and CreateAttached refuse before anything starts.
func (a *Adapter) checkCreate(id string, argv []string) error {
	if len(argv) == 0 {
		return fmt.Errorf("abduco create %q: empty argv", id)
	}
	if err := CheckSocketPath(a.SocketDir, a.user, id, a.host); err != nil {
		return err
	}
	return a.ensureDirs()
}

// waitReady polls until ready says the session is up, for about two seconds.
func waitReady(ready func() bool) bool {
	for i := 0; i < 100; i++ {
		if ready() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func errNotReady(id string) error {
	return fmt.Errorf("abduco create %q: session/pidfile not ready after create", id)
}

// Create makes a DETACHED session running argv under the wrapper. abduco drops
// what the program prints before the first Attach.
func (a *Adapter) Create(id, cwd string, argv, env []string) error {
	if err := a.checkCreate(id, argv); err != nil {
		return err
	}
	pf := a.pidfile(id)
	_ = os.Remove(pf)
	cmd := exec.Command(a.Bin, append([]string{"-n", id}, wrapped(pf, argv)...)...)
	cmd.Dir = cwd // agent (via abduco → wrapper → exec) inherits the working dir
	cmd.Env = a.withSocketDir(env)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("abduco create %q: %w: %s", id, err, strings.TrimSpace(string(out)))
	}
	// Poll InnerAlive (not just Alive): the socket is bound by the daemonized
	// server slightly before the wrapper writes its pidfile, and callers rely on
	// the pid record existing the moment Create returns.
	if !waitReady(func() bool { return a.InnerAlive(id) }) {
		return errNotReady(id)
	}
	return nil
}

// CreateAttached makes a session and is its first client, in one
// `abduco -e <detachkey> -c <id>` on a fresh PTY of the given size: abduco then
// reads nothing from the program until this client is connected, so its first
// output is kept (a shell's first prompt, which Create followed by Attach
// loses). It returns what Attach returns, and the pidfile exists by then.
//
// A program that ends at once is not an error: its output and abduco's exit line
// are in the reader, as for one that ends later. On an error nothing is left
// running or on disk, so the caller has nothing to tear down; an id that is in
// use is refused and its session is not touched.
//
// The client's argv and env are the server's (abduco forks the server from it),
// for as long as the client lives; isCreator tells the two apart.
func (a *Adapter) CreateAttached(id, cwd string, argv, env []string, rows, cols uint16) (*exec.Cmd, *os.File, io.Reader, error) {
	if err := a.checkCreate(id, argv); err != nil {
		return nil, nil, nil, err
	}
	// abduco refuses this too, but only after the live session's pidfile is gone,
	// and discard must be able to take every process it finds for its own.
	if c, err := net.DialTimeout("unix", SocketPath(a.SocketDir, a.user, id, a.host), time.Second); err == nil {
		_ = c.Close()
		return nil, nil, nil, fmt.Errorf("abduco create %q: the session exists already", id)
	}
	pf := a.pidfile(id)
	_ = os.Remove(pf)
	cmd := exec.Command(a.Bin, append([]string{"-e", a.DetachKey, "-c", id}, wrapped(pf, argv)...)...)
	cmd.Dir = cwd
	cmd.Env = a.withSocketDir(env)
	f, out, err := ptyrun.Start(cmd, &pty.Winsize{Rows: rows, Cols: cols})
	if err != nil {
		// With a SysProcAttr, os/exec names the program for a folder that is not there.
		if cwd != "" {
			if _, serr := os.Stat(cwd); serr != nil {
				err = serr
			}
		}
		return nil, nil, nil, fmt.Errorf("abduco create %q: %w", id, err)
	}
	if waitReady(func() bool { return a.InnerAlive(id) || a.innerEnded(id) }) {
		return cmd, f, out, nil
	}
	if said := a.discard(id, cmd, f, out); said != "" {
		return nil, nil, nil, fmt.Errorf("abduco create %q: %s", id, said)
	}
	return nil, nil, nil, errNotReady(id)
}

// innerEnded reports that the wrapper ran and the program is gone again.
func (a *Adapter) innerEnded(id string) bool {
	inner, _, err := a.readPids(id)
	return err == nil && inner > 1 && !a.procExists(inner)
}

// discard ends everything a CreateAttached that never got ready started, and
// returns what abduco itself had to say, if anything: what comes after the
// client's first terminal sequence is the program's and is not for an error.
func (a *Adapter) discard(id string, cmd *exec.Cmd, f *os.File, out io.Reader) string {
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	_ = a.Kill(id)
	// The server can run with no pidfile (it could not be written), or still be on
	// its way up. A process that forks and ends between the listing and the look at
	// it hides its child from one round, hence two empty ones.
	for clean, i := 0, 0; clean < 2 && i < 50; i++ {
		clean++
		pids, _ := a.procs.pids()
		for _, pid := range pids {
			if argv, err := a.procs.args(pid); err != nil || creatorPidfile(argv) != a.pidfile(id) {
				continue
			}
			if !a.ownsClient(pid) {
				continue
			}
			clean = 0
			for _, p := range pids {
				if p > 1 && a.ppidOf(p) == pid {
					_ = a.procs.kill(-p, syscall.SIGKILL) // the program leads its own group
				}
			}
			_ = a.procs.kill(pid, syscall.SIGKILL)
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = os.Remove(a.pidfile(id))
	_ = os.Remove(SocketPath(a.SocketDir, a.user, id, a.host))

	// The PTY's last holder is gone, so the reader ends. Bounded all the same.
	all := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(out)
		all <- b
	}()
	var said string
	select {
	case b := <-all:
		said, _, _ = strings.Cut(string(b), "\x1b")
	case <-time.After(time.Second):
	}
	_ = f.Close()
	return strings.TrimSpace(said)
}

// creatorPidfile is the pidfile in the argv of an abduco that CreateAttached
// started, "" for any other process. The server and the client both have it. The
// wrapper's text is not compared: a later version may have to know this one's.
func creatorPidfile(argv []string) string {
	// abduco -e <key> -c <id> sh -c <wrap> <pidfile> <program...>
	if len(argv) < 10 || argv[1] != "-e" || argv[3] != "-c" || argv[5] != "sh" || argv[6] != "-c" {
		return ""
	}
	return argv[8]
}

// isCreator reports whether pid is the client half of a CreateAttached of ours.
// Its server is a fork with the same argv and env and holds the user's shell, so
// the answer is yes only while the session is alive and its pidfile names
// another process as the server. The argv is any process's word: what it names is
// read by readPids, after the caller has checked whose process it is.
func (a *Adapter) isCreator(pid int, argv []string) bool {
	pf := creatorPidfile(argv)
	if pf == "" || pf != a.pidfile(argv[4]) || !a.InnerAlive(argv[4]) {
		return false
	}
	_, srv, err := a.readPids(argv[4])
	return err == nil && srv != pid
}

// Attach starts `abduco -e <detachkey> -a <id>` on a fresh PTY. The detach key
// lives on the attach client (it intercepts it) so a user typing through the WS
// can't accidentally detach with the default Ctrl-\. Resizing this PTY forwards
// SIGWINCH to the agent (POC-verified) so the caller's existing resize path is
// unchanged. The PTY's output is read from the returned reader, which reads the
// master from before the client starts: an agent that ends just after the attach
// keeps its last bytes and abduco's exit line on macOS (ptyrun, #415).
func (a *Adapter) Attach(id string, rows, cols uint16) (*exec.Cmd, *os.File, io.Reader, error) {
	var lastErr error
	for i := 0; i < 25; i++ {
		if !a.Alive(id) {
			lastErr = fmt.Errorf("session %q not alive", id)
			time.Sleep(20 * time.Millisecond)
			continue
		}
		cmd := exec.Command(a.Bin, "-e", a.DetachKey, "-a", id)
		cmd.Env = a.withSocketDir(os.Environ())
		f, out, err := ptyrun.Start(cmd, &pty.Winsize{Rows: rows, Cols: cols})
		if err == nil {
			return cmd, f, out, nil
		}
		lastErr = err
		time.Sleep(20 * time.Millisecond)
	}
	return nil, nil, nil, fmt.Errorf("abduco attach %q: %w", id, lastErr)
}

// List returns live session names by walking the socket dir for socket files
// (<SocketDir>/abduco/<user>/<name>@<host>) and stripping the "@<host>" suffix.
func (a *Adapter) List() ([]string, error) {
	if _, err := os.Stat(a.SocketDir); os.IsNotExist(err) {
		return nil, nil
	}
	var ids []string
	err := filepath.WalkDir(a.SocketDir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, e := d.Info()
		if e != nil || info.Mode()&os.ModeSocket == 0 {
			return nil
		}
		name := d.Name()
		if i := strings.LastIndex(name, "@"); i >= 0 {
			name = name[:i]
		}
		ids = append(ids, name)
		return nil
	})
	return ids, err
}

// LiveSessions counts the sessions abduco would reattach under socketDir:
// each listed id whose agent is still running (InnerAlive, the check Reconcile
// trusts). It reads only; neither directory is created.
func LiveSessions(socketDir, pidDir string) (int, error) {
	a := &Adapter{SocketDir: socketDir, PidDir: pidDir, procs: hostProcesses()}
	ids, err := a.List()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		if a.InnerAlive(id) {
			n++
		}
	}
	return n, nil
}

// Alive reports whether the session's socket is present. NOT the exit/detach
// discriminator (socket unlink races the attach EOF) — use InnerAlive for that.
func (a *Adapter) Alive(id string) bool {
	ids, _ := a.List()
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// InnerAlive is the authoritative agent-liveness check: the inner pid exists and
// is genuinely ours (its parent is our abduco server, whose id-bearing cmdline we
// verify). Correctly false after the agent exits even while the server lingers.
func (a *Adapter) InnerAlive(id string) bool {
	inner, srv, err := a.readPids(id)
	if err != nil {
		return false
	}
	return inner > 1 && a.ppidOf(inner) == srv && a.srvIsOurs(srv, id)
}

// InnerGone reports that the agent is known to have ended. It is not the opposite
// of InnerAlive: with a pidfile or a process table that cannot be read (no file
// descriptor left, say) both are false, and nobody may call the agent ended.
func (a *Adapter) InnerGone(id string) bool {
	inner, srv, err := a.readPids(id)
	if err != nil {
		return errors.Is(err, os.ErrNotExist) // no record: Kill removes it last, and nothing else does
	}
	if errors.Is(a.procs.kill(inner, 0), syscall.ESRCH) {
		return true
	}
	parent, err := a.procs.ppid(inner)
	if err != nil {
		return false
	}
	if parent != srv {
		return true // the pid is another process's now, or the server is gone
	}
	args, err := a.procs.args(srv)
	return err == nil && len(args) > 0 && !isServer(args, id)
}

// InnerPid returns the agent's own pid from the session's pidfile (`inner=`).
// The wrapper execs the agent, so this is the agent process itself — the key
// Claude Code's live registry (~/.claude/sessions/<pid>.json) is filed under.
func (a *Adapter) InnerPid(id string) (int, bool) {
	inner, _, err := a.readPids(id)
	if err != nil || inner <= 0 {
		return 0, false
	}
	return inner, true
}

// SessionPids maps each listed session id to its abduco server pid, so the
// resource sampler can sum the server and everything beneath it. A pid is kept
// only when it passes the same ownership guard Kill uses (srvIsOurs): a reused
// pid is dropped, never attributed to CuliBox. The guard reads argv to decide;
// only the pid leaves this function.
func (a *Adapter) SessionPids() map[string]int {
	ids, _ := a.List()
	out := make(map[string]int, len(ids))
	for _, id := range ids {
		_, srv, err := a.readPids(id)
		if err != nil || srv <= 1 || !a.srvIsOurs(srv, id) {
			continue
		}
		out[id] = srv
	}
	return out
}

// Kill tears the session down: inner PROCESS GROUP (agent + children, TERM→KILL)
// then the abduco SERVER (delist/unlink). Guarded against reused pids. Idempotent.
func (a *Adapter) Kill(id string) error {
	pf := a.pidfile(id)
	inner, srv, err := a.readPids(id)
	if err != nil {
		return ErrNotFound
	}
	// The server's id-bearing cmdline is the anchor of trust. If srv is NOT our
	// abduco server for this id, pids may have been reused and NEITHER pid is
	// trustworthy — signal nothing (the reused-pid guard, applied to the whole
	// teardown, not just the server kill). Limitation: if the server died
	// out-of-band, we won't group-kill the inner here; in practice a server dying
	// closes the pty master and the agent takes SIGHUP with it — a rare surviving
	// orphan is strictly preferable to SIGKILLing a reused foreign process group.
	if srv <= 1 || !a.srvIsOurs(srv, id) {
		_ = os.Remove(pf)
		return nil
	}
	if inner > 1 && a.ppidOf(inner) == srv {
		_ = a.procs.kill(-inner, syscall.SIGTERM)
		if !a.waitGone(inner, 3*time.Second) {
			_ = a.procs.kill(-inner, syscall.SIGKILL)
			a.waitGone(inner, time.Second)
		}
	}
	_ = a.procs.kill(srv, syscall.SIGTERM)
	if !a.waitGone(srv, 2*time.Second) {
		_ = a.procs.kill(srv, syscall.SIGKILL)
		a.waitGone(srv, time.Second)
	}
	_ = os.Remove(pf)
	return nil
}

// srvIsOurs confirms pid is an abduco server for exactly this id (exact-token
// match on id so "bash-1" doesn't match "bash-10").
func (a *Adapter) srvIsOurs(pid int, id string) bool { return isServer(a.cmdlineArgs(pid), id) }

func isServer(argv []string, id string) bool {
	hasAbduco, hasID := false, false
	for _, arg := range argv {
		if strings.Contains(arg, "abduco") {
			hasAbduco = true
		}
		if arg == id {
			hasID = true
		}
	}
	return hasAbduco && hasID
}

// readPids is the one way to a session's pidfile. An id can come from another
// process's argv, so one that is not a plain name leads nowhere.
func (a *Adapter) readPids(id string) (inner, srv int, err error) {
	if id == "" || id == "." || id == ".." || strings.ContainsRune(id, filepath.Separator) {
		return 0, 0, fmt.Errorf("abduco: %q is no session id", id)
	}
	return readPidfile(a.pidfile(id))
}

// maxPidfile is far more than two pids take.
const maxPidfile = 256

// readPidfile reads a small regular file and nothing else: no link is followed,
// and a FIFO (which would hold CuliBox's start for ever) or a device is refused.
func readPidfile(path string) (inner, srv int, err error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, 0, err
	}
	defer file.Close()
	if fi, err := file.Stat(); err != nil {
		return 0, 0, err
	} else if !fi.Mode().IsRegular() {
		return 0, 0, fmt.Errorf("abduco: pidfile %q is not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(file, maxPidfile+1))
	if err != nil {
		return 0, 0, err
	}
	if len(b) > maxPidfile {
		return 0, 0, fmt.Errorf("abduco: pidfile %q is too large", path)
	}
	for _, f := range strings.Fields(string(b)) {
		kv := strings.SplitN(f, "=", 2)
		if len(kv) != 2 {
			continue
		}
		n, e := strconv.Atoi(kv[1])
		if e != nil {
			continue
		}
		switch kv[0] {
		case "inner":
			inner = n
		case "srv":
			srv = n
		}
	}
	if inner == 0 || srv == 0 {
		return inner, srv, fmt.Errorf("abduco: incomplete pidfile %q", path)
	}
	return inner, srv, nil
}

// ppidOf is the parent pid, or 0 when it cannot be read — callers compare it
// against a known server pid, so 0 always reads as "not ours".
func (a *Adapter) ppidOf(pid int) int {
	p, err := a.procs.ppid(pid)
	if err != nil {
		return 0
	}
	return p
}

// cmdlineArgs is the process argv, or nil when it cannot be read.
func (a *Adapter) cmdlineArgs(pid int) []string {
	args, err := a.procs.args(pid)
	if err != nil {
		return nil
	}
	return args
}

func (a *Adapter) procExists(pid int) bool { return a.procs.kill(pid, 0) == nil }

func (a *Adapter) waitGone(pid int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if !a.procExists(pid) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return !a.procExists(pid)
}

// attachArgv reports whether argv is an abduco ATTACH client (`-a`/`-A`). A
// server (`-n`/`-c`) is the user's running agent; killing one would destroy the
// session persistence exists to protect. A `-c` argv can also be the client that
// made the session: isCreator decides that one, which argv alone cannot.
func attachArgv(argv []string) bool {
	if len(argv) == 0 || filepath.Base(argv[0]) != "abduco" {
		return false
	}
	attach := false
	for _, a := range argv[1:] {
		switch a {
		case "-n", "-c":
			return false
		case "-a", "-A":
			attach = true
		}
	}
	return attach
}

// inSocketDir reports whether a process with this env has exactly socketDir as
// its ABDUCO_SOCKET_DIR. Session ids collide freely between dev, prod and
// throwaway instances, so the socket dir — not the id — is the owner check.
func inSocketDir(env []string, socketDir string) bool {
	return slices.Contains(env, "ABDUCO_SOCKET_DIR="+socketDir)
}

// ownsClient reports whether pid is this user's and runs with this adapter's socket
// folder. It is asked before a process found in the table is signalled.
func (a *Adapter) ownsClient(pid int) bool {
	if owner, err := a.procs.uid(pid); err != nil || owner != os.Geteuid() {
		return false
	}
	env, err := a.procs.env(pid)
	return err == nil && inSocketDir(env, a.SocketDir)
}

// SweepOrphanAttachers kills abduco attach clients left behind by a previous
// daemon for THIS socket dir, and returns how many it killed.
//
// Call it at startup, before Reconcile creates this daemon's own clients — at
// that moment every matching client is by definition an orphan. This is the only
// cleanup that survives a daemon SIGKILL or panic, where no shutdown handler
// ever runs; without it such an orphan spins at 100% CPU until the box is
// rebooted or someone notices.
func (a *Adapter) SweepOrphanAttachers() int {
	pids, err := a.procs.pids()
	if err != nil {
		return 0
	}
	self := os.Getpid()
	killed := 0
	for _, pid := range pids {
		if pid <= 1 || pid == self {
			continue
		}
		argv, err := a.procs.args(pid)
		if err != nil || !(attachArgv(argv) || creatorPidfile(argv) != "") {
			continue // argv first: env is read only for abduco's
		}
		if !a.ownsClient(pid) {
			continue
		}
		// Last, because it reads a file whose name comes from that argv.
		if !attachArgv(argv) && !a.isCreator(pid, argv) {
			continue
		}
		// SIGKILL directly: a spinning client is in a tight userspace loop and
		// has nothing to flush, and this runs before any session is wired up.
		if err := a.procs.kill(pid, syscall.SIGKILL); err == nil {
			killed++
		}
	}
	return killed
}
