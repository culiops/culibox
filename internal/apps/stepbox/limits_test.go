package stepbox_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/box"
)

// New checks the limits the way the box layer does: TmpSize is spliced into
// the --tmpfs option list, so a comma there would add mount options.
func TestNewValidatesLimits(t *testing.T) {
	for name, edit := range map[string]func(*stepbox.Options){
		"tmp comma": func(o *stepbox.Options) { o.TmpSize = "1m,suid" },
		"pids":      func(o *stepbox.Options) { o.PidsLimit = 5 },
		"cpus":      func(o *stepbox.Options) { o.CPUs = -1 },
		"cpus frac": func(o *stepbox.Options) { o.CPUs = 0.001 },
	} {
		o := stepbox.Options{Docker: &fakeDocker{}, Image: "img", Instance: "TEST", DataDir: t.TempDir()}
		edit(&o)
		if _, err := stepbox.New(o); err == nil {
			t.Errorf("%s: New accepted %+v", name, o)
		}
	}
}

// Memory comes from the box layer's resolver (box.Manager.MemoryCap), so a step
// box gets the session limit. A value that is not a size ("max", "") is
// refused before docker runs; no resolver = box.DefaultMemory.
func TestMemoryFromTheBoxLayer(t *testing.T) {
	for _, bad := range []string{"max", "", "1m,x", "512m"} {
		f := &fakeDocker{}
		r, _ := newRunner(t, f, func(o *stepbox.Options) {
			o.MemoryCap = func(context.Context) (string, error) { return bad, nil }
		})
		fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Run(context.Background(), fo, stepbox.Step{Network: testNet, Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}}); err == nil || len(f.byCmd("run")) != 0 {
			t.Errorf("memory %q: err %v, runs %d; want refused", bad, err, len(f.byCmd("run")))
		}
	}
	f := &fakeDocker{}
	r, _ := newRunner(t, f, nil)
	fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Run(context.Background(), fo, stepbox.Step{Network: testNet, Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}}); err != nil {
		t.Fatal(err)
	}
	if got := pairValues(f.byCmd("run")[0].args, "--memory"); !slices.Equal(got, []string{box.DefaultMemory}) {
		t.Fatalf("--memory %q, want %s with no resolver", got, box.DefaultMemory)
	}
}

// Env is an allow-list (EnvAllow): a name the engine does not set refuses the
// step before docker runs. HOME and PATH are refused too: the image sets them,
// and in the docker CLI's env they would steer the CLI itself (its contexts
// live under $HOME/.docker, its helpers on PATH).
func TestEnvAllowList(t *testing.T) {
	run := func(env ...string) (*fakeDocker, error) {
		f := &fakeDocker{}
		r, _ := newRunner(t, f, nil)
		fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.Run(context.Background(), fo, stepbox.Step{Network: testNet, Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}, Env: env})
		return f, err
	}
	for _, kv := range []string{
		"PYTHONPATH=/evil", "PYTHONSTARTUP=/evil.py", "PYTHONHOME=/evil", "BASH_ENV=/evil.sh", "ENV=/evil.sh",
		"LD_PRELOAD=/evil.so", "NODE_OPTIONS=--require=/evil", "PERL5OPT=-Mevil", "BASH_FUNC_x%%=() { :; }",
		"HOME=/host/home", "PATH=/host/bin", "DOCKER_HOST=tcp://evil", "FOO=bar", "APP_PARAM_=x", "LC_=x",
		// Proxy settings come only from the egress layer, through Step.Egress
		// (D2 fix round 1, M4): never through the step's own env.
		"HTTPS_PROXY=http://p", "HTTP_PROXY=http://p", "NO_PROXY=x", "https_proxy=http://p", "http_proxy=http://p", "no_proxy=x",
		"NODE_USE_ENV_PROXY=1", "ALL_PROXY=http://p",
		// APP_RUN_ID is one exact name, not a prefix.
		"APP_RUN_ID_X=1", "APP_RUN_IDS=1", "APP_RUN_ID_=1",
	} {
		if f, err := run(kv); err == nil || len(f.byCmd("run")) != 0 {
			t.Errorf("%q: err %v; want the step refused", kv, err)
		}
	}
	ok := []string{
		"APP_PARAM_WINDOW_DAYS=30", "APP_PAID_DEMO_PER_RUN=20", "APP_RUN_ID=0123456789abcdef", "LANG=C.UTF-8", "LC_ALL=C.UTF-8", "TZ=UTC",
		"CLAUDE_CODE_OAUTH_TOKEN=t", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
	}
	f, err := run(ok...)
	if err != nil {
		t.Fatal(err)
	}
	names := pairValues(f.byCmd("run")[0].args, "-e")
	for _, kv := range ok {
		if n, _, _ := strings.Cut(kv, "="); !slices.Contains(names, n) {
			t.Errorf("allowed %s missing from -e names %q", n, names)
		}
	}
	// Later tasks extend the one list.
	saved := slices.Clone(stepbox.EnvAllow)
	t.Cleanup(func() { stepbox.EnvAllow = saved })
	stepbox.EnvAllow = append(stepbox.EnvAllow, "CULIBOX_STEP_X", "CULIBOX_PFX_*")
	if _, err := run("CULIBOX_STEP_X=1", "CULIBOX_PFX_A=2"); err != nil {
		t.Fatalf("extended allow-list: %v", err)
	}
}

// Extra mounts (an agent step's pinned config) come only from the data
// folders the box layer composes read-only (bundle/, library-sessions/), never
// from boxstate, and land only inside the step home, never over its
// conversations folder.
func TestExtraMountRules(t *testing.T) {
	r, data := newRunner(t, &fakeDocker{}, nil)
	mk := func(rel string) string {
		p := filepath.Join(data, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	bundle := mk("bundle/s/settings.json")
	lib := mk("library-sessions/s/mcp.json")
	other := mk("boxstate/ab-box-0123456789ab/.claude.json")
	ca := mk("ca/x.pem")
	step := 0
	try := func(m box.Mount) error {
		step++
		fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "s" + string(rune('a'+step)), AppInstance: appInst, App: appFiles(), Agent: true})
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.Run(context.Background(), fo, stepbox.Step{Network: testNet, Argv: []string{"/usr/local/bin/claude"}, Mounts: []box.Mount{m}})
		return err
	}
	for _, m := range []box.Mount{
		{Host: bundle, Box: "/home/agent/.claude/settings.json"},
		{Host: lib, Box: "/home/agent/.config/mcp.json"},
	} {
		if err := try(m); err != nil {
			t.Errorf("%v: %v", m, err)
		}
	}
	for _, m := range []box.Mount{
		{Host: other, Box: "/home/agent/x.json"},              // boxstate: another box's home
		{Host: ca, Box: "/home/agent/x.pem"},                  // ca/ is the trust bundle's alone
		{Host: bundle, Box: "/opt/settings.json"},             // outside the step home
		{Host: bundle, Box: "/home/agent"},                    // the home itself
		{Host: bundle, Box: box.ConversationsBox + "/x.json"}, // over the conversations folder
		{Host: bundle, Box: "/home/agent/../etc/x"},           // not clean
	} {
		if err := try(m); err == nil {
			t.Errorf("%v: accepted", m)
		}
	}
}
