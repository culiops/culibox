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
	"github.com/culiops/culibox/internal/broker"
)

// D4: a code step that uses AWS gets its broker principal's way to the
// credential broker (broker.Hooks.StepAccess): the read-only binds from the
// data root's broker folder and the env that points its AWS tools there.
// Nothing else passes: another source or target, another env name, or any of
// it on an agent step refuses the step before docker runs.
func TestBrokerAccessReachesOnlyACodeStep(t *testing.T) {
	type rig struct {
		f    *fakeDocker
		r    *stepbox.Runner
		data string
	}
	mk := func() rig {
		f := &fakeDocker{}
		r, data := newRunner(t, f, nil)
		return rig{f, r, data}
	}
	dirs := func(data string) (bind, sock string) {
		bind = filepath.Join(data, "broker", "binding-0123456789ab")
		sock = filepath.Join(data, "broker", "b", "cdef0123456789ab")
		for _, d := range []string{bind, sock} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		return bind, sock
	}
	const tok = "step-cdef0123456789ab.nonce.mac-sekret"
	access := func(bind, sock string) *stepbox.BrokerAccess {
		return &stepbox.BrokerAccess{
			Mounts: []box.Mount{{Host: bind, Box: broker.BoxDir}, {Host: sock, Box: broker.SockBoxDir}},
			Env: []string{"AWS_CONFIG_FILE=" + broker.BoxDir + "/aws-config", "AWS_PROFILE=demo", "AWS_REGION=us-east-1",
				"AWS_DEFAULT_REGION=us-east-1", "AGENTBOX_BROKER=unix:///run/agentbox-broker/s", "TF_CLI_ARGS_plan=-lock=false",
				broker.TokenEnv + "=" + tok},
		}
	}
	run := func(x rig, agent bool, ba *stepbox.BrokerAccess) error {
		fo, err := x.r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles(), Agent: agent})
		if err != nil {
			t.Fatal(err)
		}
		_, err = x.r.Run(context.Background(), fo, stepbox.Step{Network: testNet, Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}, Broker: ba})
		return err
	}

	x := mk()
	bind, sock := dirs(x.data)
	if err := run(x, false, access(bind, sock)); err != nil {
		t.Fatal(err)
	}
	c := x.f.byCmd("run")[0]
	mounts := pairValues(c.args, "--mount")
	for _, want := range []string{
		"type=bind,src=" + bind + ",dst=" + broker.BoxDir + ",readonly",
		"type=bind,src=" + sock + ",dst=" + broker.SockBoxDir + ",readonly",
	} {
		if !slices.Contains(mounts, want) {
			t.Errorf("--mount %q lacks %q", mounts, want)
		}
	}
	names := pairValues(c.args, "-e")
	for _, n := range []string{"AWS_CONFIG_FILE", "AWS_PROFILE", "AWS_REGION", "AWS_DEFAULT_REGION", "AGENTBOX_BROKER", broker.TokenEnv, "TF_CLI_ARGS_plan"} {
		if !slices.Contains(names, n) {
			t.Errorf("-e names %q lack %s", names, n)
		}
	}
	if !slices.Contains(c.env, broker.TokenEnv+"="+tok) {
		t.Errorf("the docker CLI env lacks the step's token")
	}
	for _, a := range c.args {
		if strings.Contains(a, "sekret") {
			t.Errorf("the step's broker token reached argv: %q", a)
		}
	}

	refused := map[string]func(data, bind, sock string) *stepbox.BrokerAccess{
		"agent step": func(_, bind, sock string) *stepbox.BrokerAccess { return access(bind, sock) },
		"source outside broker/": func(data, _, _ string) *stepbox.BrokerAccess {
			return &stepbox.BrokerAccess{Mounts: []box.Mount{{Host: filepath.Join(data, "boxstate"), Box: broker.BoxDir}}}
		},
		"source is broker/ itself": func(data, _, _ string) *stepbox.BrokerAccess {
			return &stepbox.BrokerAccess{Mounts: []box.Mount{{Host: filepath.Join(data, "broker"), Box: broker.BoxDir}}}
		},
		"unclean source": func(_, bind, _ string) *stepbox.BrokerAccess {
			return &stepbox.BrokerAccess{Mounts: []box.Mount{{Host: bind + "/../../ca", Box: broker.BoxDir}}}
		},
		"other target": func(_, bind, _ string) *stepbox.BrokerAccess {
			return &stepbox.BrokerAccess{Mounts: []box.Mount{{Host: bind, Box: "/home/agent/.aws"}}}
		},
		"target twice": func(_, bind, sock string) *stepbox.BrokerAccess {
			return &stepbox.BrokerAccess{Mounts: []box.Mount{{Host: bind, Box: broker.BoxDir}, {Host: sock, Box: broker.BoxDir}}}
		},
		"other env name": func(_, _, _ string) *stepbox.BrokerAccess {
			return &stepbox.BrokerAccess{Env: []string{"AWS_ACCESS_KEY_ID=AKIAEXAMPLE"}}
		},
		"proxy env name": func(_, _, _ string) *stepbox.BrokerAccess {
			return &stepbox.BrokerAccess{Env: []string{"HTTPS_PROXY=http://elsewhere"}}
		},
		"not NAME=VALUE": func(_, _, _ string) *stepbox.BrokerAccess {
			return &stepbox.BrokerAccess{Env: []string{"AWS_PROFILE"}}
		},
	}
	for name, mkAccess := range refused {
		x := mk()
		b2, s2 := dirs(x.data)
		if err := run(x, name == "agent step", mkAccess(x.data, b2, s2)); err == nil {
			t.Errorf("%s: want the step refused", name)
		}
		if n := len(x.f.byCmd("run")); n != 0 {
			t.Errorf("%s: docker ran", name)
		}
	}
}
