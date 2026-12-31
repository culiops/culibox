package main

// Apps that run without a sign-in (internal/unattended), wired to the rest of
// serve: the connections, a connection's read role for what the check reads,
// the write windows, and the audit log.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/unattended"
	"github.com/culiops/culibox/internal/web"
)

// unattendedKind is the cred_audit kind of these rows (auditlog.unattendedParts).
const unattendedKind = "unattended"

// unattendedReadTTL is how long the read credential of a check lives: the
// shortest STS gives, and longer than a check may take.
const unattendedReadTTL = 15 * time.Minute

// unattendedRecheckEvery is how often it is asked whether a weekly check is due
// (unattended.Setup.Recheck). It limits itself; the minutes are for its second
// look at something odd.
const unattendedRecheckEvery = 5 * time.Minute

// unattendedDeps is what serve hands the setup. broker is nil when it did not
// start.
type unattendedDeps struct {
	cfg     config.Config
	dataDir string
	broker  *brokerService
	conns   func() []config.AWSConnection // web.ProfileManager.AWSBindings
	audit   unattendedAudit
	// noLayer: there is no box layer, so no app can run here; next is what to do
	// about it (nil, or "", when nothing says).
	noLayer bool
	next    func() (string, string)

	// Tests only: the keys, AWS, and the clock.
	keys   unattended.Keys
	reader func(context.Context, config.AWSConnection) (unattended.AccountReader, error)
	client unattended.Client
	caller func(context.Context, config.AWSConnection, unattended.Session) (string, error)
	now    func() time.Time
}

// unattendedAudit is the audit log (lazyAudit).
type unattendedAudit interface {
	web.CredRecorder
	WriteCredentialValid(account string, now time.Time) (bool, error)
}

// unattendedWire joins the setup and the apps' approvals: the setup asks which
// apps a connection has and has their records rewritten, and the apps service
// asks the setup how an app signs in. A nil one is no setup at all.
//
// The locks are taken in one order: Setup's, then the apps service's, then those
// of the projects and the state files. So nothing here may call a press of the
// setup (Start, TurnOn, TurnOff, Recover) from inside the apps service, and
// SignIn, Signs, RoleFor and Role, which are called there, take none of Setup's
// that a press holds.
type unattendedWire struct {
	*unattended.Setup
	engine atomic.Pointer[unattendedApps] // set once the apps store is open
}

type unattendedApps struct {
	svc     *apps.Service
	project func(string) (needs.Project, error)
}

var errNoAppsStore = errors.New("the apps store cannot be read: the CuliBox log has the reason")

// startUnattended builds the setup and tells the broker which accounts need
// their trust left alone. Call it before startApps, whose service it gives its
// signer and which finishes what the last stop cut off, and before the server
// takes a request: a write window granted earlier would not have been checked.
func startUnattended(d unattendedDeps) *unattendedWire {
	if appsFixture != nil && appsFixture.Unattended != nil {
		appsFixture.Unattended(&d) // nil in every normal build (appsfixture_hook.go)
	}
	if d.now == nil {
		d.now = time.Now
	}
	if d.reader == nil {
		d.reader = d.account
	}
	if d.keys == nil {
		d.keys = unattended.NewKeys(d.dataDir)
	}
	w := &unattendedWire{}
	w.Setup = unattended.New(unattended.Deps{
		Keys:       d.keys,
		Dir:        d.dataDir,
		Enabled:    func() bool { return d.cfg.AppsUnattended },
		CannotRun:  d.cannotRun,
		Conns:      d.conns,
		Apps:       w.apps,
		LiveRoles:  w.liveRoles,
		Resign:     w.resign,
		Account:    d.reader,
		Client:     d.client,
		Caller:     d.caller,
		WindowOpen: d.windowOpen,
		AccountOf: func(c config.AWSConnection) string {
			id, err := runner.ConnAccount(c)
			if err != nil {
				return ""
			}
			return id
		},
		Audit: func(action, name, actor, detail string) error {
			return d.audit.RecordCred(broker.CredEvent{Action: action, Kind: unattendedKind, Name: name, Actor: actor, Detail: detail})
		},
		Now: d.now,
	})
	if d.broker != nil {
		// Also with the setting off: what was turned on is still in AWS.
		d.broker.Hooks.B.SetTrustNeeded(w.TrustNeeded)
	}
	return w
}

// use gives the setup the apps service. Without one no press writes a record.
func (w *unattendedWire) use(svc *apps.Service, pj appsProjects) {
	if w != nil {
		w.engine.Store(&unattendedApps{svc, appsProject(pj, "", nil)})
	}
}

func (w *unattendedWire) recover(logf func(string, ...any)) {
	if w == nil {
		return
	}
	if err := w.Recover(); err != nil {
		logf("running without a sign-in: what was cut off could not be finished: %v", err)
	}
}

func (w *unattendedWire) recheck(ctx context.Context, logf func(string, ...any)) {
	if err := w.Recheck(ctx); err != nil && ctx.Err() == nil {
		logf("running without a sign-in: %v", err)
	}
}

// apps are the apps that are on and use a connection.
func (w *unattendedWire) apps(connection string) ([]unattended.AppsOn, error) {
	e := w.engine.Load()
	if e == nil {
		return nil, errNoAppsStore
	}
	list, err := e.svc.OnConnection(connection)
	if err != nil {
		return nil, err
	}
	out := make([]unattended.AppsOn, len(list))
	for i, a := range list {
		out[i] = unattended.AppsOn(a)
	}
	return out, nil
}

// liveRoles are the apps whose records name a role of their own.
func (w *unattendedWire) liveRoles() ([]unattended.LiveRole, error) {
	e := w.engine.Load()
	if e == nil {
		return nil, errNoAppsStore
	}
	return e.svc.LiveRoles()
}

// resign rewrites the records of a connection's apps for how they sign in now.
func (w *unattendedWire) resign(connection, actor, why string) error {
	e := w.engine.Load()
	if e == nil {
		return errNoAppsStore
	}
	return e.svc.ResignAs(unattendedSigner{w.Setup, e.project, apps.ProjectSigner(e.project), true}, connection, actor, why)
}

// signer says how an app signs in: as its own role where that is on, else as the
// project's connection does.
func (w *unattendedWire) signer(project func(string) (needs.Project, error)) apps.Signer {
	own := apps.ProjectSigner(project)
	if w == nil {
		return own
	}
	return unattendedSigner{w.Setup, project, own, false}
}

type unattendedSigner struct {
	setup     *unattended.Setup
	project   func(string) (needs.Project, error)
	own       apps.Signer
	resigning bool // see Setup.SignIn
}

func (s unattendedSigner) Target(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error) {
	// Also for an app with its own role: the project has to give it the
	// connection still.
	own, err := s.own.Target(project, connection, app, actions, prev)
	if err != nil {
		if p, perr := s.project(project); s.resigning && perr == nil &&
			!slices.ContainsFunc(p.AWSConnections, func(c needs.AWSConn) bool { return c.Name == connection }) {
			// The app cannot run. Resign leaves it alone, as one whose project is
			// gone, and goes on with the others.
			return permission.Target{}, fmt.Errorf("%w with the connection %s", apps.ErrNoProject, connection)
		}
		return permission.Target{}, err
	}
	t, isOwn, err := s.setup.SignIn(connection, app, actions, prev, s.resigning)
	if err != nil {
		return permission.Target{}, &broker.AppRoleError{Connection: connection, Err: err}
	}
	if isOwn {
		return own, nil
	}
	return t, nil
}

// cannotRun is why no app can run here, nil when one can. The next step is read
// at each refusal, as for a Box session.
func (d unattendedDeps) cannotRun() error {
	if !d.noLayer {
		return nil
	}
	next := ""
	if d.next != nil {
		next, _ = d.next()
	}
	if next == "" {
		next = "CuliBox could not set up boxes when it started. Run `culibox doctor` to see why."
	}
	return fmt.Errorf("%w: %s", unattended.ErrNoBoxes, next)
}

// account reads AWS with the read role of a connection, in a session made the
// way a session's own credential is.
func (d unattendedDeps) account(ctx context.Context, c config.AWSConnection) (unattended.AccountReader, error) {
	if d.broker == nil {
		return nil, errBrokerListen
	}
	policy, err := awsscope.SessionPolicy(awsscope.PartitionOf(c.RoleARN), c.S3Read)
	if err != nil {
		return nil, err
	}
	m, err := d.broker.Minter.Mint(ctx, broker.MintInput{SourceProfile: c.SourceProfile, Region: c.Region, RoleARN: c.RoleARN,
		SessionName: awsscope.SessionName("unattended"), Policy: policy, Duration: unattendedReadTTL})
	if err != nil {
		return nil, err
	}
	return unattended.NewAccountReader(ctx, aws.Credentials{AccessKeyID: m.AccessKeyID, SecretAccessKey: m.SecretAccessKey,
		SessionToken: m.SessionToken, Source: "culibox-unattended"}, c.Region, c.SourceProfile)
}

// windowOpen reports whether a session may hold write credentials of the
// account. The broker knows of every window since this start; what one from before
// handed out has its row in the audit log, also when its session is gone. A log
// that cannot be read counts as a yes.
func (d unattendedDeps) windowOpen(account string) bool {
	if d.broker != nil && d.broker.Hooks.B.WriteOpenIn(account) {
		return true
	}
	valid, err := d.audit.WriteCredentialValid(account, d.now())
	if err != nil {
		log.Printf("running without a sign-in: whether a write credential is still good: %v", err)
	}
	return valid || err != nil
}

// unattendedRole is what a step signs in with, as the broker takes it. The two
// packages cannot share the type: the broker uses unattended.
func unattendedRole(r *unattended.SignRole) *broker.UnattendedRole {
	if r == nil {
		return nil
	}
	return (*broker.UnattendedRole)(r)
}
