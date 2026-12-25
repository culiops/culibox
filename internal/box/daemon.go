package box

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ProbeTimeout bounds one daemon probe (Ping, and the runtime check at boot): a
// daemon that accepts the connection and never answers must not hold boot, a
// boxed spawn or /api/meta. A healthy or a stopped daemon answers in well under
// a second; this only caps the hung one.
const ProbeTimeout = 5 * time.Second

// The ways a docker that is installed can be unusable, as a probe sees them.
// Anything else a probe reports is unclassified (DaemonReason says to run
// doctor). The error text of a classified error still carries docker's own
// words, for the log; the web layer never shows it (DaemonReason does).
var (
	// ErrDockerNotRunning: nothing answers at the daemon's endpoint (stopped, or
	// its socket is gone).
	ErrDockerNotRunning = errors.New("docker daemon is not running")
	// ErrDockerDenied: the endpoint is there and this user may not use it (not in
	// the docker group).
	ErrDockerDenied = errors.New("no permission to use the docker daemon")
	// ErrDockerDesktop: the daemon answers and is Docker Desktop, which cannot run
	// CuliBox's boxes on Linux, WSL included (#119): it runs in a VM of its own.
	// macOS never asks this: its boxes run in CuliBox's own VM.
	ErrDockerDesktop = errors.New("the docker daemon is Docker Desktop")
)

// IsDockerDesktop reads `docker info`'s OperatingSystem and Name, the daemon's own
// words for itself. "Docker Desktop (containerized)" was seen on WSL2.
func IsDockerDesktop(operatingSystem, name string) bool {
	return strings.Contains(strings.ToLower(operatingSystem), "docker desktop") || strings.EqualFold(name, "docker-desktop")
}

// The two lines a probe adds to its `docker info` format so the same call also
// says whether the daemon is Docker Desktop. Prefixed: the output can carry a
// warning of the CLI's own.
const (
	infoOSPrefix   = "culibox-os="
	infoNamePrefix = "culibox-name="
	infoWhoFormat  = "\n" + infoOSPrefix + "{{.OperatingSystem}}\n" + infoNamePrefix + "{{.Name}}"
)

// infoSaysDesktop reads those two lines from a `docker info` output.
func infoSaysDesktop(out string) bool {
	var osName, name string
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(l, infoOSPrefix); ok {
			osName = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(l, infoNamePrefix); ok {
			name = strings.TrimSpace(v)
		}
	}
	return IsDockerDesktop(osName, name)
}

// Ping asks the daemon to answer and classifies a failure: ErrDockerNotRunning,
// ErrDockerDenied, ErrDockerDesktop, or the raw error. Read-only and cheap
// (`docker info` on a healthy host; a stopped daemon refuses at once). Callers
// bound it with ProbeTimeout.
func (c CLIClient) Ping(ctx context.Context) error {
	// Not c.run: WaitDelay is set for this probe only. A child that outlives docker
	// and keeps its output pipe open would otherwise hold CombinedOutput (and the
	// caller's "refresh running" flag) past ctx; the other docker calls are left as
	// they were, since a long-running one may rely on its pipe.
	cmd := c.command(ctx, "info", "--format", "{{.ServerVersion}}"+infoWhoFormat)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if errors.Is(err, exec.ErrWaitDelay) {
		// docker itself exited 0 (Go reports this error only then) and a child held
		// the pipe: the daemon answered.
		err = nil
	}
	if err != nil {
		err = fmt.Errorf("docker info: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if err != nil && ctx.Err() != nil {
		// A killed child reads "signal: killed"; say what ended it.
		return fmt.Errorf("docker info: %w", ctx.Err())
	}
	if err == nil && infoSaysDesktop(string(out)) {
		return ErrDockerDesktop
	}
	return classifyDaemonErr(err)
}

// classifyDaemonErr maps what the docker CLI printed. Permission is tested
// first: its message also names the socket and the daemon. A context that ran
// out is neither: the daemon may be hung, and "not running" would be a guess.
func classifyDaemonErr(err error) error {
	if err == nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	s := strings.ToLower(err.Error())
	switch {
	case strings.Contains(s, "permission denied"):
		return fmt.Errorf("%w: %v", ErrDockerDenied, err)
	case strings.Contains(s, "cannot connect to the docker daemon"),
		strings.Contains(s, "is the docker daemon running"),
		strings.Contains(s, "if the daemon is running"),
		strings.Contains(s, "connection refused"),
		(strings.Contains(s, "dial unix") || strings.Contains(s, "dial tcp")) && strings.Contains(s, "no such file or directory"):
		return fmt.Errorf("%w: %v", ErrDockerNotRunning, err)
	}
	return err
}

// The short reasons the page matches word for word (profileview.js
// pfvUnavailable and pfvDaemonRefuses, spawnpreview.js spawnBoxRefusalLine), and
// the fix that goes with each. The reasons never change: new words go in the
// fixes, which every surface shows beside the reason (doctor, box setup, init,
// the spawn refusal, /api/meta box_next_step).
const (
	ReasonDockerNotRunning = "Docker is not running"
	ReasonDockerDenied     = "no permission to use Docker"
	ReasonDockerDesktop    = "Docker Desktop is not supported on Linux"
	FixDockerNotRunning    = "Start the Docker service (for example `sudo systemctl start docker`)."
	FixDockerDenied        = "Add your user to the docker group, then sign in again."
	FixDockerDesktop       = "Install Docker Engine on this Linux system. On WSL, first turn off Docker Desktop's WSL integration for it."
)

// DaemonReason is the plain sentence for a probe error ("" for nil), for the
// profile page and a refused spawn. Never err's own text: it can hold a socket
// path, and this goes to the browser.
func DaemonReason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrDockerNotRunning):
		return ReasonDockerNotRunning
	case errors.Is(err, ErrDockerDenied):
		return ReasonDockerDenied
	case errors.Is(err, ErrDockerDesktop):
		return ReasonDockerDesktop
	}
	return "run `culibox doctor` for details"
}

// DaemonFix is the one sentence that fixes a classified probe error, "" for nil
// and for anything unclassified or timed out: a fix there would be a guess.
func DaemonFix(err error) string {
	switch {
	case errors.Is(err, ErrDockerNotRunning):
		return FixDockerNotRunning
	case errors.Is(err, ErrDockerDenied):
		return FixDockerDenied
	case errors.Is(err, ErrDockerDesktop):
		return FixDockerDesktop
	}
	return ""
}

// DaemonRefusal is the refusal of a boxed spawn for a classified probe error, as
// ErrBoxUnavailable: the reason and the fix sentence, shown to the user as is. nil
// for nil and for any other probe failure: the spawn's own docker calls report what
// is wrong, and a refusal here would be a guess.
func DaemonRefusal(err error) error {
	fix := DaemonFix(err)
	if fix == "" {
		return nil
	}
	refusal := fmt.Errorf("%w: %s. %s", ErrBoxUnavailable, DaemonReason(err), fix)
	if errors.Is(err, ErrDockerDesktop) {
		return WithNext(refusal, NextDockerEngineDoc)
	}
	return refusal
}

// DaemonFixFor is DaemonFix for a caller that holds the short reason (as
// DaemonReason returned it) and not the error. "" for any other text.
func DaemonFixFor(reason string) string {
	switch reason {
	case ReasonDockerNotRunning:
		return FixDockerNotRunning
	case ReasonDockerDenied:
		return FixDockerDenied
	case ReasonDockerDesktop:
		return FixDockerDesktop
	}
	return ""
}

// daemonDownErr is a docker error classifyDaemonErr reads as
// ErrDockerNotRunning, with its own text unchanged (a log line stays what it
// was).
type daemonDownErr struct{ err error }

func (e daemonDownErr) Error() string { return e.err.Error() }

func (e daemonDownErr) Unwrap() []error { return []error{ErrDockerNotRunning, e.err} }

// daemonDeniedErr is a docker error classifyDaemonErr reads as ErrDockerDenied,
// with its own text unchanged, like daemonDownErr.
type daemonDeniedErr struct{ err error }

func (e daemonDeniedErr) Error() string { return e.err.Error() }

func (e daemonDeniedErr) Unwrap() []error { return []error{ErrDockerDenied, e.err} }
