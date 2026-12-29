package stepbox_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/extraca"
)

// A step box runs under the name its caller chose before the run (D2: the
// egress principal is bound to that name before docker starts it). A name
// that is not a step box name is refused before docker runs; no name gets a
// fresh one (TestArgvShape).
func TestRunUsesTheGivenName(t *testing.T) {
	f := &fakeDocker{}
	r, _ := newRunner(t, f, nil)
	fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	name := stepbox.NewName()
	if !stepbox.IsName(name) {
		t.Fatalf("NewName = %q, not a step box name", name)
	}
	if other := stepbox.NewName(); other == name {
		t.Fatalf("NewName gave %q twice", name)
	}
	res, err := r.Run(context.Background(), fo, stepbox.Step{Network: testNet, Name: name, Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := pairValues(f.byCmd("run")[0].args, "--name"); !slices.Equal(got, []string{name}) || res.Name != name {
		t.Fatalf("--name %q, result %q; want %q", got, res.Name, name)
	}
	for _, bad := range []string{"ab-box-0123456789abcdef", "ab-step-0123", "ab-step-0123456789ABCDEF", "--rm"} {
		before := len(f.byCmd("run"))
		if _, err := r.Run(context.Background(), fo, stepbox.Step{Network: testNet, Name: bad, Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}}); err == nil {
			t.Errorf("name %q: want the step refused", bad)
		}
		if len(f.byCmd("run")) != before {
			t.Errorf("name %q: docker ran", bad)
		}
	}
}

// The egress layer's env for the step's principal (Step.Egress) reaches the
// box whole, whatever names it holds: HTTPS_PROXY with the principal's
// credential, NO_PROXY, NODE_USE_ENV_PROXY (without it Node tools such as
// Claude Code ignore the proxy) and any name the egress layer adds later. The
// step's own env (Step.Env) stays on the strict EnvAllow. Values reach only
// the docker CLI's env, never argv, and an egress value wins over a step one.
// Names that steer the docker CLI itself or the trust bundle are refused even
// there: the values travel through the CLI's env.
func TestEgressEnvPassesThrough(t *testing.T) {
	run := func(s stepbox.Step) (*fakeDocker, error) {
		f := &fakeDocker{}
		r, _ := newRunner(t, f, nil)
		fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
		if err != nil {
			t.Fatal(err)
		}
		s.Argv = []string{"/usr/bin/python3", "app/scripts/collect.py"}
		_, err = r.Run(context.Background(), fo, s)
		return f, err
	}
	eg := []string{
		"HTTPS_PROXY=http://step-0123456789abcdef:pw-sekret@172.29.72.1:3129",
		"https_proxy=http://step-0123456789abcdef:pw-sekret@172.29.72.1:3129",
		"NO_PROXY=localhost,127.0.0.1,::1", "no_proxy=localhost,127.0.0.1,::1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CHECKPOINT_DISABLE=1",
		"NODE_USE_ENV_PROXY=1", "SOME_LATER_PROXY_SWITCH=1",
	}
	f, err := run(stepbox.Step{Network: testNet, Env: []string{"APP_PARAM_X=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=0"}, Egress: eg})
	if err != nil {
		t.Fatal(err)
	}
	c := f.byCmd("run")[0]
	names := pairValues(c.args, "-e")
	for _, kv := range append([]string{"APP_PARAM_X=1"}, eg...) {
		n, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(names, n) {
			t.Errorf("-e names %q lack %s", names, n)
		}
	}
	if n := len(names); n != len(slices.Compact(slices.Sorted(slices.Values(names)))) {
		t.Errorf("-e names repeat: %q", names)
	}
	for _, a := range c.args {
		if strings.Contains(a, "sekret") {
			t.Errorf("the principal's credential reached argv: %q", a)
		}
	}
	// The egress value is the one the box gets (exec keeps the last one).
	last := map[string]string{}
	for _, kv := range c.env {
		n, v, _ := strings.Cut(kv, "=")
		last[n] = v
	}
	for _, kv := range eg {
		n, v, _ := strings.Cut(kv, "=")
		if last[n] != v {
			t.Errorf("docker env %s = %q, want %q", n, last[n], v)
		}
	}

	// Step.Env is still the strict list: a proxy name there is refused, so the
	// proxy env comes only from the egress layer.
	for _, kv := range []string{"NODE_USE_ENV_PROXY=1", "HTTPS_PROXY=http://wrong", "no_proxy=*"} {
		if f, err := run(stepbox.Step{Network: testNet, Env: []string{kv}}); err == nil || len(f.byCmd("run")) != 0 {
			t.Errorf("%s in Step.Env: err %v; want the step refused", kv, err)
		}
	}
	// Names that steer the docker CLI or the trust bundle, or that are not
	// NAME=VALUE, are refused in Step.Egress too.
	for _, kv := range []string{"HOME=/h", "PATH=/p", "DOCKER_HOST=tcp://x:2376", "DOCKER_CONFIG=/c",
		"DOCKER_CONTEXT=x", extraca.EnvNames[0] + "=/evil.pem", "SSL_CERT_DIR=/evil", "bad name=1", "NOEQUALS", "=x"} {
		if f, err := run(stepbox.Step{Network: testNet, Egress: []string{kv}}); err == nil || len(f.byCmd("run")) != 0 {
			t.Errorf("Step.Egress %q: err %v; want the step refused", kv, err)
		}
	}
}

// M3: the network a step box joins is the step's (Step.Network, the egress
// layer's own name, passed per step by the runner), so the network the egress
// layer made ready and the one the box joins are one value. There is no
// runner-wide network to disagree with it. No network refuses the step
// (ErrNoNetwork) and a name docker could read as a flag is refused, both before
// docker runs.
func TestRunJoinsTheStepNetwork(t *testing.T) {
	f := &fakeDocker{}
	r, _ := newRunner(t, f, nil)
	fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{"/usr/bin/python3", "app/scripts/collect.py"}
	if _, err := r.Run(context.Background(), fo, stepbox.Step{Network: "agent-box-egress-other", Argv: argv}); err != nil {
		t.Fatal(err)
	}
	if got := pairValues(f.byCmd("run")[0].args, "--network"); !slices.Equal(got, []string{"agent-box-egress-other"}) {
		t.Fatalf("--network %q, want the step's", got)
	}
	if _, err := r.Run(context.Background(), fo, stepbox.Step{Argv: argv}); !errors.Is(err, stepbox.ErrNoNetwork) {
		t.Fatalf("no network: err %v, want ErrNoNetwork", err)
	}
	for _, bad := range []string{"-x", "--network=host", "a b", "host\n", "a,b"} {
		if _, err := r.Run(context.Background(), fo, stepbox.Step{Network: bad, Argv: argv}); err == nil {
			t.Errorf("network %q: want the step refused", bad)
		}
	}
	if n := len(f.byCmd("run")); n != 1 {
		t.Fatalf("%d docker runs, want only the good one", n)
	}
}

// M2: what Run waits for before docker starts the box (the trust bundle, which
// waits for the box layer's operations, and the memory limit) is bounded by
// StartWait, so the step principal's TTL, which started before Run, always
// covers it. Past the bound the step is refused as ErrBusy; a caller that
// stops is not "busy".
func TestStartWaitsAreBounded(t *testing.T) {
	block := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	for name, edit := range map[string]func(o *stepbox.Options){
		"trust bundle": func(o *stepbox.Options) {
			o.CABundle = func(ctx context.Context) (string, error) { return "", block(ctx) }
		},
		"memory limit": func(o *stepbox.Options) {
			o.MemoryCap = func(ctx context.Context) (string, error) { return "", block(ctx) }
		},
	} {
		f := &fakeDocker{}
		r, _ := newRunner(t, f, func(o *stepbox.Options) {
			o.StartWait = 50 * time.Millisecond
			edit(o)
		})
		fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err = r.Run(context.Background(), fo, stepbox.Step{Network: testNet, Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}})
		if !errors.Is(err, stepbox.ErrBusy) || time.Since(start) > 5*time.Second || len(f.byCmd("run")) != 0 {
			t.Errorf("%s: err %v after %v, runs %d; want ErrBusy at the bound and no box", name, err, time.Since(start), len(f.byCmd("run")))
		}
		// The caller stopping is the caller's, not a busy box layer.
		ctx, cancel := context.WithCancel(context.Background())
		go func() { time.Sleep(10 * time.Millisecond); cancel() }()
		r2, _ := newRunner(t, &fakeDocker{}, func(o *stepbox.Options) { o.StartWait = time.Minute; edit(o) })
		fo2, err := r2.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r2.Run(ctx, fo2, stepbox.Step{Network: testNet, Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}}); err == nil || errors.Is(err, stepbox.ErrBusy) {
			t.Errorf("%s: a stopped caller gave %v, want an error that is not ErrBusy", name, err)
		}
	}
}

// A step that is one of many under one time limit counts the wait for its box in
// that time: the wait stops with it, and the box gets what the wait left.
func TestStartWaitCountsAgainstTheTimeout(t *testing.T) {
	const slow = 200 * time.Millisecond
	run := func(wait func(ctx context.Context) error, st stepbox.Step) (*fakeDocker, error) {
		t.Helper()
		f := &fakeDocker{}
		r, _ := newRunner(t, f, func(o *stepbox.Options) {
			o.StartWait = time.Minute
			o.MemoryCap = func(ctx context.Context) (string, error) { return "2g", wait(ctx) }
		})
		fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
		if err != nil {
			t.Fatal(err)
		}
		st.Network, st.Argv = testNet, []string{"/usr/bin/python3", "app/scripts/collect.py"}
		_, err = r.Run(context.Background(), fo, st)
		return f, err
	}
	block := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	start := time.Now()
	f, err := run(block, stepbox.Step{Timeout: 50 * time.Millisecond, WaitInTimeout: true})
	if !errors.Is(err, stepbox.ErrNoTime) || errors.Is(err, stepbox.ErrBusy) || time.Since(start) > 5*time.Second || len(f.byCmd("run")) != 0 {
		t.Errorf("err %v after %v, runs %d; want ErrNoTime and no box", err, time.Since(start), len(f.byCmd("run")))
	}
	for counted, most := range map[bool]time.Duration{true: 10 * time.Second, false: 10*time.Second + slow} {
		var began time.Time
		f, err := run(func(context.Context) error { began = time.Now(); time.Sleep(slow); return nil },
			stepbox.Step{Timeout: 10 * time.Second, WaitInTimeout: counted})
		runs := f.byCmd("run")
		if err != nil || len(runs) != 1 {
			t.Fatalf("counted %v: %v, %d runs", counted, err, len(runs))
		}
		// began is a moment after Run read its clock: a little slack.
		if got := runs[0].deadline.Sub(began); got > most+50*time.Millisecond || got < most-slow/2 {
			t.Errorf("counted %v: the box's limit ends %v after the wait began, want about %v", counted, got, most)
		}
	}
}
