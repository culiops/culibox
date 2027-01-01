package main

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/web"
)

// fakeAppsProjects is the project store as the apps engine reads it: a fixed
// set of projects, their named connections from the host list (as
// ProfileManager.GetWithBindings resolves them) and the delete guard it is
// given.
type fakeAppsProjects struct {
	mu       sync.Mutex
	projects map[string]config.AgentConfig
	conns    []config.AWSConnection
	clients  map[string]string // GitHub App to client id
	damaged  error             // the projects file cannot be read
	guard    func(string) error
}

// All comes in no order: what is made of it must not depend on one.
func (f *fakeAppsProjects) All() []config.AgentConfig {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Collect(maps.Values(f.projects))
}

func (f *fakeAppsProjects) GitHubAppClientIDs() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.clients)
}

func (f *fakeAppsProjects) ReadOnly(string) bool { return true }

func (f *fakeAppsProjects) ChangeGitHub(string, string, func(*config.GitHubBinding, []config.AgentConfig) (string, error)) (string, error) {
	return "", errors.New("these projects cannot be changed")
}

func (f *fakeAppsProjects) set(p config.AgentConfig) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.projects[p.Name] = p
}

func (f *fakeAppsProjects) GetWithBindings(name string) (config.AgentConfig, config.Bindings, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.projects[name]
	if !ok {
		return config.AgentConfig{}, config.Bindings{}, false
	}
	bs := config.Bindings{AWS: p.AWS, GitHub: p.GitHub, EgressAllow: p.EgressAllow, EgressOpen: p.EgressOpen}
	for _, n := range p.AWSConnections {
		if c, ok := config.AWSConnByName(f.conns, n); ok {
			bs.AWSConns = append(bs.AWSConns, c)
		}
	}
	return p, bs, true
}

func (f *fakeAppsProjects) Unreadable() error { return f.damaged }

func (f *fakeAppsProjects) SetDeleteGuard(g func(string) error) {
	f.mu.Lock()
	f.guard = g
	f.mu.Unlock()
}

func testAck() *awsprobe.Ack {
	return &awsprobe.Ack{State: awsprobe.GateNotReadOnly, Caller: "arn:aws:sts::210987654321:assumed-role/Admin/me", Refused: []string{"s3:putobject"}, At: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
}

// N1 (slice D): the adapter sets AWSConn.AccountID exactly as the runner's
// grant check reads it (runner.ConnAccount): the role ARN's account for
// assume_role, the source profile's sso_account_id (host AWS files) for
// sso_direct. Any other derivation makes every AWS step refused, because the
// grant compares the two. FullAccessAck is the Credentials ack's digest, and
// only on sso_direct (D4).
func TestAppsProjectAccountIDLikeTheRunner(t *testing.T) {
	awsCfg := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(awsCfg, []byte("[profile sso-p]\nsso_account_id = 210987654321\nsso_role_name = ReadOnly\nsso_start_url = https://example.awsapps.com/start\nsso_region = us-east-1\nregion = us-east-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", awsCfg)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "none"))
	ack := testAck()
	pj := &fakeAppsProjects{
		projects: map[string]config.AgentConfig{"proj": {Name: "proj", Account: "work", AWSConnections: []string{"main", "sso", "sso-acked", "gone"}}},
		conns: []config.AWSConnection{
			{Name: "main", AWSBinding: config.AWSBinding{SourceProfile: "p", RoleARN: "arn:aws:iam::123456789012:role/agentbox-agent", Region: "us-east-1"}},
			{Name: "sso", AWSBinding: config.AWSBinding{SourceProfile: "sso-p", Region: "eu-west-1", Mode: config.AWSModeSSODirect}},
			{Name: "sso-acked", AWSBinding: config.AWSBinding{SourceProfile: "sso-p", Region: "eu-west-1", Mode: config.AWSModeSSODirect}, FullAccessAck: ack},
			// An ack on an assume_role connection is not the sso_direct full-access one.
			{Name: "role-acked", AWSBinding: config.AWSBinding{SourceProfile: "p", RoleARN: "arn:aws:iam::111122223333:role/x", Region: "us-east-1"}, FullAccessAck: ack},
		},
	}
	p, err := appsProject(pj, "", func(string) error { return nil })("proj")
	if err != nil {
		t.Fatal(err)
	}
	want := []needs.AWSConn{
		{Name: "main", Kind: needs.KindAssumeRole, AccountID: "123456789012", Region: "us-east-1", Identity: "arn:aws:iam::123456789012:role/agentbox-agent"},
		{Name: "sso", Kind: needs.KindSSODirect, AccountID: "210987654321", Region: "eu-west-1", Identity: "AWSReservedSSO_ReadOnly"},
		{Name: "sso-acked", Kind: needs.KindSSODirect, AccountID: "210987654321", Region: "eu-west-1", Identity: "AWSReservedSSO_ReadOnly", FullAccessAck: ack.Digest()},
	}
	if !slices.Equal(p.AWSConnections, want) {
		t.Fatalf("connections:\n got %+v\nwant %+v", p.AWSConnections, want)
	}
	pj.projects["proj"] = config.AgentConfig{Name: "proj", AWSConnections: []string{"role-acked"}}
	p, err = appsProject(pj, "", func(string) error { return nil })("proj")
	if err != nil || len(p.AWSConnections) != 1 || p.AWSConnections[0].FullAccessAck != "" || p.AWSConnections[0].AccountID != "111122223333" {
		t.Fatalf("assume_role with an ack: %+v, %v", p.AWSConnections, err)
	}
	// The same derivation the grant uses: they agree on every connection.
	for _, c := range pj.conns {
		got := appsNeedsConn(c).AccountID
		if live, err := runner.ConnAccount(c); err != nil || live != got {
			t.Errorf("%s: adapter %q, runner %q (%v)", c.Name, got, live, err)
		}
		if appsNeedsConn(c).AccountUnknown {
			t.Errorf("%s: account read, but marked unknown", c.Name)
		}
	}
	// E5 fix round 1, Minor 1: an sso_direct account that cannot be read is
	// marked so (needs makes it an unmet with its own words), not left as an
	// empty account.
	unread := config.AWSConnection{Name: "sso-gone", AWSBinding: config.AWSBinding{SourceProfile: "no-such-profile", Region: "eu-west-1", Mode: config.AWSModeSSODirect}}
	if n := appsNeedsConn(unread); !n.AccountUnknown || n.AccountID != "" || n.Identity != "" {
		t.Fatalf("unreadable sso_direct account: %+v", n)
	}
	// An assume_role account comes from CuliBox's own role ARN, not the AWS
	// config: one that names none is not "check the AWS config".
	noAccount := config.AWSConnection{Name: "role-x", AWSBinding: config.AWSBinding{SourceProfile: "p", RoleARN: "arn:aws:iam:::role/x", Region: "us-east-1"}}
	if n := appsNeedsConn(noAccount); n.AccountUnknown || n.AccountID != "" {
		t.Fatalf("assume_role without an account: %+v", n)
	}
}

// R13: the egress ceiling is the proxy's own rule (policyFor): an unbound
// project or one with egress_open is open; otherwise the allowlist is
// egress.Effective of its bindings. A legacy inline aws binding is not a
// connection. Account and the headless token come from the project and the
// launcher.
func TestAppsProjectCeilingAndAccount(t *testing.T) {
	pj := &fakeAppsProjects{
		projects: map[string]config.AgentConfig{
			"open":   {Name: "open", Account: "work"},
			"bound":  {Name: "bound", AWSConnections: []string{"main"}, EgressAllow: []string{"api.example.com"}},
			"opened": {Name: "opened", AWSConnections: []string{"main"}, EgressOpen: true},
			"inline": {Name: "inline", AWS: &config.AWSBinding{SourceProfile: "p", RoleARN: "arn:aws:iam::123456789012:role/x", Region: "us-east-1", EgressAllow: []string{"inline.example.com"}}},
		},
		conns: []config.AWSConnection{{Name: "main", AWSBinding: config.AWSBinding{SourceProfile: "p", RoleARN: "arn:aws:iam::123456789012:role/x", Region: "us-east-1", EgressAllow: []string{"conn.example.com"}}}},
	}
	tokens := map[string]bool{"open": true}
	project := appsProject(pj, "", func(name string) error {
		if tokens[name] {
			return nil
		}
		return errors.New("no token")
	})
	p, err := project("open")
	if err != nil || !p.EffectiveEgress.Open || p.Account != "work" || !p.AccountHasToken || len(p.AWSConnections) != 0 {
		t.Fatalf("unbound: %+v, %v", p, err)
	}
	p, err = project("bound")
	_, boundBs, _ := pj.GetWithBindings("bound")
	wantAllow := egress.Effective(boundBs)
	if err != nil || p.EffectiveEgress.Open || !slices.Equal(p.EffectiveEgress.Allow, wantAllow) || p.AccountHasToken {
		t.Fatalf("bound: %+v, %v (want allow %v)", p, err, wantAllow)
	}
	if !slices.Contains(p.EffectiveEgress.Allow, "api.example.com") || !slices.Contains(p.EffectiveEgress.Allow, "conn.example.com") {
		t.Errorf("bound allow %v lacks the project's or the connection's hosts", p.EffectiveEgress.Allow)
	}
	if p, err = project("opened"); err != nil || !p.EffectiveEgress.Open {
		t.Fatalf("egress_open: %+v, %v", p, err)
	}
	p, err = project("inline")
	if err != nil || len(p.AWSConnections) != 0 || p.EffectiveEgress.Open || !slices.Contains(p.EffectiveEgress.Allow, "inline.example.com") {
		t.Fatalf("inline binding: %+v, %v", p, err)
	}
	// No launcher: no token.
	if p, _ := appsProject(pj, "", nil)("open"); p.AccountHasToken {
		t.Error("a nil headless check counts as a token")
	}
}

// A project that is gone (a config seed removed, a deleted project) is
// apps.ErrNoProject for the Service and the runner alike, and the broker's
// connection reader refuses it too.
func TestAppsProjectMissing(t *testing.T) {
	pj := &fakeAppsProjects{projects: map[string]config.AgentConfig{"proj": {Name: "proj", AWSConnections: []string{"main"}}},
		conns: []config.AWSConnection{{Name: "main", AWSBinding: config.AWSBinding{SourceProfile: "p", RoleARN: "arn:aws:iam::123456789012:role/x", Region: "us-east-1"}}}}
	if _, err := appsProject(pj, "", nil)("gone"); !errors.Is(err, apps.ErrNoProject) {
		t.Fatalf("project: %v", err)
	}
	if _, err := appsConns(pj)("gone"); !errors.Is(err, apps.ErrNoProject) {
		t.Fatalf("conns: %v", err)
	}
	cs, err := appsConns(pj)("proj")
	if err != nil || len(cs) != 1 || cs[0].Name != "main" {
		t.Fatalf("conns of proj: %+v, %v", cs, err)
	}
}

// The step box runs on the box layer's own docker, image, caps and trust
// bundle, and its folders live under the same state root the broker serves
// from: on macOS the symlink-resolved VM root, not the data dir as typed, or
// every AWS step is refused (its broker mounts would not lie under the
// root).
func TestAppsStepOptionsFromTheBoxLayer(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "data")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	ca := writeTestCA(t, "Corp Root", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	cfg := config.Config{DockerBin: "/bin/sh", ColimaBin: "/bin/sh", BoxImage: "img:pinned", BoxPidsLimit: 300, BoxTmpSize: "2g", BoxCPUs: 1.5, ExtraCACerts: []string{ca}, BoxMemory: "3g"}
	l, err := newBoxLayer(cfg, link, link, "darwin", &fakeColima{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if l.stateRoot == link {
		t.Fatalf("the darwin state root is not resolved: %s", l.stateRoot)
	}
	// The image the layer probes with, whatever the config says.
	l.image = "img:layer"
	o := appsStepOptions(l, nil, cfg)
	if o.DataDir != l.stateRoot {
		t.Errorf("DataDir = %q, want the broker's state root %q", o.DataDir, l.stateRoot)
	}
	if o.Image != l.image {
		t.Errorf("Image = %q, want the image stepVerify probes with (%q)", o.Image, l.image)
	}
	if o.DockerBin != l.dockerBin || !slices.Equal(o.DockerArgs, l.dockerArgs) || len(o.DockerArgs) == 0 {
		t.Errorf("docker = %q %v, want %q %v", o.DockerBin, o.DockerArgs, l.dockerBin, l.dockerArgs)
	}
	if o.Instance != cfg.BoxInstance() || o.PidsLimit != 300 || o.TmpSize != "2g" || o.CPUs != 1.5 {
		t.Errorf("caps: %+v", o)
	}
	ctx := context.Background()
	if o.MemoryCap == nil || o.Runtime == nil || o.CABundle == nil {
		t.Fatalf("box manager hooks missing: memory %v runtime %v ca %v", o.MemoryCap != nil, o.Runtime != nil, o.CABundle != nil)
	}
	gm, gerr := o.MemoryCap(ctx)
	wm, werr := l.boxes.MemoryCap(ctx)
	if gm != wm || (gerr == nil) != (werr == nil) || gm != "3g" {
		t.Errorf("MemoryCap = %q, %v; box layer %q, %v", gm, gerr, wm, werr)
	}
	if o.Runtime() != l.boxes.Runtime() {
		t.Errorf("Runtime = %q, box layer %q", o.Runtime(), l.boxes.Runtime())
	}
	// With extra CAs configured the box layer's bundle needs the image (no
	// docker here), so both fail the same way; an "off" bundle would be "", nil.
	gc, gerr := o.CABundle(ctx)
	wc, werr := l.boxes.CABundle(ctx)
	if gc != wc || gerr == nil || werr == nil || gerr.Error() != werr.Error() {
		t.Errorf("CABundle = %q, %v; box layer %q, %v", gc, gerr, wc, werr)
	}
}

// Every step box passes the session containment check (layer.stepVerify)
// before it joins the egress network: the runner's egress seam is wired with
// it. Without the egress service there is no seam, and every step is refused.
func TestAppsEgressRunsTheStepCheck(t *testing.T) {
	l, svc, _ := recheckBox(t, "darwin")
	probes := 0
	l.egressProbe = func(ctx context.Context, _ *egress.Proxy, name string, _ egress.ProbeTarget, exec egress.ExecInput) error {
		probes++
		if !strings.HasPrefix(name, stepCheckBase+"-recheck-") {
			t.Errorf("probe principal %q is not a step check container", name)
		}
		return errors.New("probe refused")
	}
	eg := appsEgress(l, svc)
	if eg == nil {
		t.Fatal("no egress seam with a running egress service")
	}
	err := eg.Verify(context.Background(), "ab-step-0123456789abcdef")
	if probes != 1 {
		t.Fatalf("the step check ran %d probes, want 1 (err %v)", probes, err)
	}
	if err == nil || !strings.Contains(err.Error(), "probe refused") {
		t.Fatalf("Verify = %v, want the probe's refusal", err)
	}
	if appsEgress(l, nil) != nil || appsEgress(nil, svc) != nil {
		t.Error("a seam without an egress service or a box layer")
	}
}

// The broker seam exists only with a running broker; without it every AWS
// step is refused (need_unmet), never run without credentials fences.
func TestAppsBrokerOnlyWithTheBroker(t *testing.T) {
	pj := &fakeAppsProjects{projects: map[string]config.AgentConfig{}}
	if appsBroker(nil, pj, false) != nil {
		t.Fatal("a broker seam without a broker")
	}
	b := broker.New([]byte("0123456789abcdef0123456789abcdef"), func(string) (broker.SessionView, bool) { return broker.SessionView{}, false }, nil, nil)
	if appsBroker(&brokerService{Hooks: broker.Hooks{B: b, StateRoot: t.TempDir()}}, pj, false) == nil {
		t.Fatal("no broker seam with a running broker")
	}
}

// appsTestDeps is a full set of engine dependencies without a box layer,
// egress or broker, the fixture catalog and one project "proj".
func appsTestDeps(t *testing.T) (appsDeps, *fakeAppsProjects, *recAudit) {
	t.Helper()
	pj := &fakeAppsProjects{
		projects: map[string]config.AgentConfig{"proj": {Name: "proj", AWSConnections: []string{"main"}}},
		conns:    []config.AWSConnection{{Name: "main", AWSBinding: config.AWSBinding{SourceProfile: "p", RoleARN: "arn:aws:iam::123456789012:role/x", Region: "us-east-1", EgressAllow: []string{"ce.us-east-1.amazonaws.com", "sts.us-east-1.amazonaws.com"}}}},
	}
	au := &recAudit{}
	return appsDeps{
		cfg:      config.Config{},
		dataDir:  t.TempDir(),
		projects: pj,
		headless: func(string) error { return nil },
		auth:     fakeHeadless{},
		audit:    au,
		catalog:  catalog.New(os.DirFS("../../internal/apps/catalog/testdata")),
		logf:     t.Logf,
	}, pj, au
}

// fakeHeadless is the launcher's headless capability with a token.
type fakeHeadless struct{}

func (fakeHeadless) HeadlessAuth(string) ([]string, error) {
	return []string{"CLAUDE_CODE_OAUTH_TOKEN=x"}, nil
}

// recAudit records audit rows.
type recAudit struct {
	mu   sync.Mutex
	rows []broker.CredEvent
}

func (r *recAudit) RecordCred(e broker.CredEvent) error {
	r.mu.Lock()
	r.rows = append(r.rows, e)
	r.mu.Unlock()
	return nil
}

func (r *recAudit) actions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, e := range r.rows {
		out = append(out, e.Action)
	}
	return out
}

func enableFixture(t *testing.T, svc *apps.Service) store.Instance {
	t.Helper()
	return enableFixtureIn(t, svc, "proj")
}

// enableFixtureIn turns the fixture app on in project.
func enableFixtureIn(t *testing.T, svc *apps.Service, project string) store.Instance {
	t.Helper()
	res, err := svc.Preview(project, "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	in, err := svc.Enable(project, "fixture", nil, nil, res.NeedsHash, "web")
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// approveFixture approves the instance's trial for its confirmed needs hash
// (E5), so a run that is not a trial passes the claim. It writes past the
// service, so the scheduler's first Tick can undo it on what it read before:
// Reconcile waits for that Tick, and then the approval is looked at again.
func approveFixture(t *testing.T, eng *appsEngine, in store.Instance) store.Instance {
	t.Helper()
	for range 3 {
		if done, err := eng.Store.ApproveTrial(in.ID, in.Version, in.NeedsHash, "0123456789abcdef", "web", "CuliBox", time.Now()); err != nil || !done {
			t.Fatalf("ApproveTrial: %v, %v", done, err)
		}
		if err := eng.Svc.Reconcile(); err != nil {
			t.Fatal(err)
		}
		if r, err := eng.Svc.Request(in.ID); err == nil && r.State == permission.Approved {
			got, err := eng.Store.GetInstance(in.ID)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
	}
	t.Fatal("the approval did not stay")
	return in
}

// The scheduler is wired with the engine's store, runner, catalog and audit,
// the E5 approval gate, and the new-month resume: without Resume a
// budget_ceiling pause never clears.
func TestAppsScheduleConfig(t *testing.T) {
	d, _, au := appsTestDeps(t)
	eng := startApps(d)
	t.Cleanup(func() { eng.Begin(); eng.Wait(5 * time.Second) })
	if eng.Svc == nil || eng.Sched == nil || eng.Store == nil {
		t.Fatalf("engine: %+v", eng)
	}
	in := enableFixture(t, eng.Svc)
	cfg := appsScheduleConfig(eng.Store, eng.runner, eng.Svc, d)
	if cfg.Store == nil || cfg.Runner == nil || cfg.Audit == nil || cfg.App == nil {
		t.Fatalf("scheduler config: %+v", cfg)
	}
	if a, ok := cfg.App("fixture"); !ok || a.Name != "fixture" {
		t.Fatalf("App(fixture) = %v, %v", a, ok)
	}
	if cfg.Gate == nil || cfg.Live == nil || cfg.Tick == nil || cfg.BeforeTrial == nil {
		t.Fatal("no gate, tick or trial hook")
	}
	// E5: a new instance is in trial; approved for its hash, the gate opens.
	// The live half reads the project without the headless token: the hash
	// it works out must still be the one Enable stored with the token read
	// (deps' headless says the account has one).
	if lv := cfg.Live(in); lv.Hash != in.NeedsHash || lv.Hold != "" {
		t.Fatalf("live %+v; want the confirmed hash %q", lv, in.NeedsHash)
	}
	if ok, why := cfg.Gate(in, cfg.Live(in)); ok || why != apps.ReasonWaitingApproval {
		t.Fatalf("gate of a new instance = %v %q; want closed, waiting for the trial", ok, why)
	}
	approved := approveFixture(t, eng, in)
	if ok, why := cfg.Gate(approved, cfg.Live(approved)); !ok {
		t.Fatalf("gate of an approved instance closed: %s", why)
	}
	var ref *schedule.Refused
	if err := eng.Sched.RunNow(in.ID, "web"); errors.As(err, &ref) && ref.Reason == apps.ReasonWaitingApproval {
		t.Fatalf("the engine's scheduler refused an approved Run now: %v", err)
	}
	// A ceiling pause from an earlier month ends on the resume.
	if err := eng.Store.SetPaused(in.ID, apps.PausedBudgetCeiling, "monthly limit reached"); err != nil {
		t.Fatal(err)
	}
	paused, _ := eng.Store.GetInstance(in.ID)
	if cfg.Resume == nil {
		t.Fatal("no new-month resume: a budget_ceiling pause would never clear")
	}
	after, err := cfg.Resume(paused, time.Now())
	if err != nil || after.Paused != "" {
		t.Fatalf("Resume = %+v, %v; want the pause cleared", after, err)
	}
	if !slices.Contains(au.actions(), apps.ActionResumed) {
		t.Errorf("audit %v lacks %s", au.actions(), apps.ActionResumed)
	}
}

// E4: the scheduler checks the sign-in ahead of a slot. The lead time is the
// apps_sign_in_lead_hours setting (0 turns it off), the connections are the
// ones the instance's confirmed choices bind, read from the live project (a
// connection since removed is not one), and the renew is set. The renew itself
// is an AWS call and is never made here.
func TestAppsScheduleConfigSignIn(t *testing.T) {
	d, pj, _ := appsTestDeps(t)
	six := 6
	d.cfg.AppsSignInLeadHours = &six
	eng := startApps(d)
	t.Cleanup(func() { eng.Begin(); eng.Wait(5 * time.Second) })
	in := enableFixture(t, eng.Svc)
	cfg := appsScheduleConfig(eng.Store, eng.runner, eng.Svc, d)
	if cfg.SignInLead != 6*time.Hour {
		t.Fatalf("SignInLead = %v, want the setting (6h)", cfg.SignInLead)
	}
	if cfg.SignInConns == nil || cfg.SignInRenew == nil {
		t.Fatalf("sign-in seams: conns %v renew %v", cfg.SignInConns != nil, cfg.SignInRenew != nil)
	}
	// A second connection added to the project since is not one the app uses.
	pj.mu.Lock()
	pj.conns = append(pj.conns, config.AWSConnection{Name: "extra", AWSBinding: config.AWSBinding{SourceProfile: "q", RoleARN: "arn:aws:iam::210987654321:role/x", Region: "us-east-1"}})
	pj.projects["proj"] = config.AgentConfig{Name: "proj", AWSConnections: []string{"main", "extra"}}
	pj.mu.Unlock()
	got, err := cfg.SignInConns(in)
	if err != nil || len(got) != 1 || got[0].Name != "main" || got[0].SourceProfile != "p" {
		t.Fatalf("SignInConns = %+v, %v; want the project's connection main", got, err)
	}
	// Off: the setting 0.
	zero := 0
	d.cfg.AppsSignInLeadHours = &zero
	if off := appsScheduleConfig(eng.Store, eng.runner, eng.Svc, d); off.SignInLead >= 0 {
		t.Fatalf("lead 0 = %v; want negative (off)", off.SignInLead)
	}
	// The default is 12 hours.
	d.cfg.AppsSignInLeadHours = nil
	if def := appsScheduleConfig(eng.Store, eng.runner, eng.Svc, d); def.SignInLead != 12*time.Hour {
		t.Fatalf("default lead = %v", def.SignInLead)
	}
	// A project that is gone is apps.ErrNoProject, which the pre-check skips quietly.
	pj.mu.Lock()
	delete(pj.projects, "proj")
	pj.mu.Unlock()
	if _, err := cfg.SignInConns(in); !errors.Is(err, apps.ErrNoProject) {
		t.Fatalf("SignInConns with the project gone: %v; want ErrNoProject", err)
	}
}

// With no box layer, egress or broker the engine still starts (the console
// keeps working); the runner has no egress and no broker seam, so every step
// is refused need_unmet and nothing reaches docker unfenced.
func TestStartAppsWithoutDependencies(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	parts := appsWiring(d)
	if parts.run.Egress != nil || parts.run.Broker != nil {
		t.Fatalf("seams without services: egress %v broker %v", parts.run.Egress, parts.run.Broker)
	}
	if parts.run.Project == nil || parts.run.Auth == nil || parts.run.App == nil || parts.run.Audit == nil || parts.run.DataDir != d.dataDir {
		t.Fatalf("runner config: %+v", parts.run)
	}
	if parts.svc.Project == nil || parts.svc.Audit == nil || parts.svc.DataDir != d.dataDir || parts.svc.Catalog != d.catalog {
		t.Fatalf("service config: %+v", parts.svc)
	}
	eng := startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	if eng.Svc == nil || eng.Sched == nil {
		t.Fatalf("engine did not start: %+v", eng)
	}
	// No box layer: every run is refused before its claim, with the reason
	// (the scheduler records it on the slot's row); nothing is run.
	in := enableFixture(t, eng.Svc)
	row, err := eng.runner.Run(context.Background(), runner.Request{InstanceID: in.ID, Trigger: "now"})
	if !errors.Is(err, errNoBoxLayer) || row.ID != "" {
		t.Fatalf("Run without a box layer = %+v, %v", row, err)
	}
	// The app's card shows these words: they say what to do.
	if u := (*runner.Unready)(nil); !errors.As(err, &u) {
		t.Errorf("no words for a person: %#v", err)
	}
	if s := err.Error(); !strings.HasPrefix(s, "apps run in boxes") || !strings.Contains(s, "culibox doctor") {
		t.Errorf("the card would say %q", s)
	}
}

// Boot: runs a stopped CuliBox left running are ended failed/crash before the
// scheduler starts (a running row would block every new claim); the project
// delete guard is installed; the run retention sweep runs at start.
func TestStartAppsBoot(t *testing.T) {
	d, pj, _ := appsTestDeps(t)
	// A first start makes the store and an instance with two runs.
	eng := startApps(d)
	in := approveFixture(t, eng, enableFixture(t, eng.Svc))
	old := time.Now().AddDate(0, 0, -200)
	for _, r := range []store.Run{
		{ID: "aaaaaaaaaaaaaaa1", InstanceID: in.ID, Trigger: "schedule", State: store.StateRunning, AppVersion: "1.0.0", NeedsHash: in.NeedsHash, CreatedAt: time.Now(), StartedAt: time.Now()},
		{ID: "aaaaaaaaaaaaaaa2", InstanceID: in.ID, Trigger: "schedule", State: store.StateSucceeded, AppVersion: "1.0.0", CreatedAt: old, StartedAt: old, EndedAt: old},
	} {
		if err := eng.Store.InsertRun(r); err != nil {
			t.Fatal(err)
		}
	}
	// Its paid step was running when CuliBox stopped (killed, or the 5 s
	// shutdown bound ran out): the next start charges its whole cap (R14,
	// slice E review I1).
	stepAt := time.Now()
	if err := eng.Store.InsertStep(store.Step{RunID: "aaaaaaaaaaaaaaa1", Step: "collect", Attempt: 1, State: store.StateRunning, StartedAt: stepAt,
		PaidCaps: &store.PaidCaps{Sources: []store.PaidCap{{Source: "ce", Cap: 50, USDPerRequest: 0.01}}}}); err != nil {
		t.Fatal(err)
	}
	oldDir := filepath.Join(d.dataDir, "apps", in.ID, "runs", "aaaaaaaaaaaaaaa2")
	if err := os.MkdirAll(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	eng.Begin()
	eng.Wait(5 * time.Second)

	pj.SetDeleteGuard(nil)
	eng = startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	r, err := eng.Store.GetRun("aaaaaaaaaaaaaaa1")
	if err != nil || r.State != store.StateFailed || r.Class != store.ClassCrash {
		t.Fatalf("orphaned run: %+v, %v; want failed/crash", r, err)
	}
	if usd, err := eng.Store.MonthUSD(in.ID, stepAt.Format("2006-01")); err != nil || usd < 0.4999 || usd > 0.5001 {
		t.Fatalf("month total after the boot = %v, %v; want the orphaned step's whole cap 0.50", usd, err)
	}
	if pj.guard == nil {
		t.Fatal("no project delete guard")
	}
	if err := pj.guard("proj"); !errors.Is(err, apps.ErrProjectHasApps) {
		t.Fatalf("guard(proj) = %v", err)
	}
	if err := pj.guard("other"); err != nil {
		t.Fatalf("guard(other) = %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Lstat(oldDir); errors.Is(err, os.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the retention sweep did not remove a 200-day-old run folder at start")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// An apps store that cannot be opened leaves no engine, and the delete guard
// refuses every project delete with the reason (fail closed: whether a project
// has apps cannot be read). A store from a newer CuliBox is opened read-only:
// the guard still reads it, and nothing runs.
func TestStartAppsStoreProblems(t *testing.T) {
	d, pj, _ := appsTestDeps(t)
	if err := os.MkdirAll(filepath.Join(d.dataDir, "apps", "apps.db"), 0o700); err != nil { // a folder where the file belongs
		t.Fatal(err)
	}
	eng := startApps(d)
	if eng.Svc != nil || eng.Sched != nil {
		t.Fatalf("an engine on a broken store: %+v", eng)
	}
	eng.Begin()
	eng.Wait(time.Second)
	if pj.guard == nil {
		t.Fatal("no guard")
	}
	// The refusal names the fix: the file to check, and the restart. It never
	// says to move the store aside: the next start would then sweep every
	// instance folder as one with no row.
	db := filepath.Join(d.dataDir, "apps", "apps.db")
	guardFix := "Check that " + db + " is a file CuliBox can read and write; if the error says it lacks columns, stop CuliBox and move it aside with its -wal and -shm files. Then restart CuliBox"
	if err := pj.guard("proj"); err == nil || !strings.Contains(err.Error(), guardFix) {
		t.Fatalf("guard = %v, want a refusal naming the file to check", err)
	}

	// Slice E re-review N2: a store an earlier build made (a column is
	// missing) gets the same refusal, which covers its fix too.
	d3, pj3, _ := appsTestDeps(t)
	eng3 := startApps(d3)
	eng3.Begin()
	eng3.Wait(5 * time.Second)
	db3 := filepath.Join(d3.dataDir, "apps", "apps.db")
	dropAppsColumn(t, db3, "steps", "paid_caps")
	pj3.SetDeleteGuard(nil)
	eng3 = startApps(d3)
	eng3.Begin()
	eng3.Wait(time.Second)
	if eng3.Svc != nil {
		t.Fatal("an engine on a store missing a column")
	}
	if err := pj3.guard("proj"); err == nil || !strings.Contains(err.Error(), "lacks steps.paid_caps") ||
		!strings.Contains(err.Error(), "Check that "+db3+" is a file CuliBox can read and write; if the error says it lacks columns, stop CuliBox and move it aside") {
		t.Fatalf("guard on a store missing a column = %v", err)
	}

	d2, pj2, _ := appsTestDeps(t)
	eng2 := startApps(d2)
	enableFixture(t, eng2.Svc)
	eng2.Begin()
	eng2.Wait(5 * time.Second)
	bumpAppsSchema(t, filepath.Join(d2.dataDir, "apps", "apps.db"))
	eng2 = startApps(d2)
	defer func() { eng2.Begin(); eng2.Wait(time.Second) }()
	if eng2.Svc == nil || eng2.Sched != nil {
		t.Fatalf("newer store: svc %v sched %v; want reads only", eng2.Svc != nil, eng2.Sched != nil)
	}
	if err := pj2.guard("proj"); !errors.Is(err, apps.ErrProjectHasApps) {
		t.Fatalf("guard on the read-only store = %v", err)
	}
}

// Final review C M1: the crash sweep of Open sessions (their boxes and open-*
// copies) needs no store, so a store that cannot be opened, or one a newer
// CuliBox made, does not leave the box a crash left running with the account
// token in its environment.
func TestStartAppsSweepsOpenSessionsWhenTheStoreIsBroken(t *testing.T) {
	for _, c := range []string{"unreadable", "newer"} {
		t.Run(c, func(t *testing.T) {
			d, _, _ := appsTestDeps(t)
			l, fc, fd := darwinLayer(t, false)
			fc.running = true
			d.layer = l
			d.dataDir = l.dataDir
			db := filepath.Join(d.dataDir, "apps", "apps.db")
			if c == "unreadable" {
				if err := os.MkdirAll(db, 0o700); err != nil { // a folder where the file belongs
					t.Fatal(err)
				}
			} else {
				eng := startApps(d)
				eng.Begin()
				eng.Wait(5 * time.Second)
				bumpAppsSchema(t, db)
			}
			_, dir, err := stepbox.NewOpenFolder(l.stateRoot)
			if err != nil {
				t.Fatal(err)
			}
			mkdirAll(t, filepath.Join(dir, "conv"), filepath.Join(dir, "home"))
			eng := startApps(d)
			defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
			if present(dir) {
				t.Errorf("the open folder %s is left with a store that cannot run", dir)
			}
			if !strings.Contains(fd.log(), "label="+stepbox.LabelOpen) {
				t.Errorf("no Open session box listing:\n%s", fd.log())
			}
		})
	}
}

// TestAppsStopsBeforeBoxLayer: the apps engine stops before the services its
// steps use. Its stop starts right after BeginShutdown, so no new step box
// starts during the egress drain and the drain does not wait for step
// tunnels; it is waited for (bounded) after the other background jobs and
// before egress (RemoveStep needs the proxy) and the broker (EndStep needs the
// broker). There is no box layer stop step: egress and broker are what a
// step's cleanup needs (R19).
func TestAppsStopsBeforeBoxLayer(t *testing.T) {
	var steps []string
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	awaitShutdown(stop, shutdownSteps{
		BeginShutdown: func() { steps = append(steps, "begin") },
		StopApps:      func() { steps = append(steps, "apps-stop") },
		DrainEgress:   func(context.Context) { steps = append(steps, "drain") },
		DetachAll:     func() int { steps = append(steps, "detach"); return 0 },
		StopAnalytics: func() {},
		StopLibrary:   func() { steps = append(steps, "library") },
		WaitApps:      func() { steps = append(steps, "apps-wait") },
		StopEgress:    func(context.Context) { steps = append(steps, "egress") },
		StopBroker:    func(context.Context) { steps = append(steps, "broker") },
		ShutdownHTTP:  func(context.Context) error { steps = append(steps, "http"); return nil },
	}, func(string, ...any) {})
	if got := strings.Join(steps, ","); got != "begin,apps-stop,drain,detach,library,apps-wait,egress,broker,http" {
		t.Errorf("steps = %s", got)
	}
}

// The broker order pin on its own: with no egress, the apps wait still comes
// before the broker stops.
func TestAwaitShutdown_WaitsForAppsBeforeTheBroker(t *testing.T) {
	var steps []string
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	awaitShutdown(stop, shutdownSteps{
		DetachAll:     func() int { return 0 },
		StopAnalytics: func() {},
		StopApps:      func() { steps = append(steps, "apps-stop") },
		WaitApps:      func() { steps = append(steps, "apps-wait") },
		StopBroker:    func(context.Context) { steps = append(steps, "broker") },
		ShutdownHTTP:  func(context.Context) error { steps = append(steps, "http"); return nil },
	}, func(string, ...any) {})
	if got := strings.Join(steps, ","); got != "apps-stop,apps-wait,broker,http" {
		t.Errorf("steps = %s", got)
	}
}

// The engine's stop: Begin returns at once, Wait is bounded and closes the
// store only once the scheduler and the background passes have returned.
func TestAppsEngineStop(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	eng := startApps(d)
	start := time.Now()
	eng.Begin()
	if time.Since(start) > time.Second {
		t.Fatal("Begin blocks")
	}
	eng.Wait(5 * time.Second)
	if _, err := eng.Store.ListInstances(); err == nil {
		t.Fatal("the store is still open after Wait")
	}
	// Twice is harmless; a nil engine too.
	eng.Begin()
	eng.Wait(time.Second)
	var none *appsEngine
	none.Begin()
	none.Wait(time.Second)
}

// dropAppsColumn removes a column from the apps store at path, as a store an
// earlier build made lacks it.
func dropAppsColumn(t *testing.T, path, table, col string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`ALTER TABLE ` + table + ` DROP COLUMN ` + col); err != nil {
		t.Fatal(err)
	}
}

// Slice E re-review doubt 2: an orphaned paid step whose caps cannot be read
// pauses only its instance at the next start, with an app_paused row; the
// run still ends.
func TestStartAppsAuditsAnUnreadableCapsPause(t *testing.T) {
	d, _, au := appsTestDeps(t)
	eng := startApps(d)
	in := approveFixture(t, eng, enableFixture(t, eng.Svc))
	if err := eng.Store.InsertRun(store.Run{ID: "aaaaaaaaaaaaaaa1", InstanceID: in.ID, Trigger: "schedule", State: store.StateRunning,
		AppVersion: in.Version, NeedsHash: in.NeedsHash}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Store.InsertStep(store.Step{RunID: "aaaaaaaaaaaaaaa1", Step: "collect", Attempt: 1, State: store.StateRunning,
		PaidCaps: &store.PaidCaps{Sources: []store.PaidCap{{Source: "ce", Cap: 5, USDPerRequest: 0.01}}}}); err != nil {
		t.Fatal(err)
	}
	eng.Begin()
	eng.Wait(5 * time.Second)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(d.dataDir, "apps", "apps.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE steps SET paid_caps = '{bad' WHERE run_id = 'aaaaaaaaaaaaaaa1'`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	eng = startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	if r, _ := eng.Store.GetRun("aaaaaaaaaaaaaaa1"); r.State != store.StateFailed {
		t.Fatalf("run %+v not ended", r)
	}
	got, _ := eng.Store.GetInstance(in.ID)
	if got.Paused != apps.PausedNeedReconfirm || got.PauseReason != store.ReasonPaidCapsUnreadable {
		t.Fatalf("paused %q %q", got.Paused, got.PauseReason)
	}
	au.mu.Lock()
	defer au.mu.Unlock()
	found := false
	for _, e := range au.rows {
		if e.Action == apps.ActionPaused && e.Name == "proj/fixture" && e.Detail == store.ReasonPaidCapsUnreadable {
			found = true
		}
	}
	if !found {
		t.Fatalf("no app_paused row: %+v", au.rows)
	}
}

// Slice E round 3: unreadable caps on an instance that was paused already
// pause nothing, but are logged and audited (app_paid_uncounted), so the
// uncounted spend is on record when that pause ends by itself.
func TestStartAppsRecordsUncountedSpendOfAPausedApp(t *testing.T) {
	d, _, au := appsTestDeps(t)
	logs := &logRec{}
	d.logf = logs.logf
	eng := startApps(d)
	in := approveFixture(t, eng, enableFixture(t, eng.Svc))
	if err := eng.Store.InsertRun(store.Run{ID: "aaaaaaaaaaaaaaa1", InstanceID: in.ID, Trigger: "schedule", State: store.StateRunning,
		AppVersion: in.Version, NeedsHash: in.NeedsHash}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Store.InsertStep(store.Step{RunID: "aaaaaaaaaaaaaaa1", Step: "collect", Attempt: 1, State: store.StateRunning,
		PaidCaps: &store.PaidCaps{Sources: []store.PaidCap{{Source: "ce", Cap: 5, USDPerRequest: 0.01}}}}); err != nil {
		t.Fatal(err)
	}
	eng.Store.SetPaused(in.ID, apps.PausedBudgetCeiling, "limit")
	eng.Begin()
	eng.Wait(5 * time.Second)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(d.dataDir, "apps", "apps.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE steps SET paid_caps = '{bad' WHERE run_id = 'aaaaaaaaaaaaaaa1'`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	eng = startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	if got, _ := eng.Store.GetInstance(in.ID); got.Paused != apps.PausedBudgetCeiling {
		t.Fatalf("paused %q, want the earlier budget_ceiling kept", got.Paused)
	}
	if rows := au.rowsOf(apps.ActionPaidUncounted); len(rows) != 1 || !strings.Contains(rows[0], "paused already (budget_ceiling)") {
		t.Fatalf("app_paid_uncounted rows %v", rows)
	}
	if !logs.has(in.ID+": a paid step cut off when CuliBox stopped had limits that could not be read") ||
		!logs.has("is not counted (the app was paused already)") || logs.has("no longer in apps.db") {
		t.Fatalf("not logged as paused already:\n%s", strings.Join(logs.lines, "\n"))
	}
}

// A store an older CuliBox used knows the app and its approval, but no approval
// record: the start makes it, before the first slot. One that is there stays,
// also when it ended.
func TestStartAppsFollowsAnOlderStore(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	eng := startApps(d)
	in := approveFixture(t, eng, enableFixture(t, eng.Svc))
	restart := func(stmt string) permission.Request {
		t.Helper()
		eng.Begin()
		eng.Wait(5 * time.Second)
		db, err := sql.Open("sqlite", "file:"+filepath.Join(d.dataDir, "apps", "apps.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
		db.Close()
		eng = startApps(d)
		r, err := eng.Svc.Request(in.ID)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := restart(`DELETE FROM permission_requests`)
	if r.State != permission.Approved || r.NeedsHash != in.NeedsHash || r.TrialRun != in.ApprovedTrialRun || r.EndsAt.IsZero() {
		t.Errorf("record %+v; want one approved with an end", r)
	}
	if got := restart(`UPDATE permission_requests SET state = 'ended'`); got.ID != r.ID || got.State != permission.Ended {
		t.Errorf("record %+v; want the ended one", got)
	}
	eng.Begin()
	eng.Wait(5 * time.Second)
}

// Slice E round 4: an unreadable cut-off step whose app instance row is gone
// is logged as such, not as "paused already", and writes no row.
func TestStartAppsLogsUncountedSpendOfAGoneInstance(t *testing.T) {
	d, _, au := appsTestDeps(t)
	logs := &logRec{}
	d.logf = logs.logf
	eng := startApps(d)
	in := approveFixture(t, eng, enableFixture(t, eng.Svc))
	if err := eng.Store.InsertRun(store.Run{ID: "aaaaaaaaaaaaaaa1", InstanceID: in.ID, Trigger: "schedule", State: store.StateRunning,
		AppVersion: in.Version, NeedsHash: in.NeedsHash}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Store.InsertStep(store.Step{RunID: "aaaaaaaaaaaaaaa1", Step: "collect", Attempt: 1, State: store.StateRunning,
		PaidCaps: &store.PaidCaps{Sources: []store.PaidCap{{Source: "ce", Cap: 5, USDPerRequest: 0.01}}}}); err != nil {
		t.Fatal(err)
	}
	eng.Begin()
	eng.Wait(5 * time.Second)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(d.dataDir, "apps", "apps.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`UPDATE steps SET paid_caps = '{bad' WHERE run_id = 'aaaaaaaaaaaaaaa1'`, `DELETE FROM instances WHERE id = '` + in.ID + `'`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	eng = startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	if rows := au.rowsOf(apps.ActionPaidUncounted); len(rows) != 0 {
		t.Fatalf("app_paid_uncounted rows %v; want none for a gone instance", rows)
	}
	if logs.has("paused already") || logs.has("could not be written") {
		t.Fatalf("logged as paused already or as a write failure:\n%s", strings.Join(logs.lines, "\n"))
	}
	if !logs.has(in.ID + ": a paid step cut off when CuliBox stopped had limits that could not be read from apps.db, so what it spent is not counted; the app instance is no longer in apps.db, so there is no app to pause or record it on") {
		t.Fatalf("not logged:\n%s", strings.Join(logs.lines, "\n"))
	}
}

// bumpAppsSchema makes the apps store at path look like a newer CuliBox's.
func bumpAppsSchema(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
}

// fakeTickers hands startApps tickers the test fires, and records the period
// each was asked for.
type fakeTickers struct {
	mu      sync.Mutex
	periods []time.Duration
	chans   []chan time.Time
}

func (f *fakeTickers) new(d time.Duration) (<-chan time.Time, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := make(chan time.Time)
	f.periods, f.chans = append(f.periods, d), append(f.chans, c)
	return c, func() {}
}

// asked waits until n tickers were made (each after its pass at start).
func (f *fakeTickers) asked(t *testing.T, n int) []time.Duration {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.mu.Lock()
		got := slices.Clone(f.periods)
		f.mu.Unlock()
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("tickers made: %v, want %d", got, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The run retention runs at start and then once a day: a run folder that ages
// past the retention while CuliBox runs goes at the next daily pass.
func TestAppsRetentionRunsDaily(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	ft := &fakeTickers{}
	d.ticker = ft.new
	eng := startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	// No box layer: the retention is the only periodic pass.
	if got := ft.asked(t, 1); !slices.Equal(got, []time.Duration{24 * time.Hour}) {
		t.Fatalf("periodic passes every %v, want the retention once a day", got)
	}
	// The start pass is done (its ticker is made after it); a folder that is
	// old now goes at the next tick.
	in := enableFixture(t, eng.Svc)
	old := time.Now().AddDate(0, 0, -200)
	if err := eng.Store.InsertRun(store.Run{ID: "aaaaaaaaaaaaaaa3", InstanceID: in.ID, Trigger: "schedule", State: store.StateSucceeded,
		AppVersion: "1.0.0", CreatedAt: old, StartedAt: old, EndedAt: old}); err != nil {
		t.Fatal(err)
	}
	oldDir := filepath.Join(d.dataDir, "apps", in.ID, "runs", "aaaaaaaaaaaaaaa3")
	if err := os.MkdirAll(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ft.chans[0] <- time.Now()
	deadline := time.Now().Add(5 * time.Second)
	for present(oldDir) {
		if time.Now().After(deadline) {
			t.Fatal("the daily retention pass did not remove a 200-day-old run folder")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// countRunner counts the runs it is asked for and refuses each before its
// claim.
type countRunner struct{ n *atomic.Int32 }

func (c countRunner) Run(context.Context, runner.Request) (store.Run, error) {
	c.n.Add(1)
	return store.Run{}, errors.New("refused")
}

// When Begin returns, no run starts any more: a Run now asked for right
// after it is refused and nothing reaches the runner. (Begin used to stop the
// scheduler in a goroutine, so a dispatch could start a run in between.)
func TestAppsEngineBeginStopsRunsAtOnce(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	base := startApps(d)
	defer func() { base.Begin(); base.Wait(5 * time.Second) }()
	in := enableFixture(t, base.Svc)
	var n atomic.Int32
	for i := range 20 {
		e := &appsEngine{logf: t.Logf, done: make(chan struct{}),
			Sched: schedule.New(appsScheduleConfig(base.Store, countRunner{&n}, base.Svc, d))}
		_, e.cancel = context.WithCancel(context.Background())
		e.Begin()
		var ref *schedule.Refused
		if err := e.Sched.RunNow(in.ID, "web"); !errors.As(err, &ref) {
			t.Fatalf("try %d: Run now right after Begin = %v, want refused", i, err)
		}
		e.Wait(5 * time.Second)
	}
	if got := n.Load(); got != 0 {
		t.Fatalf("%d run(s) reached the runner after Begin returned", got)
	}
}

// Slice F1: the web API gets the engine's handles, the one project adapter,
// the VM-off mark, the step credential rows and the SSO names. An engine
// whose store did not open gives the API no service, so every apps endpoint
// answers "apps unavailable".
func TestAppsWebFromTheEngine(t *testing.T) {
	d, pj, _ := appsTestDeps(t)
	mints := func(string, []string, int) ([]broker.Row, error) { return nil, nil }
	eng := startApps(d)
	defer func() { eng.Begin(); eng.Wait(5 * time.Second) }()
	w := appsWeb(eng, mints)
	if w.Svc != eng.Svc || w.Sched != eng.Sched || w.Store != eng.Store || w.DataDir != d.dataDir ||
		w.Audit == nil || w.Project == nil || w.VMOffByHand == nil || w.StepMints == nil || w.SSOConns == nil {
		t.Fatalf("web engine %+v", w)
	}
	if w.Projects != web.AppsProjects(pj) || w.ReposElsewhere == nil {
		t.Fatalf("the projects of the GitHub presses: %v", w.Projects)
	}
	if w.VMOffByHand(context.Background()) {
		t.Fatal("VM off by hand without a box layer")
	}
	if _, err := w.Project("proj"); err != nil {
		t.Fatalf("project adapter: %v", err)
	}
	if _, err := w.Project("gone"); !errors.Is(err, apps.ErrNoProject) {
		t.Fatalf("missing project: %v", err)
	}
	// SSO: an sso_direct connection is one; an assume_role one whose source
	// profile is not an SSO one is not.
	pj.mu.Lock()
	pj.conns = append(pj.conns, config.AWSConnection{Name: "sso", AWSBinding: config.AWSBinding{SourceProfile: "sso-p", Region: "eu-west-1", Mode: config.AWSModeSSODirect}})
	pj.projects["proj"] = config.AgentConfig{Name: "proj", AWSConnections: []string{"main", "sso"}}
	pj.mu.Unlock()
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "none"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "none"))
	if got := w.SSOConns(context.Background(), "proj", []string{"main", "sso", "nope"}); !slices.Equal(got, []string{"sso"}) {
		t.Fatalf("SSO connections %v", got)
	}

	d2, _, _ := appsTestDeps(t)
	if err := os.MkdirAll(filepath.Join(d2.dataDir, "apps", "apps.db"), 0o700); err != nil {
		t.Fatal(err)
	}
	broken := startApps(d2)
	broken.Begin()
	broken.Wait(time.Second)
	if w := appsWeb(broken, mints); w.Svc != nil || w.Store != nil || w.Sched != nil {
		t.Fatalf("web engine on a broken store %+v", w)
	}
}

// F1 review m5: the card's sign-in reads run on the request's context, so a
// browser that went away stops them; each is still bounded by its timeout.
func TestAppsSSOConnsUseTheRequestContext(t *testing.T) {
	type key struct{}
	conns := func(string) ([]config.AWSConnection, error) {
		return []config.AWSConnection{{Name: "main", AWSBinding: config.AWSBinding{SourceProfile: "p", Region: "eu-west-1"}}}, nil
	}
	var got []any
	var bounded []bool
	signIn := func(ctx context.Context, c config.AWSConnection, _ time.Time) broker.SignIn {
		got = append(got, ctx.Value(key{}))
		_, ok := ctx.Deadline()
		bounded = append(bounded, ok)
		return broker.SignIn{State: broker.SignedIn}
	}
	ctx := context.WithValue(context.Background(), key{}, "request")
	if out := appsSSOConns(conns, signIn)(ctx, "proj", []string{"main"}); !slices.Equal(out, []string{"main"}) {
		t.Fatalf("SSO connections %v", out)
	}
	if len(got) != 1 || got[0] != "request" || !bounded[0] {
		t.Fatalf("sign-in read on %v (deadline %v); want the request's context with a timeout", got, bounded)
	}
}
