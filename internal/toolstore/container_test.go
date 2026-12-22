package toolstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/culiops/culibox/internal/box"
)

// dockerCall is one docker CLI call the fake Exec saw.
type dockerCall struct {
	argv, env []string
	ctxErr    error
	stdin     string
}

// fakeDocker is an Exec that records every call and answers with reply.
type fakeDocker struct {
	calls []dockerCall
	reply func(argv []string, stdout, stderr io.Writer) error
}

func (f *fakeDocker) exec(ctx context.Context, argv, env []string, stdin io.Reader, stdout, stderr io.Writer) error {
	c := dockerCall{argv: slices.Clone(argv), env: slices.Clone(env), ctxErr: ctx.Err()}
	if stdin != nil {
		b, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		c.stdin = string(b)
	}
	f.calls = append(f.calls, c)
	if f.reply == nil {
		return nil
	}
	return f.reply(argv, stdout, stderr)
}

const testImageID = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// emptyProxies is what keeps the docker CLI's own proxies out of a container.
var emptyProxies = []string{"-e", "HTTP_PROXY=", "-e", "http_proxy=", "-e", "HTTPS_PROXY=", "-e", "https_proxy=",
	"-e", "FTP_PROXY=", "-e", "ftp_proxy=", "-e", "ALL_PROXY=", "-e", "all_proxy=", "-e", "NO_PROXY=", "-e", "no_proxy="}

// countRun is how often part stands in s as one unbroken run.
func countRun(s, part []string) int {
	n := 0
	for i := 0; i+len(part) <= len(s); i++ {
		if slices.Equal(s[i:i+len(part)], part) {
			n++
		}
	}
	return n
}

func TestInstallArgsIsolation(t *testing.T) {
	args := installArgs("culibox-tool-j1", "j1", "dev", testImageID, "echo hi", []string{"CULIBOX_TOOL_DIR", "CULIBOX_TOOL_FORMAT"})
	want := []string{"run", "--rm", "-i", "--init", "--pull=never", "--log-driver", "none",
		"--name", "culibox-tool-j1",
		"--label", "culibox.tool-install=j1", "--label", "culibox.tool-install.instance=dev",
		"--network", "none"}
	hardening := box.HardeningArgs(box.Hardening{PidsLimit: 256, TmpSize: "256m", Memory: "2g"})
	want = append(want, hardening...)
	want = append(want, emptyProxies...)
	want = append(want, "--mount", "type=volume,dst=/var/tmp",
		"-e", "CULIBOX_TOOL_DIR", "-e", "CULIBOX_TOOL_FORMAT",
		"--entrypoint", "sh", testImageID, "-c", "echo hi")
	if !slices.Equal(args, want) {
		t.Fatalf("argv\n got %q\nwant %q", args, want)
	}

	// The same facts one by one, so a change of the line above cannot drop one
	// of them unseen.
	for _, run := range [][]string{{"--network", "none"}, {"--log-driver", "none"}, {"--pull=never"}, {"--rm"}, hardening} {
		if countRun(args, run) != 1 {
			t.Errorf("argv holds %q %d times, want once", run, countRun(args, run))
		}
	}
	// The docker CLI fills in each name its config's proxies block has and the
	// command line does not, upper and lower case apart. Such an address can hold
	// a password.
	for _, n := range []string{"HTTP_PROXY", "HTTPS_PROXY", "FTP_PROXY", "ALL_PROXY", "NO_PROXY"} {
		for _, n := range []string{n, strings.ToLower(n)} {
			if countRun(args, []string{"-e", n + "="}) != 1 {
				t.Errorf("argv does not set %s to nothing: %q", n, args)
			}
		}
	}
	if countRun(args, []string{"--mount"}) != 1 || countRun(args, []string{"--network"}) != 1 {
		t.Errorf("want one mount and one network: %q", args)
	}
	for _, a := range args {
		for _, never := range []string{"type=bind", "docker.sock", "--privileged", "--cap-add", "--volume",
			"--pid=", "--userns", "--device", "--env", box.LabelInstance, box.LabelFileIDs} {
			if strings.Contains(a, never) {
				t.Errorf("argv word %q holds %q", a, never)
			}
		}
		if a == "-v" || a == "host" || a == "--pid" {
			t.Errorf("argv holds %q", a)
		}
	}
	if workDir != "/var/tmp/culibox-tool" {
		t.Errorf("workDir = %q", workDir)
	}
}

func TestInstallEnvIsClean(t *testing.T) {
	for _, n := range dockerEnvNames {
		t.Setenv(n, "") // restored after the test
		os.Unsetenv(n)
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("HOME", "/somewhere")
	t.Setenv("DOCKER_HOST", "unix:///run/d.sock")
	t.Setenv("DOCKER_TLS_VERIFY", "1")
	t.Setenv("DOCKER_CERT_PATH", "/somewhere/certs")
	for _, n := range []string{"AWS_SECRET_ACCESS_KEY", "HTTPS_PROXY", "AGENTBOX_BROKER_TOKEN", "CULIBOX_TOOL_LEAK"} {
		t.Setenv(n, "from-the-server")
	}
	f := &fakeDocker{}
	d := dockerCLI{bin: "docker", args: []string{"--context", "c"}, exec: f.exec}
	err := d.runInstall(context.Background(), "j1", "dev", testImageID, "script",
		[]string{"CULIBOX_TOOL_FORMAT=zip", "CULIBOX_TOOL_EXCLUDE=one\ntwo=2"}, strings.NewReader("the file"), io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("%d docker calls, want 1", len(f.calls))
	}
	c := f.calls[0]
	want := []string{"PATH=/usr/bin:/bin", "HOME=/somewhere", "DOCKER_HOST=unix:///run/d.sock",
		"DOCKER_TLS_VERIFY=1", "DOCKER_CERT_PATH=/somewhere/certs",
		"CULIBOX_TOOL_FORMAT=zip", "CULIBOX_TOOL_EXCLUDE=one\ntwo=2"}
	if !slices.Equal(c.env, want) {
		t.Errorf("env = %q, want %q", c.env, want)
	}
	if !slices.Equal(c.argv[:4], []string{"docker", "--context", "c", "run"}) {
		t.Errorf("argv starts %q", c.argv[:4])
	}
	// Values travel in the CLI's environment only: ps shows argv to everyone.
	for _, a := range c.argv {
		if strings.Contains(a, "zip") || strings.Contains(a, "two=2") {
			t.Errorf("argv word %q holds a value", a)
		}
	}
	if countRun(c.argv, []string{"-e", "CULIBOX_TOOL_FORMAT", "-e", "CULIBOX_TOOL_EXCLUDE"}) != 1 {
		t.Errorf("names not forwarded: %q", c.argv)
	}
	if c.stdin != "the file" {
		t.Errorf("stdin = %q", c.stdin)
	}
}

func TestInstallEnvRefusesOtherNames(t *testing.T) {
	for _, kv := range []string{"AWS_PROFILE=topvalue", "PATH=topvalue", "DOCKER_HOST=topvalue", "HTTPS_PROXY=topvalue",
		"CULIBOX_TOOL_=topvalue", "CULIBOX_TOOL_a=topvalue", "XCULIBOX_TOOL_A=topvalue", "CULIBOX_TOOL_A", "=topvalue", "CULIBOX_TOOL_A\nB=topvalue"} {
		f := &fakeDocker{}
		d := dockerCLI{bin: "docker", exec: f.exec}
		err := d.runInstall(context.Background(), "j1", "dev", testImageID, "script", []string{kv}, nil, io.Discard, io.Discard)
		if err == nil || len(f.calls) != 0 {
			t.Errorf("%q: err %v, %d docker calls; want a refusal before docker", kv, err, len(f.calls))
		} else if strings.Contains(err.Error(), "topvalue") {
			t.Errorf("%q: the error holds the value: %v", kv, err)
		}
	}
}

func TestInstallRefusesBadJobOrImage(t *testing.T) {
	for _, c := range []struct{ job, image string }{
		{"", testImageID}, {"../x", testImageID}, {"A", testImageID},
		{"j1", "culibox:latest"}, {"j1", ""}, {"j1", "sha256:abc"}, {"j1", "--privileged"},
	} {
		f := &fakeDocker{}
		d := dockerCLI{bin: "docker", exec: f.exec}
		if err := d.runInstall(context.Background(), c.job, "dev", c.image, "script", nil, nil, io.Discard, io.Discard); err == nil || len(f.calls) != 0 {
			t.Errorf("job %q image %q: err %v, %d docker calls", c.job, c.image, err, len(f.calls))
		}
	}
}

// removedByRm answers docker rm the way docker does: the name on stdout.
func removedByRm(argv []string, stdout io.Writer) error {
	_, err := io.WriteString(stdout, argv[len(argv)-1]+"\n")
	return err
}

func TestRemoveContainerByOwnName(t *testing.T) {
	f := &fakeDocker{reply: func(argv []string, stdout, _ io.Writer) error { return removedByRm(argv, stdout) }}
	d := dockerCLI{bin: "docker", args: []string{"--host", "h"}, exec: f.exec}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the job was cancelled: its container still has to go
	if err := d.removeContainer(ctx, containerName("j1")); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("%d docker calls, want 1", len(f.calls))
	}
	if want := []string{"docker", "--host", "h", "rm", "-f", "-v", "culibox-tool-j1"}; !slices.Equal(f.calls[0].argv, want) {
		t.Errorf("argv = %q, want %q", f.calls[0].argv, want)
	}
	if f.calls[0].ctxErr != nil {
		t.Errorf("the removal ran on a context that had ended: %v", f.calls[0].ctxErr)
	}

	f.reply = func(_ []string, _, stderr io.Writer) error {
		io.WriteString(stderr, "Cannot connect to the daemon\nmore\n")
		return errors.New("exit status 1")
	}
	if err := d.removeContainer(context.Background(), containerName("j1")); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
		t.Errorf("err = %v, want docker's first line in it", err)
	}
}

// A CLI killed while it creates the container leaves the daemon to finish: the
// container is there only after the first rm has found nothing.
func TestRemoveContainerThatAppearsLate(t *testing.T) {
	const none = "Error response from daemon: No such container: culibox-tool-j1\n"
	for _, c := range []struct {
		name string
		miss error // what rm exits with when there is no such container
	}{{"docker says nothing is wrong", nil}, {"docker fails", errors.New("exit status 1")}} {
		synctest.Test(t, func(t *testing.T) {
			f := &fakeDocker{}
			f.reply = func(argv []string, stdout, stderr io.Writer) error {
				if len(f.calls) < 3 {
					io.WriteString(stderr, none)
					return c.miss
				}
				return removedByRm(argv, stdout)
			}
			d := dockerCLI{bin: "docker", exec: f.exec}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := d.removeContainer(ctx, containerName("j1")); err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
			if len(f.calls) != 3 {
				t.Errorf("%s: %d docker calls, want 3: two that found nothing and the removal", c.name, len(f.calls))
			}
			for _, call := range f.calls {
				if call.ctxErr != nil {
					t.Errorf("%s: a retry ran on a context that had ended", c.name)
				}
			}

			// It never appears: a bounded wait, and no error.
			f.calls = nil
			f.reply = func(_ []string, _, stderr io.Writer) error {
				io.WriteString(stderr, none)
				return c.miss
			}
			start := time.Now()
			if err := d.removeContainer(ctx, containerName("j1")); err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
			if took := time.Since(start); took < 3*time.Second || took > 10*time.Second || len(f.calls) < 3 {
				t.Errorf("%s: gave up after %v and %d calls", c.name, took, len(f.calls))
			}

			// The CLI ended by itself, so --rm has done it: no wait.
			f.calls = nil
			if err := d.removeContainer(context.Background(), containerName("j1")); err != nil || len(f.calls) != 1 {
				t.Errorf("%s: err %v, %d docker calls, want 1", c.name, err, len(f.calls))
			}
		})
	}
}

func TestRemoveContainerAlreadyBeingRemoved(t *testing.T) {
	f := &fakeDocker{reply: func(_ []string, _, stderr io.Writer) error {
		io.WriteString(stderr, "Error response from daemon: removal of container culibox-tool-j1 is already in progress\n")
		return errors.New("exit status 1")
	}}
	d := dockerCLI{bin: "docker", exec: f.exec}
	if err := d.removeContainer(context.Background(), containerName("j1")); err != nil || len(f.calls) != 1 {
		t.Errorf("err %v, %d docker calls", err, len(f.calls))
	}
}

func TestBootCleanupOnlyOwnJobs(t *testing.T) {
	// j2 is another data root's: DEV and PROD can share the daemon and the
	// instance name. The last two only look like a job's.
	list := "culibox-tool-j1\nculibox-tool-j2\nculibox-tool-j1x\nx-culibox-tool-j1\n"
	f := &fakeDocker{}
	f.reply = func(argv []string, stdout, _ io.Writer) error {
		if slices.Contains(argv, "ps") {
			io.WriteString(stdout, list)
			return nil
		}
		return removedByRm(argv, stdout)
	}
	d := dockerCLI{bin: "docker", exec: f.exec}
	if err := d.BootCleanup(context.Background(), []string{"j1", "j3"}); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 2 {
		t.Fatalf("calls %+v, want a listing and one removal", f.calls)
	}
	// No instance filter: the name of this data root's own job says whose it is,
	// also after env_label was changed.
	if want := []string{"docker", "ps", "-a", "--no-trunc", "--filter", "label=culibox.tool-install",
		"--format", "{{.Names}}"}; !slices.Equal(f.calls[0].argv, want) {
		t.Errorf("listing = %q, want %q", f.calls[0].argv, want)
	}
	if want := []string{"docker", "rm", "-f", "-v", "culibox-tool-j1"}; !slices.Equal(f.calls[1].argv, want) {
		t.Errorf("removal = %q, want %q", f.calls[1].argv, want)
	}

	// No job folder here: nothing of ours can be left, and docker is not asked.
	f.calls = nil
	if err := d.BootCleanup(context.Background(), nil); err != nil || len(f.calls) != 0 {
		t.Errorf("no jobs: err %v, %d docker calls", err, len(f.calls))
	}

	// One failed removal does not keep the next from its turn, and is said.
	f.calls = nil
	good := f.reply
	f.reply = func(argv []string, stdout, stderr io.Writer) error {
		if slices.Contains(argv, "culibox-tool-j1") {
			return errors.New("exit status 1")
		}
		return good(argv, stdout, stderr)
	}
	if err := d.BootCleanup(context.Background(), []string{"j1", "j2"}); err == nil || len(f.calls) != 3 {
		t.Errorf("err %v, %d calls; want an error and both removals tried", err, len(f.calls))
	}

	f.reply = func([]string, io.Writer, io.Writer) error { return errors.New("exit status 1") }
	if err := d.BootCleanup(context.Background(), []string{"j1"}); err == nil {
		t.Error("a listing that failed is not an error")
	}
}

func TestSweepOnlyStoppedOldOwn(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	// 31 and 29 minutes: a job may take 20, and a container that shows up late in
	// one can still be started.
	old, young := "2026-12-22 16:29:00 +0700 +07", "2026-12-22 09:31:00 +0000 UTC"
	row := func(name, state, created, instance string) string {
		return strings.Join([]string{name, state, created, instance}, "\t") + "\n"
	}
	// The fake ignores the filters, so every row below is also refused by the
	// code itself where it must be.
	list := row("culibox-tool-late", "created", old, "dev") +
		row("culibox-tool-ended", "exited", old, "dev") +
		row("culibox-tool-probe-00ff", "dead", old, "dev") +
		row("culibox-tool-young", "created", young, "dev") +
		row("culibox-tool-live", "running", old, "dev") +
		row("culibox-tool-going", "removing", old, "dev") +
		row("culibox-tool-prod", "created", old, "prod") +
		row("culibox-tool-nolabel", "created", old, "") +
		row("other", "created", old, "dev") +
		row("culibox-tool-baddate", "created", "yesterday", "dev") +
		"culibox-tool-short\tcreated\n"
	f := &fakeDocker{}
	f.reply = func(argv []string, stdout, stderr io.Writer) error {
		if slices.Contains(argv, "ps") {
			io.WriteString(stdout, list)
			return nil
		}
		return removedByRm(argv, stdout)
	}
	d := dockerCLI{bin: "docker", exec: f.exec}
	if err := d.Sweep(context.Background(), "dev", now); err != nil {
		t.Fatal(err)
	}
	var gone []string
	for _, c := range f.calls[1:] {
		// Without -f: docker then refuses one that has started since the listing.
		if !slices.Equal(c.argv[:3], []string{"docker", "rm", "-v"}) || len(c.argv) != 4 {
			t.Errorf("removal = %q", c.argv)
		}
		gone = append(gone, c.argv[len(c.argv)-1])
	}
	if want := []string{"culibox-tool-late", "culibox-tool-ended", "culibox-tool-probe-00ff"}; !slices.Equal(gone, want) {
		t.Errorf("removed %q, want %q", gone, want)
	}
	if countRun(f.calls[0].argv, []string{"--format", "{{.Names}}\t{{.State}}\t{{.CreatedAt}}\t{{.Label \"culibox.tool-install.instance\"}}"}) != 1 {
		t.Errorf("listing = %q", f.calls[0].argv)
	}
	for _, want := range []string{"label=culibox.tool-install", "label=culibox.tool-install.instance=dev"} {
		if countRun(f.calls[0].argv, []string{"--filter", want}) != 1 {
			t.Errorf("listing %q has no filter %q", f.calls[0].argv, want)
		}
	}

	// One that is gone by now is no error; one that cannot go is, after the rest.
	f.calls = nil
	f.reply = func(argv []string, stdout, stderr io.Writer) error {
		switch argv[len(argv)-1] {
		case "culibox-tool-late":
			io.WriteString(stderr, "Error response from daemon: container is running\n")
			return errors.New("exit status 1")
		case "culibox-tool-ended":
			io.WriteString(stderr, "Error response from daemon: No such container: culibox-tool-ended\n")
			return errors.New("exit status 1")
		}
		if slices.Contains(argv, "ps") {
			io.WriteString(stdout, list)
			return nil
		}
		return removedByRm(argv, stdout)
	}
	err := d.Sweep(context.Background(), "dev", now)
	if err == nil || !strings.Contains(err.Error(), "culibox-tool-late") || strings.Contains(err.Error(), "culibox-tool-ended") || len(f.calls) != 4 {
		t.Errorf("err %v, %d docker calls", err, len(f.calls))
	}

	f.reply = func([]string, io.Writer, io.Writer) error { return errors.New("exit status 1") }
	if err := d.Sweep(context.Background(), "dev", now); err == nil {
		t.Error("a listing that failed is not an error")
	}
}

// The production Exec gives the CLI exactly env: never this process's own.
func TestDockerExecEnvironment(t *testing.T) {
	t.Setenv("AWS_SECRET_ACCESS_KEY", "from-the-server")
	bin := fakeCLI(t, "/usr/bin/env\n/bin/cat\necho \"$1\" >&2\n")
	for _, env := range [][]string{{"CULIBOX_TOOL_A=1"}, {}, nil} {
		var out, errOut bytes.Buffer
		if err := DockerExec(context.Background(), []string{bin, "word"}, env, strings.NewReader("in"), &out, &errOut); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "AWS_") {
			t.Errorf("env %q: the CLI saw this process's environment:\n%s", env, out.String())
		}
		if len(env) > 0 && !strings.Contains(out.String(), "CULIBOX_TOOL_A=1\n") {
			t.Errorf("env %q did not arrive:\n%s", env, out.String())
		}
		if !strings.HasSuffix(out.String(), "in") || errOut.String() != "word\n" {
			t.Errorf("stdout %q stderr %q", out.String(), errOut.String())
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := DockerExec(ctx, []string{bin}, nil, nil, io.Discard, io.Discard); !errors.Is(err, context.Canceled) {
		t.Errorf("a context that has ended: err = %v", err)
	}
}

// fakeCLI writes a shell script that stands in for the docker CLI.
func fakeCLI(t *testing.T, body string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

// writerFunc calls itself for each write.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestDockerExecCancelledMidRun(t *testing.T) {
	bin := fakeCLI(t, "echo started\nexec sleep 60\n")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := writerFunc(func(p []byte) (int, error) { cancel(); return len(p), nil })
	start := time.Now()
	err := DockerExec(ctx, []string{bin}, nil, nil, out, io.Discard)
	if err == nil || ctx.Err() == nil {
		t.Fatalf("err %v, ctx %v", err, ctx.Err())
	}
	// Why callers ask ctx.Err() and not the error.
	if errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "killed") {
		t.Errorf("err = %v, want the killed process", err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("the CLI ran on for %v", took)
	}
}

// A CLI that exits 0 while its output is still open may have been cut short.
func TestDockerExecUnfinishedOutputIsAnError(t *testing.T) {
	old := dockerWaitDelay
	dockerWaitDelay = 50 * time.Millisecond
	defer func() { dockerWaitDelay = old }()
	bin := fakeCLI(t, "sleep 2 &\necho part\nexit 0\n")
	var out bytes.Buffer
	if err := DockerExec(context.Background(), []string{bin}, nil, nil, &out, io.Discard); !errors.Is(err, exec.ErrWaitDelay) {
		t.Errorf("err = %v with output %q, want exec.ErrWaitDelay", err, out.String())
	}
}
