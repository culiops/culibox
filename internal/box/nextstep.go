package box

import (
	"errors"
	"fmt"
)

// NextStep names the one thing a user can do about a refused start (#425). The
// server tags the refusal where it is made; the web layer turns the tag into
// the control the page draws. A tag never changes the refusal's text or what
// errors.Is sees.
type NextStep string

const (
	// NextEndSessions: sessions in the box that refused must end first.
	NextEndSessions NextStep = "end_sessions"
	// NextRetry: the refusal is transient; starting again may work.
	NextRetry NextStep = "retry"
	// NextSetupImage: the box image is missing or wrong; box setup fixes it.
	NextSetupImage NextStep = "setup_image"
	// NextVMFolders: the box VM's folder list does not match; the VM folders
	// home applies it.
	NextVMFolders NextStep = "vm_folders"
	// NextRestartServe: egress control is not running; serve needs a restart.
	NextRestartServe NextStep = "restart_serve"
	// NextSeccompDoc: Docker's seccomp is off; the docs say how to turn it on.
	NextSeccompDoc NextStep = "seccomp_doc"
	// NextDockerEngineDoc: Docker is Docker Desktop on Linux; the docs say how to
	// put Docker Engine in its place.
	NextDockerEngineDoc NextStep = "docker_engine_doc"
	// NextCopy: the fix is a command CuliBox never runs for the user; the page
	// shows it with a Copy button.
	NextCopy NextStep = "copy"
)

// nextError tags err with a next step. Its text is err's, and it unwraps to
// err, so every errors.Is and errors.As on err still answers.
type nextError struct {
	err error
	n   NextStep
	cmd string
}

func (e *nextError) Error() string { return e.err.Error() }
func (e *nextError) Unwrap() error { return e.err }

// WithNext tags err with the next step n. A nil err stays nil.
func WithNext(err error, n NextStep) error {
	if err == nil {
		return nil
	}
	return &nextError{err: err, n: n}
}

// WithNextCommand tags err with NextCopy and the command to copy. A nil err
// stays nil.
func WithNextCommand(err error, cmd string) error {
	if err == nil {
		return nil
	}
	return &nextError{err: err, n: NextCopy, cmd: cmd}
}

// LiveSessionsError is the refusal of a start into a box that still runs N
// sessions and cannot be reused or recreated until they end. Box is its name.
// Its text is Msg after ErrBoxUnavailable's, exactly the sentence the callers
// built with fmt.Errorf before.
type LiveSessionsError struct {
	Box string
	N   int
	Msg string
	// cause, when set, is the refusal Msg continues (the mount-changed refusal);
	// the text is then cause's, a space, Msg.
	cause error
}

func (e *LiveSessionsError) Error() string {
	if e.cause != nil {
		return e.cause.Error() + " " + e.Msg
	}
	return ErrBoxUnavailable.Error() + ": " + e.Msg
}

func (e *LiveSessionsError) Unwrap() error {
	if e.cause != nil {
		return e.cause
	}
	return ErrBoxUnavailable
}

// NextOf reports the next step of a refusal: the outermost tag WithNext or
// WithNextCommand put on it; else NextSeccompDoc for ErrSeccompOff; else
// NextEndSessions for a LiveSessionsError. cmd is the command of a NextCopy.
func NextOf(err error) (n NextStep, cmd string, ok bool) {
	var ne *nextError
	if errors.As(err, &ne) {
		return ne.n, ne.cmd, true
	}
	if errors.Is(err, ErrSeccompOff) {
		return NextSeccompDoc, "", true
	}
	var le *LiveSessionsError
	if errors.As(err, &le) {
		return NextEndSessions, "", true
	}
	return "", "", false
}

// liveSessions builds the LiveSessionsError for box name with n live sessions.
func liveSessions(name string, n int, format string, args ...any) *LiveSessionsError {
	return &LiveSessionsError{Box: name, N: n, Msg: fmt.Sprintf(format, args...)}
}
