package web

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/unattended"
)

// appsFixture loads the fixture app of the catalog package's testdata.
func appsFixture(t *testing.T) *catalog.Catalog {
	t.Helper()
	return appsFixtureWith(t, nil)
}

// appsFixtureWith is appsFixture with edit applied to its app.yaml text.
func appsFixtureWith(t *testing.T, edit func(string) string) *catalog.Catalog {
	t.Helper()
	root := fstest.MapFS{}
	src := os.DirFS("../apps/catalog/testdata/fixture")
	err := fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(src, p)
		if edit != nil && p == "app.yaml" {
			b = []byte(edit(string(b)))
		}
		root["fixture/"+p] = &fstest.MapFile{Data: b}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	c := catalog.New(root)
	if errs := c.Errors(); len(errs) != 0 {
		t.Fatalf("fixture catalog: %v", errs)
	}
	return c
}

// appsRunner refuses every run before its claim (no step runs in these
// tests); it records what it was asked.
type appsRunner struct {
	mu   sync.Mutex
	reqs []runner.Request
}

func (f *appsRunner) Run(_ context.Context, req runner.Request) (store.Run, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	return store.Run{}, errors.New("no runs in the web tests")
}

type appsRig struct {
	t     *testing.T
	s     *Server
	e     *AppsEngine
	st    *store.Store
	rec   *fakeCredRec
	data  string
	now   time.Time
	pmu   sync.Mutex
	projs map[string]needs.Project
	mints []broker.Row
	// sign is what every connection's host sign-in reads as; renew, when set,
	// is asked to renew it. The card's look ahead of a slot is off.
	sign  broker.SignIn
	renew func() error
	// ownRole, when set, answers for the role made for an app: then every app signs
	// in with one.
	ownRole func(permission.Target, string) (*broker.UnattendedRole, error)
	// github, when set, is a project's GitHub connection.
	github func(project string) needs.GitHubAccess
}

// signer is how the apps sign in: as the project's connection does, or ownRole.
func (g *appsRig) signer(project func(string) (needs.Project, error)) apps.Signer {
	return appsSigner(func(p, connection, app string, actions []string, prev *permission.Target) (permission.Target, error) {
		t, err := apps.ProjectSigner(project).Target(p, connection, app, actions, prev)
		if g.ownRole != nil {
			t.Identity, t.NarrowedBy = "arn:aws:iam::123456789012:role/agentbox-app-"+app, permission.PremadeRole
		}
		return t, err
	})
}

type appsSigner func(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error)

func (f appsSigner) Target(project, connection, app string, actions []string, prev *permission.Target) (permission.Target, error) {
	return f(project, connection, app, actions, prev)
}

func newAppsRig(t *testing.T) *appsRig {
	t.Helper()
	return newAppsRigOf(t, appsFixture(t))
}

// newAppsRigOf is newAppsRig with the fixture app as cat has it.
func newAppsRigOf(t *testing.T, cat *catalog.Catalog) *appsRig {
	t.Helper()
	data := t.TempDir()
	st, err := store.Open(filepath.Join(data, "apps", "apps.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	g := &appsRig{t: t, st: st, rec: &fakeCredRec{}, data: data, now: time.Now(), sign: broker.SignIn{State: broker.SignInNotSSO}}
	conn := needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "123456789012", Region: "us-east-1"}
	base := needs.Project{AWSConnections: []needs.AWSConn{conn}, Account: "work", AccountHasToken: true,
		EffectiveEgress: needs.Egress{Open: true}}
	g.projs = map[string]needs.Project{"proj": base, "other": base}
	project := func(name string) (needs.Project, error) {
		g.pmu.Lock()
		defer g.pmu.Unlock()
		p, ok := g.projs[name]
		if !ok {
			return needs.Project{}, apps.ErrNoProject
		}
		if g.github != nil {
			p.GitHub = g.github(name)
		}
		// Who each connection signs in as, which the tests do not name.
		p.AWSConnections = slices.Clone(p.AWSConnections)
		for i := range p.AWSConnections {
			switch c := &p.AWSConnections[i]; {
			case c.Identity != "" || c.AccountID == "":
			case c.Kind == needs.KindSSODirect:
				c.Identity = "AWSReservedSSO_Reader"
			default:
				c.Identity = "arn:aws:iam::" + c.AccountID + ":role/reader"
			}
		}
		return p, nil
	}
	svc := apps.New(apps.Config{Store: st, Catalog: cat, DataDir: data, Audit: g.rec, Project: project,
		Signer: g.signer(project), AppRole: func(t permission.Target, app string) (*broker.UnattendedRole, error) {
			if g.ownRole == nil {
				return nil, unattended.ErrOff
			}
			return g.ownRole(t, app)
		},
		Now: func() time.Time { return g.now }})
	sch := schedule.New(schedule.Config{Store: st, Runner: &appsRunner{}, App: cat.Get, Audit: g.rec,
		Live: svc.Live, Gate: apps.ApprovalDecision, OwnRole: svc.OwnRoleTrouble, Resume: svc.ResumeIfNewMonth, BeforeTrial: svc.BeforeTrial, SignInLead: -1,
		SignInConns: func(in store.Instance) ([]config.AWSConnection, error) {
			p, err := project(in.Project)
			var out []config.AWSConnection
			for _, c := range p.AWSConnections {
				out = append(out, config.AWSConnection{Name: c.Name, AWSBinding: config.AWSBinding{SourceProfile: "host-" + c.Name}})
			}
			return out, err
		},
		SignInRead:  func(context.Context, config.AWSConnection, time.Time) broker.SignIn { return g.sign },
		SignInRenew: func(context.Context, config.AWSConnection) error { return g.renew() }})
	t.Cleanup(sch.Stop)
	g.e = &AppsEngine{Svc: svc, Sched: sch, Store: st, DataDir: data, Audit: g.rec, Project: project,
		Now: func() time.Time { return g.now },
		StepMints: func(actor string, sessions []string, limit int) ([]broker.Row, error) {
			var out []broker.Row
			for _, r := range g.mints {
				if r.Profile == actor && slices.Contains(sessions, r.SessionID) && len(out) < limit {
					out = append(out, r)
				}
			}
			return out, nil
		}}
	g.s = &Server{Apps: g.e}
	return g
}

// call sends a request through the routing handler as the signed-in browser
// of this page (cookie, same origin), unless kind says otherwise.
func (g *appsRig) call(method, path, body string) *httptest.ResponseRecorder {
	return g.callAs(method, path, body, credCookie, "http://"+host)
}

func (g *appsRig) callAs(method, path, body string, kind credKind, origin string) *httptest.ResponseRecorder {
	h := g.s.handleProjectApps
	if path == "/api/apps" {
		h = g.s.handleAppsCatalog
	}
	return do(h, storeReq(method, path, body, origin, kind))
}

func (g *appsRig) decode(w *httptest.ResponseRecorder, v any) {
	g.t.Helper()
	if w.Code/100 != 2 {
		g.t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), v); err != nil {
		g.t.Fatalf("%v: %s", err, w.Body)
	}
}

// preview asks the fixture's preview in project; acked are connection,
// ack_fp pairs.
func (g *appsRig) preview(project string, acked ...string) appPreview {
	g.t.Helper()
	body := `{}`
	if len(acked) > 0 {
		m := map[string]string{}
		for i := 0; i+1 < len(acked); i += 2 {
			m[acked[i]] = acked[i+1]
		}
		b, _ := json.Marshal(map[string]any{"acked": m})
		body = string(b)
	}
	var v appPreview
	g.decode(g.call("POST", "/api/projects/"+project+"/apps/fixture/preview", body), &v)
	return v
}

// enable turns the fixture on in project through the API.
func (g *appsRig) enable(project string) store.Instance {
	g.t.Helper()
	v := g.preview(project)
	w := g.call("POST", "/api/projects/"+project+"/apps/fixture/enable", `{"power_digest":"`+v.PowerDigest+`","needs_hash":"`+v.NeedsHash+`"}`)
	if w.Code != 200 {
		g.t.Fatalf("enable: %d %s", w.Code, w.Body)
	}
	in, err := g.st.FindInstance(project, "fixture")
	if err != nil {
		g.t.Fatal(err)
	}
	return in
}

// trialRun records an ended trial run of in with every step's row (state
// "succeeded" unless rows says otherwise, "" = no row).
func (g *appsRig) trialRun(in store.Instance, state, class string, rows map[string]string) store.Run {
	g.t.Helper()
	t0 := g.now.Add(-time.Hour)
	run := store.Run{ID: newAppsID(g.t), InstanceID: in.ID, Trigger: store.TriggerTrial, State: state, Class: class,
		AppVersion: in.Version, NeedsHash: in.NeedsHash, CreatedAt: t0, StartedAt: t0, EndedAt: t0.Add(10 * time.Minute),
		CostUSD: 0.42, PaidRequests: `{"demo":6}`, Tunnels: `{"ce.us-east-1.amazonaws.com":3,"api.anthropic.com":2}`}
	if state == store.StateRunning {
		run.EndedAt = time.Time{}
	}
	if q, err := g.st.LatestRequest(in.ID); err == nil {
		run.RequestID = q.ID // as its claim does
	}
	if err := g.st.InsertRun(run); err != nil {
		g.t.Fatal(err)
	}
	for _, s := range []string{"collect", "think", "check", "report"} {
		sc, ok := rows[s]
		if !ok {
			sc = "succeeded/ok"
		}
		if sc == "" {
			continue
		}
		st, cl, _ := strings.Cut(sc, "/")
		row := store.Step{RunID: run.ID, Step: s, Attempt: 1, State: st, Class: cl, StartedAt: t0, EndedAt: t0.Add(time.Minute)}
		if s == "collect" {
			// Its box principal: the run's mints are this session's rows.
			row.PaidRequests, row.NotNarrowed, row.Principal = 6, true, "step-1"+run.ID[1:]
		}
		if s == "think" {
			row.CostUSD = 0.42
		}
		if err := g.st.InsertStep(row); err != nil {
			g.t.Fatal(err)
		}
	}
	return run
}

func newAppsID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 8)
	f, err := os.Open("/dev/urandom")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Read(b); err != nil {
		t.Fatal(err)
	}
	const hexd = "0123456789abcdef"
	out := make([]byte, 16)
	for i, c := range b {
		out[2*i], out[2*i+1] = hexd[c>>4], hexd[c&15]
	}
	return string(out)
}

// keep writes runs/<run>/<step>/<name> of an instance, as the runner keeps it.
func (g *appsRig) keep(in store.Instance, run, step, name, body string) string {
	g.t.Helper()
	dir := filepath.Join(g.data, "apps", in.ID, "runs", run, step)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		g.t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		g.t.Fatal(err)
	}
	return p
}

func (g *appsRig) card(project string) appCard {
	g.t.Helper()
	var v struct {
		Apps []appCard `json:"apps"`
	}
	g.decode(g.call("GET", "/api/projects/"+project+"/apps", ""), &v)
	if len(v.Apps) != 1 {
		g.t.Fatalf("cards %+v", v.Apps)
	}
	return v.Apps[0]
}

func (g *appsRig) auditActions() []string { return g.rec.actions() }

// appsPosts are every state-changing POST, with a body that would be valid.
var appsPosts = []string{"preview", "enable", "reconfirm", "disable", "run", "trial", "approve", "renew", "accept-not-narrowed", "ceiling", "schedule", "delete",
	"allow-github", "add-repos", "github-check"}

// Controller resolution 1 (R17): every POST is browserOnly. A bearer
// request is refused before it reaches the engine, and the refusal is
// audited (app_refused). One subtest per POST.
func TestAppsBearerRefusedOnEveryPost(t *testing.T) {
	for _, op := range appsPosts {
		t.Run(op, func(t *testing.T) {
			g := newAppsRig(t)
			in := g.enable("proj")
			before := len(g.rec.events)
			body := `{"needs_hash":"` + in.NeedsHash + `"}`
			switch op {
			case "preview", "disable", "run", "trial":
				body = `{}`
			case "enable", "reconfirm", "renew":
				body = `{"needs_hash":"` + in.NeedsHash + `","power_digest":"` + g.card("proj").Approval.PowerDigest + `"}`
			case "accept-not-narrowed":
				a := g.card("proj").Approval
				body = `{"request_id":"` + a.ID + `","needs_hash":"` + in.NeedsHash + `","power_digest":"` + a.PowerDigest + `"}`
			case "approve":
				body = `{"run":"0123456789abcdef","needs_hash":"` + in.NeedsHash + `","power_digest":"` + g.card("proj").Approval.PowerDigest + `"}`
			case "ceiling":
				body = `{"month":"` + g.now.Format("2006-01") + `","usd":10}`
			case "schedule":
				body = `{"hhmm":"08:30"}`
			case "delete":
				body = `{"facts_token":"x"}`
			}
			path := "/api/projects/proj/apps/fixture/" + op
			w := g.callAs("POST", path, body, credBearer, "http://"+host)
			if w.Code != 403 {
				t.Fatalf("bearer: %d %s", w.Code, w.Body)
			}
			if _, msg := errCode(t, w); msg != appsBrowserOnlyMsg {
				t.Fatalf("message %q", msg)
			}
			got := g.rec.events[before:]
			if len(got) != 1 || got[0].Action != "app_refused" || got[0].Kind != "app" || got[0].Name != "proj/fixture" ||
				got[0].Actor != "bearer" || !strings.Contains(got[0].Detail, appsPostOps[op]) {
				t.Fatalf("refusal rows %+v", got)
			}
			// A cookie from another origin, or with no Origin, is refused too.
			g.now = g.now.Add(2 * appsRefuseEvery)
			for _, origin := range []string{"https://evil.example", ""} {
				if w := g.callAs("POST", path, body, credCookie, origin); w.Code != 403 {
					t.Fatalf("cookie from %q: %d %s", origin, w.Code, w.Body)
				}
			}
			after, err := g.st.FindInstance("proj", "fixture")
			if err != nil || after.Enabled != in.Enabled || after.ScheduleHHMM != in.ScheduleHHMM ||
				after.CeilingOverride != in.CeilingOverride || after.ApprovedHash != "" {
				t.Fatalf("a refused POST changed the instance: %+v, %v", after, err)
			}
			for _, a := range g.auditActions()[before:] {
				if a != "app_refused" {
					t.Fatalf("a refused POST reached the engine: %v", g.auditActions()[before:])
				}
			}
		})
	}
}

// The refusal rows are throttled per app and credential kind, and a name
// that is neither on nor in the catalog for an existing project writes none.
func TestAppsRefusalRowsBounded(t *testing.T) {
	g := newAppsRig(t)
	g.enable("proj")
	before := len(g.rec.events)
	for i := 0; i < 5; i++ {
		g.callAs("POST", "/api/projects/proj/apps/fixture/run", `{}`, credBearer, "http://"+host)
	}
	g.callAs("POST", "/api/projects/nope/apps/fixture/run", `{}`, credBearer, "http://"+host)
	g.callAs("POST", "/api/projects/proj/apps/made-up/run", `{}`, credBearer, "http://"+host)
	if n := len(g.rec.events) - before; n != 1 {
		t.Fatalf("refusal rows %d; want 1", n)
	}
	g.now = g.now.Add(appsRefuseEvery)
	g.callAs("POST", "/api/projects/proj/apps/fixture/run", `{}`, credBearer, "http://"+host)
	if n := len(g.rec.events) - before; n != 2 {
		t.Fatalf("refusal rows after a second %d; want 2", n)
	}
}

// GETs are for the signed-in browser only (R17).
func TestAppsGetsAreCookieOnly(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	for _, p := range []string{"/api/apps", "/api/projects/proj/apps", "/api/projects/proj/apps/fixture",
		"/api/projects/proj/apps/fixture/runs", "/api/projects/proj/apps/fixture/runs/" + run.ID,
		"/api/projects/proj/apps/fixture/runs/" + run.ID + "/report.md", "/api/projects/proj/apps/fixture/export",
		"/api/projects/proj/apps/fixture/delete-facts"} {
		if w := g.callAs("GET", p, "", credBearer, ""); w.Code != 403 {
			t.Errorf("bearer GET %s: %d", p, w.Code)
		}
		if w := g.callAs("GET", p, "", credCookie, "https://evil.example"); w.Code != 403 {
			t.Errorf("cross-origin GET %s: %d", p, w.Code)
		}
	}
}

// Controller resolution 2: preview never writes, whatever it is asked.
func TestAppsPreviewHasNoSideEffect(t *testing.T) {
	g := newAppsRig(t)
	for i := 0; i < 2; i++ {
		v := g.preview("proj")
		if v.NeedsHash == "" || v.Summary == "" || v.Version != "1.0.0" || len(v.Sources) != 1 || !v.Sources[0].On ||
			v.Sources[0].Connection != "prod" || len(v.Params) != 2 || v.Schedule == nil || v.Schedule.HHMM != "07:00" {
			t.Fatalf("preview %+v", v)
		}
	}
	if list, _ := g.st.ListInstances(); len(list) != 0 || len(g.rec.events) != 0 {
		t.Fatalf("preview wrote: %d instances, rows %v", len(list), g.auditActions())
	}
	if _, err := os.Stat(filepath.Join(g.data, "apps")); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(filepath.Join(g.data, "apps"))
	for _, e := range ents {
		if e.IsDir() {
			t.Fatalf("preview made a folder %s", e.Name())
		}
	}
	// With an instance: the preview reads its stored values, changes nothing.
	in := g.enable("proj")
	rows := len(g.rec.events)
	g.call("POST", "/api/projects/proj/apps/fixture/preview", `{"picks":{"demo":"prod"},"acked":{"prod":"x"}}`)
	after, _ := g.st.GetInstance(in.ID)
	if after != in || len(g.rec.events) != rows {
		t.Fatalf("preview changed the instance or wrote a row:\n%+v\n%+v", in, after)
	}
	// An unknown app is a 404.
	if w := g.call("POST", "/api/projects/proj/apps/nope/preview", `{}`); w.Code != 404 {
		t.Fatalf("unknown app preview: %d", w.Code)
	}
}

// Controller resolution 2: enable and reconfirm are bound to the needs hash
// the preview showed with the same full-access ticks (the "what was shown"
// binding, like /answer's command hash).
func TestAppsEnableBoundToShownHash(t *testing.T) {
	g := newAppsRig(t)
	g.pmu.Lock()
	g.projs["proj"] = needs.Project{AWSConnections: []needs.AWSConn{{Name: "sso", Kind: needs.KindSSODirect,
		AccountID: "111122223333", Region: "us-east-1", FullAccessAck: "ack-digest-1"}},
		Account: "work", AccountHasToken: true, EffectiveEgress: needs.Egress{Open: true}}
	g.pmu.Unlock()
	plain, ticked := g.preview("proj"), g.preview("proj", "sso", "ack-digest-1")
	if plain.NeedsHash == ticked.NeedsHash || !ticked.Sources[0].AckRequired || !ticked.Sources[0].Acked || plain.Sources[0].Acked {
		t.Fatalf("the tick is not in the preview: %+v / %+v", plain.Sources, ticked.Sources)
	}
	digest := `"power_digest":"` + plain.PowerDigest + `"` // the same with and without the tick
	for name, body := range map[string]string{
		"no hash":                      `{` + digest + `}`,
		"empty hash":                   `{` + digest + `,"needs_hash":""}`,
		"another hash":                 `{` + digest + `,"needs_hash":"` + strings.Repeat("0", 64) + `"}`,
		"the ticked hash, no tick":     `{` + digest + `,"needs_hash":"` + ticked.NeedsHash + `"}`,
		"the plain hash with the tick": `{` + digest + `,"needs_hash":"` + plain.NeedsHash + `","acked":{"sso":"ack-digest-1"}}`,
	} {
		w := g.call("POST", "/api/projects/proj/apps/fixture/enable", body)
		if code, _ := errCode(t, w); w.Code != 409 || code != "needs_changed" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if list, _ := g.st.ListInstances(); len(list) != 0 {
		t.Fatalf("a refused enable made an instance")
	}
	w := g.call("POST", "/api/projects/proj/apps/fixture/enable", `{"power_digest":"`+ticked.PowerDigest+`","needs_hash":"`+ticked.NeedsHash+`","acked":{"sso":"ack-digest-1"},"params":{"window_days":14}}`)
	var v struct{ App appCard }
	g.decode(w, &v)
	if v.App.State != "trial" || v.App.StateText != apps.ReasonWaitingApproval || !v.App.Enabled {
		t.Fatalf("card after enable %+v", v.App)
	}
	in, _ := g.st.FindInstance("proj", "fixture")
	if in.NeedsHash != ticked.NeedsHash || !strings.Contains(in.Acks, "sso") || !strings.Contains(in.Params, "14") {
		t.Fatalf("stored %+v", in)
	}
	// Bad bodies.
	for _, body := range []string{`{"needs_hash":1}`, `{"extra":1}`, `{} {}`, strings.Repeat(" ", appsBodyMax+1) + "{}"} {
		if w := g.call("POST", "/api/projects/proj/apps/fixture/disable", body); w.Code != 400 {
			t.Errorf("body %.20q: %d", body, w.Code)
		}
	}

	// Reconfirm: only while waiting, bound the same way.
	if w := g.call("POST", "/api/projects/proj/apps/fixture/reconfirm", `{"power_digest":"`+ticked.PowerDigest+`","needs_hash":"`+ticked.NeedsHash+`","acked":{"sso":"ack-digest-1"}}`); w.Code != 409 {
		t.Fatalf("reconfirm while not waiting: %d %s", w.Code, w.Body)
	}
	if err := g.st.SetPaused(in.ID, apps.PausedNeedReconfirm, "asks for more"); err != nil {
		t.Fatal(err)
	}
	if c := g.card("proj"); c.State != "paused" || len(c.Problems) == 0 || c.Problems[0].Fix != "reconfirm" {
		t.Fatalf("waiting card %+v", c)
	}
	for _, body := range []string{`{` + digest + `}`, `{` + digest + `,"needs_hash":"` + ticked.NeedsHash + `"}`} {
		w := g.call("POST", "/api/projects/proj/apps/fixture/reconfirm", body)
		if code, _ := errCode(t, w); w.Code != 409 || code != "needs_changed" {
			t.Errorf("reconfirm %s: %d %s", body, w.Code, w.Body)
		}
	}
	if w := g.call("POST", "/api/projects/proj/apps/fixture/reconfirm", `{"power_digest":"`+ticked.PowerDigest+`","needs_hash":"`+ticked.NeedsHash+`","acked":{"sso":"ack-digest-1"}}`); w.Code != 200 {
		t.Fatalf("reconfirm: %d %s", w.Code, w.Body)
	}
	if got, _ := g.st.GetInstance(in.ID); got.Paused != "" {
		t.Fatalf("still paused %q", got.Paused)
	}
}

// Controller resolution 3: the card offers Approve only for a trial
// Approvable accepts; approve posts that run and hash, and every refusal has
// a person's words and a status.
func TestAppsApproveTrial(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	other := g.enable("other")
	if c := g.card("proj"); c.State != "trial" || c.ApproveRun != "" || c.StateText != apps.ReasonWaitingApproval {
		t.Fatalf("new card %+v", c)
	}
	bad := g.trialRun(in, store.StateFailed, "crash", map[string]string{"collect": "failed/crash", "think": "not_run/",
		"check": "not_run/", "report": "not_run/"})
	if c := g.card("proj"); c.State != "trial" || c.ApproveRun != "" || c.LastTrial == nil || c.LastTrial.ID != bad.ID {
		t.Fatalf("card after a crashed trial %+v", c)
	}
	post := func(run, hash string) *httptest.ResponseRecorder {
		return g.call("POST", "/api/projects/proj/apps/fixture/approve", `{"run":"`+run+`","power_digest":"`+g.card("proj").Approval.PowerDigest+`","needs_hash":"`+hash+`"}`)
	}
	for name, c := range map[string]struct {
		run, hash, code string
		status          int
	}{
		"incomplete":           {bad.ID, in.NeedsHash, "trial_incomplete", 409},
		"another project's":    {g.trialRun(other, store.StateSucceeded, "ok", nil).ID, other.NeedsHash, "not_trial_run", 404},
		"not a run id":         {"../../x", in.NeedsHash, "not_trial_run", 404},
		"unknown":              {"0123456789abcdef", in.NeedsHash, "not_trial_run", 404},
		"no hash (good trial)": {"", "", "not_trial_run", 404},
	} {
		w := post(c.run, c.hash)
		if code, msg := errCode(t, w); w.Code != c.status || code != c.code || msg == "" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	good := g.trialRun(in, store.StateSucceeded, "ok", nil)
	c := g.card("proj")
	if c.State != "waiting_approval" || c.ApproveRun != good.ID || c.NeedsHash != in.NeedsHash || c.Approved {
		t.Fatalf("card after a good trial %+v", c)
	}
	for _, h := range []string{"", strings.Repeat("0", 64), in.NeedsHash[:12]} {
		w := post(good.ID, h)
		if code, _ := errCode(t, w); w.Code != 409 || code != "needs_changed" {
			t.Errorf("hash %q: %d %s", h, w.Code, w.Body)
		}
	}
	if got, _ := g.st.GetInstance(in.ID); got.ApprovedHash != "" {
		t.Fatal("a refused approve approved")
	}
	before := len(g.rec.events)
	w := post(c.ApproveRun, c.NeedsHash)
	var v struct{ App appCard }
	g.decode(w, &v)
	if v.App.State != "approved" || !v.App.Approved {
		t.Fatalf("card after approve %+v", v.App)
	}
	if acts := g.auditActions()[before:]; len(acts) != 1 || acts[0] != "app_approved" {
		t.Fatalf("audit %v", acts)
	}
}

// Controller resolution 4: the card's state follows the E5 order, with the
// problems derived on read, the runs left, the budget's raise amount, the
// sign-in and VM lines and the open findings.
func TestAppsCardStates(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	c := g.card("proj")
	if c.App != "fixture" || c.Version != "1.0.0" || !c.InCatalog || c.RunNowLeft == nil || *c.RunNowLeft != 3 ||
		c.Budget == nil || c.Budget.RaiseToUSD != 10 || c.Budget.BaseUSD != 5 || c.Budget.CanRaise ||
		c.Schedule == nil || !c.Schedule.TimeEditable || c.Schedule.HHMM != "07:00" || c.Schedule.Next == "" ||
		c.OpenFindings == nil || *c.OpenFindings != 0 || len(c.Problems) != 0 || c.SSOConnections == nil {
		t.Fatalf("new card %+v", c)
	}
	// An unmet need is a problem with its fix, and it clears by itself.
	g.pmu.Lock()
	p := g.projs["proj"]
	g.projs["proj"] = needs.Project{AWSConnections: p.AWSConnections, Account: "work", AccountHasToken: false,
		EffectiveEgress: needs.Egress{Allow: []string{"api.anthropic.com"}}}
	g.pmu.Unlock()
	c = g.card("proj")
	fixes := map[string]bool{}
	for _, pr := range c.Problems {
		fixes[pr.Fix] = pr.Text != ""
	}
	if !fixes[needs.FixAddHost] || !fixes[needs.FixOpenAccounts] {
		t.Fatalf("problems %+v", c.Problems)
	}
	g.pmu.Lock()
	g.projs["proj"] = p
	g.pmu.Unlock()
	if c = g.card("proj"); len(c.Problems) != 0 {
		t.Fatalf("problems did not clear: %+v", c.Problems)
	}
	// Running wins over the trial state.
	running := g.trialRun(in, store.StateRunning, "", map[string]string{"think": "", "check": "", "report": ""})
	if c = g.card("proj"); c.State != "running" || c.Running == nil || c.Running.ID != running.ID || c.StateText != "Running its trial" {
		t.Fatalf("running card %+v", c)
	}
	running.State, running.Class, running.EndedAt = store.StateFailed, "crash", g.now
	if err := g.st.UpdateRun(running); err != nil {
		t.Fatal(err)
	}
	// The newest report.json gives the open-finding count.
	good := g.trialRun(in, store.StateSucceeded, "ok", nil)
	g.keep(in, good.ID, "report", "report.json", findingsDoc(3, 0))
	if c = g.card("proj"); c.OpenFindings == nil || *c.OpenFindings != 3 || c.FindingsRun != good.ID || c.State != "waiting_approval" {
		t.Fatalf("findings card %+v", c)
	}
	// Approved, then a project change sends it back to trial with its words.
	if w := g.call("POST", "/api/projects/proj/apps/fixture/approve", `{"run":"`+good.ID+`","power_digest":"`+g.card("proj").Approval.PowerDigest+`","needs_hash":"`+in.NeedsHash+`"}`); w.Code != 200 {
		t.Fatalf("approve: %d %s", w.Code, w.Body)
	}
	if c = g.card("proj"); c.State != "approved" {
		t.Fatalf("approved card %+v", c)
	}
	g.pmu.Lock()
	g.projs["proj"] = needs.Project{AWSConnections: []needs.AWSConn{{Name: "prod", Kind: needs.KindAssumeRole,
		AccountID: "210987654321", Region: "us-east-1"}}, Account: "work", AccountHasToken: true, EffectiveEgress: needs.Egress{Open: true}}
	g.pmu.Unlock()
	if c = g.card("proj"); c.State != "trial" || c.StateText != apps.ReasonChangedSinceApproval || c.Approved {
		t.Fatalf("project changed card %+v", c)
	}
	// Held: an sso_direct account that cannot be read.
	g.pmu.Lock()
	g.projs["proj"] = needs.Project{AWSConnections: []needs.AWSConn{{Name: "prod", Kind: needs.KindSSODirect,
		AccountUnknown: true, Region: "us-east-1"}}, Account: "work", AccountHasToken: true, EffectiveEgress: needs.Egress{Open: true}}
	g.pmu.Unlock()
	if c = g.card("proj"); c.State != "held" || !strings.Contains(c.StateText, "Can't read the AWS account") {
		t.Fatalf("held card %+v", c)
	}
	g.pmu.Lock()
	g.projs["proj"] = p
	g.pmu.Unlock()
	// Paused at the monthly limit: the raise is offered with RaiseToUSD.
	if err := g.st.SetPaused(in.ID, apps.PausedBudgetCeiling, ""); err != nil {
		t.Fatal(err)
	}
	if c = g.card("proj"); c.State != "paused" || c.Budget == nil || !c.Budget.CanRaise || c.Problems[0].Fix != "raise_ceiling" {
		t.Fatalf("budget card %+v", c)
	}
	if err := g.st.SetPaused(in.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	// Turned off.
	if w := g.call("POST", "/api/projects/proj/apps/fixture/disable", ``); w.Code != 200 {
		t.Fatalf("disable: %d %s", w.Code, w.Body)
	}
	if c = g.card("proj"); c.State != "off" || c.Enabled {
		t.Fatalf("off card %+v", c)
	}
	// The project is gone: its own card.
	g.pmu.Lock()
	delete(g.projs, "proj")
	g.pmu.Unlock()
	var v struct {
		Apps           []appCard
		ProjectMissing bool `json:"project_missing"`
	}
	g.decode(g.call("GET", "/api/projects/proj/apps", ""), &v)
	if len(v.Apps) != 1 || v.Apps[0].State != "project_missing" || !v.ProjectMissing {
		t.Fatalf("project missing %+v", v)
	}
}

// The VM line (F5) comes from VMOffByHand through the /api/vm-state cache.
func TestAppsVMOffByHandCached(t *testing.T) {
	g := newAppsRig(t)
	g.enable("proj")
	calls := 0
	g.e.VMOffByHand = func(context.Context) bool { calls++; return true }
	for i := 0; i < 3; i++ {
		var v struct {
			Off  bool   `json:"vm_off_by_hand"`
			Text string `json:"vm_off_text"`
		}
		g.decode(g.call("GET", "/api/projects/proj/apps", ""), &v)
		if !v.Off || v.Text != AppsVMOffText {
			t.Fatalf("vm line %+v", v)
		}
	}
	if calls != 1 {
		t.Fatalf("VMOffByHand asked %d times; want 1 (cached)", calls)
	}
}

// Final review B I1: the preview of an app that was turned off says so, and whether turning it on again keeps its approval (the same needs
// hash), so the Turn on dialog does not promise a trial it will not ask for, or an approval it will not keep.
func TestAppsPreviewOfAnOffAppSaysWhatTurnOnKeeps(t *testing.T) {
	g := newAppsRig(t)
	if v := g.preview("proj"); v.Existing || v.KeepsApproval {
		t.Fatalf("a new app: existing %v keeps %v", v.Existing, v.KeepsApproval)
	}
	g.enable("proj")
	if v := g.preview("proj"); !v.Existing || !v.Enabled || v.KeepsApproval {
		t.Fatalf("a trial app: %+v", v)
	}
	off := func() {
		t.Helper()
		if w := g.call("POST", "/api/projects/proj/apps/fixture/disable", ``); w.Code != 200 {
			t.Fatalf("disable: %d %s", w.Code, w.Body)
		}
	}
	off()
	if v := g.preview("proj"); !v.Existing || v.Enabled || v.KeepsApproval {
		t.Fatalf("off, never approved: %+v", v)
	}
	in := g.enable("proj")
	g.approve(in)
	off()
	if v := g.preview("proj"); !v.Existing || v.Enabled || !v.KeepsApproval {
		t.Fatalf("off, approved, nothing changed: %+v", v)
	}
	// Another role in the same account: the same needs, and still a new trial.
	g.signsAs("arn:aws:iam::123456789012:role/other")
	if v := g.preview("proj"); !v.Existing || v.KeepsApproval || v.NeedsHash != in.NeedsHash {
		t.Fatalf("off, approved, another role: %+v", v)
	}
	// The project changed under it (another account): the approval would be cleared.
	g.pmu.Lock()
	p := g.projs["proj"]
	p.AWSConnections = []needs.AWSConn{{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"}}
	g.projs["proj"] = p
	g.pmu.Unlock()
	if v := g.preview("proj"); !v.Existing || v.KeepsApproval {
		t.Fatalf("off, approved, needs changed: %+v", v)
	}
}

// Final re-review N1: the card of an app paused for an uncounted paid step says so in readable words and offers the one action the server
// accepts, the confirm; "Raise the limit" is not offered (the server would refuse it: the month has room).
func TestAppsCardOfTheUncountedPause(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	if err := g.st.SetPaused(in.ID, apps.PausedNeedReconfirm, store.ReasonPaidUncountedPause); err != nil {
		t.Fatal(err)
	}
	c := g.card("proj")
	if c.State != "paused" || !strings.Contains(c.StateText, "paid step's requests could not be recorded") || len(c.Problems) == 0 {
		t.Fatalf("card %+v", c)
	}
	for _, p := range c.Problems {
		if p.Fix == "raise_ceiling" {
			t.Fatalf("offers Raise the limit: %+v", c.Problems)
		}
	}
	if c.Problems[0].Fix != "reconfirm" {
		t.Fatalf("problems %+v; want the confirm", c.Problems)
	}
	v := g.preview("proj")
	if w := g.call("POST", "/api/projects/proj/apps/fixture/reconfirm", `{"power_digest":"`+v.PowerDigest+`","needs_hash":"`+v.NeedsHash+`"}`); w.Code != 200 {
		t.Fatalf("reconfirm: %d %s", w.Code, w.Body)
	}
	if got, _ := g.st.GetInstance(in.ID); got.Paused != "" {
		t.Fatalf("still paused %q", got.Paused)
	}
}

// Final review B m3: the list says when the apps cannot be changed (no
// scheduler, as with a store a newer CuliBox made), so the page draws no
// button the server would refuse.
func TestAppsListSaysWhenAppsAreReadOnly(t *testing.T) {
	g := newAppsRig(t)
	g.enable("proj")
	read := func() bool {
		var v struct {
			ReadOnly *bool `json:"read_only"`
		}
		g.decode(g.call("GET", "/api/projects/proj/apps", ""), &v)
		if v.ReadOnly == nil {
			t.Fatal("the list has no read_only")
		}
		return *v.ReadOnly
	}
	if read() {
		t.Error("a working engine is read_only")
	}
	g.e.Sched = nil
	if !read() {
		t.Error("an engine with no scheduler is not read_only")
	}
}

// Controller resolution 10: a run named in the URL must belong to the
// project's instance of the app. Another project's run is "no such run".
func TestAppsRunOwnership(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	other := g.enable("other")
	mine := g.trialRun(in, store.StateSucceeded, "ok", nil)
	theirs := g.trialRun(other, store.StateSucceeded, "ok", nil)
	g.keep(other, theirs.ID, "report", "report.md", "# their report")
	for _, p := range []string{"/runs/" + theirs.ID, "/runs/" + theirs.ID + "/report.md", "/runs/0123456789abcdef"} {
		w := g.call("GET", "/api/projects/proj/apps/fixture"+p, "")
		if code, _ := errCode(t, w); w.Code != 404 || code != "no_run" || strings.Contains(w.Body.String(), "their report") {
			t.Errorf("%s: %d %s", p, w.Code, w.Body)
		}
	}
	if w := g.call("GET", "/api/projects/proj/apps/fixture/runs/"+mine.ID, ""); w.Code != 200 {
		t.Fatalf("own run: %d %s", w.Code, w.Body)
	}
	// Paths that are not a run id or not this layout are not found.
	paths := []string{"/runs/../../other/apps/fixture", "/runs/" + mine.ID + "/state.db", "/runs/" + mine.ID + "/x/report.md", "/nope"}
	if up := strings.ToUpper(mine.ID); up != mine.ID { // the same id when it happens to have no letter
		paths = append(paths, "/runs/"+up)
	}
	for _, p := range paths {
		if w := g.call("GET", "/api/projects/proj/apps/fixture"+p, ""); w.Code != 404 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	// The history lists only the instance's own runs.
	var v struct{ Runs []appRunView }
	g.decode(g.call("GET", "/api/projects/proj/apps/fixture/runs", ""), &v)
	if len(v.Runs) != 1 || v.Runs[0].ID != mine.ID {
		t.Fatalf("runs %+v", v.Runs)
	}
}

// Controller resolution 5: the run detail has the steps (a when-false step
// says so), the map, and the trial measurements next to what the app
// declares.
func TestAppsRunDetailMeasurements(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := g.trialRun(in, store.StateSucceeded, "ok", map[string]string{"think": "skipped/", "check": "skipped/"})
	t0 := run.StartedAt
	collect := "step-1" + run.ID[1:] // the collect row's principal (trialRun)
	g.mints = []broker.Row{
		{Time: t0.Add(time.Minute), SessionID: collect, Profile: broker.StepActor(in.ID), Entry: "prod",
			AccountID: "123456789012", RoleARN: "arn:aws:iam::123456789012:role/reader", Outcome: broker.OutcomeMinted},
		{Time: t0.Add(2 * time.Minute), SessionID: collect, Profile: broker.StepActor(in.ID), Entry: "prod",
			AccountID: "123456789012", RoleARN: "arn:aws:iam::123456789012:role/reader", Outcome: broker.OutcomeMinted},
		{Time: t0.Add(-time.Hour), SessionID: "step-2222222222222222", Profile: broker.StepActor(in.ID), Entry: "prod",
			Outcome: broker.OutcomeMinted}, // another run's step, before this one
		{Time: run.EndedAt.Add(time.Minute), SessionID: "step-3333333333333333", Profile: broker.StepActor(in.ID), Entry: "late",
			Outcome: broker.OutcomeMinted}, // another run's step, after this one ended
		{Time: t0.Add(3 * time.Minute), SessionID: "step-4444444444444444", Profile: broker.StepActor(in.ID), Entry: "during",
			Outcome: broker.OutcomeMinted}, // in the run's time, but no step of it
	}
	g.keep(in, run.ID, "report", "report.md", "# report")
	var d appRunDetail
	g.decode(g.call("GET", "/api/projects/proj/apps/fixture/runs/"+run.ID, ""), &d)
	if d.Run.ID != run.ID || d.Run.Trigger != "trial" || d.NeedsHash != in.NeedsHash || len(d.Steps) != 4 || !d.HasReport {
		t.Fatalf("detail %+v", d)
	}
	for _, s := range d.Steps {
		switch s.Step {
		case "think", "check":
			if s.Text != AppsSkippedStepText || s.State != "skipped" {
				t.Errorf("skipped step %+v", s)
			}
		case "collect":
			if s.Narrowed || s.PaidRequests != 6 || s.Kind != "code" {
				t.Errorf("collect %+v", s)
			}
		}
	}
	if len(d.Map) != 4 || d.Map[1].ID != "think" || d.Map[1].When != "collect.count > 0" || d.Map[1].Text != AppsSkippedStepText ||
		d.Map[3].Files[0] != "report.md" || d.Map[3].State != "succeeded" {
		t.Fatalf("map %+v", d.Map)
	}
	m := d.Measured
	if m.HostsReached["ce.us-east-1.amazonaws.com"] != 3 || len(m.DeclaredHosts) != 3 || m.AgentCostUSD != 0.42 || m.AgentBudgetUSD != 1.5 ||
		len(m.NotNarrowed) != 1 || m.NotNarrowed[0] != "collect" || len(m.Paid) != 1 || m.Paid[0].Requests != 6 ||
		m.Paid[0].ChargedUSD != 0.06 || m.Paid[0].PerRunRequests != 20 || m.ChargedUSD != 0.06 ||
		len(m.DeclaredActions["demo"]) != 2 || m.Ledger == nil {
		t.Fatalf("measured %+v", m)
	}
	if len(m.Mints) != 1 || m.Mints[0].Count != 2 || m.Mints[0].Connection != "prod" || m.Mints[0].Outcome != "minted" ||
		m.MintsTruncated {
		t.Fatalf("mints %+v", m.Mints)
	}
	// More rows than the API reads: the list says it is cut short.
	g.mints = nil
	for i := 0; i <= appsMintsMax; i++ {
		g.mints = append(g.mints, broker.Row{Time: t0.Add(time.Second), SessionID: collect, Profile: broker.StepActor(in.ID),
			Entry: "prod", Outcome: broker.OutcomeMinted})
	}
	var cut appRunDetail
	g.decode(g.call("GET", "/api/projects/proj/apps/fixture/runs/"+run.ID, ""), &cut)
	if !cut.Measured.MintsTruncated || len(cut.Measured.Mints) != 1 || cut.Measured.Mints[0].Count != appsMintsMax {
		t.Fatalf("truncated mints %+v %v", cut.Measured.Mints, cut.Measured.MintsTruncated)
	}
	g.mints = g.mints[:appsMintsMax]
	g.decode(g.call("GET", "/api/projects/proj/apps/fixture/runs/"+run.ID, ""), &cut)
	if cut.Measured.MintsTruncated || cut.Measured.Mints[0].Count != appsMintsMax {
		t.Fatalf("exactly the most: %+v %v", cut.Measured.Mints, cut.Measured.MintsTruncated)
	}
	// Mints unknown without the audit reader: null, not an empty list.
	g.e.StepMints = nil
	var raw struct {
		Measured map[string]any `json:"measured"`
	}
	g.decode(g.call("GET", "/api/projects/proj/apps/fixture/runs/"+run.ID, ""), &raw)
	if v, ok := raw.Measured["mints"]; !ok || v != nil {
		t.Fatalf("mints without a reader: %v", raw.Measured["mints"])
	}
}

// Controller resolutions 6 and 7: report.md is served as text a page cannot
// run, and only a plain file with one link within the cap is read; the
// findings count reads report.json the same way.
func TestAppsReportServedSafely(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	if w := g.call("GET", "/api/projects/proj/apps/fixture/runs/"+run.ID+"/report.md", ""); w.Code != 404 {
		t.Fatalf("no report: %d", w.Code)
	}
	p := g.keep(in, run.ID, "report", "report.md", "<script>alert(1)</script>")
	w := g.call("GET", "/api/projects/proj/apps/fixture/runs/"+run.ID+"/report.md", "")
	h := w.Header()
	if w.Code != 200 || w.Body.String() != "<script>alert(1)</script>" || h.Get("Content-Security-Policy") != "sandbox" ||
		h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" ||
		!strings.HasPrefix(h.Get("Content-Type"), "text/plain") {
		t.Fatalf("report: %d %v %q", w.Code, h, w.Body)
	}
	secret := filepath.Join(t.TempDir(), "credentials")
	if err := os.WriteFile(secret, []byte("aws_secret_access_key = x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A link planted where the report goes is never followed.
	os.Remove(p)
	if err := os.Symlink(secret, p); err != nil {
		t.Fatal(err)
	}
	w = g.call("GET", "/api/projects/proj/apps/fixture/runs/"+run.ID+"/report.md", "")
	if w.Code == 200 || strings.Contains(w.Body.String(), "aws_secret") {
		t.Fatalf("followed a link: %d %s", w.Code, w.Body)
	}
	// A hard link to a host file is refused too.
	os.Remove(p)
	if err := os.Link(secret, p); err != nil {
		t.Fatal(err)
	}
	w = g.call("GET", "/api/projects/proj/apps/fixture/runs/"+run.ID+"/report.md", "")
	if w.Code == 200 || strings.Contains(w.Body.String(), "aws_secret") {
		t.Fatalf("read a hard link: %d %s", w.Code, w.Body)
	}
	// A linked report.json makes the count unknown, never read.
	j := g.keep(in, run.ID, "report", "report.json", "x")
	os.Remove(j)
	if err := os.Symlink(secret, j); err != nil {
		t.Fatal(err)
	}
	if c := g.card("proj"); c.OpenFindings != nil {
		t.Fatalf("findings through a link: %v", *c.OpenFindings)
	}
	// One over the cap is unknown too.
	os.Remove(j)
	g.keep(in, run.ID, "report", "report.json", `{"findings":[`+strings.Repeat(`1,`, appsFindingsMax/2)+`1]}`)
	if c := g.card("proj"); c.OpenFindings != nil {
		t.Fatalf("findings over the cap: %v", *c.OpenFindings)
	}
}

// Controller resolution 8: with no engine, or an engine whose store did not
// open, every apps endpoint answers the one "apps unavailable" error.
func TestAppsUnavailableWithoutEngine(t *testing.T) {
	for name, e := range map[string]*AppsEngine{"nil": nil, "no service": {}, "no store": {Svc: apps.New(apps.Config{})}} {
		s := &Server{Apps: e}
		gets := []string{"/api/apps", "/api/projects/proj/apps", "/api/projects/proj/apps/fixture",
			"/api/projects/proj/apps/fixture/runs", "/api/projects/proj/apps/fixture/runs/0123456789abcdef",
			"/api/projects/proj/apps/fixture/runs/0123456789abcdef/report.md", "/api/projects/proj/apps/fixture/export",
			"/api/projects/proj/apps/fixture/delete-facts", "/api/projects/proj/apps/fixture/runs/0123456789abcdef/output/collect"}
		for _, p := range gets {
			h := s.handleProjectApps
			if p == "/api/apps" {
				h = s.handleAppsCatalog
			}
			w := do(h, storeReq("GET", p, "", "", credCookie))
			if code, msg := errCode(t, w); w.Code != 503 || code != "apps_unavailable" || msg != appsUnavailableMsg {
				t.Errorf("%s: GET %s: %d %s", name, p, w.Code, w.Body)
			}
		}
		for _, op := range appsPosts {
			w := do(s.handleProjectApps, storeReq("POST", "/api/projects/proj/apps/fixture/"+op, `{}`, "http://"+host, credCookie))
			if code, _ := errCode(t, w); w.Code != 503 || code != "apps_unavailable" {
				t.Errorf("%s: POST %s: %d %s", name, op, w.Code, w.Body)
			}
			// A bearer is still refused (and nothing is audited: no recorder).
			if w := do(s.handleProjectApps, storeReq("POST", "/api/projects/proj/apps/fixture/"+op, `{}`, "http://"+host, credBearer)); w.Code != 403 {
				t.Errorf("%s: bearer POST %s: %d", name, op, w.Code)
			}
		}
	}
	// No scheduler (a newer CuliBox's store): the runs and the time answer it.
	g := newAppsRig(t)
	g.enable("proj")
	g.e.Sched = nil
	for _, op := range []string{"run", "trial", "schedule"} {
		body := `{}`
		if op == "schedule" {
			body = `{"hhmm":"08:30"}`
		}
		if w := g.call("POST", "/api/projects/proj/apps/fixture/"+op, body); w.Code != 503 {
			t.Errorf("no scheduler: %s: %d %s", op, w.Code, w.Body)
		}
	}
	if c := g.card("proj"); c.RunNowLeft != nil {
		t.Fatalf("runs left without a scheduler: %v", *c.RunNowLeft)
	}
}

// Run trial starts in trial; Run now is refused there with the gate's words.
func TestAppsRunNowAndTrial(t *testing.T) {
	g := newAppsRig(t)
	g.enable("proj")
	w := g.call("POST", "/api/projects/proj/apps/fixture/run", `{}`)
	if code, msg := errCode(t, w); w.Code != 409 || code != "refused" || msg != apps.ReasonWaitingApproval {
		t.Fatalf("Run now in trial: %d %s", w.Code, w.Body)
	}
	w = g.call("POST", "/api/projects/proj/apps/fixture/trial", ``)
	if w.Code != 202 {
		t.Fatalf("Run trial: %d %s", w.Code, w.Body)
	}
	var v struct{ App appCard }
	g.decode(w, &v)
	if v.App.App != "fixture" {
		t.Fatalf("card %+v", v.App)
	}
	if w := g.call("POST", "/api/projects/proj/apps/nope/trial", ``); w.Code != 404 {
		t.Fatalf("unknown app: %d", w.Code)
	}
}

// Controller resolution 9 (R16): the time change goes through the
// scheduler's Retime (quiet slot + forget) and the service's audited write.
func TestAppsScheduleTime(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	for _, bad := range []string{`{"hhmm":"7:00"}`, `{"hhmm":"25:00"}`, `{}`} {
		w := g.call("POST", "/api/projects/proj/apps/fixture/schedule", bad)
		if code, _ := errCode(t, w); w.Code != 422 || code != "bad_time" {
			t.Errorf("%s: %d %s", bad, w.Code, w.Body)
		}
	}
	before := len(g.rec.events)
	var v struct{ App appCard }
	g.decode(g.call("POST", "/api/projects/proj/apps/fixture/schedule", `{"hhmm":"08:30"}`), &v)
	if v.App.Schedule == nil || v.App.Schedule.HHMM != "08:30" || v.App.Schedule.Cron != "30 8 * * 1" {
		t.Fatalf("schedule %+v", v.App.Schedule)
	}
	if acts := g.auditActions()[before:]; len(acts) != 1 || acts[0] != "app_schedule" {
		t.Fatalf("audit %v", acts)
	}
	if last, err := g.st.LastSlot(in.ID); err != nil || last.IsZero() {
		t.Fatalf("no quiet slot noted: %v %v", last, err)
	}
}

// Raise, delete facts + delete, and export.
func TestAppsCeilingDeleteExport(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	month := g.now.Format("2006-01")
	if w := g.call("POST", "/api/projects/proj/apps/fixture/ceiling", `{"month":"`+month+`","usd":10}`); w.Code != 409 {
		t.Fatalf("raise with room left: %d %s", w.Code, w.Body)
	}
	if err := g.st.AddLedger(in.ID, month, "demo", 500, 5); err != nil {
		t.Fatal(err)
	}
	if err := g.st.SetPaused(in.ID, apps.PausedBudgetCeiling, ""); err != nil {
		t.Fatal(err)
	}
	c := g.card("proj")
	w := g.call("POST", "/api/projects/proj/apps/fixture/ceiling", `{"month":"`+month+`","usd":`+jsonNum(c.Budget.RaiseToUSD)+`}`)
	if w.Code != 200 {
		t.Fatalf("raise: %d %s", w.Code, w.Body)
	}
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	g.keep(in, run.ID, "report", "report.md", "# r")
	if err := g.st.SetFeedback(store.Feedback{InstanceID: in.ID, RunID: run.ID, FindingID: "f1", Group: "waste", Answer: "real",
		Actor: "secret-actor", At: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	zw := g.call("GET", "/api/projects/proj/apps/fixture/export", "")
	if h := zw.Header(); zw.Code != 200 || h.Get("Content-Type") != "application/zip" ||
		h.Get("Content-Disposition") != `attachment; filename="culibox-app-fixture.zip"` ||
		h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("export: %d %v", zw.Code, zw.Header())
	}
	zr, err := zip.NewReader(bytes.NewReader(zw.Body.Bytes()), int64(zw.Body.Len()))
	if err != nil || len(zr.File) != 2 || zr.File[0].Name != "feedback.json" || !strings.HasSuffix(zr.File[1].Name, "report.md") {
		t.Fatalf("zip %v %v", err, zr)
	}
	fr, err := zr.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	fbody, _ := io.ReadAll(fr)
	fr.Close()
	var fbs []map[string]string
	if err := json.Unmarshal(fbody, &fbs); err != nil || len(fbs) != 1 ||
		fbs[0]["finding_id"] != "f1" || fbs[0]["group"] != "waste" || fbs[0]["answer"] != "real" || fbs[0]["at"] != "2026-12-21T09:00:00Z" ||
		len(fbs[0]) != 4 || strings.Contains(string(fbody), "secret-actor") {
		t.Fatalf("feedback.json = %s (%v); want [{finding_id, group, answer, at}] and no actor", fbody, err)
	}
	var f struct {
		Runs  int    `json:"runs"`
		Token string `json:"facts_token"`
	}
	g.decode(g.call("GET", "/api/projects/proj/apps/fixture/delete-facts", ""), &f)
	if f.Runs != 1 || f.Token == "" {
		t.Fatalf("facts %+v", f)
	}
	if w := g.call("POST", "/api/projects/proj/apps/fixture/delete", `{"facts_token":"x"}`); w.Code != 409 {
		t.Fatalf("delete with another token: %d", w.Code)
	}
	if w := g.call("POST", "/api/projects/proj/apps/fixture/delete", `{"facts_token":"`+f.Token+`"}`); w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if _, err := g.st.GetInstance(in.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("still there: %v", err)
	}
	if w := g.call("GET", "/api/projects/proj/apps/fixture", ""); w.Code != 404 {
		t.Fatalf("card after delete: %d", w.Code)
	}
}

func jsonNum(f float64) string {
	b, _ := json.Marshal(f)
	return string(b)
}

// GET /api/apps lists the catalog.
func TestAppsCatalog(t *testing.T) {
	g := newAppsRig(t)
	var v struct{ Apps []appCatalogView }
	g.decode(g.call("GET", "/api/apps", ""), &v)
	if len(v.Apps) != 1 || v.Apps[0].App != "fixture" || len(v.Apps[0].Steps) != 4 || len(v.Apps[0].Sources) != 1 ||
		v.Apps[0].Sources[0].PaidAPI == nil || v.Apps[0].Schedule.HHMM != "07:00" {
		t.Fatalf("catalog %+v", v.Apps)
	}
	if w := g.call("POST", "/api/apps", ""); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/apps: %d", w.Code)
	}
}

// The catalog says which source of an app reads past skill runs: without it
// such a source looks like one that takes nothing.
func TestAppsCatalogSkillRunsSource(t *testing.T) {
	m := &manifest.Manifest{App: "past", Sources: map[string]manifest.Source{
		"past": {Label: "Past runs", SkillRuns: &manifest.SkillRunsNeed{Param: "skills"}},
		"web":  {Label: "Web", Egress: []string{"feed.example.com"}},
	}}
	b, err := json.Marshal(catalogView("past", "1.0.0", m, time.UTC, time.Now()).Sources)
	if err != nil {
		t.Fatal(err)
	}
	const want = `[{"name":"past","label":"Past runs","aws_actions":[],"egress":[],"skill_runs":true},` +
		`{"name":"web","label":"Web","aws_actions":[],"egress":["feed.example.com"]}]`
	if string(b) != want {
		t.Fatalf("sources = %s\nwant %s", b, want)
	}
}

// pastRunsRig is the web rig with the fixture app as one that reads past skill
// runs: its checker step takes the source.
func pastRunsRig(t *testing.T) *appsRig {
	t.Helper()
	return newAppsRigOf(t, appsFixtureWith(t, func(y string) string {
		for old, next := range map[string]string{
			"state:\n": "  skills:\n    type: skills\n    optional: true\n    label: Skills to watch\nstate:\n",
			"steps:\n": "  past:\n    label: Past runs\n    skill_runs:\n      param: skills\nsteps:\n",
			"    inputs: [think]\n    sources: none\n": "    inputs: [think]\n    sources: past\n",
		} {
			if strings.Count(y, old) != 1 {
				t.Fatalf("the fixture has %q %d times", old, strings.Count(y, old))
			}
			y = strings.Replace(y, old, next, 1)
		}
		return y
	}))
}

func (g *appsRig) pastFolder(project, folder string, boxes bool) {
	g.pmu.Lock()
	defer g.pmu.Unlock()
	p := g.projs[project]
	p.Home, p.SkillFolder, p.SkillBoxes = "/home/u", folder, boxes
	g.projs[project] = p
}

// The card's approval names past conversations and their folder, for the list
// behind See and for the card's line. An app that reads none keeps its view.
func TestAppsApprovalNamesPastConversations(t *testing.T) {
	raw := func(g *appsRig) string { return g.call("GET", "/api/projects/proj/apps", "").Body.String() }
	g := pastRunsRig(t)
	g.pastFolder("proj", "/home/u/code/shop", true)
	want := appPastView{Source: "past", Folder: "~/code/shop"}
	in := g.enable("proj")
	if got := g.card("proj").Approval.PastConversations; got == nil || *got != want {
		t.Fatalf("on trial: %+v", got)
	}
	g.approve(in)
	c := g.card("proj")
	if got := c.Approval.PastConversations; c.State != "approved" || got == nil || *got != want {
		t.Fatalf("%s: %+v", c.State, got)
	}
	if !strings.Contains(raw(g), `"past_conversations":{"source":"past","folder":"~/code/shop"}`) {
		t.Errorf("card %s", raw(g))
	}
	// A folder nobody confirmed is not named: the card waits for a confirm.
	g.pastFolder("proj", "/home/u/code/other", true)
	if got := g.card("proj").Approval.PastConversations; got != nil {
		t.Errorf("after the folder changed: %+v", got)
	}

	plain := newAppsRig(t)
	plain.pastFolder("proj", "/home/u/code/shop", true)
	plain.approved()
	if strings.Contains(raw(plain), "past_conversations") {
		t.Errorf("an app without the source: %s", raw(plain))
	}
}

// With no folder the preview says what is missing and what fixes it.
func TestAppsPreviewNoFolderForPastRuns(t *testing.T) {
	g := pastRunsRig(t)
	got := g.preview("proj").Unmet
	want := []AppsProblem{{Kind: "folder", Text: needs.NoFolderText, Fix: "choose_folder", Source: "past"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unmet %+v, want %+v", got, want)
	}
}

// Every API text a person reads says "project", never "profile".
func TestAppsWordsSayProject(t *testing.T) {
	src, err := os.ReadFile("apps_api.go")
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(src), "\n") {
		if strings.Contains(line, `"`) && strings.Contains(strings.ToLower(line), "profile") &&
			!strings.Contains(line, "SignInProfile") && !strings.Contains(line, "source_profile") {
			t.Errorf("line %d says profile: %s", i+1, line)
		}
	}
}

// Task F2 (A4 carry): the Library's On cell of an app lists the projects
// where the app is turned on, read from the app instances, not from project
// picks (an app is never a pick). A turned-off instance is not "on"; with no
// apps engine an app is on nowhere.
func TestLibraryAppOnInReadsInstances(t *testing.T) {
	g := newAppsRig(t)
	g.s.Library = &fakeLibrary{entries: []library.Entry{
		{Name: "fixture", Kind: library.KindApp, Origin: library.OriginShipped, Source: library.Source{Type: library.SourceBuiltin}},
		{Name: "other-app", Kind: library.KindApp, Origin: library.OriginShipped, Source: library.Source{Type: library.SourceBuiltin}},
	}}
	onIn := func() map[string][]string {
		t.Helper()
		w := do(g.s.handleLibrary, storeReq("GET", "/api/library", "", "http://"+host, credCookie))
		if w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		var got struct {
			Entries []struct {
				Name string   `json:"name"`
				OnIn []string `json:"on_in"`
			} `json:"entries"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		out := map[string][]string{}
		for _, e := range got.Entries {
			out[e.Name] = e.OnIn
		}
		return out
	}
	g.enable("proj")
	g.enable("other")
	if got := onIn(); !reflect.DeepEqual(got, map[string][]string{"fixture": {"other", "proj"}, "other-app": {}}) {
		t.Fatalf("on_in %v", got)
	}
	if w := g.call("POST", "/api/projects/other/apps/fixture/disable", `{}`); w.Code != 200 {
		t.Fatalf("disable: %d %s", w.Code, w.Body)
	}
	if got := onIn(); !reflect.DeepEqual(got["fixture"], []string{"proj"}) {
		t.Fatalf("a turned-off instance is not on: %v", got)
	}
	// A project that no longer exists is not listed: its instance stays (the card says project_missing) but the app is on nowhere there.
	g.enable("other")
	delete(g.projs, "other")
	if got := onIn(); !reflect.DeepEqual(got["fixture"], []string{"proj"}) {
		t.Fatalf("a deleted project is not listed: %v", got)
	}
	g.s.Apps = nil
	if got := onIn(); len(got["fixture"]) != 0 {
		t.Fatalf("no apps engine: on nowhere, got %v", got)
	}
}

// An anchor click that downloads the export is a plain navigation (F5): the browser sends the cookie and Sec-Fetch-Site: same-origin
// (or none for a typed address), and no Origin header. It must get the zip with its attachment headers; a cross-site one must not.
func TestAppsExportByAnAnchorClick(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	g.keep(in, run.ID, "report", "report.md", "# r")
	get := func(site string) *httptest.ResponseRecorder {
		r := storeReq("GET", "/api/projects/proj/apps/fixture/export", "", "", credCookie)
		if site != "" {
			r.Header.Set("Sec-Fetch-Site", site)
		}
		return do(g.s.handleProjectApps, r)
	}
	for _, site := range []string{"same-origin", "none", ""} {
		w := get(site)
		if h := w.Header(); w.Code != 200 || h.Get("Content-Type") != "application/zip" ||
			h.Get("Content-Disposition") != `attachment; filename="culibox-app-fixture.zip"` ||
			h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" {
			t.Fatalf("Sec-Fetch-Site %q: %d %v", site, w.Code, w.Header())
		}
		if _, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len())); err != nil {
			t.Fatalf("Sec-Fetch-Site %q: not a zip: %v", site, err)
		}
	}
	if w := get("cross-site"); w.Code == 200 {
		t.Fatalf("a cross-site export was served: %d", w.Code)
	}
}

func TestAppsRouteSkillUse(t *testing.T) {
	const base, run = "/api/projects/p/apps/a/", "0123456789abcdef"
	for path, want := range map[string]appsRoute{
		base + "runs/" + run + "/use": {project: "p", app: "a", op: "runs", run: run, sub: "use"},
		base + "undo":                 {project: "p", app: "a", op: "undo"},
		base + "skill-changes":        {project: "p", app: "a", op: "skill-changes"},
	} {
		if got, ok := parseAppsRoute(path); !ok || got != want {
			t.Errorf("%s: %+v %v", path, got, ok)
		}
	}
	for _, path := range []string{base + "runs/nothex/use", base + "runs/" + run + "/use/x", base + "undo/" + run + "/use"} {
		if got, ok := parseAppsRoute(path); ok {
			t.Errorf("%s parsed: %+v", path, got)
		}
	}
}
