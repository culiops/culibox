package main

// The seam that starts an Open session (apps slice 1g, T5): web.AppsEngine's
// OpenSession. The endpoint (internal/web/apps_open.go) has vetted the step and
// made the copy of the conversation; this readies the box (runner.PrepareOpen:
// the principal, the home, the argv), runs it as a session (session.SpawnAppOpen)
// and sees to its end: the time limit and the disk cap each end it through
// KillAs, and every end path runs the one End, which removes the box, the
// principal and the copy.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/gitrepo"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/web"
)

// openSessions is the session layer's side of starting and ending an Open
// session (*session.Manager).
type openSessions interface {
	SpawnAppOpen(session.AppOpenSpec) (*session.Session, error)
	KillAs(id, actor string) error
}

// openPrepared is a readied Open session: the box's argv and env, and the two
// ends of it. Close removes the box, the principal and the copy (the End of a
// session that ran); Abandon removes the box and the principal only (a session
// that never started: the endpoint removes the copy). Each runs its steps once.
type openPrepared struct {
	ID, Name  string
	Argv, Env []string
	Close     func() error
	Abandon   func() error
}

// openPrepare readies an Open session; realPrepare is the runner's.
type openPrepare func(ctx context.Context, req runner.OpenRequest) (*openPrepared, error)

// openDiskWatch measures an open folder until ctx ends and calls over once when
// it is over the cap (stepbox.Runner.WatchOpenDisk).
type openDiskWatch func(ctx context.Context, id string, over func())

// realPrepare is runner.Runner.PrepareOpen over the real step box runner.
func realPrepare(rn *runner.Runner) openPrepare {
	return func(ctx context.Context, req runner.OpenRequest) (*openPrepared, error) {
		b, err := rn.PrepareOpen(ctx, req)
		if err != nil {
			return nil, err
		}
		return &openPrepared{ID: b.ID, Name: b.Name, Argv: b.Argv, Env: b.Env, Close: b.Close, Abandon: b.Abandon}, nil
	}
}

// openWired is whether every part of the seam is there. Without them the page
// is never told it may offer Open session (web.AppsEngine.OpenSession nil).
func (e *appsEngine) openWired() bool {
	return e != nil && e.Store != nil && e.openPrep != nil && e.openSess != nil && e.openDisk != nil
}

// openLimit is how long an Open session may run.
func (e *appsEngine) openLimit() time.Duration {
	if e.openMax > 0 {
		return e.openMax
	}
	return stepbox.OpenMaxTime
}

// openSession is web.AppsEngine.OpenSession. The whole of it, from before the
// principal is made until the session is listed (or the start failed and was
// cleaned up), is inside the gate, so a stop that begins meanwhile waits for
// it and then ends what it made.
func (e *appsEngine) openSession(ctx context.Context, req web.AppOpenRequest) (any, error) {
	var out session.Info
	err := e.withOpenAdmitted(func() error {
		in, err := e.startOpen(ctx, req)
		out = in
		return err
	})
	if errors.Is(err, errOpensStopped) {
		return nil, &web.AppOpenRefused{Reason: errOpensStopped.Error(), Code: "stopping"}
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// startOpen readies the box, runs it as a session under the project and starts
// the session's limits. On a refusal nothing is left but the copy, which the
// endpoint removes.
func (e *appsEngine) startOpen(ctx context.Context, req web.AppOpenRequest) (session.Info, error) {
	in := store.Instance{ID: req.Instance, Project: req.Project, App: req.App}
	// The box layer is readied first, as a Run now readies it: on macOS this starts a stopped
	// VM (a person pressed the button, so the F5 off-by-hand mark does not stop it), on Linux it
	// runs the daemon and image checks. What it reports (the VM restarting) is a refusal in
	// words; the caller going away is not; anything else it only logged, and the runner's own
	// fences refuse in words next (box_unavailable).
	if e.openReady != nil {
		if err := e.openReady(ctx, in, schedule.TriggerNow); err != nil {
			if ctx.Err() != nil {
				return session.Info{}, err
			}
			e.logf("apps: readying the box layer for an Open session of run %s step %s: %v", shortID(req.Run), req.Step, err)
			return session.Info{}, web.OpenSpawnRefusal(err)
		}
	}
	ob, err := e.openPrep(ctx, runner.OpenRequest{
		Instance:  in,
		SessionID: req.SessionID, Model: req.Model, Tools: req.Tools, Copy: req.Copy,
	})
	if err != nil {
		var ref *runner.OpenRefused
		if errors.As(err, &ref) {
			return session.Info{}, &web.AppOpenRefused{Reason: ref.Reason, Code: ref.Code}
		}
		return session.Info{}, err // not worded here: the endpoint logs it and says one fixed line
	}
	// End runs once, on whichever end path comes first; it must never call
	// KillAs or Kill for its own session (a re-entrant Once deadlocks), and it
	// never waits for the limits below, which may be inside KillAs themselves.
	wctx, stop := context.WithCancel(context.Background())
	end := func() {
		stop()
		if err := ob.Close(); err != nil {
			e.logf("apps: ending the Open session of run %s step %s: %v", shortID(req.Run), req.Step, err)
		}
	}
	acct, root := e.openProject(req.Project)
	sess, err := e.openSess.SpawnAppOpen(session.AppOpenSpec{
		Project: req.Project,
		Name:    fmt.Sprintf("%s · %s · run %s", req.App, req.Step, shortID(req.Run)),
		Account: acct, WorkspaceRoot: root,
		Argv: ob.Argv, Env: ob.Env,
		Record: session.AppOpenRecord{Instance: req.Instance, Run: req.Run, Step: req.Step, OpenID: ob.ID, Box: ob.Name},
		End:    end,
	})
	if err != nil {
		// The session layer does not call End for a start that failed: the box
		// and the principal go here, the copy with the endpoint.
		stop()
		e.logf("apps: starting the Open session of run %s step %s: %v", shortID(req.Run), req.Step, err)
		if aerr := ob.Abandon(); aerr != nil {
			e.logf("apps: removing the box of an Open session that did not start: %v", aerr)
		}
		return session.Info{}, web.OpenSpawnRefusal(err)
	}
	e.watchOpen(wctx, sess.ID, ob.ID)
	return sess.Info(), nil
}

// watchOpen starts the two limits of a session. Each ends it by KillAs and
// returns when the session has ended (wctx is cancelled by its End), so neither
// outlives it.
func (e *appsEngine) watchOpen(ctx context.Context, sid, openID string) {
	e.openGo.Add(2)
	go func() {
		defer e.openGo.Done()
		t := time.NewTimer(e.openLimit())
		defer t.Stop()
		select {
		case <-ctx.Done():
		case <-t.C:
			e.killOpen(sid, "its time limit")
		}
	}()
	go func() {
		defer e.openGo.Done()
		e.openDisk(ctx, openID, func() { e.killOpen(sid, "its disk limit") })
	}()
}

// killOpen ends the session by id, as CuliBox. A session that is gone already
// (it ended first) is not an error.
func (e *appsEngine) killOpen(sid, why string) {
	err := e.openSess.KillAs(sid, "culibox")
	switch {
	case err == nil:
		e.logf("apps: Open session %s ended: it reached %s", sid, why)
	case errors.Is(err, session.ErrNotFound):
	default:
		e.logf("apps: ending Open session %s at %s: %v", sid, why, err)
	}
}

// openProject is the project's agent account and the folder the page lists its sessions under
// (both display only). The folder is the one an ordinary session of the project gets
// (session.workspaceRootOf): its clone source, else the repository holding its default folder;
// "" when there is none, as for an ordinary session.
func (e *appsEngine) openProject(project string) (account, root string) {
	if e.deps.projects == nil {
		return "", ""
	}
	p, _, ok := e.deps.projects.GetWithBindings(project)
	if !ok {
		return "", ""
	}
	return p.Account, workspaceRootOfProject(p)
}

func workspaceRootOfProject(p config.AgentConfig) string {
	if p.CloneOf != "" {
		return gitrepo.Normalize(p.CloneOf)
	}
	return gitrepo.WorkspaceRoot(p.DefaultCwd)
}

// shortID is the first 8 characters of a run id, for the session's name.
func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
