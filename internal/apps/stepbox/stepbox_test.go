package stepbox_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/state"
	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/extraca"
)

var stepName = regexp.MustCompile(`^ab-step-[0-9a-f]{16}$`)

func appFiles() fstest.MapFS {
	return fstest.MapFS{
		"app.yaml":           {Data: []byte("app: fixture\n")},
		"scripts/collect.py": {Data: []byte("print(1)\n")},
		"prompts/think.md":   {Data: []byte("think\n")},
	}
}

func agentSpec() stepbox.Spec {
	return stepbox.Spec{
		RunID: runID, StepID: "think", AppInstance: appInst,
		App: appFiles(),
		Inputs: map[string]fs.FS{
			"collect": fstest.MapFS{"output.json": {Data: []byte(`{"count":3}`)}},
			"prior":   fstest.MapFS{"sub/x.txt": {Data: []byte("x")}},
		},
		State: true,
		Agent: true,
	}
}

// TestArgvShape: one `docker run --rm` per step, named ab-step-<16hex>,
// labelled for the sweep, on the egress network, with the session box's own
// hardening (read from internal/box, not copied), -w /work, the D14 folder
// mounted piece by piece, env by name only, then image and argv.
func TestArgvShape(t *testing.T) {
	f := &fakeDocker{}
	r, data := newRunner(t, f, func(o *stepbox.Options) {
		o.AddHosts = []string{"proxy:10.0.0.1"}
		o.PidsLimit, o.TmpSize, o.CPUs = 99, "128m", 1.5
		o.MemoryCap = func(context.Context) (string, error) { return "2g", nil }
		o.Runtime = func() string { return box.RuntimeSysbox }
		o.CABundle = func(context.Context) (string, error) {
			return filepath.Join(o.DataDir, "ca", "bundle-x.pem"), nil
		}
	})
	if err := os.MkdirAll(filepath.Join(data, "ca"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "ca", "bundle-x.pem"), []byte("pem"), 0o644); err != nil {
		t.Fatal(err)
	}
	bundleSrc := filepath.Join(data, "bundle", "step", "settings.json")
	if err := os.MkdirAll(filepath.Dir(bundleSrc), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundleSrc, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	fo, err := r.Prepare(agentSpec())
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{"/usr/local/bin/claude", "-p", "--model", "sonnet"}
	res, err := r.Run(context.Background(), fo, stepbox.Step{Network: testNet,
		Argv: argv,
		Env: []string{
			"APP_PARAM_NOTE=sekret-value", "CLAUDE_CODE_OAUTH_TOKEN=tok-sekret",
			// a caller's CA name is dropped: Run alone points them at the bundle
			"SSL_CERT_FILE=/evil.pem",
		},
		Stdin:  strings.NewReader("the prompt"),
		Mounts: []box.Mount{{Host: bundleSrc, Box: "/home/agent/.claude/settings.json"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	runs := f.byCmd("run")
	if len(runs) != 1 {
		t.Fatalf("want one docker run, got %d", len(runs))
	}
	args := runs[0].args
	if args[0] != "run" {
		t.Fatalf("argv must start with run: %q", args)
	}
	for _, flag := range []string{"--rm", "--init", "--pull=never", "-i"} {
		if !has(args, flag) {
			t.Errorf("missing %s: %q", flag, args)
		}
	}
	// A step's stdout is not kept by the daemon (a json-file log would grow
	// on the shared docker disk); the runner reads it from the CLI.
	if got := pairValues(args, "--log-driver"); !slices.Equal(got, []string{"none"}) {
		t.Errorf("--log-driver %q, want none", got)
	}
	if has(args, "-d") || has(args, "-t") || has(args, "-v") || has(args, "--privileged") {
		t.Errorf("no -d, -t, -v or --privileged in a step box: %q", args)
	}
	names := pairValues(args, "--name")
	if len(names) != 1 || !stepName.MatchString(names[0]) || res.Name != names[0] {
		t.Fatalf("--name %q (result %q), want one ab-step-<16hex>", names, res.Name)
	}
	labels := pairValues(args, "--label")
	if !slices.Contains(labels, stepbox.LabelStep+"="+appInst) || !slices.Contains(labels, stepbox.LabelOwner+"=TEST") {
		t.Errorf("labels %q, want %s=<instance id> and %s=<CuliBox instance>", labels, stepbox.LabelStep, stepbox.LabelOwner)
	}
	// A step box never carries the session boxes' instance label: the session
	// sweep and the workspace claim check select by it (see box.LabelCAScratch).
	for _, l := range labels {
		if strings.HasPrefix(l, box.LabelInstance+"=") || strings.HasPrefix(l, box.LabelWorkspace+"=") {
			t.Errorf("step box carries session label %q", l)
		}
	}
	if got := pairValues(args, "--network"); !slices.Equal(got, []string{"agent-box-egress-test"}) {
		t.Errorf("--network %q", got)
	}
	if got := pairValues(args, "--add-host"); !slices.Equal(got, []string{"proxy:10.0.0.1"}) {
		t.Errorf("--add-host %q", got)
	}
	// No weaker than a session box: the session hardening, as one run.
	want := box.HardeningArgs(box.Hardening{PidsLimit: 99, TmpSize: "128m", Memory: "2g", CPUs: 1.5})
	if !containsRun(args, want) {
		t.Errorf("step argv lacks the session hardening %q:\n%q", want, args)
	}
	if got := pairValues(args, "--user"); !slices.Equal(got, []string{box.BoxUser()}) {
		t.Errorf("--user %q, want only %q", got, box.BoxUser())
	}
	if !has(args, "--runtime="+box.RuntimeSysbox) {
		t.Errorf("sysbox runtime missing: %q", args)
	}
	if got := pairValues(args, "-w"); !slices.Equal(got, []string{stepbox.Workdir}) || stepbox.Workdir != "/work" {
		t.Errorf("-w %q, want /work", got)
	}

	dir := fo.Dir()
	wantMounts := []string{
		"type=bind,src=" + filepath.Join(dir, "app") + ",dst=/work/app,readonly",
		"type=bind,src=" + filepath.Join(dir, "in", "collect") + ",dst=/work/in/collect,readonly",
		"type=bind,src=" + filepath.Join(dir, "in", "prior") + ",dst=/work/in/prior,readonly",
		"type=bind,src=" + filepath.Join(dir, "state") + ",dst=/work/state",
		"type=bind,src=" + filepath.Join(dir, "out") + ",dst=/work/out",
		"type=bind,src=" + filepath.Join(dir, "home") + ",dst=/home/agent",
		"type=bind,src=" + filepath.Join(dir, "conv") + ",dst=" + box.ConversationsBox,
		"type=bind,src=" + filepath.Join(dir, "agent") + ",dst=/work/agent,readonly",
		"type=bind,src=" + bundleSrc + ",dst=/home/agent/.claude/settings.json,readonly",
		"type=bind,src=" + filepath.Join(data, "ca", "bundle-x.pem") + ",dst=" + extraca.ContainerBundle + ",readonly",
	}
	gotMounts := pairValues(args, "--mount")
	sort.Strings(gotMounts)
	sort.Strings(wantMounts)
	if !slices.Equal(gotMounts, wantMounts) {
		t.Errorf("mounts:\n got %q\nwant %q", gotMounts, wantMounts)
	}

	// Env: names only in argv, values through the docker CLI's env.
	envNames := pairValues(args, "-e")
	wantNames := append([]string{"APP_PARAM_NOTE", "CLAUDE_CODE_OAUTH_TOKEN"}, extraca.EnvNames...)
	sort.Strings(wantNames)
	if !slices.Equal(envNames, wantNames) {
		t.Errorf("-e names %q, want %q", envNames, wantNames)
	}
	for _, a := range args {
		if strings.Contains(a, "sekret") || strings.Contains(a, "/evil") {
			t.Errorf("a value reached argv: %q", a)
		}
	}
	env := runs[0].env
	for _, kv := range []string{"APP_PARAM_NOTE=sekret-value", "CLAUDE_CODE_OAUTH_TOKEN=tok-sekret", "SSL_CERT_FILE=" + extraca.ContainerBundle} {
		if !slices.Contains(env, kv) {
			t.Errorf("docker env lacks %q: %q", kv, env)
		}
	}
	for _, kv := range env {
		if strings.Contains(kv, "/evil") {
			t.Errorf("dropped value reached the docker env: %q", kv)
		}
	}
	if runs[0].stdin != "the prompt" {
		t.Errorf("stdin %q", runs[0].stdin)
	}
	// Image, then the argv, last.
	tail := args[len(args)-len(argv)-1:]
	if !slices.Equal(tail, append([]string{"culiops/agent-box:base"}, argv...)) {
		t.Errorf("argv must end with image + command, got %q", tail)
	}
}

// A code step mounts no conversations folder and may carry no extra mounts;
// with no CA bundle and no stdin there is no CA mount and no -i.
func TestArgvShapeCodeStep(t *testing.T) {
	f := &fakeDocker{}
	r, _ := newRunner(t, f, nil)
	spec := stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles(), State: true}
	fo, err := r.Prepare(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Run(context.Background(), fo, stepbox.Step{Network: testNet,
		Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"},
	}); err != nil {
		t.Fatal(err)
	}
	args := f.byCmd("run")[0].args
	if has(args, "-i") {
		t.Errorf("-i without stdin: %q", args)
	}
	for _, m := range pairValues(args, "--mount") {
		if strings.Contains(m, box.ConversationsBox) || strings.Contains(m, extraca.ContainerBundle) {
			t.Errorf("code step got %q", m)
		}
	}
	if n := len(pairValues(args, "--mount")); n != 4 { // app, state, out, home
		t.Errorf("code step mounts %d, want 4: %q", n, pairValues(args, "--mount"))
	}
	fo2, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "other", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Run(context.Background(), fo2, stepbox.Step{Network: testNet,
		Argv:   []string{"/usr/bin/python3", "app/scripts/collect.py"},
		Mounts: []box.Mount{{Host: fo2.Dir(), Box: "/x"}},
	})
	if err == nil || len(f.byCmd("run")) != 1 {
		t.Fatalf("a code step with extra mounts must be refused before docker runs: %v", err)
	}
}

// No egress network, no step: it must never run on the default bridge.
func TestNoNetworkRefused(t *testing.T) {
	f := &fakeDocker{}
	r, _ := newRunner(t, f, nil)
	fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Run(context.Background(), fo, stepbox.Step{Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}})
	if !errors.Is(err, stepbox.ErrNoNetwork) {
		t.Fatalf("err = %v, want ErrNoNetwork", err)
	}
	if len(f.all()) != 0 {
		t.Fatalf("docker was called: %v", f.all())
	}
}

// A mount source outside the folders the VM shares would not exist in the VM
// on macOS: refused before docker runs, on both OSes.
func TestMountOutsideSharesRefused(t *testing.T) {
	f := &fakeDocker{}
	r, _ := newRunner(t, f, nil)
	spec := agentSpec()
	fo, err := r.Prepare(spec)
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	_, err = r.Run(context.Background(), fo, stepbox.Step{Network: testNet,
		Argv:   []string{"/usr/local/bin/claude"},
		Mounts: []box.Mount{{Host: outside, Box: "/home/agent/x"}},
	})
	if err == nil || len(f.byCmd("run")) != 0 {
		t.Fatalf("err = %v, runs %d: a mount outside the shares must be refused", err, len(f.byCmd("run")))
	}
}

// TestTimeoutRemoves: the deadline kills the CLI, and the box itself is removed
// by name on a fresh context (the step's own is done); the class is timeout.
func TestTimeoutRemoves(t *testing.T) {
	f := &fakeDocker{run: func(ctx context.Context, _ io.Writer) error {
		<-ctx.Done()
		return exitErr{-1} // the CLI was killed
	}}
	r, _ := newRunner(t, f, nil)
	fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.Run(context.Background(), fo, stepbox.Step{Network: testNet,
		Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}, Timeout: 30 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fail != stepbox.FailTimeout || runner.Class(res.Fail) != runner.ClassTimeout {
		t.Fatalf("Fail = %q, want timeout", res.Fail)
	}
	rms := f.byCmd("rm")
	if len(rms) != 1 || !slices.Equal(rms[0].args, []string{"rm", "-f", res.Name}) {
		t.Fatalf("want one rm -f %s, got %v", res.Name, rms)
	}
	if rms[0].ctxErr != nil {
		t.Fatalf("rm ran on a done context: %v", rms[0].ctxErr)
	}
}

// A deadline on the caller's context is a timeout too, not a stop.
func TestCallerDeadlineIsTimeout(t *testing.T) {
	f := &fakeDocker{run: func(ctx context.Context, _ io.Writer) error {
		<-ctx.Done()
		return exitErr{-1}
	}}
	r, _ := newRunner(t, f, nil)
	fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	res, err := r.Run(ctx, fo, stepbox.Step{Network: testNet, Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}})
	if err != nil || res.Fail != stepbox.FailTimeout || res.Stopped {
		t.Fatalf("res %+v err %v, want timeout, not stopped", res, err)
	}
	if rms := f.byCmd("rm"); len(rms) != 1 || rms[0].ctxErr != nil {
		t.Fatalf("want one rm -f on a live context, got %v", rms)
	}
}

// A caller's cancel (CuliBox stopping, R19) removes the box too: crash, Stopped.
func TestCancelRemoves(t *testing.T) {
	f := &fakeDocker{run: func(ctx context.Context, _ io.Writer) error {
		<-ctx.Done()
		return exitErr{-1}
	}}
	r, _ := newRunner(t, f, nil)
	fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	res, err := r.Run(ctx, fo, stepbox.Step{Network: testNet, Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fail != stepbox.FailCrash || runner.Class(res.Fail) != runner.ClassCrash || !res.Stopped {
		t.Fatalf("res = %+v, want crash + Stopped", res)
	}
	if rms := f.byCmd("rm"); len(rms) != 1 || rms[0].ctxErr != nil {
		t.Fatalf("want one rm -f on a live context, got %v", rms)
	}
}

// A step that ends on its own: exit code from the client, stdout kept, no rm
// (--rm removes it), no failure class from the runner (the success rule judges).
func TestExitCodeAndStdout(t *testing.T) {
	f := &fakeDocker{run: func(_ context.Context, w io.Writer) error {
		_, _ = io.WriteString(w, "hello\n")
		return exitErr{3}
	}}
	r, _ := newRunner(t, f, nil)
	fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	var live bytes.Buffer
	res, err := r.Run(context.Background(), fo, stepbox.Step{Network: testNet,
		Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"},
		Live: func(rd io.Reader) { _, _ = io.Copy(&live, rd) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || res.Fail != "" || string(res.Stdout) != "hello\n" || live.String() != "hello\n" {
		t.Fatalf("res = %+v live %q", res, live.String())
	}
	// A non-zero exit may be docker's own (125: created, never started), so
	// the box is removed by name anyway, on a fresh bounded context.
	rms := f.byCmd("rm")
	if len(rms) != 1 || rms[0].args[len(rms[0].args)-1] != res.Name || rms[0].ctxErr != nil || rms[0].deadline.IsZero() {
		t.Fatalf("want one bounded rm -f after exit 3, got %v", rms)
	}

	// Exit 0: --rm removed it, no rm call.
	f2 := &fakeDocker{}
	r2, _ := newRunner(t, f2, nil)
	fo2, err := r2.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := r2.Run(context.Background(), fo2, stepbox.Step{Network: testNet, Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}}); err != nil || res.ExitCode != 0 || res.Fail != "" {
		t.Fatalf("exit 0: %+v %v", res, err)
	}
	if len(f2.byCmd("rm")) != 0 {
		t.Fatal("no rm for a step that exited 0")
	}
}

// TestStdoutCapped: the first byte over 32 MiB stops the step: its box is
// removed by name and the class is crash, the saved copy ends at 32 MiB with a
// marker, and the live reader (the agent stream parser) saw every byte up to
// the stop. A runaway printer never runs on to its time limit.
func TestStdoutCapped(t *testing.T) {
	chunk := bytes.Repeat([]byte("x"), 64<<10)
	var written int64
	f := &fakeDocker{run: func(ctx context.Context, w io.Writer) error {
		for written < 4*stepbox.MaxStdout { // bounded, so a missing stop fails rather than hangs
			if ctx.Err() != nil {
				return exitErr{-1} // the CLI was killed
			}
			n, err := w.Write(chunk)
			written += int64(n)
			if err != nil {
				return err
			}
		}
		return nil
	}}
	r, _ := newRunner(t, f, nil)
	fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	var seen int64
	res, err := r.Run(context.Background(), fo, stepbox.Step{Network: testNet,
		Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"},
		Live: func(rd io.Reader) { seen, _ = io.Copy(io.Discard, rd) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || res.Fail != stepbox.FailCrash || runner.Class(res.Fail) != runner.ClassCrash {
		t.Fatalf("Truncated %v Fail %q, want true + crash", res.Truncated, res.Fail)
	}
	if !strings.Contains(res.Reason, "32 MiB") {
		t.Fatalf("Reason %q must say the output was over 32 MiB", res.Reason)
	}
	if written > stepbox.MaxStdout+int64(len(chunk)) {
		t.Fatalf("the step kept printing after the cap: %d bytes", written)
	}
	if len(res.Stdout) != stepbox.MaxStdout+len(stepbox.StdoutMarker) || !bytes.HasSuffix(res.Stdout, []byte(stepbox.StdoutMarker)) {
		t.Fatalf("saved stdout %d bytes, want %d ending in the marker", len(res.Stdout), stepbox.MaxStdout+len(stepbox.StdoutMarker))
	}
	if seen != written {
		t.Fatalf("live reader saw %d of %d bytes", seen, written)
	}
	rms := f.byCmd("rm")
	if len(rms) != 1 || rms[0].args[len(rms[0].args)-1] != res.Name || rms[0].ctxErr != nil || rms[0].deadline.IsZero() {
		t.Fatalf("want one bounded rm -f %s on a live context, got %v", res.Name, rms)
	}
}

// A live reader that stops early never blocks the step: the rest is drained.
func TestLiveReaderMayStopEarly(t *testing.T) {
	f := &fakeDocker{run: func(_ context.Context, w io.Writer) error {
		for i := 0; i < 64; i++ {
			if _, err := w.Write(bytes.Repeat([]byte("y"), 64<<10)); err != nil {
				return err
			}
		}
		return nil
	}}
	r, _ := newRunner(t, f, nil)
	fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.Run(context.Background(), fo, stepbox.Step{Network: testNet,
		Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"},
		Live: func(rd io.Reader) { _, _ = rd.Read(make([]byte, 10)) },
	})
	if err != nil || res.Fail != "" || len(res.Stdout) != 64*64<<10 {
		t.Fatalf("res %+v err %v", res.Fail, err)
	}
}

// TestFolderUnderSharedRoot: the step folder (D14, R3) is
// <data>/boxstate/.appsteps/<run>/<step>, inside the one writable folder the
// box VM shares on macOS; on Linux the same path.
func TestFolderUnderSharedRoot(t *testing.T) {
	r, data := newRunner(t, &fakeDocker{}, nil)
	fo, err := r.Prepare(agentSpec())
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(data, "boxstate", ".appsteps", runID, "think")
	if fo.Dir() != want {
		t.Fatalf("Dir() = %q, want %q", fo.Dir(), want)
	}
	shared := false
	for _, m := range boxvm.DataMounts(data) {
		if m.Writable && strings.HasPrefix(fo.Dir(), m.Location+string(filepath.Separator)) {
			shared = true
			if fo.Base() != m.Location {
				t.Errorf("Base() = %q, want the share %q", fo.Base(), m.Location)
			}
		}
	}
	if !shared {
		t.Fatalf("%s is not under a writable VM-shared data folder %v", fo.Dir(), boxvm.DataMounts(data))
	}
	for _, sub := range []string{"app", "in/collect", "in/prior", "state", "out", "home", "conv"} {
		if st, err := os.Lstat(filepath.Join(fo.Dir(), filepath.FromSlash(sub))); err != nil || !st.IsDir() {
			t.Errorf("%s: %v", sub, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(fo.Dir(), "app", "scripts", "collect.py")); err != nil || string(b) != "print(1)\n" {
		t.Errorf("app copy: %q %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(fo.Dir(), "in", "prior", "sub", "x.txt")); err != nil || string(b) != "x" {
		t.Errorf("input copy: %q %v", b, err)
	}
	if fo.StateRel() != filepath.Join(".appsteps", runID, "think", "state") {
		t.Errorf("StateRel() = %q", fo.StateRel())
	}
	if fo.OutDir() != filepath.Join(want, "out") || fo.ConvDir() != filepath.Join(want, "conv") {
		t.Errorf("OutDir %q ConvDir %q", fo.OutDir(), fo.ConvDir())
	}
}

// The uid plan: no chown and no wider modes. The box runs as the host user
// (the session box's --user), so a step folder made 0700/0600 by this process
// is the box user's own, as a session box home under boxstate is. The state
// copy state.CopyIn makes (0600) is then readable and writable in the box.
func TestStepFolderOwnerAndModes(t *testing.T) {
	f := &fakeDocker{}
	r, data := newRunner(t, f, nil)
	fo, err := r.Prepare(agentSpec())
	if err != nil {
		t.Fatal(err)
	}
	inst := filepath.Join(data, "apps", appInst)
	if err := state.CopyIn(inst, fo.Base(), fo.StateRel()); err != nil {
		t.Fatalf("state.CopyIn into the step folder: %v", err)
	}
	err = filepath.WalkDir(fo.Dir(), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := os.Lstat(p)
		if err != nil {
			return err
		}
		want := os.FileMode(0o600)
		if d.IsDir() {
			want = 0o700 | fs.ModeDir
		}
		if st.Mode() != want {
			t.Errorf("%s: mode %v, want %v", p, st.Mode(), want)
		}
		if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Getuid() {
			t.Errorf("%s: uid %d, want %d", p, sys.Uid, os.Getuid())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(data, "boxstate", ".appsteps"), filepath.Join(data, "boxstate", ".appsteps", runID)} {
		if st, err := os.Stat(d); err != nil || st.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v, want 0700", d, st, err)
		}
	}
	if _, err := r.Run(context.Background(), fo, stepbox.Step{Network: testNet, Argv: []string{"/usr/local/bin/claude"}}); err != nil {
		t.Fatal(err)
	}
	if got := pairValues(f.byCmd("run")[0].args, "--user"); !slices.Equal(got, []string{box.BoxUser()}) {
		t.Fatalf("--user %q, want the session box user %q", got, box.BoxUser())
	}
	// The conversations mountpoint inside the home exists before docker runs,
	// so the daemon does not create it as root.
	if st, err := os.Lstat(filepath.Join(fo.Dir(), "home", ".claude", "projects")); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Fatalf("home/.claude/projects: %v %v", st, err)
	}
}

// Folder names are never user text, and a step folder is made once.
func TestPrepareRefuses(t *testing.T) {
	r, _ := newRunner(t, &fakeDocker{}, nil)
	ok := stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()}
	for name, edit := range map[string]func(*stepbox.Spec){
		"run id":       func(s *stepbox.Spec) { s.RunID = "../x" },
		"short run id": func(s *stepbox.Spec) { s.RunID = "abc" },
		"step id":      func(s *stepbox.Spec) { s.StepID = "../x" },
		"step upper":   func(s *stepbox.Spec) { s.StepID = "Collect" },
		"instance":     func(s *stepbox.Spec) { s.AppInstance = "x" },
		"input name":   func(s *stepbox.Spec) { s.Inputs = map[string]fs.FS{"../x": fstest.MapFS{}} },
		"no app":       func(s *stepbox.Spec) { s.App = nil },
	} {
		s := ok
		edit(&s)
		if _, err := r.Prepare(s); err == nil {
			t.Errorf("%s: Prepare accepted %+v", name, s)
		}
	}
	if _, err := r.Prepare(ok); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Prepare(ok); err == nil {
		t.Fatal("a second Prepare of the same step folder must fail")
	}
}

// Remove takes the step folder away, RemoveRun the whole run folder; neither
// follows a link out of the share.
func TestRemove(t *testing.T) {
	r, data := newRunner(t, &fakeDocker{}, nil)
	fo, err := r.Prepare(agentSpec())
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep")
	if err := os.WriteFile(keep, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(fo.Dir(), "out", "link")); err != nil {
		t.Fatal(err)
	}
	if err := r.Remove(fo); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(fo.Dir()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("step folder still there: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("Remove followed a link out: %v", err)
	}
	if err := r.RemoveRun(runID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(data, "boxstate", ".appsteps", runID)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("run folder still there: %v", err)
	}
	if err := r.RemoveRun("../.."); err == nil {
		t.Fatal("RemoveRun must refuse a bad run id")
	}
}

// CommandArgv is the D14 layout for a code step's command: the tool by its
// image path, the one script word under app/, every other word as written.
func TestCommandArgv(t *testing.T) {
	got, err := stepbox.CommandArgv([]string{"python3", "-u", "scripts/collect.py", "state/x", "scripts/data"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/usr/bin/python3", "-u", "app/scripts/collect.py", "state/x", "scripts/data"}
	if !slices.Equal(got, want) {
		t.Fatalf("CommandArgv = %q, want %q", got, want)
	}
	got, err = stepbox.CommandArgv([]string{"duckdb", "-f", "scripts/q.sql", "state/db.duckdb"})
	if err != nil || !slices.Equal(got, []string{"/usr/local/bin/duckdb", "-f", "app/scripts/q.sql", "state/db.duckdb"}) {
		t.Fatalf("duckdb: %q %v", got, err)
	}
	for _, bad := range [][]string{nil, {"node", "x.js"}, {"python3", "-c", "1"}} {
		if _, err := stepbox.CommandArgv(bad); err == nil {
			t.Errorf("CommandArgv(%q) accepted", bad)
		}
	}
	if stepbox.AppDir != "/work/app" || stepbox.InDir != "/work/in" || stepbox.StateDir != "/work/state" || stepbox.OutDir != "/work/out" {
		t.Fatal("layout constants moved")
	}
	if !strings.HasPrefix(box.ConversationsBox, stepbox.HomeDir+"/") {
		t.Fatalf("ConversationsBox %q is not inside the step home %q", box.ConversationsBox, stepbox.HomeDir)
	}
}

// An agent step's pinned config (C4, R8) is written by CuliBox into agent/
// before the box starts, and the box sees it read-only at AgentDir. Names are
// plain file names, written once, 0600; a code step has no agent/ folder.
func TestWriteAgentFile(t *testing.T) {
	r, _ := newRunner(t, &fakeDocker{}, nil)
	fo, err := r.Prepare(agentSpec())
	if err != nil {
		t.Fatal(err)
	}
	if stepbox.AgentDir != "/work/agent" {
		t.Fatalf("AgentDir = %q", stepbox.AgentDir)
	}
	if err := fo.WriteAgentFile("settings.json", []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(fo.Dir(), "agent", "settings.json")
	st, err := os.Lstat(p)
	if err != nil || st.Mode() != 0o600 {
		t.Fatalf("agent/settings.json: %v %v, want a 0600 file", st, err)
	}
	if b, _ := os.ReadFile(p); string(b) != `{"a":1}` {
		t.Fatalf("content %q", b)
	}
	if err := fo.WriteAgentFile("settings.json", []byte("x")); err == nil {
		t.Error("a second write of the same file must fail")
	}
	for _, bad := range []string{"", ".", "..", "../x", "a/b", "/abs", "-x"} {
		if err := fo.WriteAgentFile(bad, []byte("x")); err == nil {
			t.Errorf("WriteAgentFile(%q) accepted", bad)
		}
	}
	// A planted link in agent/ is never followed.
	outside := filepath.Join(t.TempDir(), "target")
	if err := os.Symlink(outside, filepath.Join(fo.Dir(), "agent", "mcp.json")); err != nil {
		t.Fatal(err)
	}
	if err := fo.WriteAgentFile("mcp.json", []byte("x")); err == nil {
		t.Error("write through a planted link accepted")
	}
	if _, err := os.Lstat(outside); err == nil {
		t.Error("the link target was created")
	}

	code, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(code.Dir(), "agent")); err == nil {
		t.Error("a code step has an agent/ folder")
	}
	if err := code.WriteAgentFile("settings.json", []byte("x")); err == nil {
		t.Error("a code step took an agent file")
	}
}

// Review C minor 2: a step that makes a folder unreadable (chmod 000) in a
// folder it writes must not leave the step folder behind. A planted link in
// such a folder is still removed, not followed.
func TestRemoveFolderWithNoPermissions(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores folder modes")
	}
	r, _ := newRunner(t, &fakeDocker{}, nil)
	fo, err := r.Prepare(agentSpec())
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep")
	if err := os.WriteFile(keep, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outside, 0o750); err != nil {
		t.Fatal(err)
	}
	var locked []string
	for _, top := range []string{"out", "home"} {
		deep := filepath.Join(fo.Dir(), top, "a", "b")
		if err := os.MkdirAll(deep, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(deep, "f"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		// A link to a folder outside, below a locked folder.
		if err := os.Symlink(outside, filepath.Join(deep, "link")); err != nil {
			t.Fatal(err)
		}
		locked = append(locked, deep, filepath.Join(fo.Dir(), top, "a"))
	}
	for _, p := range locked {
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, p := range locked {
			os.Chmod(p, 0o700)
		}
	})
	if err := r.Remove(fo); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Lstat(fo.Dir()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("step folder still there: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("Remove followed a link out: %v", err)
	}
	if st, err := os.Stat(outside); err != nil || st.Mode().Perm() != 0o750 {
		t.Fatalf("a link target had its mode changed: %v %v", st, err)
	}
}

// The step's stderr is kept from its end, not its start: the cause of an exit
// is the last thing the CLI says. StderrCut says that bytes were dropped.
func TestStderrKeepsTheTail(t *testing.T) {
	run := func(t *testing.T, write func(w io.Writer)) stepbox.Result {
		t.Helper()
		f := &fakeDocker{stderr: write, run: func(ctx context.Context, w io.Writer) error { return exitErr{1} }}
		r, _ := newRunner(t, f, nil)
		fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
		if err != nil {
			t.Fatal(err)
		}
		res, err := r.Run(context.Background(), fo, stepbox.Step{Network: testNet, Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	t.Run("under the cap", func(t *testing.T) {
		res := run(t, func(w io.Writer) { io.WriteString(w, "Error: boom\n") })
		if res.Stderr != "Error: boom\n" || res.StderrCut {
			t.Fatalf("Stderr %q cut %v", res.Stderr, res.StderrCut)
		}
	})
	t.Run("over the cap", func(t *testing.T) {
		const first, last = "FIRST-LINE-NOISE\n", "Error: the real cause\n"
		res := run(t, func(w io.Writer) {
			io.WriteString(w, first)
			for range 3 * (64 << 10) / 1024 {
				io.WriteString(w, strings.Repeat("n", 1023)+"\n")
			}
			io.WriteString(w, last)
		})
		if !res.StderrCut || len(res.Stderr) != 64<<10 {
			t.Fatalf("cut %v, %d bytes kept", res.StderrCut, len(res.Stderr))
		}
		if !strings.HasSuffix(res.Stderr, last) || strings.Contains(res.Stderr, "FIRST-LINE") {
			t.Fatalf("kept the start, not the end: ...%q", res.Stderr[len(res.Stderr)-40:])
		}
	})
}

// The inputs that are not step ids: the run's feedback snapshot, the list of
// repositories and the records of past skill runs, by their exact names. Every
// other name that is not a step id stays refused.
func TestPrepareAllowsTheEnginesInputsOnly(t *testing.T) {
	r, _ := newRunner(t, &fakeDocker{}, nil)
	mk := func(name string) (*stepbox.Folder, error) {
		return r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles(),
			Inputs: map[string]fs.FS{name: fstest.MapFS{"doc.json": {Data: []byte(`{"version":1}`)}}}})
	}
	for input, folder := range map[string]string{stepbox.FeedbackInput: "_feedback", stepbox.GitHubInput: "_github",
		stepbox.SkillRunsInput: "_skill_runs"} {
		fo, err := mk(input)
		if err != nil {
			t.Fatalf("the %s input: %v", input, err)
		}
		b, err := os.ReadFile(filepath.Join(fo.Dir(), "in", folder, "doc.json"))
		if err != nil || string(b) != `{"version":1}` {
			t.Fatalf("staged %s/doc.json = %q, %v", folder, b, err)
		}
		if err := r.Remove(fo); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{"_other", "_feedback2", "_Feedback", "_feedback/x", "../_feedback", "_", "_GitHub", "_github2", "_github/x",
		"_skill_runs2", "_skill_runs/x", "_skillruns"} {
		if fo, err := mk(bad); err == nil {
			r.Remove(fo)
			t.Errorf("input name %q was accepted", bad)
		}
	}
}
