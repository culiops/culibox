// Package clone creates and serves a boxed profile's clone of a host repo
// (spec §6). This file holds the only place agent-box executes the host's git:
// TestOnlyGitexecRunsGit fails if any other non-test file runs it.
//
// The rules that keep a box-owned .git from being a way onto the host:
// git runs on the host only while a clone is being created (before any box has
// seen it) or against the user's own repo, never with `-C <clone>`; and every
// exec gets an explicit clean environment, never os.Environ().
package clone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const (
	maxGitStdout = 16 << 20 // a git call here prints a config value or a progress line, not a pack
	maxGitStderr = 8 << 10  // error text kept in the returned error
)

// Git runs one host git command. dir == "" means no -C. env is used exactly:
// an implementation must not add the process environment to it.
type Git interface {
	Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error)
}

// ExecGit is the real Git, running the binary at Bin.
//
// OwnGroup runs each git in a process group of its own and kills the whole
// group, not only git, when the context ends, and again once git has exited,
// on every return path. A child git starts (index-pack, a transport helper,
// upload-pack for a local URL) can otherwise outlive the git that was killed:
// measured by the Library fetch review, an index-pack resolving a 70 KB
// crafted REF_DELTA pack kept running 9.6 s after its git fetch was killed.
// Only the Library's fetch of an untrusted repository sets it; every other
// caller keeps the default (no group, only git itself is killed).
type ExecGit struct {
	Bin      string
	OwnGroup bool
}

// NewExecGit finds git on the daemon's PATH. This is the only LookPath("git")
// in the codebase.
func NewExecGit() (ExecGit, error) {
	bin, err := exec.LookPath("git")
	if err != nil {
		return ExecGit{}, fmt.Errorf("git not found on PATH (clone mode needs the host git): %w", err)
	}
	return ExecGit{Bin: bin}, nil
}

// CleanEnv is the environment of every host git exec: no inherited variables
// (no GIT_DIR, GIT_EXEC_PATH, GIT_SSH_COMMAND, credentials, proxies), no system
// or user config, no prompts, no transport. Callers that need the user's global
// config replace GIT_CONFIG_GLOBAL and HOME explicitly (see globalEnv); the two
// calls that need the file transport use fileOnlyEnv.
//
// GIT_NO_LAZY_FETCH=1: a repo whose config declares a promisor remote
// (extensions.partialClone, remote.<name>.promisor) makes git fetch any object
// it lacks from that remote, which runs the remote's uploadpack or
// core.sshCommand, both commands from that config (#371 S1, reproduced with git
// 2.39.5). A box that once wrote clone_of's .git can declare one. The variable
// turns the lazy fetch off on a git that knows it (measured: git 2.39.5 honours
// it). An older git build ignores it, and `culibox doctor` says so
// (LazyFetchHonoured, which measures rather than reads the version).
//
// GIT_ALLOW_PROTOCOL= (empty): no transport at all, so a lazy fetch that a git
// ignoring GIT_NO_LAZY_FETCH starts fails before it runs anything. git reads
// this variable before any config, so no protocol.<name>.allow in the repo's
// own config can re-allow a transport, as it can past hardenFlags'
// protocol.allow=never (#372; measured, git 2.39.5 with lazy fetching on: the
// repo's protocol.file.allow=always beat -c protocol.allow=never and ran the
// remote's command; with the empty variable git said "transport 'file' not
// allowed" and ran nothing).
//
// GIT_NO_REPLACE_OBJECTS=1 and GIT_GRAFT_FILE at a file that is not there: a
// refs/replace/ entry or an info/grafts file in the user's repo gives a commit
// other parents or content than its own, so a range read through one can skip
// a box commit (#422: the on-base check called a branch "same changes" and the
// hand-back scan missed a program, both through a planted grafts file).
// GIT_NO_REPLACE_OBJECTS does not turn grafts off (measured, git 2.39.5).
// Every host call reads the real history; hardenFlags' core.commitGraph=false
// does the same for a planted commit-graph.
//
// GIT_AUTHOR_* and GIT_COMMITTER_*: git writes the committer into every reflog
// line. Without these it is the name in the repo's own config, text a box may
// have chosen (#455); with them a reflog says which lines are CuliBox's.
func CleanEnv() []string {
	return []string{
		"PATH=/usr/bin:/bin",
		"LC_ALL=C",
		"HOME=/nonexistent",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_PAGER=cat",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_ALLOW_PROTOCOL=",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_GRAFT_FILE=" + noGraftFile,
		"GIT_AUTHOR_NAME=" + gitName,
		"GIT_AUTHOR_EMAIL=" + gitEmail,
		"GIT_COMMITTER_NAME=" + gitName,
		"GIT_COMMITTER_EMAIL=" + gitEmail,
	}
}

// gitName and gitEmail are who CuliBox's own git calls say they are.
const (
	gitName  = "CuliBox"
	gitEmail = "culibox@localhost"
)

// noGraftFile is where CleanEnv points GIT_GRAFT_FILE: a path that is not there.
const noGraftFile = "/nonexistent/grafts"

// fileOnlyEnv is CleanEnv with the file transport allowed and no other. Only
// two host calls get it, the two that read clone_of through git's transport:
// the first copy's `git clone` (a local clone checks the file transport, and
// runs git upload-pack in clone_of) and the bundle import into clone_of (a
// bundle is read through the file transport). A promisor remote over any other
// transport (ssh, ext::, http) fails there whatever the repo's config allows.
// One over the file transport does not: on a git that ignores
// GIT_NO_LAZY_FETCH, a lazy fetch in either call runs that remote's uploadpack,
// a command from clone_of's config. So the daemon refuses a clone_of whose
// config declares a promisor remote or includes another file before either call
// runs (PartialCloneWhy, the daemon's checkOf): where a box may have written
// that config, on any git; anywhere, on a git that ignores the variable.
func fileOnlyEnv() []string {
	env := CleanEnv()
	for i, kv := range env {
		if kv == "GIT_ALLOW_PROTOCOL=" {
			env[i] = "GIT_ALLOW_PROTOCOL=file"
		}
	}
	return env
}

// hardenFlags are the git options every host git call in a user repo
// (clone_of) starts with. A hook (reference-transaction fires on the ref update
// of fetch; measured, git 2.43) or an fsmonitor command planted in that repo's
// .git must never run on the host, whatever the repo's own config says: a
// command-line -c beats the repo config.
//
// Nor may a call leave work running after it returns: `git fetch` starts
// automatic maintenance (`maintenance run --auto`, detached since git 2.47;
// `gc --auto` before 2.29), which with git 2.56 was measured repacking clone_of
// (cruft pack, multi-pack-index, info/refs) after the fetch had returned.
// maintenance.auto=false and gc.auto=0 turn that off for CuliBox's own calls
// only; the user's git still maintains the repo as before.
//
// protocol.allow=never: no call here needs a transport. It is only a second
// line behind CleanEnv's empty GIT_ALLOW_PROTOCOL, and a weaker one: git reads
// protocol.<name>.allow before protocol.allow, so a repo config that sets the
// per-protocol key beats this flag (#372). The environment decides first, so
// the bundle import, the one hardened call that reads a file through git's
// transport, gets the file transport back from fileOnlyEnv, not from a flag.
//
// fetch.bundleURI= and transfer.bundleURI=false: a fetch-time bundle list
// (a newer git; 2.39 has neither key) is read from the repo's config and is not a transport, so
// GIT_ALLOW_PROTOCOL does not stop it. A list planted in clone_of's config
// made the bundle import also bring objects and refs/bundles/* from a host
// path, outside the quarantine ref and its checks (measured on git 2.43 by the
// #372 host review; an empty fetch.bundleURI on the command line fetched
// nothing extra). An older git ignores both keys.
//
// The rest keep a program the repo's config names from running during
// CuliBox's own calls (#422), each measured on git 2.39.5 with the repo's key
// set and the pin on the command line:
//   - signatures: log.showSignature (git log), merge.verifySignatures (the
//     auto-merge's merge --ff-only) and a %G format each run the signing
//     program of the signature's format. Both switches are off, and every
//     program key, the SSH default-key command too, names noProgram, so no
//     path that reads or makes a signature can reach a program;
//   - core.alternateRefsCommand: a fetch into a repo with alternates runs it.
//     Fetch already refuses such a repo; empty runs nothing;
//   - core.commitGraph=false: a planted commit-graph with false parents reads
//     like a graft (see CleanEnv);
//   - core.useReplaceRefs=false: the repo's own core.useReplaceRefs=true turns
//     replace refs back on past CleanEnv's GIT_NO_REPLACE_OBJECTS (and past
//     --no-replace-objects) on git before 2.42, Apple's 2.39 included
//     (measured on 2.39.5 by the #422 review: an unmerged box branch read as
//     merged).
//
// The keys a fixed flag cannot pin, because the repo names them: a diff
// driver's command and textconv (every call that prints a patch passes
// --no-ext-diff --no-textconv; diff.external is beaten by --no-ext-diff too)
// and a filter driver (filterPins, for the two calls that read or write work
// tree files). A pager never starts: git's stdout is never a terminal here,
// and CleanEnv's GIT_PAGER=cat stands behind that. A credential helper or an
// SSH command needs a transport, which CleanEnv does not allow.
var hardenFlags = []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false",
	"-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "protocol.allow=never",
	"-c", "fetch.bundleURI=", "-c", "transfer.bundleURI=false", "-c", "log.showSignature=false",
	"-c", "merge.verifySignatures=false",
	"-c", "gpg.program=" + noProgram, "-c", "gpg.openpgp.program=" + noProgram,
	"-c", "gpg.x509.program=" + noProgram, "-c", "gpg.ssh.program=" + noProgram,
	"-c", "gpg.ssh.defaultKeyCommand=" + noProgram,
	"-c", "core.alternateRefsCommand=", "-c", "core.commitGraph=false", "-c", "core.useReplaceRefs=false"}

// noProgram is the program hardenFlags give every signing key: an absolute
// path that does not exist, so git can never find a program there.
const noProgram = "/nonexistent/culibox-no-program"

// filterPins turns off each filter driver that out names: the NUL-separated
// key names of `config -z --name-only --get-regexp ^filter\.`. A filter driver
// is a program from the repo's config that git runs on a file's content: the
// clean side when status looks at a file whose times changed, the smudge side
// when a checkout writes one. The driver's name is the repo's own, so no fixed
// flag can pin it (#422). An empty command is no filter (measured, git
// 2.39.5: status ran neither an empty clean nor an empty process), and
// required=false keeps git from refusing for the missing command. A name a -c
// pair cannot carry (one with '=') is an error: the caller then runs nothing.
func filterPins(out []byte) ([]string, error) {
	var pins []string
	seen := map[string]bool{}
	s := string(out)
	if s == "" {
		return nil, nil
	}
	if !strings.HasSuffix(s, "\x00") {
		return nil, errors.New("the filter list is cut short")
	}
	for _, key := range strings.Split(strings.TrimSuffix(s, "\x00"), "\x00") {
		rest, ok := strings.CutPrefix(key, "filter.")
		i := strings.LastIndexByte(rest, '.')
		if !ok || i <= 0 {
			return nil, fmt.Errorf("unexpected filter key %q", key)
		}
		name := rest[:i]
		if strings.ContainsAny(name, "=\n") {
			return nil, fmt.Errorf("a filter driver name git's -c cannot carry: %q", name)
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		pins = append(pins, "-c", "filter."+name+".clean=", "-c", "filter."+name+".smudge=",
			"-c", "filter."+name+".process=", "-c", "filter."+name+".required=false")
	}
	return pins, nil
}

// hardened is args with hardenFlags in front, before the subcommand (and before
// any caller -c, which is for the fetch's fsck options).
func hardened(args ...string) []string {
	return append(append([]string{}, hardenFlags...), args...)
}

// StdinGit is a Git that can also feed a command's standard input. Only the
// fetch path needs it (index-pack --stdin of a bundle's pack); it lives here so
// this file stays the only place git is executed.
type StdinGit interface {
	Git
	RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error)
}

// StreamGit is a Git that can hand a command's standard output to the caller
// as it is produced, instead of buffering it under maxGitStdout. The handback
// scan needs it: it reads blobs of any size and keeps only their first bytes.
// It lives here for the same reason as StdinGit.
type StreamGit interface {
	Git
	Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error
}

// Run executes git with stdin closed and env as the whole environment. stdout
// is capped at 16 MiB (more is an error, not a truncation); the error carries
// at most 8 KiB of stderr. A non-zero exit is an *exec.ExitError under the
// returned error (errors.As).
func (g ExecGit) Run(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	return g.RunStdin(ctx, dir, env, nil, args...)
}

// RunStdin is Run with stdin read from the given reader (nil = closed).
func (g ExecGit) RunStdin(ctx context.Context, dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	argv := make([]string, 0, len(args)+2)
	if dir != "" {
		argv = append(argv, "-C", dir)
	}
	argv = append(argv, args...)
	cmd := exec.CommandContext(ctx, g.Bin, argv...)
	cmd.Env = append([]string{}, env...) // non-nil: an empty env is empty, not the process env
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = stdin
	if g.OwnGroup {
		ownGroup(cmd)
	}
	out := &capBuffer{max: maxGitStdout}
	errb := &capBuffer{max: maxGitStderr}
	cmd.Stdout, cmd.Stderr = out, errb
	sub := gitSubcommand(args)
	err := cmd.Run()
	if g.OwnGroup {
		endGroup(cmd)
	}
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", sub, err, strings.TrimSpace(errb.buf.String()))
	}
	if out.over {
		return nil, fmt.Errorf("git %s: output larger than %d bytes", sub, maxGitStdout)
	}
	return out.buf.Bytes(), nil
}

// gitSubcommand is the name an error gives the git command: the first argument
// after any leading "-c key=value" and "-C dir" pairs, so a hardened command
// reads "git merge: ..." and not "git -c: ...".
func gitSubcommand(args []string) string {
	i := 0
	for i+1 < len(args) && (args[i] == "-c" || args[i] == "-C") {
		i += 2
	}
	if i < len(args) {
		return args[i]
	}
	return ""
}

// Stream is RunStdin with stdout going to the caller's writer as git writes it.
// A writer that returns an error stops git: the process is killed (WaitDelay
// bounds the wait for its pipes) and that error is returned, so a reader that
// has seen enough of a huge blob ends it without draining it. Stderr is kept up
// to maxGitStderr for the error text, as in Run.
func (g ExecGit) Stream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	argv := make([]string, 0, len(args)+2)
	if dir != "" {
		argv = append(argv, "-C", dir)
	}
	argv = append(argv, args...)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(cctx, g.Bin, argv...)
	cmd.Env = append([]string{}, env...)
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = stdin
	if g.OwnGroup {
		ownGroup(cmd)
	}
	sw := &stopWriter{w: stdout, stop: cancel}
	errb := &capBuffer{max: maxGitStderr}
	cmd.Stdout, cmd.Stderr = sw, errb
	sub := gitSubcommand(args)
	err := cmd.Run()
	if g.OwnGroup {
		endGroup(cmd)
	}
	if sw.err != nil {
		return sw.err // the reader stopped git; the kill is not a git failure
	}
	if err != nil {
		return fmt.Errorf("git %s: %w: %s", sub, err, strings.TrimSpace(errb.buf.String()))
	}
	return nil
}

// ownGroup makes cmd the leader of a new process group (its pgid is its pid;
// every child it starts inherits it) and makes the context's end kill the
// whole group. Setpgid and kill(-pgid) mean the same on Linux and macOS.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// ESRCH: no member is left, git has already exited. Saying so
	// (os.ErrProcessDone, as the standard library's default Cancel does)
	// keeps Wait from reporting the context's error for a git that finished
	// on its own.
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, syscall.ESRCH):
			return os.ErrProcessDone
		default:
			return cmd.Process.Kill()
		}
	}
}

// endGroup kills what is left of cmd's group once Wait has returned: git
// itself is reaped, but a child it started may live on in the group, and the
// pgid cannot be given to another group while any member exists. Right after
// the reap, as internal/ssologin does with its own groups.
func endGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// stopWriter remembers the first error of w and calls stop on it, which kills
// the process that is writing.
type stopWriter struct {
	w    io.Writer
	stop func()
	err  error
}

// errWriterPanicked is what Stream returns when the caller's writer panicked.
// os/exec runs the writer on its own copy goroutine, so a panic there (a parser
// meeting hostile bytes) would not reach any recover of the caller and would
// kill the process. It is turned into this error here, the one place every
// streamed byte passes through, which also stops git.
var errWriterPanicked = errors.New("the stream's writer panicked")

func (s *stopWriter) Write(p []byte) (n int, err error) {
	if s.err != nil {
		return 0, s.err
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("clone: a git output reader stopped with an internal error: %v", r)
			n, err = 0, errWriterPanicked
			s.err = err
			s.stop()
		}
	}()
	n, err = s.w.Write(p)
	if err != nil {
		s.err = err
		s.stop()
	}
	return n, err
}

// capBuffer keeps the first max bytes and swallows the rest, so a chatty child
// never blocks on a full pipe; over reports that bytes were dropped.
type capBuffer struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (c *capBuffer) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); len(p) <= room {
		c.buf.Write(p)
	} else {
		if room > 0 {
			c.buf.Write(p[:room])
		}
		c.over = true
	}
	return len(p), nil
}

// exitCode returns git's exit status when err is a non-zero exit.
func exitCode(err error) (int, bool) {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), true
	}
	return 0, false
}
