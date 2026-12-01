package doctor

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
)

const dockerHostFilesURL = "https://github.com/culiops/culibox/blob/main/docs/INSTALL.md#requirements"

func hostFilesRow(rs []Result) *Result {
	for i := range rs {
		if rs[i].Check == "docker host files" {
			return &rs[i]
		}
	}
	return nil
}

// #119: a Linux docker daemon that does not see the host's files as they are
// (Docker Desktop for Linux, a remote docker host) refuses every boxed spawn
// (#108). Doctor says so before the first spawn. The row is a WARN, not a FAIL:
// the Linux box-tier rows that stop boxed sessions (daemon down, image missing,
// runtimes unreadable) are WARN because the host tier still works, and a FAIL
// would make `culibox doctor` exit 1 for someone who runs Docker Desktop and
// only host sessions.
func TestDockerHostFilesRow(t *testing.T) {
	const eng = "Ubuntu 24.04.1 LTS"
	for _, tc := range []struct {
		name   string
		v      box.DaemonView
		status string
		want   []string // all must be in the detail
		not    []string // none may be
	}{
		{"Docker Desktop for Linux", box.DaemonView{OperatingSystem: "Docker Desktop", Name: "docker-desktop", Endpoint: "unix:///home/u/.docker/desktop/docker.sock"},
			Warn, []string{"Docker Desktop", "Not supported", "install Docker Engine on this host", dockerHostFilesURL}, nil},
		{"Docker Desktop by name only", box.DaemonView{OperatingSystem: "Ubuntu", Name: "docker-desktop", Endpoint: "unix:///var/run/docker.sock"},
			Warn, []string{"Docker Desktop", "Not supported"}, nil},
		{"Docker Desktop in any case", box.DaemonView{OperatingSystem: "docker desktop", Name: "h"},
			Warn, []string{"Docker Desktop"}, nil},
		{"remote tcp", box.DaemonView{OperatingSystem: eng, Name: "build1", Endpoint: "tcp://203.0.113.5:2376"},
			Warn, []string{"remote", "tcp://", "Not supported", "install Docker Engine on this host", dockerHostFilesURL}, []string{"203.0.113.5"}},
		{"remote ssh", box.DaemonView{OperatingSystem: eng, Name: "build1", Endpoint: "ssh://dev@host.example"},
			Warn, []string{"remote", "ssh://", "Not supported"}, []string{"host.example", "dev@"}},
		{"tcp on loopback may be this machine", box.DaemonView{OperatingSystem: eng, Name: "h", Endpoint: "tcp://127.0.0.1:2375"},
			Warn, []string{"tcp://", "may be this machine", "forward", "unix socket"}, []string{"Not supported"}},
		{"tcp on localhost", box.DaemonView{OperatingSystem: eng, Name: "h", Endpoint: "tcp://localhost:2375"},
			Warn, []string{"may be this machine"}, nil},
		{"ssh to this machine", box.DaemonView{OperatingSystem: eng, Name: "h", Endpoint: "ssh://me@127.0.0.1"},
			Warn, []string{"ssh://", "may be this machine"}, []string{"Not supported", "me@"}},
		{"tcp on ::1", box.DaemonView{OperatingSystem: eng, Name: "h", Endpoint: "tcp://[::1]:2375"},
			Warn, []string{"may be this machine"}, nil},
		// 0.0.0.0 and :: are what a local Engine listening on every address is
		// reached by: ambiguous like loopback, never "remote" (measured for 0.0.0.0).
		{"tcp on 0.0.0.0", box.DaemonView{OperatingSystem: eng, Name: "h", Endpoint: "tcp://0.0.0.0:2375"},
			Warn, []string{"may be this machine"}, []string{"Not supported", "remote"}},
		{"tcp on [::]", box.DaemonView{OperatingSystem: eng, Name: "h", Endpoint: "tcp://[::]:2375"},
			Warn, []string{"may be this machine"}, []string{"Not supported", "remote"}},
		// What docker prints for DOCKER_HOST values that carry no scheme or a
		// stray space: it normalises them to tcp://, and a value that still
		// reaches us raw gets the same reading.
		{"normalised bare host:port is remote", box.DaemonView{OperatingSystem: eng, Name: "h", Endpoint: "tcp://203.0.113.5:2376"},
			Warn, []string{"remote", "Not supported"}, nil},
		{"raw host:port with no scheme is tcp", box.DaemonView{OperatingSystem: eng, Name: "h", Endpoint: "host.example:2376"},
			Warn, []string{"remote", "tcp://", "Not supported"}, []string{"host.example"}},
		{"raw value with a leading space", box.DaemonView{OperatingSystem: eng, Name: "h", Endpoint: " tcp://203.0.113.5:2376"},
			Warn, []string{"remote", "Not supported"}, nil},
		{"local Engine, rootful socket", box.DaemonView{OperatingSystem: eng, Name: "h", Endpoint: "unix:///var/run/docker.sock"},
			Pass, []string{"no sign of Docker Desktop or a remote daemon"}, []string{"refused", "Not supported", "own socket"}},
		{"rootless Engine socket", box.DaemonView{OperatingSystem: eng, Name: "h", Endpoint: "unix:///run/user/1000/docker.sock"},
			Pass, []string{"no sign of Docker Desktop or a remote daemon"}, []string{"Not supported"}},
		{"Engine whose endpoint could not be read", box.DaemonView{OperatingSystem: eng, Name: "h"},
			Pass, []string{"no sign of Docker Desktop", "could not be read"}, []string{"Not supported"}},
		{"DOCKER_HOST set in this process is said, on a pass", box.DaemonView{OperatingSystem: eng, Name: "h", Endpoint: "unix:///var/run/docker.sock", EnvSet: true},
			Pass, []string{"DOCKER_HOST or DOCKER_CONTEXT is set where doctor ran; CuliBox's service and its sessions may not see it", "service"}, nil},
		{"and on a warn", box.DaemonView{OperatingSystem: "Docker Desktop", Name: "docker-desktop", EnvSet: true},
			Warn, []string{"Not supported", "DOCKER_HOST or DOCKER_CONTEXT is set where doctor ran; CuliBox's service and its sessions may not see it"}, nil},
		{"an endpoint of a kind we do not know says nothing", box.DaemonView{OperatingSystem: eng, Name: "h", Endpoint: "fd://"},
			Pass, nil, []string{"Not supported"}},
		{"garbage endpoint says nothing", box.DaemonView{OperatingSystem: eng, Name: "h", Endpoint: "ab-box-1\texited\t/w"},
			Pass, nil, []string{"Not supported"}},
	} {
		rs := boxTierResults("linux", boxFacts{DaemonView: &tc.v, RuntimeRan: true, Runtime: "runc"}, tokenOK)
		row := hostFilesRow(rs)
		if row == nil || row.Status != tc.status {
			t.Errorf("%s: want a %s %q row, got:\n%s", tc.name, tc.status, "docker host files", detail(rs))
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(row.Detail, w) {
				t.Errorf("%s: detail lacks %q: %s", tc.name, w, row.Detail)
			}
		}
		for _, n := range tc.not {
			if strings.Contains(row.Detail, n) {
				t.Errorf("%s: detail has %q: %s", tc.name, n, row.Detail)
			}
		}
	}
}

// No view (docker missing, daemon down, `docker info` failed after the ping): no
// new row, so the rows doctor already prints for those stay the only noise.
func TestDockerHostFilesRowAbsentWithoutAView(t *testing.T) {
	for _, tc := range []struct {
		name string
		f    boxFacts
	}{
		{"docker missing", boxFacts{DockerErr: errors.New("not found")}},
		{"daemon down", boxFacts{DaemonErr: box.ErrDockerNotRunning}},
		{"permission denied", boxFacts{DaemonErr: box.ErrDockerDenied}},
		{"the view could not be read", boxFacts{RuntimeRan: true, Runtime: "runc", ViewErr: errors.New("docker info: boom")}},
	} {
		if row := hostFilesRow(boxTierResults("linux", tc.f, tokenOK)); row != nil {
			t.Errorf("%s: unexpected row %+v", tc.name, *row)
		}
	}
}

// macOS: the boxes run in CuliBox's own colima VM, which reads the workspace
// identity inside the VM (Options.VMIDs), so a Docker Desktop on the Mac says
// nothing about them. The row is a Linux one and is never built for darwin, even
// from facts that would flag a Linux host.
func TestDockerHostFilesRowIsNotForDarwin(t *testing.T) {
	f := ok()
	f.DaemonView = &box.DaemonView{OperatingSystem: "Docker Desktop", Name: "docker-desktop", Endpoint: "tcp://203.0.113.5:2376"}
	if row := hostFilesRow(boxTierResults("darwin", f, tokenOK)); row != nil {
		t.Fatalf("darwin must not get the Linux docker host row: %+v", *row)
	}
}

// The gatherer reads the daemon's view on Linux with a docker that answers (here
// a script), and only once the daemon answered; macOS never asks (doctor does not
// start the VM, and the VM's own daemon is not the user's).
func TestGatherBoxFactsReadsTheDaemonViewOnLinux(t *testing.T) {
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONTEXT", "")
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker")
	script := "#!/bin/sh\n" +
		"case \"$1\" in\n" +
		"  info) case \"$3\" in\n" +
		"          *OperatingSystem*) printf 'Docker Desktop\\ndocker-desktop\\n';;\n" +
		"          *Runtimes*) printf '{\"runc\":{}}\\n';;\n" +
		"          *) printf '27.0.0\\n';;\n" +
		"        esac;;\n" +
		"  context) printf 'unix:///home/u/.docker/desktop/docker.sock\\n';;\n" +
		"esac\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	f := gatherBoxFacts(config.Config{DockerBin: bin}, t.TempDir(), t.TempDir(), "linux", nil)
	if f.DaemonView == nil || f.ViewErr != nil || f.DaemonView.OperatingSystem != "Docker Desktop" ||
		f.DaemonView.Endpoint != "unix:///home/u/.docker/desktop/docker.sock" {
		t.Fatalf("view = %+v err = %v, want Docker Desktop and its socket", f.DaemonView, f.ViewErr)
	}
	if row := hostFilesRow(boxTierResults("linux", f, tokenOK)); row == nil || row.Status != Warn {
		t.Fatalf("the gathered view must flag Docker Desktop: %+v", row)
	}

	// A daemon that does not answer has no view and no view error: the daemon
	// row speaks.
	down := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(down, []byte("#!/bin/sh\necho 'Cannot connect to the Docker daemon. Is the docker daemon running?' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f = gatherBoxFacts(config.Config{DockerBin: down}, t.TempDir(), t.TempDir(), "linux", nil)
	if f.DaemonErr == nil || f.DaemonView != nil || f.ViewErr != nil {
		t.Fatalf("daemon down: facts = %+v", f)
	}
}
