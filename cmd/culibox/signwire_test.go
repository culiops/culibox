package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/unattended"
)

// ownRig is one CuliBox as serve builds it, with the apps' own sign-in: the real
// engine, broker, audit log, setup and keys. AWS and docker are not real. Whether
// the person is signed in is what the host's own AWS files say.
type ownRig struct {
	*approvalRig
	root     string
	nonce    string // of the agent session s1, on the same connection
	aws      *unattendedAWS
	wire     *unattendedWire
	person   *personMinter // what signs in as the person
	sessions atomic.Int32  // certificate sign-ins that AWS was asked for
	mu       sync.Mutex
	handed   []string // the secret parts of every session AWS gave
}

// personMinter is the person's sign-in: it works while they are signed in.
type personMinter struct {
	calls    atomic.Int32
	signedIn atomic.Bool
}

func (m *personMinter) Mint(context.Context, broker.MintInput) (broker.Creds, error) {
	m.calls.Add(1)
	if !m.signedIn.Load() {
		return broker.Creds{}, broker.ErrSSOExpired
	}
	return broker.Creds{AccessKeyID: "ASIAPERSON", SecretAccessKey: "person-secret", SessionToken: "person-token", Expiration: time.Now().Add(15 * time.Minute)}, nil
}

// ownApps are the apps fixture and second, of one step that reads actions.
func ownApps(version string, actions ...string) *catalog.Catalog {
	files := fstest.MapFS{}
	for _, name := range []string{"fixture", "second"} {
		files[name+"/app.yaml"] = &fstest.MapFile{Data: []byte(`app: ` + name + `
version: ` + version + `
summary: A small test app that reads one number.
workspace: none
schedule:
  default: "0 7 * * *"
  timezone: host
  missed: skip
sources:
  demo:
    label: Demo account
    aws:
      actions: [` + strings.Join(actions, ", ") + `]
    egress: [ce.us-east-1.amazonaws.com]
steps:
  - id: collect
    kind: code
    command: [python3, scripts/collect.py]
    sources: demo
    state: none
    limits:
      minutes: 10
`)}
		files[name+"/scripts/collect.py"] = &fstest.MapFile{Data: []byte("print(1)\n")}
	}
	return catalog.New(files)
}

func newOwnRig(t *testing.T) *ownRig {
	t.Helper()
	o := &ownRig{aws: &unattendedAWS{}, person: &personMinter{}, nonce: broker.NewNonce()}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(home, "aws-config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(home, "none"))
	// No token of this sign-in is on the host: signed out.
	if err := os.WriteFile(filepath.Join(home, "aws-config"), []byte("[profile p]\nsso_account_id = 123456789012\nsso_role_name = R\n"+
		"sso_start_url = https://example.awsapps.com/start\nsso_region = us-east-1\nregion = us-east-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.sessions.Add(1)
		rec := httptest.NewRecorder()
		o.aws.ServeHTTP(rec, r)
		o.keep(rec.Body.Bytes())
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		w.Write(rec.Body.Bytes())
	}))
	t.Cleanup(srv.Close)
	client := unattended.Client{HTTP: srv.Client(), Endpoint: srv.URL}
	o.approvalRig = newApprovalRigWith(t, func(d *appsDeps, pj *fakeAppsProjects) {
		o.root = d.dataDir
		pj.conns[0].Elevate = &config.AWSElevate{RoleARN: unattendedIAM + "role/" + unattendedWrite}
		audit, err := broker.OpenAudit(filepath.Join(o.root, "audit.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { audit.Close() })
		keys := unattended.NewFileKeys(o.root)
		b := broker.New([]byte("0123456789abcdef0123456789abcdef"), func(string) (broker.SessionView, bool) {
			// A box session on the same connection.
			return broker.SessionView{Agent: "proj", Nonce: o.nonce, Boxed: true, Live: true, Exclusive: true, Box: "b", AWSConns: slices.Clone(pj.conns)}, true
		}, unattendedMinter{Base: o.person, Keys: keys, Client: client}, audit)
		b.SetBoxSource(everyBox{})
		d.broker.Hooks.B, d.broker.Minter = b, o.person
		row := &lazyAudit{path: filepath.Join(o.root, "audit.db")}
		t.Cleanup(func() { row.Close() })
		o.wire = startUnattended(unattendedDeps{cfg: config.Config{AppsUnattended: true}, dataDir: o.root, broker: d.broker, audit: row,
			conns:  func() []config.AWSConnection { return slices.Clone(pj.conns) },
			keys:   keys,
			reader: func(context.Context, config.AWSConnection) (unattended.AccountReader, error) { return o.aws, nil },
			client: client,
			caller: func(_ context.Context, _ config.AWSConnection, s unattended.Session) (string, error) {
				return strings.Replace(strings.Replace(s.RoleARN, ":iam:", ":sts:", 1), ":role/", ":assumed-role/", 1) + "/" + s.Serial, nil
			}})
		d.unattended, d.catalog, d.audit = o.wire, ownApps("1.0.0", "ce:GetCostAndUsage"), row
	})
	return o
}

// keep remembers the secret parts of an answer of AWS.
func (o *ownRig) keep(body []byte) {
	var a struct {
		CredentialSet []struct {
			Credentials struct{ SecretAccessKey, SessionToken string }
		}
	}
	if json.Unmarshal(body, &a) != nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, c := range a.CredentialSet {
		o.handed = append(o.handed, c.Credentials.SecretAccessKey, c.Credentials.SessionToken)
	}
}

// turnOn is set up, apply, Check and Turn on, with the person signed in for it as
// it has to be; after it they are signed out.
func (o *ownRig) turnOn() {
	o.t.Helper()
	v, err := o.wire.Start("main", "web")
	if err != nil {
		o.t.Fatal(err)
	}
	o.aws.apply(o.t, v.File)
	o.press()
	o.sessions.Store(0)
}

func (o *ownRig) press() {
	o.t.Helper()
	r, err := o.wire.Check(o.t.Context(), "main", "")
	if err != nil || !r.OK {
		o.t.Fatalf("%v, %+v", err, r.Steps)
	}
	if err := o.wire.TurnOn(o.t.Context(), "main", r.Digest, nil, "web"); err != nil {
		o.t.Fatal(err)
	}
}

func (o *ownRig) target() permission.Target { return o.targetOf(o.in) }

func (o *ownRig) targetOf(in store.Instance) permission.Target {
	o.t.Helper()
	q, err := o.eng.Svc.Request(in.ID)
	if err != nil || len(q.Power.Targets) != 1 {
		o.t.Fatalf("%v, %+v", err, q)
	}
	return q.Power.Targets[0]
}

// second turns on the other app of the catalog, and approves it.
func (o *ownRig) second() store.Instance {
	o.t.Helper()
	res, err := o.eng.Svc.Preview("proj", "second", nil)
	if err != nil {
		o.t.Fatal(err)
	}
	in, err := o.eng.Svc.Enable("proj", "second", nil, nil, res.NeedsHash, "web")
	if err != nil {
		o.t.Fatal(err)
	}
	in = approveFixture(o.t, o.eng, in)
	if err := o.eng.Store.SetStateVersion(in.ID, in.Version); err != nil {
		o.t.Fatal(err)
	}
	return in
}

// scheduled runs an app as its schedule does. during is called while its step's box
// runs, with what the box asks CuliBox for a credential with; nil: the box asks once.
func (o *ownRig) scheduled(in store.Instance, during func(ask func() *httptest.ResponseRecorder)) store.Run {
	o.t.Helper()
	for _, f := range []string{"step.token", "step.go", "output.json"} {
		os.Remove(filepath.Join(o.dir, f))
	}
	if during == nil {
		during = func(ask func() *httptest.ResponseRecorder) { ask() }
	}
	done := make(chan store.Run, 1)
	go func() {
		row, err := o.eng.runner.Run(context.Background(), runner.Request{InstanceID: in.ID, Trigger: "schedule", Slot: time.Now()})
		if err != nil {
			o.t.Errorf("Run: %v", err)
		}
		done <- row
	}()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case row := <-done:
			return row
		case <-deadline:
			o.t.Fatal("no step box, and no end of the run")
		case <-time.After(20 * time.Millisecond):
		}
		tok, err := os.ReadFile(filepath.Join(o.dir, "step.token"))
		if err != nil {
			continue
		}
		got := false
		during(func() *httptest.ResponseRecorder {
			w := o.ask(string(tok))
			got = w.Code == http.StatusOK
			return w
		})
		if got { // the app's own tool: it works with a credential, and fails without
			o.write("output.json", `{"count":1}`)
		}
		o.write("step.go", "")
		return <-done
	}
}

func (o *ownRig) boxStarted() bool {
	_, err := os.Stat(filepath.Join(o.dir, "step.token"))
	return err == nil
}

func (o *ownRig) write(name, text string) {
	o.t.Helper()
	if err := os.WriteFile(filepath.Join(o.dir, name), []byte(text), 0o600); err != nil {
		o.t.Fatal(err)
	}
}

// rows are the audit rows of an app's credentials, newest first.
func (o *ownRig) rows(in store.Instance) []broker.Row {
	o.t.Helper()
	a, err := broker.OpenAudit(filepath.Join(o.root, "audit.db"))
	if err != nil {
		o.t.Fatal(err)
	}
	defer a.Close()
	ids, err := a.SessionIDs()
	if err != nil {
		o.t.Fatal(err)
	}
	rows, err := a.StepRows("app:"+in.ID, ids, 100)
	if err != nil {
		o.t.Fatal(err)
	}
	return rows
}

// refused checks a run that got nothing: need_unmet, in words that say what to press.
func (o *ownRig) refused(name string, row store.Run, words ...string) {
	o.t.Helper()
	if row.State != store.StateFailed || row.Class != string(runner.ClassNeedUnmet) {
		o.t.Errorf("%s: run %s/%s (%s), want need_unmet", name, row.State, row.Class, row.Reason)
	}
	for _, w := range words {
		if !strings.Contains(row.Reason, w) {
			o.t.Errorf("%s: %q lacks %q", name, row.Reason, w)
		}
	}
}

// Signed out and turned on: the scheduled run succeeds, with a credential of the
// app's own role. The log says so, and no secret is in what CuliBox writes.
func TestUnattendedStepNeedsNoSignIn(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	o := newOwnRig(t)
	if row := o.scheduled(o.in, nil); row.Class != string(runner.ClassAuth) {
		t.Fatalf("before: run %s/%s (%s), want signed out", row.State, row.Class, row.Reason)
	}
	o.turnOn()
	tg := o.target()
	var w *httptest.ResponseRecorder
	row := o.scheduled(o.in, func(ask func() *httptest.ResponseRecorder) { ask(); w = ask() })
	if row.State != store.StateSucceeded {
		t.Fatalf("run %s/%s (%s)", row.State, row.Class, row.Reason)
	}
	var got struct {
		AccessKeyId string
		Expiration  time.Time
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.AccessKeyId == "" || !got.Expiration.After(time.Now()) || got.Expiration.After(time.Now().Add(15*time.Minute)) {
		t.Errorf("%v, %+v", err, got)
	}
	if o.person.calls.Load() != 0 || o.sessions.Load() != 1 {
		t.Errorf("the person's sign-in was asked %d times, AWS for %d sessions", o.person.calls.Load(), o.sessions.Load())
	}
	r := o.rows(o.in)[0]
	if r.Outcome != broker.OutcomeMinted || r.RoleARN != tg.Identity || r.AccountID != unattendedAcct || r.Mode != broker.ModeUnattended ||
		len(r.SourceIdentity) != 32 || r.Narrowed != permission.PremadeRole || r.Entry != "main" || !strings.Contains(r.RoleARN, ":role/agentbox-app-fixture-") {
		t.Errorf("row %+v", r)
	}

	// Refusals write too.
	o.aws.mu.Lock()
	o.aws.trust = map[string]string{}
	o.aws.mu.Unlock()
	o.scheduled(o.in, nil)
	o.noSecret("the log of CuliBox", logged.Bytes())
	for _, f := range []string{"audit.db", "audit.db-wal", "apps/apps.db", "apps/apps.db-wal"} {
		if b, err := os.ReadFile(filepath.Join(o.root, f)); err == nil {
			o.noSecret(f, b)
		} else if !strings.HasSuffix(f, "-wal") {
			t.Error(err)
		}
	}
}

func (o *ownRig) noSecret(where string, b []byte) {
	o.t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	secrets := slices.Clone(o.handed)
	files, _ := filepath.Glob(filepath.Join(o.root, "unattended", "*", "ca.pem"))
	for _, f := range files {
		pem, err := os.ReadFile(f)
		if err != nil {
			o.t.Fatal(err)
		}
		if i := bytes.Index(pem, []byte("PRIVATE KEY-----\n")); i >= 0 {
			secrets = append(secrets, string(pem[i+17:i+17+40]))
		}
	}
	if len(o.handed) == 0 || len(secrets) == len(o.handed) {
		o.t.Fatalf("%d secrets of sessions and %d keys to look for", len(o.handed), len(secrets)-len(o.handed))
	}
	for _, s := range secrets {
		if s != "" && bytes.Contains(b, []byte(s)) {
			o.t.Errorf("a secret is in %s", where)
		}
	}
}

// state rewrites what the setup keeps about the connection.
func (o *ownRig) state(edit func(m map[string]any)) {
	o.t.Helper()
	files, _ := filepath.Glob(filepath.Join(o.root, "unattended", "*", "state.json"))
	if len(files) != 1 {
		o.t.Fatalf("states %v", files)
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		o.t.Fatal(err)
	}
	m := map[string]any{}
	if err := json.Unmarshal(b, &m); err != nil {
		o.t.Fatal(err)
	}
	edit(m)
	if b, err = json.Marshal(m); err == nil {
		err = os.WriteFile(files[0], b, 0o600)
	}
	if err != nil {
		o.t.Fatal(err)
	}
}

// While the record names the app's own role, nothing stands in for it: whatever is
// wrong with it, the run gets nothing and says what to press, also when the person is
// signed in and their sign-in would work.
func TestNoFallback(t *testing.T) {
	removeKey := func(o *ownRig) {
		files, _ := filepath.Glob(filepath.Join(o.root, "unattended", "*", "ca.pem"))
		if len(files) != 1 || os.Remove(files[0]) != nil {
			o.t.Fatalf("keys %v", files)
		}
	}
	for name, tc := range map[string]struct {
		break_ func(o *ownRig)
		words  []string
		asked  int32 // sessions that AWS was asked for
	}{
		"the key is gone": {removeKey, []string{"key for this connection is not on this computer", "Press Fix or Turn off"}, 0},
		"AWS refuses the session": {func(o *ownRig) {
			o.aws.mu.Lock()
			o.aws.trust = map[string]string{}
			o.aws.mu.Unlock()
		}, []string{"AWS did not let this app in", "press Fix or Turn off"}, 1},
		"the setup is broken": {func(o *ownRig) {
			o.state(func(m map[string]any) { m["phase"], m["broken"] = "broken", "The trust anchor is another one." })
		}, []string{"The trust anchor is another one", "Press Fix or Turn off"}, 0},
		"it is off, and the record is not changed": {func(o *ownRig) {
			o.state(func(m map[string]any) { m["phase"] = "off" })
		}, []string{apps.ReasonSigningChanged}, 0}, // a confirm gives it the person's sign-in
		"the app is not covered": {func(o *ownRig) {
			o.state(func(m map[string]any) { m["applied"].([]any)[0].(map[string]any)["app"] = "other" })
		}, []string{"does not cover this app", "apply the updated file", "Turn off"}, 0},
	} {
		for _, signedIn := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, signed in %v", name, signedIn), func(t *testing.T) {
				o := newOwnRig(t)
				o.turnOn()
				o.person.signedIn.Store(signedIn)
				tc.break_(o)
				o.refused(name, o.scheduled(o.in, nil), tc.words...)
				if o.person.calls.Load() != 0 || o.sessions.Load() != tc.asked {
					t.Errorf("the person's sign-in was asked %d times, AWS for %d sessions, want 0 and %d", o.person.calls.Load(), o.sessions.Load(), tc.asked)
				}
				for _, r := range o.rows(o.in) {
					if r.Outcome == broker.OutcomeMinted {
						t.Errorf("row %+v", r)
					}
				}
				if o.boxStarted() != (tc.asked > 0) {
					t.Errorf("a box started: %v", o.boxStarted())
				}
			})
		}
	}
	// While the step's box runs, too: the credential it has is not given again.
	t.Run("the key goes while the step runs", func(t *testing.T) {
		o := newOwnRig(t)
		o.turnOn()
		o.person.signedIn.Store(true)
		o.refused("during", o.scheduled(o.in, func(ask func() *httptest.ResponseRecorder) {
			if w := ask(); w.Code != http.StatusOK {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			removeKey(o)
			if w := ask(); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "key") {
				t.Errorf("%d %s", w.Code, w.Body)
			}
		}), "Press Fix or Turn off")
		if o.person.calls.Load() != 0 {
			t.Error("the person's sign-in was asked")
		}
	})
	// The other way round: the connection is on, and the record names the person's
	// sign-in. It is not opened as the app's role either.
	t.Run("the record names the person's sign-in", func(t *testing.T) {
		o := newOwnRig(t)
		o.turnOn()
		dir, saved := filepath.Join(o.root, "unattended"), filepath.Join(o.root, "saved")
		if err := os.CopyFS(saved, os.DirFS(dir)); err != nil {
			t.Fatal(err)
		}
		if err := o.wire.TurnOff("main", "web"); err != nil {
			t.Fatal(err)
		}
		if tg := o.target(); tg.NarrowedBy != permission.PerTask {
			t.Fatalf("record %+v", tg)
		}
		if err := errors.Join(os.RemoveAll(dir), os.Rename(saved, dir), filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
			if err == nil && e.IsDir() {
				return os.Chmod(p, 0o700)
			}
			return errors.Join(err, os.Chmod(p, 0o600))
		})); err != nil {
			t.Fatal(err)
		}
		if on, err := o.wire.Signs("main"); !on || err != nil {
			t.Fatalf("on %v, %v", on, err)
		}
		o.person.signedIn.Store(true)
		o.sessions.Store(0)
		o.refused("per task", o.scheduled(o.in, nil), apps.ReasonSigningChanged)
		if o.sessions.Load() != 0 || o.person.calls.Load() != 0 || o.boxStarted() {
			t.Errorf("%d sessions, %d of the person, a box started %v", o.sessions.Load(), o.person.calls.Load(), o.boxStarted())
		}
	})
}

// Turn off while a run goes: its next credential is refused, and is not made with
// the person's sign-in. The next run is the person's again.
func TestTurnOffDuringARun(t *testing.T) {
	o := newOwnRig(t)
	o.turnOn()
	o.person.signedIn.Store(true)
	row := o.scheduled(o.in, func(ask func() *httptest.ResponseRecorder) {
		if w := ask(); w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if err := o.wire.TurnOff("main", "web"); err != nil {
			t.Fatal(err)
		}
		if w := ask(); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "Secret") {
			t.Errorf("after Turn off: %d %s", w.Code, w.Body)
		}
	})
	o.refused("turned off", row, apps.ReasonReplaced)
	if o.person.calls.Load() != 0 || o.sessions.Load() != 1 {
		t.Errorf("the person's sign-in was asked %d times, AWS for %d sessions", o.person.calls.Load(), o.sessions.Load())
	}
	if tg := o.target(); tg.NarrowedBy != permission.PerTask {
		t.Errorf("record %+v", tg)
	}
}

// A new app on a connection that is on: the list before it is turned on says that the
// file has to be applied again, and is no reason against turning it on.
func TestTurnOnNotCovered(t *testing.T) {
	o := newOwnRig(t)
	o.turnOn()
	_, pw, err := o.eng.Svc.PreviewPower("proj", "second", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if list := o.eng.Svc.OwnRoles("second", pw); len(list) != 1 || list[0].State != apps.OwnRoleNotCovered || !strings.Contains(list[0].Text, "apply the updated file") {
		t.Errorf("%+v", list)
	}
	in := o.second()
	if cfg := appsScheduleConfig(o.eng.Store, o.eng.runner, o.eng.Svc, o.eng.deps); !strings.Contains(cfg.OwnRole("second", permission.Power{Targets: []permission.Target{o.targetOf(in)}}), "apply the updated file") ||
		cfg.OwnRole("fixture", permission.Power{Targets: []permission.Target{o.target()}}) != "" {
		t.Error("the scheduler is not told which of the two cannot run")
	}
	if !in.Enabled || o.targetOf(in).NarrowedBy != permission.PremadeRole {
		t.Errorf("turned on: %+v, %+v", in, o.targetOf(in))
	}
}

// One app that the applied file does not cover stops alone, until it is applied again.
func TestOtherAppsGoOn(t *testing.T) {
	o := newOwnRig(t)
	o.turnOn()
	in := o.second()
	o.refused("not covered", o.scheduled(in, nil), "apply the updated file")
	if row := o.scheduled(o.in, nil); row.State != store.StateSucceeded {
		t.Errorf("the covered app: run %s/%s (%s)", row.State, row.Class, row.Reason)
	}
	v, err := o.wire.View("main")
	if err != nil {
		t.Fatal(err)
	}
	o.aws.apply(t, v.File)
	o.press()
	if row := o.scheduled(in, nil); row.State != store.StateSucceeded {
		t.Errorf("applied again: run %s/%s (%s)", row.State, row.Class, row.Reason)
	}
	if o.person.calls.Load() != 0 {
		t.Error("the person's sign-in was asked")
	}
}

// Nobody is asked to sign in for a connection that needs no sign-in: not before a
// run, not before a slot, not on the card.
func TestNoSignInNagging(t *testing.T) {
	o := newOwnRig(t)
	conns := func() int {
		list, err := appsScheduleConfig(o.eng.Store, o.eng.runner, o.eng.Svc, o.eng.deps).SignInConns(o.in)
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	asks := func() (any, bool) {
		if p, ok := o.eng.Sched.SignInNow(t.Context(), o.in.ID); ok {
			return p, ok
		}
		return o.eng.Sched.SignedOut(t.Context(), o.in.ID)
	}
	if _, ok := asks(); conns() != 1 || !ok {
		t.Fatalf("before: %d connections, asks %v", conns(), ok)
	}
	o.turnOn()
	if p, ok := asks(); conns() != 0 || ok {
		t.Errorf("on: %d connections, asks %+v", conns(), p)
	}
	// Broken: signing in would not help.
	o.state(func(m map[string]any) { m["phase"], m["broken"] = "broken", "x" })
	if p, ok := asks(); conns() != 0 || ok {
		t.Errorf("broken: %d connections, asks %+v", conns(), p)
	}
	if err := o.wire.TurnOff("main", "web"); err != nil {
		t.Fatal(err)
	}
	if _, ok := asks(); conns() != 1 || !ok {
		t.Errorf("off: %d connections, asks %v", conns(), ok)
	}
}

// An agent session on the same connection signs in as the person, as ever.
func TestSessionsKeepSSO(t *testing.T) {
	o := newOwnRig(t)
	o.turnOn()
	o.person.signedIn.Store(true)
	req := httptest.NewRequest(http.MethodPost, "/v1/credentials", strings.NewReader(`{"name":"main"}`))
	req.RemoteAddr = "100.64.0.9:4000"
	req.Header.Set("Authorization", "Bearer "+o.b.Token("s1", o.nonce))
	w := httptest.NewRecorder()
	o.b.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "ASIAPERSON") || o.person.calls.Load() != 1 || o.sessions.Load() != 0 {
		t.Errorf("%d %s; the person's sign-in was asked %d times, AWS for %d sessions", w.Code, w.Body, o.person.calls.Load(), o.sessions.Load())
	}
}

// A new version that asks for more waits for the person, as ever. Confirmed, it needs
// the updated file, and until then it gets nothing.
func TestAppUpdateGrows(t *testing.T) {
	o := newOwnRig(t)
	o.turnOn()
	o.eng.Svc.SetCatalog(ownApps("1.1.0", "ce:GetCostAndUsage", "ce:GetTags"))
	if err := o.eng.Svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	in, err := o.eng.Store.GetInstance(o.in.ID)
	if err != nil || in.Paused != apps.PausedNeedReconfirm {
		t.Fatalf("%v, paused %q", err, in.Paused)
	}
	res, pw, err := o.eng.Svc.PreviewPower("proj", "fixture", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if list := o.eng.Svc.OwnRoles("fixture", pw); len(list) != 1 || list[0].State != apps.OwnRoleNotCovered || !strings.Contains(list[0].Text, "apply the updated file") {
		t.Errorf("the list to confirm: %+v", list)
	}
	if err := o.eng.Svc.Reconfirm("proj", "fixture", nil, nil, res.NeedsHash, "web"); err != nil {
		t.Fatal(err)
	}
	if in, err = o.eng.Store.GetInstance(o.in.ID); err != nil || in.Paused != "" {
		t.Fatalf("%v, paused %q (%s)", err, in.Paused, in.PauseReason)
	}
	if o.target().NarrowedBy != permission.PremadeRole {
		t.Errorf("record %+v", o.target())
	}
	if list := o.eng.Svc.OwnRoles("fixture", permission.Power{Targets: []permission.Target{o.target()}}); len(list) != 1 || list[0].State != apps.OwnRoleNotCovered {
		t.Errorf("confirmed: %+v", list)
	}
}

// ---- the minter ----

func TestUnattendedMinter(t *testing.T) {
	person := &personMinter{}
	person.signedIn.Store(true)
	aws := &unattendedAWS{}
	srv := httptest.NewServer(aws)
	defer srv.Close()
	m := unattendedMinter{Base: person, Keys: unattended.NewFileKeys(t.TempDir()), Client: unattended.Client{HTTP: srv.Client(), Endpoint: srv.URL}}
	if c, err := m.Mint(t.Context(), broker.MintInput{SourceProfile: "p"}); err != nil || c.AccessKeyID != "ASIAPERSON" {
		t.Errorf("%+v, %v", c, err)
	}
	role := &broker.UnattendedRole{Setup: "0a0a0a0a", Connection: "main", App: "fixture", Region: "us-east-1", RoleARN: unattendedIAM + "role/agentbox-app-fixture-0a0a0a0a-01020304",
		AnchorARN:  "arn:aws:rolesanywhere:us-east-1:" + unattendedAcct + ":trust-anchor/00000000-0000-4000-8000-000000000001",
		ProfileARN: "arn:aws:rolesanywhere:us-east-1:" + unattendedAcct + ":profile/00000000-0000-4000-8000-000000000001"}
	if _, err := m.Mint(t.Context(), broker.MintInput{Unattended: role}); !errors.Is(err, unattended.ErrNoKey) {
		t.Errorf("no key: %v", err)
	}
	ca, err := unattended.NewCA(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Keys.Save("0a0a0a0a", ca); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Mint(t.Context(), broker.MintInput{Unattended: role}); !errors.Is(err, unattended.ErrRefused) {
		t.Errorf("an account that knows nothing of it: %v", err)
	}
	if person.calls.Load() != 1 {
		t.Errorf("the person's sign-in was asked %d times", person.calls.Load())
	}
}

// What the plain minter can do besides minting, the broker that serve starts can do
// too: profiles of one SSO session share a sign-in, whatever apps_unattended says.
func TestBrokerKeepsWhatItsMinterCanDo(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(home, "none"))
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(home, "aws-config"))
	if err := os.WriteFile(filepath.Join(home, "aws-config"), []byte("[profile a]\nsso_session = corp\nsso_account_id = 123456789012\nsso_role_name = R\n"+
		"[profile b]\nsso_session = corp\nsso_account_id = 111122223333\nsso_role_name = R\n"+
		"[sso-session corp]\nsso_start_url = https://example.awsapps.com/start\nsso_region = us-east-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := resolved(t, shortRoot(t))
	svc, err := startBroker(root, root, "linux", 0, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Stop(context.Background()) })
	page := &awsCredService{minter: svc.Minter}
	for _, p := range []string{"a", "b"} {
		if got := svc.Hooks.B.SourceKeyOf(p); got != "corp" || page.ssoKey(p) != got {
			t.Errorf("profile %s: the broker says %q, the page %q", p, got, page.ssoKey(p))
		}
	}
	if k, err := (unattendedMinter{Base: &personMinter{}}).SourceKey(t.Context(), "a"); k != "a" || err != nil {
		t.Errorf("a base that does not say: %q, %v", k, err)
	}
}

// A minter is asked by a type assertion what else it can do, and a wrapper that does
// not pass that on fails without a word. A new assertion has to be passed on by
// unattendedMinter, and then named here.
//
// It reads the text, and so only sees an assertion on something whose name ends in
// "minter". Not seen: one on a minter under another name (m := b.minter; m.(X)), or on
// what a call gives (Minter(m).(X)).
func TestMinterAssertionsArePassedOn(t *testing.T) {
	assertion := regexp.MustCompile(`(?i)minter\)?\.\(([^)]+)\)`)
	for _, s := range []string{"b.minter.(X)", "svc.Minter.(X)", "stsMinter.(X)", "b.stsMinter.(X)", "(b.minter).(X)", "switch minter.(type)"} {
		if !assertion.MatchString(s) {
			t.Errorf("%s is not seen", s)
		}
	}
	found := 0
	for _, dir := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			b, err := os.ReadFile(p)
			for _, m := range assertion.FindAllStringSubmatch(string(b), -1) {
				if found++; strings.TrimPrefix(m[1], "broker.") != "SourceKeyer" {
					t.Errorf("%s asks a minter for %s: does unattendedMinter pass it on?", p, m[1])
				}
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if found != 2 {
		t.Errorf("%d assertions on a minter, want the broker's and the page's", found)
	}
}

// The broker that serve starts knows both ways, and keeps its keys where the setup
// does: a step with a role and no key is refused for the key, and one with a key gets
// past that. The role names no trust anchor, so AWS is never asked.
func TestBrokerIsStartedWithBothWays(t *testing.T) {
	root := resolved(t, shortRoot(t))
	svc, err := startBroker(root, root, "linux", 0, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Stop(context.Background()) })
	if _, ok := svc.Minter.(broker.STSMinter); !ok {
		t.Errorf("the page's own checks sign in with %T", svc.Minter)
	}
	b := svc.Hooks.B
	b.SetBoxSource(everyBox{})
	b.SetApprovals(yesApprovals{})
	conn := config.AWSConnection{Name: "main", AWSBinding: config.AWSBinding{SourceProfile: "p", RoleARN: unattendedIAM + "role/x", Region: "us-east-1"}}
	tok, err := b.AddStep(broker.StepGrant{ID: "step-00000000000000aa", Box: "ab-step-00000000000000aa", Instance: "0123456789abcdef", TTL: time.Minute,
		Approval: broker.StepApproval{RequestID: "q", NeedsHash: "h"},
		Conns: []broker.StepConn{{Conn: conn, Actions: []string{"ce:GetTags"}, Unattended: &broker.UnattendedRole{Setup: "0a0a0a0a", Connection: "main",
			App: "fixture", Region: "us-east-1", RoleARN: unattendedIAM + "role/agentbox-app-fixture-0a0a0a0a-01020304"}}}})
	if err != nil {
		t.Fatal(err)
	}
	(&approvalRig{b: b}).ask(tok)
	if err := b.StepRefused("step-00000000000000aa"); !errors.Is(err, unattended.ErrNoKey) {
		t.Errorf("%v, want no key", err)
	}
	if runtime.GOOS == "darwin" {
		return // the broker reads the login Keychain there, and no test writes to that
	}
	ca, err := unattended.NewCA(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := unattended.NewFileKeys(root).Save("0a0a0a0a", ca); err != nil {
		t.Fatal(err)
	}
	(&approvalRig{b: b}).ask(tok)
	if err := b.StepRefused("step-00000000000000aa"); err == nil || errors.Is(err, unattended.ErrNoKey) || !strings.Contains(err.Error(), "ARN") {
		t.Errorf("with a key: %v, want the missing trust anchor", err)
	}
}

type yesApprovals struct{}

func (yesApprovals) Narrowing(string, string) (permission.Narrowing, error) {
	return permission.PremadeRole, nil
}
func (yesApprovals) Check(broker.StepApproval, permission.Target, time.Time) error { return nil }
func (yesApprovals) Narrowed(string, string) error                                 { return nil }
func (yesApprovals) AppRole(string, string) (*broker.UnattendedRole, error)        { return nil, nil }
