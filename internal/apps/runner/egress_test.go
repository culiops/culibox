package runner

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/egress"
)

var demoHosts = []string{"ce.us-east-1.amazonaws.com", "sts.us-east-1.amazonaws.com"}

// seen is what the fake box saw of one step, at the moment it ran.
type seen struct {
	step  stepbox.Step
	grant egress.StepGrant
	bound bool
}

// watchRuns makes the rig's box note each step and the principal bound to its
// box name while it runs, then play the step with play.
func watchRuns(eg *fakeEgress, box *fakeBox, play func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error)) *[]seen {
	var out []seen
	box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		g, ok := eg.boundTo(s.Name)
		out = append(out, seen{step: s, grant: g, bound: ok})
		return play(f, s)
	}
	return &out
}

// proxyUser is the principal id in a step's HTTPS_PROXY, and its password.
func proxyUser(t *testing.T, env []string) (string, string) {
	t.Helper()
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "HTTPS_PROXY="); ok {
			u, err := url.Parse(v)
			if err != nil || u.User == nil {
				t.Fatalf("HTTPS_PROXY %q has no user", v)
			}
			p, _ := u.User.Password()
			return u.User.Username(), p
		}
	}
	t.Fatalf("no HTTPS_PROXY in %q", env)
	return "", ""
}

// noBrokerOrAWS fails when a step carries a broker socket mount, the broker's
// token or any AWS env (D2: neither step kind gets the broker yet; D4 adds the
// socket for code steps only).
func noBrokerOrAWS(t *testing.T, s stepbox.Step) {
	t.Helper()
	for _, m := range s.Mounts {
		if m.Box == broker.SockBoxDir || strings.HasPrefix(m.Box, broker.SockBoxDir+"/") ||
			strings.HasPrefix(broker.SockBoxDir, m.Box+"/") {
			t.Errorf("the step has a broker socket mount: %+v", m)
		}
	}
	for _, kv := range append(slices.Clone(s.Env), s.Egress...) {
		n, _, _ := strings.Cut(kv, "=")
		if n == broker.TokenEnv || strings.HasPrefix(n, "AWS_") || slices.Contains(broker.StaticCredEnv, n) {
			t.Errorf("the step carries %s", n)
		}
	}
}

// A code step runs behind a principal of its own: registered before docker
// runs, bound to the box's own name (ab-step-<hex> and step-<same hex>), with
// exactly the step's resolved hosts and a TTL past its time limit. The box
// gets every name and value StepEnv hands out (not a fixed list), with the
// principal's credential in HTTPS_PROXY. After the box is gone the principal
// is removed, then its tunnels are counted into the result.
func TestCodeStepEnvHasProxyOfItsPrincipal(t *testing.T) {
	r := newRig(t)
	r.eg.extra = []string{"SOME_LATER_PROXY_SWITCH=1"}
	runs := watchRuns(r.eg, r.box, func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		writeDB(t, f.Dir()+"/state/state.db", "collect")
		return stepbox.Result{Name: s.Name}, nil
	})
	cs := r.cs("collect")
	cs.Hosts = slices.Clone(demoHosts)
	res := r.runCS(cs)
	if !res.Outcome.OK() {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	if len(*runs) != 1 {
		t.Fatalf("box ran %d times", len(*runs))
	}
	got := (*runs)[0]
	if !stepbox.IsName(got.step.Name) {
		t.Fatalf("the step box has no name of its own before the run: %q", got.step.Name)
	}
	if !got.bound {
		t.Fatalf("no principal was bound to %s when it ran (calls %q)", got.step.Name, r.eg.callList())
	}
	g := got.grant
	if want := "step-" + strings.TrimPrefix(got.step.Name, stepbox.NamePrefix); g.ID != want || !egress.IsStepID(g.ID) {
		t.Errorf("principal id %q, want %q", g.ID, want)
	}
	if !slices.Equal(g.Hosts, demoHosts) {
		t.Errorf("principal hosts %q, want exactly %q", g.Hosts, demoHosts)
	}
	if limit := time.Duration(cs.Step.Limits.Minutes) * time.Minute; g.TTL <= limit || g.TTL > limit+time.Hour {
		t.Errorf("principal TTL %v, want past the step's %v limit", g.TTL, limit)
	}
	calls := r.eg.callList()
	want, err := r.eg.StepEnv(context.Background(), g.ID, "pw-"+strings.TrimPrefix(g.ID, "step-"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.step.Egress, want) {
		t.Errorf("box egress env %q, want every entry StepEnv gave %q", got.step.Egress, want)
	}
	if user, _ := proxyUser(t, got.step.Egress); user != g.ID {
		t.Errorf("HTTPS_PROXY user %q, want the step's principal %q", user, g.ID)
	}
	for _, kv := range got.step.Env {
		if strings.Contains(strings.ToUpper(kv), "PROXY") {
			t.Errorf("a proxy name in the step's own env: %q", kv)
		}
	}
	noBrokerOrAWS(t, got.step)
	if r.eg.liveCount() != 0 {
		t.Errorf("the principal is still live after the step")
	}
	if wantCalls := []string{"add " + g.ID, "env " + g.ID, "remove " + g.ID, "counts " + g.ID}; !slices.Equal(calls[len(calls)-4:], wantCalls) {
		t.Errorf("egress calls %q, want them to end %q", calls, wantCalls)
	}
	if wantT := map[string]int{"ce.us-east-1.amazonaws.com": 1, "sts.us-east-1.amazonaws.com": 1}; !equalCounts(res.Tunnels, wantT) {
		t.Errorf("tunnels %v, want %v", res.Tunnels, wantT)
	}
}

func equalCounts(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// A code step that reaches no host gets no principal and no proxy env; the
// egress network is still made ready (its box joins it).
func TestCodeStepWithNoHostHasNoPrincipal(t *testing.T) {
	r := newRig(t)
	runs := watchRuns(r.eg, r.box, func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{}, nil
	})
	res := r.run("report")
	if res.Outcome.Class == ClassNeedUnmet {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	if len(*runs) != 1 || len((*runs)[0].step.Egress) != 0 || (*runs)[0].bound {
		t.Fatalf("a step with no host got egress: %+v", *runs)
	}
	if calls := r.eg.callList(); !slices.Equal(calls, []string{"ready"}) {
		t.Fatalf("egress calls %q, want only ready", calls)
	}
	if res.Tunnels != nil {
		t.Fatalf("tunnels %v for a step with no principal", res.Tunnels)
	}
}

// R23: with no egress service, or one that cannot come up, a step is refused
// as need_unmet and never runs unfenced; nothing is charged. A principal that
// was registered is removed again. A grant the proxy refuses is a crash.
func TestStepRefusedWithoutEgress(t *testing.T) {
	refused := func(t *testing.T, r *rig, hosts []string, class Class) CodeResult {
		t.Helper()
		ran := false
		r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			ran = true
			return stepbox.Result{}, nil
		}
		cs := r.cs("collect")
		cs.Hosts = hosts
		res := r.runCS(cs)
		if res.Outcome.Class != class || ran || len(res.Paid) != 0 {
			t.Fatalf("outcome %+v, ran %v, paid %v; want %s, no run, no charge", res.Outcome, ran, res.Paid, class)
		}
		if class == ClassNeedUnmet && res.Outcome.Reason != reasonNoBoxLayer {
			t.Fatalf("reason %q, want %q", res.Outcome.Reason, reasonNoBoxLayer)
		}
		if row := r.stepRow("collect"); row.State != store.StateFailed || row.Class != string(class) {
			t.Fatalf("step row %+v", row)
		}
		return res
	}
	t.Run("no egress service", func(t *testing.T) {
		r := newRig(t)
		r.exec.egress = nil
		refused(t, r, demoHosts, ClassNeedUnmet)
		refused(t, newNoEgressRig(t), nil, ClassNeedUnmet) // no host either
	})
	t.Run("not ready", func(t *testing.T) {
		r := newRig(t)
		r.eg.readyErr = errors.New("egress: network: docker is down")
		refused(t, r, nil, ClassNeedUnmet)
	})
	t.Run("no proxy env", func(t *testing.T) {
		r := newRig(t)
		r.eg.envErr = errors.New("egress: network: docker is down")
		refused(t, r, demoHosts, ClassNeedUnmet)
		if r.eg.liveCount() != 0 {
			t.Fatal("the principal outlived the refused step")
		}
	})
	t.Run("grant refused", func(t *testing.T) {
		r := newRig(t)
		r.eg.addErr = errors.New("egress: step host: bad pattern")
		refused(t, r, demoHosts, ClassCrash)
	})
	t.Run("agent step", func(t *testing.T) {
		a := newAgentRig(t)
		a.exec.egress = nil
		ran := false
		a.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			ran = true
			return stepbox.Result{}, nil
		}
		res := a.runAgent(a.as(1, ""))
		if res.Outcome.Class != ClassNeedUnmet || res.Outcome.Reason != reasonNoBoxLayer || ran {
			t.Fatalf("outcome %+v, ran %v", res.Outcome, ran)
		}
	})
}

// newNoEgressRig is a rig whose executor has no egress service at all.
func newNoEgressRig(t *testing.T) *rig {
	r := newRig(t)
	r.exec = NewCodeExecutor(r.box, r.st, nil, r.data, func() time.Time { return r.now })
	return r
}

// A principal whose removal reports an error (its tunnels not all audited in
// time) does not fail a step that succeeded; it is retired all the same, and
// what was counted is kept. A count that cannot be read leaves no tunnels.
func TestStepPrincipalRemovalErrorKeepsTheStep(t *testing.T) {
	r := newRig(t)
	r.eg.removeErr = errors.New("egress: step: tunnels not yet audited: context deadline exceeded")
	r.box.run = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		writeDB(t, f.Dir()+"/state/state.db", "collect")
		return stepbox.Result{}, nil
	}
	cs := r.cs("collect")
	cs.Hosts = demoHosts
	res := r.runCS(cs)
	if !res.Outcome.OK() || r.eg.liveCount() != 0 {
		t.Fatalf("outcome %+v, live %d", res.Outcome, r.eg.liveCount())
	}
	if len(res.Tunnels) != 2 {
		t.Fatalf("tunnels %v, want what was counted", res.Tunnels)
	}
	r.eg.removeErr, r.eg.countsErr = nil, errors.New("audit: database is locked")
	cs.Attempt = 2
	if res = r.runCS(cs); !res.Outcome.OK() || res.Tunnels != nil {
		t.Fatalf("outcome %+v, tunnels %v", res.Outcome, res.Tunnels)
	}
}

// An agent step runs behind its own principal too, whose allowlist is only the
// agent API hosts (needs.AgentHosts, host row H1), and it gets no broker
// socket and no AWS env at all (D2; D4 gives code steps the socket, never an
// agent step).
func TestAgentStepHasNoBrokerSocket(t *testing.T) {
	a := newAgentRig(t)
	runs := watchRuns(a.eg, a.box, func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		return stepbox.Result{Stdout: []byte(stream(sessionOf(s), goodOutput, 0.25))}, nil
	})
	res := a.runAgent(a.as(1, ""))
	if !res.Outcome.OK() {
		t.Fatalf("outcome %+v", res.Outcome)
	}
	if len(*runs) != 1 || !(*runs)[0].bound {
		t.Fatalf("no principal bound while the agent ran: %+v", *runs)
	}
	got := (*runs)[0]
	if !slices.Equal(got.grant.Hosts, needs.AgentHosts) {
		t.Errorf("agent principal hosts %q, want only %q", got.grant.Hosts, needs.AgentHosts)
	}
	if user, _ := proxyUser(t, got.step.Egress); user != got.grant.ID {
		t.Errorf("HTTPS_PROXY user %q, want %q", user, got.grant.ID)
	}
	if !slices.Contains(got.step.Egress, "NODE_USE_ENV_PROXY=1") {
		t.Errorf("the agent box lacks NODE_USE_ENV_PROXY: %q", got.step.Egress)
	}
	noBrokerOrAWS(t, got.step)
	if a.eg.liveCount() != 0 {
		t.Error("the agent principal is still live after the step")
	}
	if want := map[string]int{"api.anthropic.com": 1}; !equalCounts(res.Tunnels, want) {
		t.Errorf("tunnels %v, want %v", res.Tunnels, want)
	}
}

// A run hands each step its own hosts: collect the declared hosts of the
// source it uses (resolved against the project), the agent step the agent API,
// the steps that use no source none; every principal is gone at the end, and
// the run row holds the tunnels of all its steps (D16).
func TestRunGivesEachStepItsHostsAndRecordsTunnels(t *testing.T) {
	r := newRunRig(t)
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	var hosts [][]string
	for _, g := range r.eg.grantList() {
		hosts = append(hosts, g.Hosts)
	}
	if len(hosts) != 2 || !slices.Equal(hosts[0], demoHosts) || !slices.Equal(hosts[1], needs.AgentHosts) {
		t.Fatalf("principals' hosts %q, want collect %q then think %q, and none for check and report", hosts, demoHosts, needs.AgentHosts)
	}
	if r.eg.liveCount() != 0 {
		t.Fatal("a principal outlived the run")
	}
	stored := r.stored(row.ID)
	want := `{"api.anthropic.com":1,"ce.us-east-1.amazonaws.com":1,"sts.us-east-1.amazonaws.com":1}`
	if stored.Tunnels != want {
		t.Fatalf("run tunnels %s, want %s", stored.Tunnels, want)
	}
}
