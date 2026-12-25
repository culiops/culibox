package main

import (
	"context"
	"crypto/sha1"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/permission"
)

// approvalRig is the engine as serve builds it (startApps), over a real broker, a
// real egress service and a real box layer. Only the docker CLI and AWS are not
// real: the CLI hands the test a step's token and waits, then fails the step.
type approvalRig struct {
	t   *testing.T
	eng *appsEngine
	pj  *fakeAppsProjects
	b   *broker.Broker
	in  store.Instance
	// step.token appears when a step box runs; step.go lets it end, as a success
	// when output.json is there too.
	dir string
}

type everyBox struct{}

func (everyBox) SourceOK(context.Context, string, netip.Addr) bool { return true }

type awsAnswers struct{}

func (awsAnswers) Mint(context.Context, broker.MintInput) (broker.Creds, error) {
	return broker.Creds{AccessKeyID: "id", SecretAccessKey: "secret", SessionToken: "token", Expiration: time.Now().Add(time.Hour)}, nil
}

type noRows struct{}

func (noRows) Record(broker.Row) error { return nil }

func newApprovalRig(t *testing.T) *approvalRig {
	return newApprovalRigWith(t, func(*appsDeps, *fakeAppsProjects) {})
}

// newApprovalRigWith is newApprovalRig with the config, the projects and the broker
// edited before the engine starts.
func newApprovalRigWith(t *testing.T, edit func(d *appsDeps, pj *fakeAppsProjects)) *approvalRig {
	t.Helper()
	d, pj, _ := appsTestDeps(t)
	net, dir := statefulEgressDocker(t)
	bin := filepath.Join(dir, "docker-steps")
	script := `#!/bin/sh
d=` + dir + `
case "$1 $*" in
"run "*"--name ab-step-"*) printf %s "$` + broker.TokenEnv + `" > "$d/tmp"; mv "$d/tmp" "$d/step.token"
	n=0; until [ -f "$d/step.go" ] || [ $n -gt 400 ]; do n=$((n+1)); sleep 0.05; done
	[ -f "$d/output.json" ] || exit 1
	for a; do case "$a" in type=bind,src=*,dst=/work/out) o=${a#type=bind,src=}; cp "$d/output.json" "${o%,dst=/work/out}/output.json" ;; esac; done
	exit 0 ;;
"info "*) echo 8589934592; exit 0 ;;
esac
exec ` + net + ` "$@"
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	root := resolved(t, shortRoot(t)) // macOS reaches /tmp through a link
	l, err := newBoxLayer(config.Config{DockerBin: bin}, root, root, "linux", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	l.egressProbe = func(context.Context, *egress.Proxy, string, egress.ProbeTarget, egress.ExecInput) error { return nil }
	// The egress service in its macOS shape listens on loopback, which a test may.
	_, d.egress, _ = recheckBox(t, "darwin")
	d.layer, d.dataDir = l, root
	r := &approvalRig{t: t, pj: pj, dir: dir}
	r.b = broker.New([]byte("0123456789abcdef0123456789abcdef"), func(string) (broker.SessionView, bool) { return broker.SessionView{}, false }, awsAnswers{}, noRows{})
	r.b.SetBoxSource(everyBox{})
	d.broker = &brokerService{Hooks: broker.Hooks{B: r.b, StateRoot: l.stateRoot, EP: broker.Endpoint{BoxURL: "http://172.29.72.1:9999"}}}
	edit(&d, pj)
	r.b = d.broker.Hooks.B
	r.eng = startApps(d)
	t.Cleanup(func() { r.eng.Begin(); r.eng.Wait(5 * time.Second) })
	r.eng.Sched.Stop() // its own look at the approvals would come in between; the tests start the runs
	r.in = approveFixture(t, r.eng, enableFixture(t, r.eng.Svc))
	if err := r.eng.Store.SetStateVersion(r.in.ID, r.in.Version); err != nil { // no migration before the first step
		t.Fatal(err)
	}
	return r
}

// start runs the app and returns when its first step box is running, with the
// token of the box, and the ended run.
func (r *approvalRig) start() (token string, ended <-chan store.Run) {
	r.t.Helper()
	done := make(chan store.Run, 1)
	go func() {
		row, err := r.eng.runner.Run(context.Background(), runner.Request{InstanceID: r.in.ID, Trigger: "now"})
		if err != nil {
			r.t.Errorf("Run: %v", err)
		}
		done <- row
	}()
	deadline := time.After(20 * time.Second)
	for {
		if b, err := os.ReadFile(filepath.Join(r.dir, "step.token")); err == nil {
			return string(b), done
		}
		select {
		case row := <-done:
			r.t.Fatalf("the run ended before its first step box: %s/%s (%s)", row.State, row.Class, row.Reason)
		case <-deadline:
			r.t.Fatal("no step box")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// ask is the step box asking for a credential.
func (r *approvalRig) ask(token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/credentials", strings.NewReader(`{"name":"main"}`))
	req.RemoteAddr = "100.64.0.9:4000"
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.b.Handler().ServeHTTP(w, req)
	return w
}

// The daemon as it is wired: an approval that ends, or is stopped, while a run
// goes stops the credentials of that run at once, the cached one included, and the
// run ends in words.
func TestStoppedApprovalStopsARunInProgress(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(r *approvalRig, q permission.Request) error
		words  func(q permission.Request) string
	}{
		"stopped": {func(r *approvalRig, _ permission.Request) error { return r.eng.Svc.Disable("proj", "fixture", "web") },
			func(permission.Request) string { return apps.ReasonStopped }},
		"ended": {func(r *approvalRig, q permission.Request) error { return r.eng.Svc.Tick(q.EndsAt) },
			// By the broker's clock that end is still to come: no date is said.
			func(permission.Request) string { return apps.EndedWords(time.Time{}) }},
	} {
		t.Run(name, func(t *testing.T) {
			r := newApprovalRig(t)
			q, err := r.eng.Svc.Request(r.in.ID)
			if err != nil {
				t.Fatal(err)
			}
			tok, ended := r.start()
			if w := r.ask(tok); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "secret") {
				t.Fatalf("the approved run got %d %s", w.Code, w.Body)
			}
			if err := tc.change(r, q); err != nil {
				t.Fatal(err)
			}
			if w := r.ask(tok); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "secret") {
				t.Fatalf("after it was over the run got %d %s", w.Code, w.Body)
			}
			if err := os.WriteFile(filepath.Join(r.dir, "step.go"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			row := <-ended
			if row.State != store.StateFailed || row.Class != string(runner.ClassNeedUnmet) || row.Reason != "step collect: "+tc.words(q) {
				t.Fatalf("run %s/%s (%s); want need_unmet with %q", row.State, row.Class, row.Reason, tc.words(q))
			}
		})
	}
}

// The runner of the daemon asks the service before a step: a connection that
// signs in as another role starts no box, and the app waits for a confirm.
func TestRunStopsBeforeABoxWhenSigningChanged(t *testing.T) {
	r := newApprovalRig(t)
	r.pj.mu.Lock()
	r.pj.conns[0].RoleARN = "arn:aws:iam::123456789012:role/other"
	r.pj.mu.Unlock()
	row, err := r.eng.runner.Run(context.Background(), runner.Request{InstanceID: r.in.ID, Trigger: "now"})
	if err != nil {
		t.Fatal(err)
	}
	if row.Class != string(runner.ClassNeedUnmet) || row.Reason != "step collect: "+apps.ReasonSigningChanged {
		t.Fatalf("run %s/%s (%s)", row.State, row.Class, row.Reason)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "step.token")); err == nil {
		t.Fatal("a step box ran")
	}
	in, err := r.eng.Store.GetInstance(r.in.ID)
	if err != nil || in.Paused != apps.PausedNeedReconfirm || in.ApprovedHash != "" {
		t.Fatalf("instance %+v, %v", in, err)
	}
	if q, err := r.eng.Svc.Request(r.in.ID); err != nil || q.State != permission.Void {
		t.Fatalf("record %+v, %v", q, err)
	}
}

type scoperStub struct{ asked int }

func (s *scoperStub) Scope(context.Context, broker.Creds, string, string, string) (broker.Creds, error) {
	s.asked++
	return broker.Creds{AccessKeyID: "limited", SecretAccessKey: "l", SessionToken: "lt", Expiration: time.Now().Add(15 * time.Minute),
		Principal: "arn:aws:sts::123456789012:assumed-role/AWSReservedSSO_ReadOnly_0123456789abcdef/someone"}, nil
}

// apps_scoped_sso, from the config to the credential a step's box gets on an SSO
// connection: off, AWS is not asked; on, it is, and the approval says so after.
func TestScopedSSOSettingReachesTheStep(t *testing.T) {
	const start = "https://example.awsapps.com/start"
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint(on), func(t *testing.T) {
			home := t.TempDir()
			cache := filepath.Join(home, ".aws", "sso", "cache")
			if err := os.MkdirAll(cache, 0o700); err != nil {
				t.Fatal(err)
			}
			for path, text := range map[string]string{
				filepath.Join(home, ".aws", "config"): "[profile p]\nsso_account_id = 123456789012\nsso_role_name = ReadOnly\nsso_start_url = " + start +
					"\nsso_region = us-east-1\nregion = us-east-1\n",
				filepath.Join(cache, fmt.Sprintf("%x.json", sha1.Sum([]byte(start)))): `{"accessToken":"x","expiresAt":"2999-01-01T00:00:00Z"}`,
			} {
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("HOME", home)
			t.Setenv("AWS_CONFIG_FILE", filepath.Join(home, ".aws", "config"))
			t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(home, "none"))
			r := newApprovalRigWith(t, func(d *appsDeps, pj *fakeAppsProjects) {
				d.cfg.AppsScopedSSO = on
				pj.conns[0].AWSBinding.RoleARN, pj.conns[0].AWSBinding.Mode = "", config.AWSModeSSODirect
			})
			sc := &scoperStub{}
			r.b.SetScoper(sc)
			r.b.SetGate(func(context.Context, broker.Creds, string, string, string) awsprobe.GateResult {
				return awsprobe.GateResult{State: awsprobe.GateReadOnly,
					RoleARN: "arn:aws:iam::123456789012:role/aws-reserved/sso.amazonaws.com/AWSReservedSSO_ReadOnly_0123456789abcdef"}
			})
			tok, ended := r.start()
			w := r.ask(tok)
			key, asked, says := `"id"`, 0, permission.NotNarrowed
			if on {
				key, asked, says = `"limited"`, 1, permission.PerTask
			}
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), key) || sc.asked != asked {
				t.Errorf("%d %s, AWS asked %d times", w.Code, w.Body, sc.asked)
			}
			if q, err := r.eng.Svc.Request(r.in.ID); err != nil || q.Power.Targets[0].NarrowedBy != says {
				t.Errorf("record %+v, %v; want %s", q, err, says)
			}
			if err := os.WriteFile(filepath.Join(r.dir, "step.go"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			<-ended
		})
	}
}
