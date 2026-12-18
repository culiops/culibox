package main

// The apps engine (slice E3): the instance service, the run store, the step
// box runner, the runner and the scheduler, wired from what serve already
// has. It starts after the box layer, the credential broker and the egress
// proxy, and stops before egress and the broker (shutdownSteps.StopApps and
// WaitApps).
//
// A missing dependency never stops serve and never lets a step run unfenced:
// without the egress service the runner gets no egress seam and refuses every
// step (need_unmet, R23); without the broker it gets no broker seam and
// refuses every step that uses AWS; without a box layer it gets neither, so
// nothing reaches docker. The web API (slice F1) picks up the engine's Svc and
// Sched from serve (appsEng in main.go).

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/datacompat"
	"github.com/culiops/culibox/internal/egress"
)

// appsStopWait bounds how long shutdown waits for the apps engine after the
// egress drain (WaitApps). The stop itself starts before the drain, so a
// normal stop (cancel, docker rm -f of the running step boxes) is done by then;
// the bound only matters when docker hangs. It is short because the darwin
// shutdown has about 20 s in all before launchd's SIGKILL (egressDrainBound).
// Past it serve goes on: the runs are ended crashed at the next start
// (MarkOrphansCrashed) and their boxes swept.
const appsStopWait = 5 * time.Second

// appsRetentionEvery is how often the run-folder retention and the step box
// sweep run; the first pass is at start.
const (
	appsRetentionEvery = 24 * time.Hour
)

// appsProjects is what the engine reads of the projects: the live merged
// project (config seeds and the stored ones), its bindings resolved against
// the host's current connections, and the project delete guard.
// *web.ProfileManager is the real one; its Get and DraftBindings take its lock,
// and it calls the delete guard with that lock held, which is what makes
// Enable's project re-check (apps.Service.Enable) close the delete race.
type appsProjects interface {
	Get(name string) (config.AgentConfig, bool)
	DraftBindings(p config.AgentConfig) config.Bindings
	SetDeleteGuard(f func(name string) error)
}

// appsProject is the one needs.Project adapter (R13), for the Service and the
// runner alike. It reads the project now: a project that is gone (deleted, or
// a config seed removed) is apps.ErrNoProject, so the card says so and the
// runner refuses. Its named AWS connections are the sources (a legacy inline
// aws binding is not one); the egress ceiling is the proxy's own rule
// (policyFor: unbound or egress_open is open, else egress.Effective);
// headless says whether the project's account can run an agent unattended
// (launcher.HeadlessAuth).
func appsProject(pj appsProjects, headless func(project string) error) func(string) (needs.Project, error) {
	return func(name string) (needs.Project, error) {
		p, ok := pj.Get(name)
		if !ok {
			return needs.Project{}, apps.ErrNoProject
		}
		bs := pj.DraftBindings(p)
		out := needs.Project{Account: p.Account}
		for _, c := range bs.AWSConns {
			out.AWSConnections = append(out.AWSConnections, appsNeedsConn(c))
		}
		out.AccountHasToken = headless != nil && headless(name) == nil
		if !bs.Any() || bs.EgressOpen {
			out.EffectiveEgress = needs.Egress{Open: true}
		} else {
			out.EffectiveEgress = needs.Egress{Allow: egress.Effective(bs)}
		}
		return out, nil
	}
}

// appsNeedsConn is one connection as needs sees it. AccountID is
// runner.ConnAccount's, the derivation the step grant compares with (N1): any
// other one would refuse every AWS step. "" when it cannot be read. The
// full-access acknowledgement's digest is set only for sso_direct (D4).
func appsNeedsConn(c config.AWSConnection) needs.AWSConn {
	n := needs.AWSConn{Name: c.Name, Kind: needs.KindAssumeRole, Region: c.Region}
	if c.SSODirect() {
		n.Kind = needs.KindSSODirect
		if c.FullAccessAck != nil {
			n.FullAccessAck = c.FullAccessAck.Digest()
		}
	}
	if id, err := runner.ConnAccount(c); err == nil {
		n.AccountID = id
	}
	return n
}

// appsConns is the broker seam's reader of a project's named AWS connections,
// from the live config.
func appsConns(pj appsProjects) func(string) ([]config.AWSConnection, error) {
	return func(name string) ([]config.AWSConnection, error) {
		p, ok := pj.Get(name)
		if !ok {
			return nil, apps.ErrNoProject
		}
		return pj.DraftBindings(p).AWSConns, nil
	}
}

// appsStepOptions are the step box runner's options: the box layer's docker,
// image (the one stepVerify probes with), caps, memory, runtime and trust
// bundle, and its state root, spelled exactly as the broker's (on macOS the
// symlink-resolved VM root), so a step's broker mounts lie under it. The
// network comes per step from the egress seam. Without a layer the runner
// gets a folder root and the configured image only: with no egress seam every
// step is refused before docker.
func appsStepOptions(l *boxLayer, eg *egressService, cfg config.Config, dataDir string) stepbox.Options {
	o := stepbox.Options{Instance: cfg.BoxInstance(), PidsLimit: cfg.BoxPidsLimit, TmpSize: cfg.BoxTmpSize, CPUs: cfg.BoxCPUs}
	if l == nil {
		o.DataDir, o.Image = dataDir, cfg.BoxImageOrDefault()
		return o
	}
	o.DockerBin, o.DockerArgs, o.Image, o.DataDir = l.dockerBin, l.dockerArgs, l.image, l.stateRoot
	o.MemoryCap, o.Runtime, o.CABundle = l.boxes.MemoryCap, l.boxes.Runtime, l.boxes.CABundle
	if eg != nil {
		o.AddHosts = l.boxEgress(eg.Svc).AddHosts
	}
	return o
}

// appsEgress is the runner's egress seam: the egress service, its audit (the
// tunnel counts) and the box layer's containment check for step boxes. nil
// without either, and then every step is refused.
func appsEgress(l *boxLayer, eg *egressService) runner.StepEgress {
	if l == nil || eg == nil {
		return nil
	}
	return runner.NewServiceEgress(eg.Svc, eg.Audit, l.stepVerify(eg.Svc, l.boxEgress(eg.Svc).AddHosts))
}

// appsBroker is the runner's broker seam, nil when the broker is not running:
// then every step that uses AWS is refused.
func appsBroker(b *brokerService, pj appsProjects) runner.StepBroker {
	if b == nil {
		return nil
	}
	return runner.NewServiceBroker(b.Hooks, appsConns(pj))
}

// appsDeps are what serve hands the engine. layer, egress and broker are nil
// when they did not start.
type appsDeps struct {
	cfg      config.Config
	dataDir  string // the data root: apps.db and the instance folders
	layer    *boxLayer
	egress   *egressService
	broker   *brokerService
	projects appsProjects
	headless func(project string) error // launcher.HeadlessAuth, error only
	auth     runner.AgentAuth           // the launcher
	audit    apps.Recorder
	catalog  *catalog.Catalog
	logf     func(string, ...any)
}

// appsParts are the configs the engine is built from (tests read them).
type appsParts struct {
	svc   apps.Config
	steps stepbox.Options
	run   runner.Config // Box and Store are set by startApps
}

func appsWiring(d appsDeps) appsParts {
	project := appsProject(d.projects, d.headless)
	var p appsParts
	p.svc = apps.Config{Catalog: d.catalog, DataDir: d.dataDir, Audit: d.audit, Project: project}
	p.steps = appsStepOptions(d.layer, d.egress, d.cfg, d.dataDir)
	p.run = runner.Config{
		Auth:    d.auth,
		Egress:  appsEgress(d.layer, d.egress),
		Broker:  appsBroker(d.broker, d.projects),
		App:     d.catalog.Get,
		Project: project,
		Audit:   d.audit,
		DataDir: d.dataDir,
	}
	return p
}

// appsApprovalGate is the scheduler's gate hook for the E5 trial and approval
// (plan §8 amendment A2). Open until E5 fills it.
func appsApprovalGate(*apps.Service) schedule.Gate {
	return func(store.Instance) (bool, string) { return true, "" }
}

// appsScheduleConfig is the scheduler's config. Resume is the new-month end of
// a budget_ceiling pause: without it that pause only ends by a raise.
func appsScheduleConfig(st *store.Store, rn schedule.Runner, svc *apps.Service, d appsDeps) schedule.Config {
	return schedule.Config{
		Store:  st,
		Runner: rn,
		App:    d.catalog.Get,
		Resume: svc.ResumeIfNewMonth,
		Audit:  d.audit,
		Gate:   appsApprovalGate(svc),
	}
}

// appsEngine is the running engine. Svc and Sched are what the web API
// (slice F1) uses; Sched is nil when the store is read-only (a newer
// CuliBox's) or nothing could be built. A nil engine stops as a no-op.
type appsEngine struct {
	Store *store.Store
	Svc   *apps.Service
	Sched *schedule.Scheduler

	runner schedule.Runner
	logf   func(string, ...any)
	cancel context.CancelFunc // the background passes
	bg     sync.WaitGroup
	once   sync.Once
	done   chan struct{} // closed when the scheduler and the passes returned
}

// startApps opens the apps store and starts the engine. Before the scheduler
// starts, runs a stopped CuliBox left running are ended failed/crash (a
// running row would refuse every new claim of its instance), the instances
// are compared with the catalog, and the project delete guard is installed.
// The run retention runs at start and daily. It never fails serve: a store
// that cannot be opened leaves an engine with no service, whose delete guard
// refuses every project delete with the reason (whether a project has apps
// cannot be read).
func startApps(d appsDeps) *appsEngine {
	logf := d.logf
	e := &appsEngine{logf: logf, done: make(chan struct{})}
	st, err := store.Open(filepath.Join(d.dataDir, "apps", "apps.db"))
	newer := errors.Is(err, datacompat.ErrNewer)
	if err != nil && !newer {
		logf("apps: the apps store cannot be opened (%v); apps do not run and projects cannot be deleted until it is fixed", err)
		d.projects.SetDeleteGuard(func(string) error {
			return fmt.Errorf("the apps store cannot be read (%v), so whether this project has apps is not known; nothing was deleted", err)
		})
		close(e.done)
		return e
	}
	e.Store = st
	parts := appsWiring(d)
	parts.svc.Store = st
	e.Svc = apps.New(parts.svc)
	d.projects.SetDeleteGuard(e.Svc.CheckProjectDelete)
	if newer {
		logf("apps: %v; apps are shown but do not run", err)
		close(e.done)
		return e
	}
	if n, err := st.MarkOrphansCrashed(time.Now()); err != nil {
		logf("apps: ending the runs a stopped CuliBox left running: %v", err)
	} else if n > 0 {
		logf("apps: %d run(s) a stopped CuliBox left running ended as crashed", n)
	}
	if err := e.Svc.OnCatalogLoad(); err != nil {
		logf("apps: comparing the app instances with the catalog: %v", err)
	}
	sb, err := stepbox.New(parts.steps)
	if err != nil {
		// Only a config the box layer refused too (a bad tmp size); every run
		// is then refused before its claim, and each slot gets its row.
		logf("apps: step boxes cannot run: %v", err)
		e.runner = refusingRunner{err: err}
	} else {
		parts.run.Box, parts.run.Store = sb, st
		e.runner = runner.New(parts.run)
	}
	e.Sched = schedule.New(appsScheduleConfig(st, e.runner, e.Svc, d))

	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	days := d.cfg.AppsRetentionDays()
	e.bg.Add(1)
	go func() {
		defer e.bg.Done()
		e.every(ctx, appsRetentionEvery, func() { e.retention(ctx, st, d.dataDir, days) })
	}()
	e.Sched.Start()
	return e
}

// every runs pass now and then every period until ctx ends.
func (e *appsEngine) every(ctx context.Context, period time.Duration, pass func()) {
	pass()
	t := time.NewTicker(period)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pass()
		}
	}
}

// retention is one run-folder retention pass (days 0 keeps every folder).
func (e *appsEngine) retention(ctx context.Context, st *store.Store, dataDir string, days int) {
	if days <= 0 {
		return
	}
	res, err := apps.SweepRetention(ctx, apps.RetentionConfig{Store: st, DataDir: dataDir, Days: days})
	if err != nil && ctx.Err() != nil {
		return // shutdown; the rest goes on the next start
	}
	if err != nil {
		e.logf("apps: run retention removed %d folder(s), then: %v", res.Folders, err)
	} else if res.Folders > 0 || res.Refused > 0 {
		e.logf("apps: run retention removed %d run folder(s) older than %s (%d row(s) with an id this build never makes left alone)", res.Folders, retentionDays(days), res.Refused)
	}
}

// Begin starts the stop and returns at once: the scheduler stops (no new
// run; the running ones are cancelled) and the background passes end. Safe
// to call more than once.
func (e *appsEngine) Begin() {
	if e == nil {
		return
	}
	e.once.Do(func() {
		if e.Sched == nil && e.cancel == nil {
			return // done is closed already
		}
		go func() {
			defer close(e.done)
			if e.Sched != nil {
				e.Sched.Stop()
			}
			if e.cancel != nil {
				e.cancel()
			}
			e.bg.Wait()
		}()
	})
}

// Wait waits up to bound for what Begin started, then closes the store. Past
// the bound the store stays open (a run may still write its end) and serve
// goes on; the next start ends what is left.
func (e *appsEngine) Wait(bound time.Duration) {
	if e == nil {
		return
	}
	select {
	case <-e.done:
	case <-time.After(bound):
		e.logf("apps: the engine did not stop within %s; its runs are ended at the next start", bound)
		return
	}
	if e.Store != nil {
		_ = e.Store.Close()
	}
}

// refusingRunner refuses every run before its claim (the scheduler records a
// skipped row with the reason).
type refusingRunner struct{ err error }

func (r refusingRunner) Run(context.Context, runner.Request) (store.Run, error) {
	return store.Run{}, fmt.Errorf("apps: step boxes cannot run: %w", r.err)
}
