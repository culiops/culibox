package stepbox_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/stepbox"
)

func stepDir(data string) string { return filepath.Join(data, "egress", "b", "0123456789abcdef") }

func codeFolder(t *testing.T, r *stepbox.Runner) *stepbox.Folder {
	t.Helper()
	fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	return fo
}

func noNetArgs(t *testing.T, args []string, name string, cmd []string, dir string) {
	t.Helper()
	for flag, want := range map[string]string{"--network": "none", "--hostname": name, "--add-host": name + ":127.0.0.1"} {
		if got := pairValues(args, flag); !slices.Equal(got, []string{want}) {
			t.Errorf("%s %q, want %q", flag, got, want)
		}
	}
	mount := "type=bind,src=" + dir + ",dst=/opt/agentbox-egress,readonly"
	if has := slices.Contains(pairValues(args, "--mount"), mount); has != (dir != "") {
		t.Errorf("mounts %q, folder %q", pairValues(args, "--mount"), dir)
	}
	if dir != "" {
		cmd = append([]string{"/bin/sh", "/opt/agentbox-egress/run"}, cmd...)
	}
	if tail := args[len(args)-len(cmd):]; !slices.Equal(tail, cmd) {
		t.Errorf("command %q, want %q", tail, cmd)
	}
}

func TestStepGetsItsFolderAndWrapper(t *testing.T) {
	cmd := []string{"/usr/bin/python3", "app/scripts/collect.py"}
	for _, way := range []bool{true, false} {
		f := &fakeDocker{}
		r, data := newRunner(t, f, func(o *stepbox.Options) { o.AddHosts = nil })
		dir := ""
		if way {
			dir = stepDir(data)
		}
		if _, err := r.Run(context.Background(), codeFolder(t, r), stepbox.Step{Network: "none", Name: "ab-step-0123456789abcdef", EgressDir: dir, Argv: cmd}); err != nil {
			t.Fatal(err)
		}
		noNetArgs(t, f.byCmd("run")[0].args, "ab-step-0123456789abcdef", cmd, dir)
	}
}

func TestOpenArgsGetsItsFolderAndWrapper(t *testing.T) {
	r, data, id := openRunner(t, &fakeDocker{}, func(o *stepbox.Options) { o.AddHosts = nil })
	o := openBox(id)
	o.Network, o.EgressDir = "none", stepDir(data)
	argv, _ := openArgs(t, r, o)
	noNetArgs(t, argv, stepbox.NamePrefix+id, o.Argv, stepDir(data))
}

func TestEgressFolderIsChecked(t *testing.T) {
	cmd := []string{"/usr/bin/python3", "x"}
	f := &fakeDocker{}
	r, data := newRunner(t, f, nil)
	fo := codeFolder(t, r)
	for name, s := range map[string]stepbox.Step{
		"a folder on a network":     {Network: "agent-box-egress-test", EgressDir: stepDir(data), Argv: cmd},
		"a path docker would split": {Network: "none", EgressDir: data + "/egress/b/a,b", Argv: cmd},
		"a relative path":           {Network: "none", EgressDir: "egress/b/x", Argv: cmd},
		"another folder":            {Network: "none", EgressDir: data, Argv: cmd},
		"a proxy and no way to it":  {Network: "none", Egress: []string{"HTTPS_PROXY=http://127.0.0.1:1"}, Argv: cmd},
	} {
		if _, err := r.Run(context.Background(), fo, s); err == nil || errors.Is(err, stepbox.ErrNoNetwork) || strings.Contains(err.Error(), "\n") {
			t.Errorf("%s: err = %v", name, err)
		}
		if len(f.byCmd("run")) != 0 {
			t.Errorf("%s: a box ran", name)
		}
	}
}
