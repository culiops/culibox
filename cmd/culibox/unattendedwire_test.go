package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
	profilestore "github.com/culiops/culibox/internal/store"
	"github.com/culiops/culibox/internal/unattended"
	"github.com/culiops/culibox/internal/unattended/rafake"
	"github.com/culiops/culibox/internal/web"
)

const (
	unattendedAcct  = "123456789012"
	unattendedIAM   = "arn:aws:iam::" + unattendedAcct + ":"
	unattendedWrite = "x-write"
)

// unattendedAWS is one AWS account: what the applied file made, and a write role.
type unattendedAWS struct {
	mu       sync.Mutex
	anchors  []unattended.TrustAnchor
	profiles []unattended.Profile
	trust    map[string]string
	policies map[string][]awsprobe.RolePolicy
}

func (a *unattendedAWS) apply(t *testing.T, text string) {
	t.Helper()
	f, err := rafake.ReadFile(text)
	if err != nil {
		t.Fatalf("%v: %q", err, text)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	arn := func(kind string) string {
		return "arn:aws:rolesanywhere:us-east-1:" + unattendedAcct + ":" + kind + "/00000000-0000-4000-8000-0000" + f.ID
	}
	name := "agentbox-apps-" + f.ID
	p := unattended.Profile{ARN: arn("profile"), Name: name, Enabled: true, Seconds: 900}
	a.anchors = []unattended.TrustAnchor{{ARN: arn("trust-anchor"), Name: name, Bundle: f.CertPEM, Enabled: true}}
	a.trust, a.policies = map[string]string{}, map[string][]awsprobe.RolePolicy{unattendedWrite: nil}
	for _, r := range f.Roles {
		role := unattendedIAM + "role/" + r.Name
		p.Roles = append(p.Roles, role)
		if a.trust[role], err = f.Trust(a.anchors[0].ARN, r.App); err != nil {
			t.Fatal(err)
		}
		a.policies[r.Name] = []awsprobe.RolePolicy{{Doc: r.Policy}}
	}
	if f.WriteRole != unattendedWrite {
		t.Fatalf("the file guards the write role %q", f.WriteRole)
	}
	a.policies[f.WriteRole] = []awsprobe.RolePolicy{{ARN: f.WritePolicyARN, Doc: f.WritePolicy}}
	a.profiles = []unattended.Profile{p}
}

func (a *unattendedAWS) TrustAnchors(context.Context) ([]unattended.TrustAnchor, error) {
	return a.anchors, nil
}

func (a *unattendedAWS) TrustAnchor(_ context.Context, arn string) (unattended.TrustAnchor, error) {
	for _, x := range a.anchors {
		if x.ARN == arn {
			return x, nil
		}
	}
	return unattended.TrustAnchor{}, unattended.ErrNotFound
}

func (a *unattendedAWS) Profiles(context.Context) ([]unattended.Profile, error) {
	return a.profiles, nil
}

func (a *unattendedAWS) Role(_ context.Context, name string) (unattended.Role, error) {
	if trust, ok := a.trust[unattendedIAM+"role/"+name]; ok {
		return unattended.Role{ARN: unattendedIAM + "role/" + name, Trust: trust}, nil
	}
	return unattended.Role{}, unattended.ErrNotFound
}

func (a *unattendedAWS) RolePolicies(_ context.Context, name string) ([]awsprobe.RolePolicy, error) {
	if p, ok := a.policies[name]; ok {
		return p, nil
	}
	return nil, unattended.ErrNotFound
}

func (a *unattendedAWS) ManagedPolicyDoc(context.Context, string) (string, error) {
	return "", unattended.ErrNotFound
}

func (a *unattendedAWS) Bounded(context.Context, string) (bool, error) {
	return false, unattended.ErrNotFound
}

func (a *unattendedAWS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	s := &rafake.Service{Region: "us-east-1", Anchors: map[string]rafake.Anchor{}, Profiles: map[string]rafake.Profile{}, Roles: a.trust}
	for _, x := range a.anchors {
		s.Anchors[x.ARN] = rafake.Anchor{CertPEM: x.Bundle}
	}
	for _, p := range a.profiles {
		s.Profiles[p.ARN] = rafake.Profile{Roles: p.Roles, Seconds: p.Seconds}
	}
	a.mu.Unlock()
	s.ServeHTTP(w, r)
}

// unattendedLog is the real audit log. after is called once a row is written.
type unattendedLog struct {
	*lazyAudit
	hook func(what string)
}

func (l *unattendedLog) RecordCred(e broker.CredEvent) error {
	err := l.lazyAudit.RecordCred(e)
	l.hook(e.Action)
	return err
}

func (l *unattendedLog) WriteCredentialValid(account string, now time.Time) (bool, error) {
	l.hook("window asked")
	return l.lazyAudit.WriteCredentialValid(account, now)
}

type unattendedKeysHook struct {
	unattended.Keys
	hook func(what string)
}

func (k unattendedKeysHook) Delete(id string) error {
	k.hook("before delete")
	err := k.Keys.Delete(id)
	k.hook("after delete")
	return err
}

// hookedProjects calls read after every read of a project, on the reader's own
// goroutine: the apps service reads them with its lock held.
type hookedProjects struct {
	*fakeAppsProjects
	read func()
}

func (p *hookedProjects) GetWithBindings(name string) (config.AgentConfig, config.Bindings, bool) {
	a, b, ok := p.fakeAppsProjects.GetWithBindings(name)
	p.read()
	return a, b, ok
}

// unattendedRig is one CuliBox with the real apps service, in front of a fake
// account. proj is approved, shop is in trial, and the approval of old ended.
type unattendedRig struct {
	t    *testing.T
	d    unattendedDeps
	ad   appsDeps
	pj   *hookedProjects
	aws  *unattendedAWS
	wire *unattendedWire
	eng  *appsEngine
	hook atomic.Pointer[func(what string)] // called where something was just written, or is about to be
}

func (g *unattendedRig) at(f func(what string)) { g.hook.Store(&f) }

var unattendedProjects = []string{"proj", "shop", "old"}

func newUnattendedRig(t *testing.T) *unattendedRig {
	t.Helper()
	g := &unattendedRig{t: t, aws: &unattendedAWS{}}
	g.at(func(string) {})
	ad, pj, _ := appsTestDeps(t)
	pj.conns[0].Elevate = &config.AWSElevate{RoleARN: unattendedIAM + "role/" + unattendedWrite}
	for _, p := range unattendedProjects {
		pj.projects[p] = config.AgentConfig{Name: p, AWSConnections: []string{"main"}}
	}
	g.pj = &hookedProjects{pj, func() { (*g.hook.Load())("project read") }}
	hook := func(what string) { (*g.hook.Load())(what) }
	log := &unattendedLog{&lazyAudit{path: filepath.Join(ad.dataDir, "audit.db")}, hook}
	t.Cleanup(func() { log.Close() })
	srv := httptest.NewServer(g.aws)
	t.Cleanup(srv.Close)
	ad.projects, ad.audit = g.pj, log
	g.ad = ad
	g.d = unattendedDeps{cfg: config.Config{AppsUnattended: true}, dataDir: ad.dataDir, audit: log,
		conns:  func() []config.AWSConnection { return pj.conns },
		keys:   unattendedKeysHook{unattended.NewFileKeys(ad.dataDir), hook},
		reader: func(context.Context, config.AWSConnection) (unattended.AccountReader, error) { return g.aws, nil },
		client: unattended.Client{HTTP: srv.Client(), Endpoint: srv.URL},
		caller: func(_ context.Context, _ config.AWSConnection, s unattended.Session) (string, error) {
			return strings.Replace(strings.Replace(s.RoleARN, ":iam:", ":sts:", 1), ":role/", ":assumed-role/", 1) + "/" + s.Serial, nil
		}}
	g.start()
	old := enableFixtureIn(t, g.eng.Svc, "old")
	approveFixture(t, g.eng, old)
	if err := g.eng.Svc.Tick(time.Now().Add(100 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	enableFixtureIn(t, g.eng.Svc, "shop")
	approveFixture(t, g.eng, enableFixtureIn(t, g.eng.Svc, "proj"))
	g.want("before", "own")
	return g
}

// start is a start of CuliBox: the real one.
func (g *unattendedRig) start() {
	g.t.Helper()
	g.stop()
	g.wire = startUnattended(g.d)
	g.ad.unattended = g.wire
	g.eng = startApps(g.ad)
	if g.eng.Svc == nil {
		g.t.Fatal("no apps service")
	}
	g.t.Cleanup(g.stop)
}

func (g *unattendedRig) stop() {
	if g.eng != nil {
		g.eng.Begin()
		g.eng.Wait(5 * time.Second)
		g.eng = nil
	}
}

// startBare is a start without the scheduler, so that every call of a hook is
// from the press under test.
func (g *unattendedRig) startBare() {
	g.t.Helper()
	g.stop()
	st, err := store.Open(filepath.Join(g.ad.dataDir, "apps", "apps.db"))
	if err != nil {
		g.t.Fatal(err)
	}
	g.wire = startUnattended(g.d)
	g.ad.unattended = g.wire
	parts := appsWiring(g.ad)
	parts.svc.Store = st
	g.eng = &appsEngine{Store: st, Svc: apps.New(parts.svc), logf: g.t.Logf, done: make(chan struct{}), deps: g.ad}
	close(g.eng.done)
	g.wire.use(g.eng.Svc, g.ad.projects)
}

type unattendedRecord struct {
	id       string
	state    permission.State
	ends     time.Time
	target   permission.Target
	instance store.Instance
}

func (g *unattendedRig) record(project string) unattendedRecord {
	g.t.Helper()
	list, err := g.eng.Store.ListInstances()
	if err != nil {
		g.t.Fatal(err)
	}
	in := list[slices.IndexFunc(list, func(in store.Instance) bool { return in.Project == project })]
	r, err := g.eng.Svc.Request(in.ID)
	if err != nil || len(r.Power.Targets) != 1 {
		g.t.Fatalf("%s: %v, %+v", project, err, r)
	}
	return unattendedRecord{r.ID, r.State, r.EndsAt, r.Power.Targets[0], in}
}

// want checks all three apps: how their records say they sign in ("own" or
// "role"), that what they were stays, and that both signers agree with it.
func (g *unattendedRig) want(when, sign string) {
	g.t.Helper()
	cfg := appsScheduleConfig(g.eng.Store, g.eng.runner, g.eng.Svc, g.ad)
	if err := g.eng.Svc.Tick(time.Now()); err != nil {
		g.t.Errorf("%s: %v", when, err)
	}
	for project, state := range map[string]permission.State{"proj": permission.Approved, "shop": permission.Trial, "old": permission.Ended} {
		r := g.record(project)
		if project == "old" {
			// Nobody approved it again, so it may not run, however it signs in. (The
			// service pauses it for a confirm while that is another way, and once that
			// is over a start of CuliBox puts it in trial.)
			if ok, _ := cfg.Gate(r.instance, cfg.Live(r.instance)); ok || r.state == permission.Approved || r.target.NarrowedBy == permission.PremadeRole {
				g.t.Errorf("%s: the ended approval is %s (%+v)", when, r.state, r.target)
			}
			continue
		}
		if r.state != state || r.instance.Paused != "" {
			g.t.Errorf("%s: %s is %s, paused %q; want %s", when, project, r.state, r.instance.Paused, state)
		}
		got := "own"
		if r.target.NarrowedBy == permission.PremadeRole {
			got = "role"
			if role, err := g.wire.Role(r.target, "fixture"); err != nil || role.RoleARN != r.target.Identity {
				g.t.Errorf("%s: %s: a step gets %+v, %v", when, project, role, err)
			}
		}
		if got != sign {
			g.t.Errorf("%s: %s signs in with its %s, want %s (%+v)", when, project, got, sign, r.target)
		}
		if ok, why := cfg.Gate(r.instance, cfg.Live(r.instance)); ok != (project == "proj") {
			g.t.Errorf("%s: %s may run: %v, %q", when, project, ok, why)
		}
	}
}

func (g *unattendedRig) phase() unattended.Phase {
	g.t.Helper()
	v, err := g.wire.View("main")
	if err != nil {
		g.t.Fatal(err)
	}
	return v.Phase
}

// connect gives a project the connection, or takes it away.
func (g *unattendedRig) connect(project string, yes bool) {
	g.pj.mu.Lock()
	defer g.pj.mu.Unlock()
	p := g.pj.projects[project]
	if p.AWSConnections = nil; yes {
		p.AWSConnections = []string{"main"}
	}
	g.pj.projects[project] = p
}

// ready is set up, applied and checked: the digest to turn on with.
func (g *unattendedRig) ready() string {
	g.t.Helper()
	v, err := g.wire.Start("main", "web")
	if err != nil {
		g.t.Fatal(err)
	}
	g.aws.apply(g.t, v.File)
	r, err := g.wire.Check(g.t.Context(), "main", "")
	if err != nil || !r.OK {
		g.t.Fatalf("%v, %+v", err, r.Steps)
	}
	return r.Digest
}

func (g *unattendedRig) keys() int {
	files, _ := filepath.Glob(filepath.Join(g.ad.dataDir, "unattended", "*", "ca.pem"))
	return len(files)
}

// The whole way on the real apps service: what each app was stays, only how it
// signs in changes, and the end comes when it would have come.
func TestUnattendedWholeWay(t *testing.T) {
	g := newUnattendedRig(t)
	was, ended := g.record("proj"), g.record("old")
	digest := g.ready()
	v, _ := g.wire.View("main")
	if len(v.Apps) != 3 || v.Apps[0].Project != "old" || !slices.Equal(v.Apps[0].Actions, []string{"ce:GetCostAndUsage", "ce:GetTags"}) {
		t.Errorf("the page lists %+v", v.Apps)
	}
	g.want("set up", "own")
	if err := g.wire.TurnOn(t.Context(), "main", digest, nil, "web"); err != nil {
		t.Fatal(err)
	}
	on := g.record("proj")
	if g.want("on", "role"); g.phase() != unattended.PhaseOn || !on.ends.Equal(was.ends) || on.id == was.id {
		t.Errorf("phase %s, the end %s was %s", g.phase(), on.ends, was.ends)
	}
	g.start()
	if g.want("on, started again", "role"); g.record("proj").id != on.id {
		t.Error("a start wrote new records")
	}
	if err := g.wire.TurnOff("main", "web"); err != nil {
		t.Fatal(err)
	}
	if old := g.record("old"); old.id != ended.id || old.state != permission.Ended {
		t.Errorf("the ended approval became %+v", old)
	}
	if g.want("off", "own"); g.phase() != unattended.PhaseOff || g.keys() != 0 || !g.record("proj").ends.Equal(was.ends) || g.record("proj").target.Identity != was.target.Identity {
		t.Errorf("phase %s, %d keys, %+v", g.phase(), g.keys(), g.record("proj"))
	}
}

// The minute's look at the approvals comes just after the state was changed and
// before the records are: it must not take them for a change nobody approved.
func TestUnattendedTickInBetween(t *testing.T) {
	g := newUnattendedRig(t)
	g.startBare()
	digest := g.ready()
	audited, ticks := false, 0
	g.at(func(what string) {
		audited = audited || what == unattended.ActionOn
		if audited && what == "window asked" && ticks == 0 {
			ticks++
			if err := errors.Join(g.eng.Svc.Tick(time.Now()), g.eng.Svc.Reconcile(), g.eng.Svc.BeforeTrial(g.record("shop").instance)); err != nil {
				t.Error(err)
			}
		}
	})
	if err := g.wire.TurnOn(t.Context(), "main", digest, nil, "web"); err != nil || ticks != 1 {
		t.Fatalf("%v, %d ticks", err, ticks)
	}
	g.want("on", "role")
}

type unattendedCrash struct{}

// crashAt runs f and stops CuliBox at a moment, as a power cut would: the rest of
// f never happens. Then the apps are looked at as they are, and CuliBox starts.
func (g *unattendedRig) crashAt(at func(what string) bool, f func()) {
	g.t.Helper()
	hit := false
	g.at(func(what string) {
		if !hit && at(what) {
			hit = true
			panic(unattendedCrash{})
		}
	})
	func() {
		defer func() {
			if r := recover(); r != nil && r != any(unattendedCrash{}) {
				panic(r)
			}
		}()
		f()
	}()
	g.at(func(string) {})
	if !hit {
		g.t.Fatal("it never came to that moment")
	}
	// The service of the next start may look at the approvals before Recover.
	g.startBare()
	if err := errors.Join(g.eng.Svc.Reconcile(), g.eng.Svc.Tick(time.Now())); err != nil {
		g.t.Error(err)
	}
	g.start()
}

func TestUnattendedCrash(t *testing.T) {
	at := func(name string) func() func(string) bool {
		return func() func(string) bool { return func(what string) bool { return what == name } }
	}
	// The first project read after a record's row: the records are written, and the
	// setup looks whether they name its roles.
	resigned := func() func(string) bool {
		rows := false
		return func(what string) bool {
			rows = rows || what == apps.ActionPermissionRenewed
			return rows && what == "project read"
		}
	}
	for name, c := range map[string]struct {
		on    bool // the press is Turn on
		at    func() func(string) bool
		phase unattended.Phase
		sign  string
	}{
		"on, audited":                  {true, at(unattended.ActionOn), unattended.PhaseWaiting, "own"},
		"on, before the records":       {true, at(apps.ActionPermissionRenewed), unattended.PhaseWaiting, "own"},
		"on, records written":          {true, resigned, unattended.PhaseOn, "role"},
		"off, before the records":      {false, at(apps.ActionPermissionRenewed), unattended.PhaseOff, "own"},
		"off, before the key is gone":  {false, at("before delete"), unattended.PhaseOff, "own"},
		"off, the key is gone":         {false, at("after delete"), unattended.PhaseOff, "own"},
		"off, all written and audited": {false, at(unattended.ActionOff), unattended.PhaseOff, "own"},
	} {
		t.Run(name, func(t *testing.T) {
			g := newUnattendedRig(t)
			was := g.record("proj")
			g.startBare()
			digest := g.ready()
			press := func() { _ = g.wire.TurnOn(context.Background(), "main", digest, nil, "web") }
			if !c.on {
				press()
				g.want("on", "role")
				press = func() { _ = g.wire.TurnOff("main", "web") }
			}
			g.crashAt(c.at(), press)
			g.want("after the start", c.sign)
			if g.phase() != c.phase || !g.record("proj").ends.Equal(was.ends) || (g.keys() == 0) != (c.phase == unattended.PhaseOff) {
				t.Errorf("phase %s with %d keys, want %s; the end %s was %s", g.phase(), g.keys(), c.phase, g.record("proj").ends, was.ends)
			}
		})
	}
}

// Turn on wrote a record and puts it back, because it left another app alone. A
// stop in the middle of that costs nobody an approval.
func TestUnattendedCrashWhileUndoing(t *testing.T) {
	g := newUnattendedRig(t)
	was := g.record("proj")
	g.startBare()
	digest := g.ready()
	g.connect("shop", false)
	rows := 0
	g.crashAt(func(what string) bool {
		if what == apps.ActionPermissionRenewed {
			rows++
		}
		if rows == 2 {
			g.connect("shop", true)
		}
		return rows == 2
	}, func() { _ = g.wire.TurnOn(context.Background(), "main", digest, nil, "web") })
	g.want("after the start", "own")
	if g.phase() != unattended.PhaseWaiting || !g.record("proj").ends.Equal(was.ends) {
		t.Errorf("phase %s, %+v", g.phase(), g.record("proj"))
	}
}

// An app that was first turned on while its connection runs without a sign-in
// never signed in as the person. Turn off says that it waits.
func TestUnattendedTurnOffNamesWhoIsLeft(t *testing.T) {
	g := newUnattendedRig(t)
	g.startBare()
	if err := g.wire.TurnOn(t.Context(), "main", g.ready(), nil, "web"); err != nil {
		t.Fatal(err)
	}
	g.pj.mu.Lock()
	g.pj.projects["late"] = config.AgentConfig{Name: "late", AWSConnections: []string{"main"}}
	g.pj.mu.Unlock()
	in := enableFixtureIn(t, g.eng.Svc, "late")
	if err := g.wire.TurnOff("main", "web"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		v, err := g.wire.View("main")
		if err != nil || v.Phase != unattended.PhaseOff || !strings.Contains(v.Note, "fixture in the project late") || strings.Contains(v.Note, "proj,") || strings.Contains(v.Note, "shop") {
			t.Errorf("%v, phase %s, %q", err, v.Phase, v.Note)
		}
		if err := g.eng.Svc.Tick(time.Now()); err != nil {
			t.Error(err)
		}
	}
	if got, err := g.eng.Store.GetInstance(in.ID); err != nil || got.Paused == "" {
		t.Errorf("%v, paused %q", err, got.Paused)
	}
}

// A damaged state is not known, and not a no: nothing is written over it, the
// gate is shut, and a mended state goes on as before.
func TestUnattendedDamagedState(t *testing.T) {
	g := newUnattendedRig(t)
	g.startBare()
	if err := g.wire.TurnOn(t.Context(), "main", g.ready(), nil, "web"); err != nil {
		t.Fatal(err)
	}
	was := g.record("proj")
	files, _ := filepath.Glob(filepath.Join(g.ad.dataDir, "unattended", "*", "state.json"))
	if len(files) != 1 {
		t.Fatal(files)
	}
	for _, mode := range []os.FileMode{0o644, 0o600} {
		if err := os.Chmod(files[0], mode); err != nil {
			t.Fatal(err)
		}
		g.start()
		for range 2 {
			if err := g.eng.Svc.Tick(time.Now()); err != nil {
				t.Error(err)
			}
		}
		err := g.wire.resign("main", "web", "why")
		r := g.record("proj")
		cfg := appsScheduleConfig(g.eng.Store, g.eng.runner, g.eng.Svc, g.ad)
		open, why := cfg.Gate(r.instance, cfg.Live(r.instance))
		if r.id != was.id || r.target.Identity != was.target.Identity || r.instance.Paused != "" {
			t.Errorf("%o: the record changed: %+v", mode, r)
		}
		if good := mode == 0o600; open != good || (err == nil) != good {
			t.Errorf("%o: the gate is open: %v, %q; resign: %v", mode, open, why, err)
		}
	}
}

// An app that lost the connection cannot run. It keeps nobody from turning off,
// and "on" is not said while its record is not of its own role.
func TestUnattendedAppWithoutTheConnection(t *testing.T) {
	g := newUnattendedRig(t)
	digest := g.ready()
	drop := func(yes bool) { g.connect("proj", !yes) }
	drop(true)
	if err := g.wire.TurnOn(t.Context(), "main", digest, nil, "web"); err == nil || !strings.Contains(err.Error(), "fixture in the project proj") || g.phase() != unattended.PhaseWaiting {
		t.Errorf("%v, phase %s", err, g.phase())
	}
	drop(false)
	g.want("the connection is back", "own")
	if err := g.wire.TurnOn(t.Context(), "main", digest, nil, "web"); err != nil {
		t.Fatal(err)
	}
	drop(true)
	if err := g.wire.TurnOff("main", "web"); err != nil || g.phase() != unattended.PhaseOff || g.keys() != 0 {
		t.Errorf("%v, phase %s, %d keys", err, g.phase(), g.keys())
	}
}

// A project that is gone stops neither the setup nor the weekly check of the
// connection that it used.
func TestUnattendedProjectGone(t *testing.T) {
	g := newUnattendedRig(t)
	g.startBare()
	g.pj.mu.Lock()
	delete(g.pj.projects, "shop") // in trial
	g.pj.mu.Unlock()
	if err := g.wire.TurnOn(t.Context(), "main", g.ready(), nil, "web"); err != nil {
		t.Fatal(err)
	}
	g.pj.mu.Lock()
	delete(g.pj.projects, "proj") // approved for its own role
	g.pj.mu.Unlock()
	later := time.Now().Add(8 * 24 * time.Hour)
	g.d.now = func() time.Time { return later }
	g.startBare()
	if err := g.wire.Recheck(t.Context()); err != nil {
		t.Error(err)
	}
	v, err := g.wire.View("main")
	if err != nil || v.Phase != unattended.PhaseOn || !v.CheckedAt.Equal(later) || !strings.Contains(v.AppsGone, "fixture in the project proj") || !strings.Contains(v.AppsGone, "project shop") || strings.Contains(v.AppsGone, "project old") {
		t.Errorf("%v, phase %s (%s), checked %s, %q", err, v.Phase, v.Broken, v.CheckedAt, v.AppsGone)
	}
	if err := g.wire.TurnOff("main", "web"); err != nil || g.phase() != unattended.PhaseOff || g.keys() != 0 {
		t.Errorf("%v, phase %s, %d keys", err, g.phase(), g.keys())
	}
}

// failingKeys is a Keychain that cannot be asked.
type failingKeys struct {
	unattended.Keys
	asked *int
}

func (k failingKeys) Any() (string, error) { *k.asked++; return "", errors.New("locked") }

// With the setting off, a Keychain that fails refuses no write window, unless
// something here says that apps ran without a sign-in: here, their records.
func TestUnattendedOffAsksNoKeychain(t *testing.T) {
	g := newUnattendedRig(t)
	asked := 0
	off := func(when string, needed bool) {
		t.Helper()
		g.d.cfg.AppsUnattended = false
		g.d.keys = failingKeys{g.d.keys, &asked}
		g.startBare()
		asked = 0
		if yes, why := g.wire.TrustNeeded("111122223333"); yes != needed || (asked > 0) != needed {
			t.Errorf("%s: %v, %q, asked %d times", when, yes, why, asked)
		}
	}
	keys := g.d.keys
	off("never used", false)
	g.d.keys, g.d.cfg.AppsUnattended = keys, true
	g.startBare()
	if err := g.wire.TurnOn(t.Context(), "main", g.ready(), nil, "web"); err != nil {
		t.Fatal(err)
	}
	g.stop()
	for _, left := range []string{"unattended", "unattended-used"} {
		if err := os.RemoveAll(filepath.Join(g.ad.dataDir, left)); err != nil {
			t.Fatal(err)
		}
	}
	off("only the records are left", true)
	g.d.keys, g.d.cfg.AppsUnattended = keys, true
	g.startBare()
	if yes, why := g.wire.TrustNeeded(unattendedAcct); !yes || !strings.Contains(why, "main") {
		t.Errorf("the setup is lost while it is on: %v, %q", yes, why)
	}
	if yes, why := g.wire.TrustNeeded("111122223333"); yes {
		t.Errorf("another account: %q", why)
	}
	// Without the apps store nobody can say what its records name.
	if err := os.WriteFile(filepath.Join(g.ad.dataDir, "unattended-used"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if yes, why := startUnattended(g.d).TrustNeeded("111122223333"); !yes || !strings.Contains(why, "apps store") {
		t.Errorf("no apps store: %v, %q", yes, why)
	}
}

// While the projects file cannot be read, a stored project is not known to be
// gone: nothing says so, nothing is approved or made smaller, and nobody loses an
// approval. This is the real project manager over a real file.
func TestUnattendedProjectsFileUnreadable(t *testing.T) {
	for name, c := range map[string]struct {
		text string
		gone bool
	}{
		"damaged":         {`{"version":`, false},
		"newer":           {`{"version": 999, "profiles": []}`, false},
		"readable, empty": {"", true}, // without a file: the projects are gone
	} {
		t.Run(name, func(t *testing.T) {
			g := newUnattendedRig(t)
			if err := g.wire.TurnOn(t.Context(), "main", g.ready(), nil, "web"); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "profiles.json")
			if c.text != "" {
				if err := os.WriteFile(path, []byte(c.text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ps, parseErr, err := profilestore.OpenOrReadOnly(path)
			if err != nil || (parseErr == nil) != c.gone {
				t.Fatal(parseErr, err)
			}
			// shop is in config.json too, and there without the connection: what the
			// person saved over it is not known.
			seeds := []config.AgentConfig{{Name: "shop", Bin: "bash"}}
			g.ad.projects = web.NewProfileManager(seeds, nil, config.RuntimeHost, nil, ps, func([]config.AgentConfig) {})
			g.start()
			if err := g.eng.Svc.Tick(time.Now()); err != nil {
				t.Errorf("the tick: %v", err)
			}
			v, err := g.wire.View("main")
			if err != nil {
				t.Fatal(err)
			}
			_, checkErr := g.wire.Check(t.Context(), "main", "")
			if c.gone {
				if !strings.Contains(v.AppsGone, "project proj") {
					t.Errorf("the case proves nothing: %+v", v)
				}
				return
			}
			if v.AppsGone != "" || !strings.Contains(v.AppsError, "the app fixture in the project") || !strings.Contains(v.AppsError, "projects file cannot be read") || v.File != "" || v.MayCheck {
				t.Errorf("gone %q, error %q, may check %v", v.AppsGone, v.AppsError, v.MayCheck)
			}
			if checkErr == nil {
				t.Error("a check offers a file without the apps")
			}
			for project, state := range map[string]permission.State{"proj": permission.Approved, "shop": permission.Trial} {
				if r := g.record(project); r.state != state || r.instance.Paused != "" || !r.instance.Enabled || r.target.NarrowedBy != permission.PremadeRole {
					t.Errorf("%s is %s, paused %q, %+v", project, r.state, r.instance.Paused, r.target)
				}
				for what, err := range map[string]error{
					"project":     second(appsProject(g.ad.projects, "", nil)(project)),
					"connections": second(appsConns(g.ad.projects)(project)),
				} {
					if err == nil || errors.Is(err, apps.ErrNoProject) {
						t.Errorf("%s of %s: %v", what, project, err)
					}
				}
			}
		})
	}
}

func second[T any](_ T, err error) error { return err }

// An app whose needs cannot be read is named, and never left out.
func TestUnattendedAppsUnreadable(t *testing.T) {
	g := newUnattendedRig(t)
	g.ready()
	// The project is there, and what the app confirmed is damaged.
	st, err := sql.Open("sqlite", filepath.Join(g.ad.dataDir, "apps", "apps.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Exec(`UPDATE instances SET confirmed_needs = '{' WHERE project = 'shop'`); err != nil {
		t.Fatal(err)
	}
	v, err := g.wire.View("main")
	if err != nil || !strings.Contains(v.AppsError, "fixture in the project shop") || v.File != "" {
		t.Errorf("%v, %+v", err, v)
	}
	if _, err := g.wire.Check(t.Context(), "main", ""); err == nil || !strings.Contains(err.Error(), "shop") {
		t.Errorf("%v", err)
	}
}

// No order of the presses, the minute's look and an app's own press may wait for
// each other for ever. The apps service is held while its signer and its project
// reader ask the setup, by all three of its questions.
func TestUnattendedLocks(t *testing.T) {
	g := newUnattendedRig(t)
	digest := g.ready()
	var asking sync.Map
	g.at(func(what string) {
		if what != "project read" {
			return
		}
		asking.Store("asked", true)
		if signs, err := g.wire.Signs("main"); err == nil && signs {
			t := g.wire.RoleFor("main", "fixture", []string{"ce:GetTags"}, nil)
			_, _ = g.wire.Role(t, "fixture")
		}
	})
	const rounds = 8
	work := []func(){
		func() { _ = g.wire.TurnOn(context.Background(), "main", digest, nil, "web") },
		func() { _ = g.wire.TurnOff("main", "web"); _, _ = g.wire.Start("main", "web") },
		func() { _ = g.wire.Recover() },
		func() { _ = g.wire.Recheck(context.Background()) },
		func() { _, _ = g.wire.View("main") },
		func() { _ = g.eng.Svc.Tick(time.Now()) },
		func() { _ = g.eng.Svc.Reconcile() },
		func() { _, _, _ = g.eng.Svc.PreviewPower("shop", "fixture", nil, nil) },
		func() { _, _ = g.eng.Svc.Preview("shop", "fixture", nil) },
		func() { _ = g.eng.Svc.Disable("old", "fixture", "web") },
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for _, f := range work {
			wg.Go(func() {
				for range rounds {
					f()
				}
			})
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(90 * time.Second):
		panic("the presses wait for each other") // with every goroutine's stack
	}
	if _, ok := asking.Load("asked"); !ok {
		t.Error("the setup was never asked from inside the service")
	}
}

// Serve takes a weekly look at AWS, from the engine's own passes.
func TestUnattendedRecheckRuns(t *testing.T) {
	g := newUnattendedRig(t)
	if err := g.wire.TurnOn(t.Context(), "main", g.ready(), nil, "web"); err != nil {
		t.Fatal(err)
	}
	g.stop()
	g.aws.mu.Lock()
	g.aws.profiles[0].Seconds = 3600
	g.aws.mu.Unlock()
	g.d.now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	g.start()
	for range 200 {
		if g.phase() == unattended.PhaseBroken {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	v, _ := g.wire.View("main")
	t.Errorf("nobody looked: %s", v.CheckLate)
}

// The setting decides, and its absence means off.
func TestUnattendedSetting(t *testing.T) {
	g := newUnattendedRig(t)
	g.d.cfg = config.Config{}
	g.start()
	if _, err := g.wire.Start("main", "web"); !errors.Is(err, unattended.ErrSettingOff) || g.keys() != 0 {
		t.Errorf("%v, %d keys", err, g.keys())
	}
	g.want("the setting is off", "own")
}

type plainMinter struct{}

func (plainMinter) Mint(context.Context, broker.MintInput) (broker.Creds, error) {
	return broker.Creds{AccessKeyID: "a", SecretAccessKey: "s", SessionToken: "t", Expiration: time.Now().Add(15 * time.Minute)}, nil
}

type unattendedDocs []awsprobe.RolePolicy

func (d unattendedDocs) RolePolicies(context.Context, string) ([]awsprobe.RolePolicy, error) {
	return d, nil
}

func (unattendedDocs) ManagedPolicyDoc(context.Context, string) (string, error) {
	return "", unattended.ErrNotFound
}

// olderGuardrail is the guardrail of docs/aws/agent-role from before it kept what
// lets the apps in.
func olderGuardrail(t *testing.T) unattendedDocs {
	raw, err := os.ReadFile("../../docs/aws/agent-role/guardrail.json.tftpl")
	if err != nil {
		t.Fatal(err)
	}
	const arn = unattendedIAM + "policy/agentbox-write-guardrail"
	optOut := regexp.MustCompile(`(?s)%\{ if allow_irreversible_deletes ~\}\n.*?%\{ else ~\}\n(.*?)%\{ endif ~\}\n`)
	text := strings.NewReplacer("${guardrail_arn}", arn, "${partition}", "aws", "${account}", unattendedAcct,
		"${boundary_arn}", unattendedIAM+"policy/agentbox-workload-boundary").Replace(optOut.ReplaceAllString(string(raw), "$1"))
	var doc struct {
		Version   string
		Statement []map[string]any
	}
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatal(err)
	}
	doc.Statement = slices.DeleteFunc(doc.Statement, func(s map[string]any) bool {
		return s["Sid"] == "CuliBoxAppTrustKept" || s["Sid"] == "CuliBoxAppRolesKept"
	})
	b, _ := json.Marshal(doc)
	return unattendedDocs{{ARN: arn, Doc: string(b)}}
}

// While an account has it on, a window on a write role that could change it is
// refused. Without that nothing keeps a session from letting itself in later.
func TestUnattendedGuardsWindows(t *testing.T) {
	g := newUnattendedRig(t)
	audit, err := broker.OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer audit.Close()
	view := broker.SessionView{Agent: "a", Nonce: "n", Boxed: true, Live: true, Exclusive: true, Box: "b", AWSConns: []config.AWSConnection{g.pj.conns[0]}}
	docs := olderGuardrail(t)
	restart := func() {
		b := broker.New(make([]byte, 32), func(string) (broker.SessionView, bool) { return view, true }, plainMinter{}, audit)
		b.SetPolicyReader(func(context.Context, aws.Credentials, string, string) (broker.PolicyDocsAPI, error) { return docs, nil })
		b.SetClaimCheck(func(string) error { return nil })
		g.d.broker = &brokerService{Hooks: broker.Hooks{B: b}, Minter: noMinter{}}
		g.start()
	}
	grant := func() string {
		if _, err := g.d.broker.Hooks.B.Elevate("s", broker.ElevateRequest{Name: "main", Minutes: 30, Cred: broker.CredCookie}); err != nil {
			return err.Error()
		}
		return ""
	}
	restart()
	if why := grant(); why != "" {
		t.Fatalf("nothing is on, and the window is refused: %s", why)
	}
	restart()
	if err := g.wire.TurnOn(t.Context(), "main", g.ready(), nil, "web"); err != nil {
		t.Fatal(err)
	}
	if why := grant(); !strings.Contains(why, "lets apps run without a sign-in") {
		t.Errorf("on, and a role that can change it gets a window: %q", why)
	}
	restart()
	if why := grant(); !strings.Contains(why, "lets apps run without a sign-in") {
		t.Errorf("after a restart: %q", why)
	}
	if err := os.Chmod(filepath.Join(g.ad.dataDir, "unattended"), 0o755); err != nil {
		t.Fatal(err)
	}
	if why := grant(); !strings.Contains(why, "0700") || strings.Contains(why, "Apply") {
		t.Errorf("the folder has a wrong mode, and the refusal says %q", why)
	}
}

// A write credential that was handed out before a restart keeps the trust from
// being turned on, though its session is gone and the broker knows of no window.
func TestUnattendedWindowOpen(t *testing.T) {
	g := newUnattendedRig(t)
	digest := g.ready()
	g.d.now = time.Now
	if g.d.windowOpen(unattendedAcct) {
		t.Fatal("nothing was handed out")
	}
	log := g.d.audit.(*unattendedLog)
	if err := log.a.Record(broker.Row{Time: time.Now(), SessionID: "gone", RoleARN: unattendedIAM + "role/" + unattendedWrite, Elevated: true,
		Outcome: broker.OutcomeMinted, Expires: time.Now().Add(10 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	g.start()
	if err := g.wire.TurnOn(t.Context(), "main", digest, nil, "web"); !errors.Is(err, unattended.ErrWindowOpen) {
		t.Errorf("%v", err)
	}
	if g.d.windowOpen("111122223333") {
		t.Error("open in another account")
	}
	d := g.d
	d.audit = &lazyAudit{path: filepath.Join(t.TempDir(), "no", "such", "audit.db")}
	if !d.windowOpen(unattendedAcct) {
		t.Error("a log that cannot be read is taken for a no")
	}
}

func TestUnattendedRole(t *testing.T) {
	got := unattendedRole(&unattended.SignRole{Setup: "s", Connection: "c", AnchorARN: "a", ProfileARN: "p", RoleARN: "r", Region: "eu-west-1", App: "x"})
	if *got != (broker.UnattendedRole{Setup: "s", Connection: "c", AnchorARN: "a", ProfileARN: "p", RoleARN: "r", Region: "eu-west-1", App: "x"}) || unattendedRole(nil) != nil {
		t.Errorf("%+v", got)
	}
}

// Nobody signed in is an answer of the check, not a failure of the page.
func TestUnattendedAccountNeedsASignIn(t *testing.T) {
	conn := config.AWSConnection{Name: "main", AWSBinding: config.AWSBinding{SourceProfile: "p", RoleARN: unattendedIAM + "role/x", Region: "us-east-1"}}
	for _, b := range []*brokerService{{Minter: noMinter{}}, nil} {
		if _, err := (unattendedDeps{broker: b}).account(t.Context(), conn); err == nil || strings.Contains(err.Error(), "panic") {
			t.Errorf("%v", err)
		}
	}
}

// Without the apps store nothing can be listed or approved, and it says so.
func TestUnattendedWithoutTheStore(t *testing.T) {
	g := newUnattendedRig(t)
	w := startUnattended(g.d)
	v, err := w.View("main")
	if err != nil || !strings.Contains(v.AppsError, "apps store cannot be read") {
		t.Errorf("%v, %+v", err, v)
	}
	if err := w.resign("main", "web", ""); !errors.Is(err, errNoAppsStore) {
		t.Errorf("%v", err)
	}
	if fmt.Sprintf("%T", (*unattendedWire)(nil).signer(nil)) != fmt.Sprintf("%T", apps.ProjectSigner(nil)) {
		t.Error("no setup, and not the project's sign-in")
	}
}
