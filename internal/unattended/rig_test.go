package unattended

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/unattended/rafake"
)

const (
	rigRegion = "eu-west-1"
	iamARN    = "arn:aws:iam::" + tfTestAcct + ":"
	writeRole = iamARN + "role/agentbox-agent-write"
)

// account is one AWS account: what an applied file leaves in it, and whatever a
// test changes after.
type account struct {
	t        *testing.T
	mu       sync.Mutex
	region   string
	anchors  []TrustAnchor
	profiles []Profile
	trust    map[string]string                // role ARN -> trust policy
	policies map[string][]awsprobe.RolePolicy // role name -> its policies
	managed  map[string]string                // policy ARN -> document
	bounded  map[string]bool                  // policy ARN -> somebody carries it
	bounds   map[string]string                // role name -> its permissions boundary
	deny     map[string]error                 // what a read of this name answers
	made     int
}

func newAccount(t *testing.T) *account {
	return &account{t: t, region: rigRegion, trust: map[string]string{}, policies: map[string][]awsprobe.RolePolicy{},
		managed: map[string]string{}, bounded: map[string]bool{}, bounds: map[string]string{}, deny: map[string]error{}}
}

func (a *account) arn(kind string) string {
	a.made++
	return fmt.Sprintf("arn:aws:rolesanywhere:%s:%s:%s/00000000-0000-4000-8000-%012d", a.region, tfTestAcct, kind, a.made)
}

var (
	rigRoleRE = regexp.MustCompile(`(?s)"(agentbox-app-[^"]+)" = \{\s+app = "([^"]+)"\s+actions = \[(.*?)\]`)
	rigTextRE = regexp.MustCompile(`"([^"]+)"`)
)

// apply does what terraform apply does with the file: it reads the file's text
// and nothing of the code that made it. Applied again under the same id it
// changes the roles and keeps the anchor and the profile.
func (a *account) apply(file string) {
	a.t.Helper()
	id := regexp.MustCompile(`agentbox-apps-([0-9a-f]{8})`).FindStringSubmatch(file)
	from, to := strings.Index(file, "-----BEGIN"), strings.Index(file, "-----END CERTIFICATE-----")
	if id == nil || from < 0 || to < 0 {
		a.t.Fatalf("this is not the file:\n%s", file)
	}
	cert := ""
	for l := range strings.Lines(file[from:to] + "-----END CERTIFICATE-----\n") {
		cert += strings.TrimLeft(l, " ")
	}
	name := "agentbox-apps-" + id[1]
	a.mu.Lock()
	defer a.mu.Unlock()
	if !slices.ContainsFunc(a.anchors, func(x TrustAnchor) bool { return x.Name == name }) {
		a.anchors = append(a.anchors, TrustAnchor{ARN: a.arn("trust-anchor"), Name: name, Bundle: cert, Enabled: true})
		a.profiles = append(a.profiles, Profile{ARN: a.arn("profile"), Name: name, Enabled: true, Seconds: 900,
			Mappings: []string{"x509Subject/*", "x509Issuer/*", "x509SAN/DNS", "x509SAN/URI", "x509SAN/Name/*"}})
	}
	anchor := a.anchors[slices.IndexFunc(a.anchors, func(x TrustAnchor) bool { return x.Name == name })]
	profile := &a.profiles[slices.IndexFunc(a.profiles, func(x Profile) bool { return x.Name == name })]
	for _, arn := range profile.Roles {
		delete(a.trust, arn)
		delete(a.policies, tfRoleName(arn))
	}
	profile.Roles = nil
	for _, m := range rigRoleRE.FindAllStringSubmatch(file, -1) {
		arn := iamARN + "role/" + m[1]
		profile.Roles = append(profile.Roles, arn)
		a.trust[arn] = tfRoleTrust(a.t, file, anchor.ARN, m[2])
		var actions []string
		for _, s := range rigTextRE.FindAllStringSubmatch(m[3], -1) {
			actions = append(actions, `"`+s[1]+`"`)
		}
		a.policies[m[1]] = []awsprobe.RolePolicy{{Doc: `{"Statement":[{"Action":[` + strings.Join(actions, ",") + `],"Effect":"Allow","Resource":"*"}],"Version":"2012-10-17"}`}}
	}
	if len(profile.Roles) == 0 {
		a.t.Fatal("no role in the file")
	}
	if _, rest, ok := strings.Cut(file, "policy      = <<-JSON\n"); ok {
		doc, _, _ := strings.Cut(rest, "\n  JSON\n")
		role := regexp.MustCompile(`role       = "([^"]+)"`).FindStringSubmatch(file)[1]
		p := awsprobe.RolePolicy{ARN: iamARN + "policy/agentbox-app-trust-" + id[1], Doc: doc}
		a.policies[role] = append(slices.DeleteFunc(a.policies[role], func(o awsprobe.RolePolicy) bool { return o.ARN == p.ARN }), p)
	}
}

func (a *account) read(what string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.deny[what]
}

func (a *account) TrustAnchors(context.Context) ([]TrustAnchor, error) {
	return slices.Clone(a.anchors), a.read("anchors")
}

func (a *account) TrustAnchor(_ context.Context, arn string) (TrustAnchor, error) {
	for _, x := range a.anchors {
		if x.ARN == arn {
			return x, a.read("anchor")
		}
	}
	return TrustAnchor{}, ErrNotFound
}

func (a *account) Profiles(context.Context) ([]Profile, error) {
	return slices.Clone(a.profiles), a.read("profiles")
}

func (a *account) Role(_ context.Context, name string) (Role, error) {
	if err := a.read(name); err != nil {
		return Role{}, err
	}
	for arn, trust := range a.trust {
		if tfRoleName(arn) == name {
			return Role{ARN: arn, Trust: trust, Boundary: a.bounds[name]}, nil
		}
	}
	return Role{}, ErrNotFound
}

func (a *account) RolePolicies(_ context.Context, name string) ([]awsprobe.RolePolicy, error) {
	if err := a.read("policies of " + name); err != nil {
		return nil, err
	}
	ps, ok := a.policies[name]
	if !ok {
		return nil, ErrNotFound
	}
	return ps, nil
}

func (a *account) ManagedPolicyDoc(_ context.Context, arn string) (string, error) {
	if doc, ok := a.managed[arn]; ok {
		return doc, nil
	}
	return "", ErrNotFound
}

func (a *account) Bounded(_ context.Context, arn string) (bool, error) {
	if _, ok := a.managed[arn]; !ok {
		return false, ErrNotFound
	}
	return a.bounded[arn], a.read("bounded")
}

// service is Roles Anywhere over the account as it is now.
func (a *account) service(now time.Time) *rafake.Service {
	s := &rafake.Service{Region: a.region, Now: func() time.Time { return now }, Anchors: map[string]rafake.Anchor{},
		Profiles: map[string]rafake.Profile{}, Roles: maps.Clone(a.trust)}
	for _, x := range a.anchors {
		s.Anchors[x.ARN] = rafake.Anchor{CertPEM: x.Bundle, Disabled: !x.Enabled}
	}
	for _, p := range a.profiles {
		s.Profiles[p.ARN] = rafake.Profile{Roles: p.Roles, Seconds: p.Seconds, Disabled: !p.Enabled}
	}
	return s
}

// record is an app's record in the apps store.
type record struct {
	state  permission.State
	target permission.Target
	made   int // which write made it
}

type row struct{ action, name, actor, detail string }

// rig is one CuliBox with one account. The apps store is a map that Resign
// treats as the real one does: only a live trial or approval is rewritten, all
// in one write.
type rig struct {
	t        *testing.T
	s        *Setup
	aws      *account
	dir      string
	now      time.Time
	enabled  bool
	window   bool // a write window is open
	signedIn bool
	conns    []config.AWSConnection
	apps     []AppsOn
	records  map[string]record
	resigns  int
	audit    []row
	auditErr error
	resErr   error
	alone    string // an app that Resign leaves alone
	appsErr  error
	// before and after are called around each write that is not the state's.
	before, after func(what string)
	keyErr        error // what deleting a key answers
	client        *http.Client
	endpoint      string
	who           func(Session) string
	served        func(w http.ResponseWriter, r *http.Request) bool // answers instead of the service
}

func sandbox(name string) config.AWSConnection {
	return config.AWSConnection{Name: name, AWSBinding: config.AWSBinding{SourceProfile: "sso", RoleARN: iamARN + "role/agentbox-agent", Region: rigRegion,
		Elevate: &config.AWSElevate{RoleARN: writeRole}}}
}

var (
	reads3 = []string{"ce:GetCostAndUsage", "ce:GetCostForecast", "ec2:DescribeVolumes"}
	reads5 = append([]string{"cloudwatch:GetMetricData", "ec2:DescribeInstances"}, reads3...)
)

func newRig(t *testing.T) *rig {
	t.Helper()
	g := &rig{t: t, aws: newAccount(t), dir: t.TempDir(), now: t0, enabled: true, signedIn: true,
		conns: []config.AWSConnection{sandbox("sandbox")}, records: map[string]record{},
		before: func(string) {}, after: func(string) {}}
	g.aws.policies["agentbox-agent-write"] = []awsprobe.RolePolicy{{ARN: "arn:aws:iam::aws:policy/PowerUserAccess", Doc: `{"Statement":{"Effect":"Allow","NotAction":"iam:*","Resource":"*"}}`}}
	g.app("web", "1cost", reads3, permission.Approved)
	g.app("web", "idle", []string{"ec2:DescribeInstances"}, permission.Trial)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.served == nil || !g.served(w, r) {
			g.aws.service(g.now).ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	g.client, g.endpoint = srv.Client(), srv.URL
	g.who = func(s Session) string {
		return strings.Replace(strings.Replace(s.RoleARN, ":iam:", ":sts:", 1), ":role/", ":assumed-role/", 1) + "/" + s.Serial
	}
	g.restart()
	return g
}

// restart is CuliBox stopped and started: only the disk and the store stay.
func (g *rig) restart() {
	g.s = New(Deps{Keys: rigKeys{NewKeys(g.dir), g}, Dir: g.dir, Enabled: func() bool { return g.enabled },
		Conns: func() []config.AWSConnection { return g.conns }, Apps: g.appsOn, Resign: g.resign,
		Account: func(context.Context, config.AWSConnection) (AccountReader, error) {
			if !g.signedIn {
				return nil, errors.New("not signed in")
			}
			return g.aws, nil
		},
		WindowOpen: func(account string) bool { return g.window && account == tfTestAcct },
		Client:     Client{HTTP: g.client, Endpoint: g.endpoint},
		Caller:     func(_ context.Context, _ config.AWSConnection, s Session) (string, error) { return g.who(s), nil },
		// For a connection without a role the tests write the account in its place.
		AccountOf: func(c config.AWSConnection) string {
			if c.SSODirect() {
				return c.SourceProfile
			}
			return tfTestAcct
		},
		Audit: g.record, Now: func() time.Time { return g.now }})
}

type rigKeys struct {
	Keys
	g *rig
}

func (k rigKeys) Delete(id string) error {
	k.g.before("delete")
	if k.g.keyErr != nil {
		return k.g.keyErr
	}
	err := k.Keys.Delete(id)
	k.g.after("delete")
	return err
}

var auditMu sync.Mutex

func (g *rig) record(action, name, actor, detail string) error {
	auditMu.Lock()
	defer auditMu.Unlock()
	if g.auditErr != nil {
		return g.auditErr
	}
	g.audit = append(g.audit, row{action, name, actor, detail})
	if len(detail) > 200 {
		g.t.Errorf("the detail of %s is longer than the audit log keeps: %s", action, detail)
	}
	g.after("audit " + action)
	return nil
}

func (g *rig) rows(action string) (out []row) {
	for _, r := range g.audit {
		if r.action == action {
			out = append(out, r)
		}
	}
	return out
}

func ssoTarget(conn string, actions []string) permission.Target {
	return permission.Target{Provider: permission.ProviderAWS, Connection: conn, Account: tfTestAcct, Identity: iamARN + "role/agentbox-agent",
		NarrowedBy: permission.PerTask, Actions: actions}
}

// app turns an app on, with a record that signs in with the person's sign-in.
func (g *rig) app(project, app string, actions []string, st permission.State) {
	g.apps = append(g.apps, AppsOn{Project: project, App: app, Actions: actions})
	g.records[project+"/"+app] = record{state: st, target: ssoTarget("sandbox", actions)}
}

func (g *rig) appsOn(connection string) ([]AppsOn, error) {
	if g.appsErr != nil {
		return nil, g.appsErr
	}
	var out []AppsOn
	for _, a := range g.apps {
		r := g.records[a.Project+"/"+a.App]
		if r.target.Connection != connection {
			continue
		}
		a.Live = live(r)
		if a.Live && r.target.NarrowedBy == permission.PremadeRole {
			a.Role = r.target.Identity
		}
		out = append(out, a)
	}
	return out, nil
}

func live(r record) bool { return r.state == permission.Trial || r.state == permission.Approved }

func (g *rig) resign(connection, actor, why string) error {
	g.before("resign")
	if g.resErr != nil {
		return g.resErr
	}
	next := maps.Clone(g.records)
	for _, a := range g.apps {
		r := next[a.Project+"/"+a.App]
		if r.target.Connection != connection || !live(r) {
			continue
		}
		if g.alone == a.App {
			continue
		}
		t, own, err := g.s.SignIn(connection, a.App, a.Actions, &r.target, true)
		if err != nil {
			return err
		}
		if own {
			t = ssoTarget(connection, a.Actions)
		}
		if t.Identity != r.target.Identity || t.NarrowedBy != r.target.NarrowedBy || !slices.Equal(t.Actions, r.target.Actions) {
			next[a.Project+"/"+a.App] = record{state: r.state, target: t, made: g.resigns + 1}
		}
	}
	g.records, g.resigns = next, g.resigns+1
	g.after("resign")
	return nil
}

// step is what an app's step gets now: its role, or the person's sign-in, or a
// refusal. The record decides, as in the real gate.
func (g *rig) step(project, app string) (string, error) {
	r := g.records[project+"/"+app]
	if !live(r) {
		return "", errors.New("no approval")
	}
	if r.target.NarrowedBy == permission.PremadeRole {
		role, err := g.s.Role(r.target, app)
		if err != nil {
			return "", err
		}
		return role.RoleARN, nil
	}
	if signs, err := g.s.Signs(r.target.Connection); err != nil || signs {
		return "", errors.New("how this app signs in changed, or is not known")
	}
	return "the person", nil
}

func (g *rig) view(conn string) View {
	g.t.Helper()
	v, err := g.s.View(conn)
	if err != nil {
		g.t.Fatal(err)
	}
	return v
}

func (g *rig) start(conn string) View {
	g.t.Helper()
	v, err := g.s.Start(conn, "web")
	if err != nil {
		g.t.Fatal(err)
	}
	return v
}

func (g *rig) check(conn string) Report {
	g.t.Helper()
	r, err := g.s.Check(context.Background(), conn, "")
	if err != nil {
		g.t.Fatal(err)
	}
	return r
}

func (g *rig) mustPass(conn string) Report {
	g.t.Helper()
	r := g.check(conn)
	if !r.OK || r.Digest == "" {
		g.t.Fatalf("the check fails: %+v", r.Steps)
	}
	return r
}

func (g *rig) turnOn(conn string) {
	g.t.Helper()
	g.aws.apply(g.view(conn).File)
	r := g.mustPass(conn)
	var accept []string
	for _, u := range r.Unpinned {
		accept = append(accept, u.ARN)
	}
	if err := g.s.TurnOn(context.Background(), conn, r.Digest, accept, "web"); err != nil {
		g.t.Fatal(err)
	}
}

// onRig is a rig with everything on.
func onRig(t *testing.T) *rig {
	t.Helper()
	g := newRig(t)
	g.start("sandbox")
	g.turnOn("sandbox")
	return g
}

func (g *rig) state() State {
	g.t.Helper()
	st, ok, err := g.s.lookup("sandbox")
	if err != nil || !ok {
		g.t.Fatalf("no state: %v", err)
	}
	return st
}

// anotherCert is a certificate that is not CuliBox's.
func anotherCert(t *testing.T) string {
	ca := newCA(t)
	return string(pem.EncodeToMemory(&pem.Block{Type: certBlock, Bytes: ca.cert.Raw}))
}
