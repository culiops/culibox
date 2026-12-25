package box

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// #154: a docker that is installed but whose daemon cannot be used is told apart
// by what the CLI prints. The texts are what docker prints (the Inspect test
// pins the same "Cannot connect" line).
func TestPingClassifiesTheDaemon(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stderr string
		code   int
		want   error // nil: the daemon answers, or (other) the error is neither class
		other  bool
	}{
		{name: "healthy", code: 0},
		{name: "daemon stopped (socket present, nobody listens)", code: 1,
			stderr: "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?", want: ErrDockerNotRunning},
		{name: "daemon stopped (socket gone)", code: 1,
			stderr: "failed to connect to the docker API at unix:///var/run/docker.sock; check if the path is correct and if the daemon is running: dial unix /var/run/docker.sock: connect: no such file or directory", want: ErrDockerNotRunning},
		{name: "refused", code: 1, stderr: "error during connect: Get http://x/v1.40/info: dial tcp 127.0.0.1:2375: connect: connection refused", want: ErrDockerNotRunning},
		{name: "not in the docker group", code: 1,
			stderr: "permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock: Get \"http://%2Fvar%2Frun%2Fdocker.sock/v1.47/info\": dial unix /var/run/docker.sock: connect: permission denied", want: ErrDockerDenied},
		{name: "older docker wording", code: 1,
			stderr: "Got permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock", want: ErrDockerDenied},
		{name: "something else", code: 1, stderr: "error getting credentials - err: exit status 1", other: true},
	} {
		bin, _ := fakeDockerStderr(t, map[string]string{"info": ""}, map[string]string{"info": tc.stderr}, map[string]int{"info": tc.code})
		err := CLIClient{Bin: bin}.Ping(context.Background())
		switch {
		case tc.want == nil && !tc.other:
			if err != nil {
				t.Errorf("%s: want no error, got %v", tc.name, err)
			}
		case tc.other:
			if err == nil || errors.Is(err, ErrDockerNotRunning) || errors.Is(err, ErrDockerDenied) {
				t.Errorf("%s: want an unclassified error, got %v", tc.name, err)
			}
		default:
			if !errors.Is(err, tc.want) {
				t.Errorf("%s: want %v, got %v", tc.name, tc.want, err)
			}
			if errors.Is(err, ErrDockerNotRunning) == errors.Is(err, ErrDockerDenied) {
				t.Errorf("%s: must be exactly one class: %v", tc.name, err)
			}
		}
	}
}

// The probe carries the endpoint flags like every other call, and is bounded:
// a daemon that never answers must not hold boot or /api/meta.
func TestPingCarriesFlagsAndIsBounded(t *testing.T) {
	bin, log := fakeDocker(t, map[string]string{"info": "24.0"}, nil)
	c := CLIClient{Bin: bin, Args: []string{"--host", "unix:///v/docker.sock"}}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); !strings.HasPrefix(got, "--host unix:///v/docker.sock info") {
		t.Fatalf("the probe did not carry the endpoint flags: %q", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := c.Ping(ctx); err == nil {
		t.Fatal("a cancelled probe must fail")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("a cancelled probe did not return at once")
	}
	if ProbeTimeout <= 0 || ProbeTimeout > 10*time.Second {
		t.Fatalf("ProbeTimeout %v is not a short bound", ProbeTimeout)
	}
}

// A child that outlives docker and keeps its output pipe open must not hold the probe (and whoever
// waits on it) past the probe's own context: the pipe is cut one second after docker is gone.
func TestPingIsNotHeldByAChildHoldingThePipe(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 4 &\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := (CLIClient{Bin: bin}).Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("the probe was held %v by a child holding its output", d)
	}
}

// The sentence is plain: never the CLI's own text, which carries socket paths.
func TestDaemonReasonSentences(t *testing.T) {
	raw := "dial unix /var/run/docker.sock: connect: permission denied"
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{errors.Join(ErrDockerNotRunning, errors.New(raw)), "Docker is not running"},
		{errors.Join(ErrDockerDenied, errors.New(raw)), "no permission to use Docker"},
		{errors.Join(ErrDockerDesktop, errors.New(raw)), "Docker Desktop is not supported on Linux"},
		{errors.New(raw), "run `culibox doctor` for details"},
	} {
		got := DaemonReason(tc.err)
		if got != tc.want {
			t.Errorf("DaemonReason(%v) = %q, want %q", tc.err, got, tc.want)
		}
		if strings.Contains(got, "/") {
			t.Errorf("%q carries a path", got)
		}
	}
}

// DC20: one fix sentence per refused class, shared by doctor, box setup, init, the spawn refusal and
// /api/meta. Nothing for the unclassified or timed-out probe: a fix there would be a guess.
func TestDaemonFixSentences(t *testing.T) {
	raw := errors.New("dial unix /var/run/docker.sock: connect: permission denied")
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{errors.Join(ErrDockerNotRunning, raw), "Start the Docker service (for example `sudo systemctl start docker`)."},
		{errors.Join(ErrDockerDenied, raw), "Add your user to the docker group, then sign in again."},
		{errors.Join(ErrDockerDesktop, raw), "Install Docker Engine on this Linux system. On WSL, first turn off Docker Desktop's WSL integration for it."},
		{raw, ""},
		{context.DeadlineExceeded, ""},
	} {
		if got := DaemonFix(tc.err); got != tc.want {
			t.Errorf("DaemonFix(%v) = %q, want %q", tc.err, got, tc.want)
		}
		if got := DaemonFixFor(DaemonReason(tc.err)); got != tc.want {
			t.Errorf("DaemonFixFor(%q) = %q, want %q", DaemonReason(tc.err), got, tc.want)
		}
	}
}

// deadlineClient records whether the boot-time runtime check was given a bound.
type deadlineClient struct {
	*fakeClient
	bounded bool
	left    time.Duration
}

func (d *deadlineClient) HasRuntime(ctx context.Context, name string) (bool, error) {
	if dl, ok := ctx.Deadline(); ok {
		d.bounded, d.left = true, time.Until(dl)
	}
	return d.fakeClient.HasRuntime(ctx, name)
}

// #154: boot asked the daemon about its runtimes with no deadline, so a hung
// daemon held the whole start. New bounds it.
func TestNewBoundsTheRuntimeProbe(t *testing.T) {
	c := &deadlineClient{fakeClient: newFake()}
	if _, err := New(Options{DockerBin: "/d", Image: "i", Instance: "T", StateRoot: t.TempDir(), Client: c}); err != nil {
		t.Fatal(err)
	}
	if !c.bounded || c.left > ProbeTimeout {
		t.Fatalf("the runtime probe at boot must carry a deadline of at most %v (bounded=%v, left=%v)", ProbeTimeout, c.bounded, c.left)
	}
}

// A daemon that answers and says it is Docker Desktop cannot run boxes (#119), so the probe says that instead of
// letting a later check fail for a reason that hides it. The first case is what Docker Desktop on WSL2 printed on a
// real machine (2026-12-25).
func TestDockerDesktopIsRefusedByName(t *testing.T) {
	for _, tc := range []struct {
		name, os, host string
		opts           string
		desktop        bool
	}{
		{"WSL2", "Docker Desktop (containerized)", "docker-desktop", `["name=seccomp,profile=unconfined","name=cgroupns"]`, true},
		{"by its host name alone", "Alpine Linux", "docker-desktop", `["name=seccomp,profile=unconfined"]`, true},
		{"an Engine", "Ubuntu 24.04.1 LTS", "devbox", `["name=apparmor","name=seccomp,profile=builtin"]`, false},
		{"an Engine on a machine named after it", "Ubuntu 24.04.1 LTS", "my-docker-desktop-box", `["name=seccomp,profile=builtin"]`, false},
	} {
		c := CLIClient{Bin: infoDocker(t, tc.os, tc.host, tc.opts)}
		if err := c.Ping(context.Background()); errors.Is(err, ErrDockerDesktop) != tc.desktop || (err != nil) != tc.desktop {
			t.Errorf("%s: Ping = %v", tc.name, err)
		}
		on, err := c.SeccompActive(context.Background())
		if errors.Is(err, ErrDockerDesktop) != tc.desktop || (err != nil) != tc.desktop || on == tc.desktop {
			t.Errorf("%s: SeccompActive = %v, %v", tc.name, on, err)
		}
	}
	// An Engine with seccomp off is not Docker Desktop: that refusal stays its own.
	on, err := CLIClient{Bin: infoDocker(t, "Ubuntu 24.04.1 LTS", "devbox", `["name=seccomp,profile=unconfined"]`)}.SeccompActive(context.Background())
	if on || err != nil {
		t.Errorf("an Engine with seccomp off: %v, %v", on, err)
	}
}

// infoDocker is a docker whose `info` fills in the format it is given, as the real one does.
func infoDocker(t *testing.T, os_, host, opts string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\n[ \"$1\" = info ] || exit 9\nprintf '%s\\n' \"$3\" | sed -e 's|{{.ServerVersion}}|29.1.0|' " +
		"-e 's|{{.OperatingSystem}}|" + os_ + "|' -e 's|{{.Name}}|" + host + "|' -e 's|{{json .SecurityOptions}}|" + opts + "|'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// One refusal for each class a boxed spawn is refused for, and none for the rest.
func TestDaemonRefusal(t *testing.T) {
	for _, base := range []error{ErrDockerNotRunning, ErrDockerDenied, ErrDockerDesktop} {
		err := DaemonRefusal(errors.Join(base, errors.New("dial unix /var/run/docker.sock")))
		if !errors.Is(err, ErrBoxUnavailable) || err.Error() != "containment unavailable: "+DaemonReason(base)+". "+DaemonFix(base) {
			t.Errorf("%v: refusal %v", base, err)
		}
		n, _, ok := NextOf(err)
		if desktop := base == ErrDockerDesktop; ok != desktop || (desktop && n != NextDockerEngineDoc) {
			t.Errorf("%v: next step %q, %v", base, n, ok)
		}
	}
	for _, err := range []error{nil, errors.New("error getting credentials"), context.DeadlineExceeded} {
		if got := DaemonRefusal(err); got != nil {
			t.Errorf("%v: refused: %v", err, got)
		}
	}
}
