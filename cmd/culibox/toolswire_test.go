package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	boximage "github.com/culiops/culibox/docker/culibox"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boxvm"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/toolstore"
	"github.com/culiops/culibox/internal/web"
)

var _ web.LibraryToolService = (*library.Service)(nil)

// The tool store is made under the state root, which boxes mount from, and what an
// earlier run left in it is cleaned up without holding the start back.
func TestWireLibraryTools(t *testing.T) {
	data, state := t.TempDir(), t.TempDir()
	_, svc, _, err := newLibrary(data, state, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	left := filepath.Join(state, "tools", "tmp", "job-0123456789abcdef0123456789abcdef")
	if err := os.MkdirAll(left, 0o700); err != nil {
		t.Fatal(err)
	}
	asked, answer := make(chan []string, 16), make(chan struct{})
	docker := func(ctx context.Context, argv, _ []string, _ io.Reader, _, _ io.Writer) error {
		asked <- slices.Clone(argv)
		select {
		case <-answer:
		case <-ctx.Done():
		}
		return ctx.Err()
	}
	layer := &boxLayer{dockerBin: "/usr/bin/docker", dockerArgs: []string{"--context", "here"}, stateRoot: state}
	tools, stop := wireLibraryTools(svc, &fakeToolSessions{}, layer, "img:1", "DEV", nil, docker)
	if tools == nil || stop == nil {
		t.Fatal("the tool store is off")
	}
	defer stop()
	if argv := <-asked; !slices.Equal(argv[:3], []string{"/usr/bin/docker", "--context", "here"}) {
		t.Errorf("docker was asked %q", argv)
	}
	for _, d := range []string{"store", "tmp", "logs"} {
		if fi, err := os.Lstat(filepath.Join(state, "tools", d)); err != nil || !fi.IsDir() {
			t.Errorf("tools/%s: %v", d, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(data, "tools")); !os.IsNotExist(err) {
		t.Errorf("a store in the data folder: %v", err)
	}
	if svc.ToolStates() == nil {
		t.Error("the service has no tool store")
	}
	close(answer)
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Lstat(left); os.IsNotExist(err) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("what the last run left is still there")
		}
	}
}

// The runner's rows go to the audit it is given, and a download and a fingerprint are
// asked for with the dialer that refuses this computer's own addresses.
func TestNewLibraryToolsParts(t *testing.T) {
	var rows []string
	audit := func(e toolstore.AuditEvent) error { rows = append(rows, e.Action); return nil }
	layer := &boxLayer{dockerBin: "docker", stateRoot: t.TempDir()}
	tools, err := newLibraryTools(layer, "img:1", "DEV", audit, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tools.Runner.Audit == nil || tools.Runner.Audit(toolstore.AuditEvent{Action: "x"}) != nil || !slices.Equal(rows, []string{"x"}) {
		t.Errorf("rows %q", rows)
	}
	// Nothing leaves the machine: the address is refused before any connection.
	if got, err := tools.Fingerprint(t.Context(), "https://127.0.0.1/SHA256SUMS", "tool.zip"); err == nil {
		t.Errorf("a fingerprint from this computer: %q", got)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var ref *toolstore.Refusal
	if _, err := tools.Runner.Fetch(t.Context(), "https://127.0.0.1/tool.zip", strings.Repeat("ab", 32), 1<<20, root, "f", nil); !errors.As(err, &ref) || ref.Code != toolstore.CodeAddress {
		t.Errorf("a download from this computer: %v", err)
	}
}

// What New session says when a box cannot start here, without the words that are
// for a box.
func TestToolsBlockedLinux(t *testing.T) {
	layer := func(d *fakeDocker, image string) *boxLayer {
		t.Helper()
		l, err := newBoxLayer(config.Config{DockerBin: d.bin, BoxImage: image}, t.TempDir(), t.TempDir(), "linux", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	stopped := layer(adoptDocker(t), "")
	stopped.daemon.ping = func(context.Context) error { return fmt.Errorf("%w: raw", box.ErrDockerNotRunning) }
	denied := layer(adoptDocker(t), "")
	denied.daemon.ping = func(context.Context) error { return box.ErrDockerDenied }
	hung := layer(adoptDocker(t), "")
	hung.daemon.ping = func(context.Context) error { return context.DeadlineExceeded }
	hung.img = boximage.Docker{Bin: "/nonexistent/docker"}
	for name, c := range map[string]struct {
		l    *boxLayer
		want string
	}{
		"stopped":         {stopped, "Docker is not running. Start the Docker service (for example `sudo systemctl start docker`)."},
		"not permitted":   {denied, "No permission to use Docker. Add your user to the docker group, then sign in again."},
		"no image":        {layer(adoptDocker(t), ""), "The box image is not on this machine: run `culibox box setup` (the box image is about 4 GB)."},
		"no remote image": {layer(adoptDocker(t), "ghcr.io/o/r:1"), "Box image ghcr.io/o/r:1 is not on this daemon; run `culibox box setup` to pull it."},
		"all is there":    {layer(adoptDocker(t, config.DefaultBoxImage), ""), ""},
		"the old name":    {layer(adoptDocker(t, config.LegacyDefaultBoxImage), ""), ""},
		"no answer":       {hung, ""},
	} {
		if got := c.l.toolsBlocked(t.Context()); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	tools, err := newLibraryTools(stopped, "img:1", "DEV", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := tools.Runner.WhyBlocked(); !strings.HasPrefix(got, "Docker is not running.") {
		t.Errorf("the runner is told %q", got)
	}
}

// On a Mac the box VM is asked, and never started for a tool.
func TestToolsBlockedMac(t *testing.T) {
	const off = "The box VM is not running. Start a boxed session or run `culibox box setup`, then try again."
	for name, c := range map[string]struct {
		notSetUp bool
		setUp    func(l *boxLayer, fc *fakeColima, d *fakeDocker)
		want     string
	}{
		"not set up": {true, func(*boxLayer, *fakeColima, *fakeDocker) {}, "The box VM is not set up; run `culibox box setup`."},
		"stopped":    {false, func(*boxLayer, *fakeColima, *fakeDocker) {}, off},
		"restarting": {false, func(l *boxLayer, _ *fakeColima, _ *fakeDocker) { l.ctl = &fakeVMControl{applying: true} },
			"The box VM is restarting to apply its folder list; try again in about 20 s."},
		"unreadable": {false, func(_ *boxLayer, fc *fakeColima, _ *fakeDocker) { fc.statusFails = "something else" }, ""},
		"no image": {false, func(_ *boxLayer, fc *fakeColima, _ *fakeDocker) { fc.running = true },
			"Box image not set up; run `culibox box setup`."},
		"all is there": {false, func(_ *boxLayer, fc *fakeColima, d *fakeDocker) {
			fc.running = true
			d.set(t, "image", "arm64|"+boximage.Hash()+"\n")
		}, ""},
	} {
		l, fc, d := darwinLayer(t, c.notSetUp)
		c.setUp(l, fc, d)
		if got := l.toolsBlocked(t.Context()); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
		if fc.called("start") {
			t.Errorf("%s: the VM was started", name)
		}
	}
}

func TestWireLibraryToolsOff(t *testing.T) {
	data, state := t.TempDir(), t.TempDir()
	_, svc, _, err := newLibrary(data, state, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var said bytes.Buffer
	log.SetOutput(&said)
	defer log.SetOutput(os.Stderr)
	layer := &boxLayer{dockerBin: "docker", stateRoot: state}
	if tools, _ := wireLibraryTools(nil, &fakeToolSessions{}, layer, "img:1", "DEV", nil, nil); tools != nil {
		t.Error("on without the Library")
	}
	if tools, _ := wireLibraryTools(svc, &fakeToolSessions{}, nil, "img:1", "DEV", nil, nil); tools != nil {
		t.Error("on without docker")
	}
	if said.Len() != 0 {
		t.Errorf("said %q", said.String())
	}
	// A store that cannot open turns off the tools alone.
	if err := os.WriteFile(filepath.Join(state, "tools"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if tools, _ := wireLibraryTools(svc, &fakeToolSessions{}, layer, "img:1", "DEV", nil, nil); tools != nil || !strings.Contains(said.String(), "installing tools is off") {
		t.Errorf("tools %v, said %q", tools, said.String())
	}
	if svc.ToolStates() != nil {
		t.Error("the service has a tool store")
	}
}

// The boot clean-up comes before the first sweep, and the sweep runs also when
// docker could not be asked. The same error is said once.
func TestStartLibraryTools(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var steps, said []string
		stop := startLibraryTools(
			func(context.Context) error { steps = append(steps, "boot"); return errors.New("no docker") },
			func() error { steps = append(steps, "sweep"); return errors.New("in use") },
			nil, time.Minute, func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) })
		time.Sleep(2*time.Minute + time.Second)
		stop()
		n := len(steps)
		time.Sleep(5 * time.Minute)
		if got := strings.Join(steps, ","); got != "boot,sweep,sweep,sweep" || len(steps) != n {
			t.Errorf("steps %s", got)
		}
		want := []string{"library: cleaning up after interrupted installs: no docker", "library: removing tools that are not used: in use"}
		if !slices.Equal(said, want) {
			t.Errorf("said %q", said)
		}
	})
}

// A stop while docker does not answer ends the clean-up and says nothing.
func TestStopLibraryToolsDuringTheBoot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stop := startLibraryTools(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
			func() error { t.Error("swept after the stop"); return nil }, nil, time.Minute, t.Errorf)
		synctest.Wait()
		stop()
	})
}

// A stop waits for the sweep that runs, so none is cut off in the middle, but not
// for ever.
func TestStopLibraryToolsWaitsForTheSweep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, c := range []struct{ sweep, want time.Duration }{
			{time.Second, time.Second},
			{retentionStopWait + time.Minute, retentionStopWait},
		} {
			stop := startLibraryTools(func(context.Context) error { return nil },
				func() error { time.Sleep(c.sweep); return nil }, nil, time.Hour, t.Errorf)
			synctest.Wait()
			from := time.Now()
			stop()
			if got := time.Since(from); got != c.want {
				t.Errorf("a sweep of %v: stopped after %v, want %v", c.sweep, got, c.want)
			}
		}
		time.Sleep(time.Hour) // the long sweep ends
	})
}

func TestAwaitShutdownStopsTheLibraryTools(t *testing.T) {
	var steps []string
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	awaitShutdown(stop, shutdownSteps{
		DetachAll:        func() int { return 0 },
		StopAnalytics:    func() {},
		StopLibraryTools: func() { steps = append(steps, "tools") },
		StopLibrary:      func() { steps = append(steps, "library") },
		ShutdownHTTP:     func(context.Context) error { steps = append(steps, "http"); return nil },
	}, func(string, ...any) {})
	if got := strings.Join(steps, ","); got != "tools,library,http" {
		t.Errorf("steps = %s", got)
	}
}

// serve hands the tool store to the web API and stops its clean-ups. Without the
// first every tool route is 404 and no other test of serve notices. The pins read
// main.go, as TestServeWiresTheAppsEngine does.
func TestServeWiresTheLibraryTools(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	last := -1
	for _, re := range []string{
		`(?m)^\s*libTools, stopLibraryTools = wireLibraryTools\(libSvc, mgr, layer, cfg\.BoxImageOrDefault\(\), cfg\.BoxInstance\(\), web\.LibraryToolAudit\(storeAudit\), toolstore\.DockerExec\)$`,
		`(?m)^\s*srv\.LibraryTools = libTools$`,
		`(?m)^\s*StopLibraryTools:\s+stopLibraryTools,$`,
	} {
		at := regexp.MustCompile(re).FindStringIndex(string(b))
		if at == nil || at[0] < last {
			t.Errorf("main.go lacks %s, or has it too early", re)
			continue
		}
		last = at[0]
	}
}

// The files of a tool go with its entry also through the service the web API has.
func TestLibraryServiceRemovesAToolsFiles(t *testing.T) {
	data, state := t.TempDir(), t.TempDir()
	st, svc, _, err := newLibrary(data, state, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	docker := func(context.Context, []string, []string, io.Reader, io.Writer, io.Writer) error { return nil }
	_, stop := wireLibraryTools(svc, &fakeToolSessions{}, &boxLayer{dockerBin: "docker", stateRoot: state}, "img:1", "DEV", nil, docker)
	defer stop()
	e := library.Entry{Name: "mine", Kind: library.KindTool, Source: library.Source{Type: library.SourceRelease}, Tool: &library.ToolSpec{Version: "1",
		Files: []library.ToolFile{{Arch: "amd64", URL: "https://example.com/tool.zip", SHA256: strings.Repeat("ab", 32), Size: 1, Format: "zip"}}, Programs: []library.ToolProgram{{Name: "tool", Path: "tool"}}}}
	if err := st.Add(e, "", "web"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(state, "tools", "store", "amd64", "mine")
	if err := os.MkdirAll(filepath.Join(dir, "1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (libraryService{st: st, svc: svc}).Remove(library.KindTool, "mine", "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("its files: %v", err)
	}
}

// The tool store's disk checks look at Docker's data folder too, where that folder
// is on this machine. On a Mac it is inside the box VM.
func TestLibraryToolsDockerData(t *testing.T) {
	data := t.TempDir()
	bin := filepath.Join(t.TempDir(), "docker")
	script := "#!/bin/sh\ncase \"$*\" in\n" +
		"*DockerRootDir*) echo '" + data + "';;\n" +
		"*OperatingSystem*) printf 'Debian\\nhere\\n';;\n" +
		"*) echo unix:///var/run/docker.sock;;\nesac\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	layer := &boxLayer{dockerBin: bin, cli: box.CLIClient{Bin: bin}, stateRoot: t.TempDir()}
	tools, err := newLibraryTools(layer, "img:1", "DEV", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tools.Runner.DockerData == nil {
		t.Fatal("Docker's folder is not asked for")
	}
	if got := tools.Runner.DockerData(context.Background()); got != data {
		t.Errorf("Docker's folder = %q, want %q", got, data)
	}

	layer.vm = &boxvm.VM{}
	if tools, err = newLibraryTools(layer, "img:1", "DEV", nil, nil); err != nil {
		t.Fatal(err)
	}
	if tools.Runner.DockerData != nil {
		t.Error("with a box VM, a folder of this machine is asked for")
	}
}
