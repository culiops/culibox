package stepbox_test

import (
	"context"
	"slices"
	"strings"
	"testing"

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
	res, err := r.Run(context.Background(), fo, stepbox.Step{Name: name, Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := pairValues(f.byCmd("run")[0].args, "--name"); !slices.Equal(got, []string{name}) || res.Name != name {
		t.Fatalf("--name %q, result %q; want %q", got, res.Name, name)
	}
	for _, bad := range []string{"ab-box-0123456789abcdef", "ab-step-0123", "ab-step-0123456789ABCDEF", "--rm"} {
		before := len(f.byCmd("run"))
		if _, err := r.Run(context.Background(), fo, stepbox.Step{Name: bad, Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}}); err == nil {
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
	f, err := run(stepbox.Step{Env: []string{"APP_PARAM_X=1", "HTTPS_PROXY=http://wrong"}, Egress: eg})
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

	// Step.Env is still the strict list: an egress-only name there is refused.
	if f, err := run(stepbox.Step{Env: []string{"NODE_USE_ENV_PROXY=1"}}); err == nil || len(f.byCmd("run")) != 0 {
		t.Errorf("NODE_USE_ENV_PROXY in Step.Env: err %v; want the step refused", err)
	}
	// Names that steer the docker CLI or the trust bundle, or that are not
	// NAME=VALUE, are refused in Step.Egress too.
	for _, kv := range []string{"HOME=/h", "PATH=/p", "DOCKER_HOST=tcp://x:2376", "DOCKER_CONFIG=/c",
		"DOCKER_CONTEXT=x", extraca.EnvNames[0] + "=/evil.pem", "SSL_CERT_DIR=/evil", "bad name=1", "NOEQUALS", "=x"} {
		if f, err := run(stepbox.Step{Egress: []string{kv}}); err == nil || len(f.byCmd("run")) != 0 {
			t.Errorf("Step.Egress %q: err %v; want the step refused", kv, err)
		}
	}
}
