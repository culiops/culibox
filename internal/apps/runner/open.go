package runner

// An Open session (slice 1g) readies a finished agent step's conversation as
// an interactive boxed session: the step box's hardening and network, its own
// egress principal that reaches only the agent's service, a fresh home, the
// account's token and nothing else. PrepareOpen does the runner's part (it
// makes the principal and the argv); the session layer runs the argv, and
// OpenBox.Close ends it all.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/launcher"
)

// OpenRefused is a refusal of PrepareOpen whose words a person reads as they
// are: the same words a step says when it is need_unmet. Any other error is
// for the log.
type OpenRefused struct {
	Reason string
	// Code is the page's key for the refusal: need_unmet (the agent account
	// cannot sign a session in) or box_unavailable (the box layer is not there).
	Code string
	Err  error
}

func (e *OpenRefused) Error() string { return e.Reason }
func (e *OpenRefused) Unwrap() error { return e.Err }

// openRunner is what an Open session needs of the step box runner beyond a
// step's own: the whole interactive docker argv, and the box's removal.
// *stepbox.Runner is the real one.
type openRunner interface {
	OpenArgs(ctx context.Context, o stepbox.OpenBox) (argv, env []string, err error)
	RemoveBox(ctx context.Context, name string) error
}

// OpenRequest is one Open session to ready.
type OpenRequest struct {
	// Instance is the app instance the run belongs to: its id (LabelOpen) and
	// its project, whose agent account signs the session in.
	Instance store.Instance
	// SessionID is the conversation's id, for --resume (launcher.ValidResumeID).
	SessionID string
	// Model is the step's model, "" for the account's default.
	Model string
	// Tools is the step's manifest.Step.Tools: the session is offered no more
	// than the step was.
	Tools string
	// Copy is the fresh copy of the kept conversation (CopyKeptConv). Its id
	// names the box and the principal, and its data root is the open folder's
	// one root (the executor's own is not used for it). PrepareOpen never removes it: on an
	// error the caller does (RemoveOpenFolder is idempotent); after a success
	// OpenBox.Close does.
	Copy *OpenCopy
}

// OpenBox is a readied Open session: the argv and env to run under the session
// layer, and the end of everything the runner made for it.
type OpenBox struct {
	// ID is the open folder's id: the box is ab-step-<ID>, the principal
	// step-<ID>.
	ID string
	// Name is the box's name and Principal its egress principal's id.
	Name, Principal string
	// Argv is the whole docker CLI argv (the absolute docker binary first) and
	// Env the values of its -e names (NAME=value), never in Argv; the session
	// layer adds the curated base the CLI runs under (session.AppOpenSpec.Env).
	Argv, Env []string

	e    *AgentExecutor
	run  openRunner
	net  stepNet
	copy *OpenCopy
	once sync.Once
	err  error
}

// Close ends the session's box, its principal and its copy, in that order, once
// (a second or concurrent call waits for the first and returns its answer): the
// box first, because killing the docker CLI does not end it and `--rm` removes
// it only when it ends; then the principal (its tunnels are counted), then the
// copy the box had mounted. A step that fails does not stop the next: the error
// is reported, and the sweep catches the box.
func (b *OpenBox) Close() error { return b.end(true) }

// Abandon is Close for a session that never started: the box and the principal
// go, in the same order, but the copy stays, because its owner (the endpoint
// that made it) removes it on the error it is given. It is the same one end as
// Close: whichever comes first decides, and the other does nothing.
func (b *OpenBox) Abandon() error { return b.end(false) }

func (b *OpenBox) end(withCopy bool) error {
	b.once.Do(func() {
		ctx := context.Background()
		var errs []error
		if err := b.run.RemoveBox(ctx, b.Name); err != nil {
			errs = append(errs, fmt.Errorf("removing the open box: %w", err))
		}
		b.e.e.closeNet(ctx, b.net)
		if withCopy {
			if err := b.copy.Remove(); err != nil {
				errs = append(errs, fmt.Errorf("removing the open folder: %w", err))
			}
		}
		b.err = errors.Join(errs...)
	})
	return b.err
}

// PrepareOpen readies an Open session. In order: the account's token (taken as
// an agent step takes it: only the token and the traffic switch get through), the
// egress layer up (Ready), the containment check (Verify), a principal whose
// allowlist is exactly the agent's hosts (AddStep) bound to the box's name, its
// env (StepEnv), the open folder's home and config (stepbox.PrepareOpen), and
// the argv (OpenArgs). With no egress service, or a failed check, the open is
// refused and never started unfenced; every error after the principal exists
// removes it. The open box has no broker principal, no AWS name and no other
// host: it can reach the agent's service and nothing else.
//
// The principal's TTL is stepbox.OpenMaxTime plus the step grace: at it the
// proxy closes the principal's tunnels, so the session layer ends the session
// at OpenMaxTime itself.
func (a *AgentExecutor) PrepareOpen(ctx context.Context, req OpenRequest) (*OpenBox, error) {
	e := a.e
	if req.Copy == nil || !hex16.MatchString(req.Copy.ID) {
		return nil, errors.New("runner: no open folder to prepare")
	}
	runner, ok := e.box.(openRunner)
	if !ok {
		return nil, &OpenRefused{Reason: reasonNoBoxLayer, Code: "box_unavailable", Err: errors.New("runner: the box layer cannot open a session")}
	}
	tail, err := openArgv(req.SessionID, req.Model, req.Tools)
	if err != nil {
		return nil, err
	}
	cfg, err := headlessConfig(req.Model, req.Tools)
	if err != nil {
		return nil, fmt.Errorf("runner: the agent's settings could not be made: %w", err)
	}

	authEnv, err := a.auth.HeadlessAuth(req.Instance.Project)
	if err != nil {
		class, reason := authFailure(err)
		if class == ClassNeedUnmet {
			// A step's words say "unattended"; a person is sitting in this one.
			switch {
			case errors.Is(err, launcher.ErrNoHeadlessToken):
				reason = launcher.ErrAccountNoToken.Error()
			case errors.Is(err, launcher.ErrNoHeadless):
				reason = "this project's agent cannot open a session"
			}
			return nil, &OpenRefused{Reason: reason, Code: "need_unmet", Err: err}
		}
		return nil, fmt.Errorf("runner: %s: %w", reason, err)
	}
	token := tokenOf(authEnv)

	name := stepbox.NamePrefix + req.Copy.ID
	sn, refused, ok := e.openNetAs(ctx, name, slices.Clone(needs.AgentHosts), stepbox.OpenMaxTime+grantGrace, nil)
	if !ok {
		if refused.Class == ClassNeedUnmet {
			return nil, &OpenRefused{Reason: refused.Reason, Code: "box_unavailable", Err: refused.Err}
		}
		return nil, fmt.Errorf("runner: %s: %w", refused.Reason, redactedErr{err: nonNil(refused.Err), token: token})
	}
	// From here the principal exists: every error takes it away again.
	fail := func(err error) (*OpenBox, error) {
		e.closeNet(ctx, sn)
		return nil, redactedErr{err: err, token: token}
	}
	if err := stepbox.PrepareOpen(req.Copy.dataDir, req.Copy.ID, stepbox.OpenConfig{Agent: cfg}); err != nil {
		return fail(fmt.Errorf("runner: preparing the open folder: %w", err))
	}
	argv, env, err := runner.OpenArgs(ctx, stepbox.OpenBox{
		ID: req.Copy.ID, AppInstance: req.Instance.ID,
		Network: sn.network, EgressDir: sn.dir, Egress: sn.env,
		Env: headlessEnv(authEnv), Argv: tail,
	})
	if err != nil {
		return fail(fmt.Errorf("runner: the session's box could not be made: %w", err))
	}
	if err := ctx.Err(); err != nil { // the caller went away while it was readied: no session is started for nobody
		return fail(fmt.Errorf("runner: the open was cancelled: %w", err))
	}
	return &OpenBox{
		ID: req.Copy.ID, Name: name, Principal: sn.id,
		Argv: argv, Env: env,
		e: a, run: runner, net: sn, copy: req.Copy,
	}, nil
}

func nonNil(err error) error {
	if err == nil {
		return errors.New("no reason given")
	}
	return err
}
