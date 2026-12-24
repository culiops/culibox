package main

import (
	"context"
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
	dir string // step.token appears when a step box runs; step.go lets it end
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
	t.Helper()
	d, pj, _ := appsTestDeps(t)
	net, dir := statefulEgressDocker(t)
	bin := filepath.Join(dir, "docker-steps")
	script := `#!/bin/sh
d=` + dir + `
case "$1 $*" in
"run "*"--name ab-step-"*) printf %s "$` + broker.TokenEnv + `" > "$d/tmp"; mv "$d/tmp" "$d/step.token"
	n=0; until [ -f "$d/step.go" ] || [ $n -gt 400 ]; do n=$((n+1)); sleep 0.05; done
	exit 1 ;;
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
