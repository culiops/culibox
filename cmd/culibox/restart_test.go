package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"syscall"
	"testing"
	"time"
)

func TestSelfRestartRequest(t *testing.T) {
	dir := t.TempDir()
	stop := make(chan os.Signal, 1)
	r := newSelfRestart(stop, dir)
	if got := r.Pending(); got != "" {
		t.Fatalf("Pending before Request = %q, want empty", got)
	}
	if err := r.Request("/opt/culibox"); err != nil {
		t.Fatalf("Request: %v", err)
	}
	select {
	case sig := <-stop:
		if sig != syscall.SIGTERM {
			t.Fatalf("signal = %v, want SIGTERM", sig)
		}
	default:
		t.Fatal("no signal was sent into stop")
	}
	select {
	case sig := <-stop:
		t.Fatalf("a second signal arrived: %v", sig)
	default:
	}
	if got := r.Pending(); got != "/opt/culibox" {
		t.Fatalf("Pending = %q, want /opt/culibox", got)
	}
	fi, err := os.Lstat(filepath.Join(dir, "upgrade-doctor-pending"))
	if err != nil {
		t.Fatalf("marker: %v", err)
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Fatalf("marker mode = %v, want a regular 0600 file", fi.Mode())
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("data dir holds %d entries, want only the marker", len(ents))
	}
}

func TestSelfRestartMarkerReplacesSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "upgrade-doctor-pending")
	if err := os.Symlink(victim, marker); err != nil {
		t.Fatal(err)
	}
	r := newSelfRestart(make(chan os.Signal, 1), dir)
	if err := r.Request("/opt/culibox"); err != nil {
		t.Fatalf("Request: %v", err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("the symlink target was written through: %q", b)
	}
	if fi, err := os.Lstat(marker); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("marker after Request: %v, %v", fi, err)
	}
}

func TestSelfRestartMarkerFailureStillRestarts(t *testing.T) {
	stop := make(chan os.Signal, 1)
	r := newSelfRestart(stop, filepath.Join(t.TempDir(), "no-such-dir"))
	if err := r.Request("/opt/culibox"); err != nil {
		t.Fatalf("Request: %v", err)
	}
	if len(stop) != 1 || r.Pending() != "/opt/culibox" {
		t.Fatalf("restart not requested: %d signals, Pending %q", len(stop), r.Pending())
	}
}

func TestSelfRestartSecondRequestNoBlock(t *testing.T) {
	stop := make(chan os.Signal, 1)
	r := newSelfRestart(stop, t.TempDir())
	if err := r.Request("/opt/first"); err != nil {
		t.Fatal(err)
	}
	// stop is full now: a blocking send would hang here.
	if err := r.Request("/opt/second"); err != nil {
		t.Fatalf("second Request: %v", err)
	}
	if got := r.Pending(); got != "/opt/first" {
		t.Fatalf("Pending = %q, want the first exe", got)
	}
	if len(stop) != 1 {
		t.Fatalf("%d signals queued, want 1", len(stop))
	}
}

func TestSelfRestartFullStopStillRecords(t *testing.T) {
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGINT // a normal stop is already waiting
	r := newSelfRestart(stop, t.TempDir())
	if err := r.Request("/opt/culibox"); err != nil {
		t.Fatal(err)
	}
	if r.Pending() != "/opt/culibox" {
		t.Fatalf("Pending = %q", r.Pending())
	}
}

func seamsForTest(t *testing.T) {
	t.Helper()
	oldExec, oldExit := execFn, exitFn
	t.Cleanup(func() { execFn, exitFn = oldExec, oldExit })
}

func TestExecSelfPassesArgs(t *testing.T) {
	seamsForTest(t)
	var gotExe string
	var gotArgs, gotEnv []string
	execFn = func(exe string, args, env []string) error {
		gotExe, gotArgs, gotEnv = exe, args, env
		return nil
	}
	exitFn = func(int) { t.Fatal("exit called after a successful exec") }
	args := []string{"culibox", "serve", "-service"}
	env := []string{"A=1", "B=2"}
	execSelf("/opt/culibox", args, env)
	if gotExe != "/opt/culibox" || !reflect.DeepEqual(gotArgs, args) || !reflect.DeepEqual(gotEnv, env) {
		t.Fatalf("exec got %q %q %q", gotExe, gotArgs, gotEnv)
	}
}

func TestExecSelfFailureExits1(t *testing.T) {
	seamsForTest(t)
	execFn = func(string, []string, []string) error { return errors.New("exec format error") }
	code := -1
	exitFn = func(c int) { code = c }
	execSelf("/opt/culibox", []string{"culibox"}, nil)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

// The upgrade API must be registered on a release build: serve sets
// srv.Upgrade from upgradeHook before srv.Handler() is built, and a nil hook
// would be a silent 404 in production.
func TestUpgradeHookIsWired(t *testing.T) {
	oldC, oldV := channel, version
	t.Cleanup(func() { channel, version = oldC, oldV })
	channel, version = "release", "v1.0.0"
	r := newSelfRestart(make(chan os.Signal, 1), t.TempDir())
	if h := upgradeHook(t.TempDir(), nil, r.Request, nil); h == nil {
		t.Fatal("upgradeHook is nil on a release build")
	}
	channel = ""
	if h := upgradeHook(t.TempDir(), nil, r.Request, nil); h != nil {
		t.Fatal("upgradeHook is not nil on a non-release build")
	}
}

// TestSelfRestartUserStopWinsOverALaterRequest: a stop signal that arrives while
// the install still runs begins serve's drain. The install finishing during the
// drain must not turn that stop into an exec: Request refuses, records nothing,
// writes no marker and sends no signal (which would cut the drain).
func TestSelfRestartUserStopWinsOverALaterRequest(t *testing.T) {
	dir := t.TempDir()
	stop := make(chan os.Signal, 1)
	r := newSelfRestart(stop, dir)
	stop <- syscall.SIGINT // the user's Ctrl-C, before any Request
	var reqErr error
	cut := false
	awaitShutdown(stop, shutdownSteps{
		Stopping: r.Stopping,
		DrainEgress: func(ctx context.Context) {
			reqErr = r.Request("/opt/culibox") // the install finishes mid-drain
			select {
			case <-ctx.Done():
				cut = true
			case <-time.After(100 * time.Millisecond):
			}
		},
		DrainBound:    time.Minute,
		DetachAll:     func() int { return 0 },
		StopAnalytics: func() {},
		ShutdownHTTP:  func(context.Context) error { return nil },
	}, func(string, ...any) {})
	if reqErr == nil || reqErr.Error() != "CuliBox was already stopping" {
		t.Fatalf("Request during a user stop = %v", reqErr)
	}
	if cut {
		t.Fatal("the refused Request cut the drain")
	}
	if got := r.Pending(); got != "" {
		t.Fatalf("Pending = %q: the stop would exec", got)
	}
	if len(stop) != 0 {
		t.Fatalf("%d signals queued", len(stop))
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("data dir holds %v, want no marker", ents)
	}
}

// TestSelfRestartStoppingAfterRequestKeepsIt: the shutdown a Request itself began
// takes its own SIGTERM; Stopping then changes nothing and serve execs.
func TestSelfRestartStoppingAfterRequestKeepsIt(t *testing.T) {
	stop := make(chan os.Signal, 1)
	r := newSelfRestart(stop, t.TempDir())
	if err := r.Request("/opt/culibox"); err != nil {
		t.Fatal(err)
	}
	awaitShutdown(stop, shutdownSteps{
		Stopping:      r.Stopping,
		DetachAll:     func() int { return 0 },
		StopAnalytics: func() {},
		ShutdownHTTP:  func(context.Context) error { return nil },
	}, func(string, ...any) {})
	if got := r.Pending(); got != "/opt/culibox" {
		t.Fatalf("Pending = %q", got)
	}
}

// TestSelfRestartRequestEmptyExe: no binary named, no restart: an error, no
// signal, nothing recorded, no marker.
func TestSelfRestartRequestEmptyExe(t *testing.T) {
	dir := t.TempDir()
	stop := make(chan os.Signal, 1)
	r := newSelfRestart(stop, dir)
	if err := r.Request(""); err == nil {
		t.Fatal("Request(\"\") = nil")
	}
	if len(stop) != 0 || r.Pending() != "" {
		t.Fatalf("%d signals, Pending %q", len(stop), r.Pending())
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("data dir holds %v", ents)
	}
	// A real Request still works afterwards.
	if err := r.Request("/opt/culibox"); err != nil || r.Pending() != "/opt/culibox" || len(stop) != 1 {
		t.Fatalf("Request after an empty one: %v, %q, %d", err, r.Pending(), len(stop))
	}
}

// TestSelfRestartMarkerRenameFailure: the marker's temp file is written but the
// rename over the marker's name fails (a non-empty directory sits there). The temp
// file is removed and the restart is still requested.
func TestSelfRestartMarkerRenameFailure(t *testing.T) {
	dir := t.TempDir()
	block := filepath.Join(dir, "upgrade-doctor-pending")
	if err := os.MkdirAll(filepath.Join(block, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeDoctorMarker(dir); err == nil {
		t.Fatal("writeDoctorMarker over a non-empty directory = nil")
	}
	stop := make(chan os.Signal, 1)
	r := newSelfRestart(stop, dir)
	if err := r.Request("/opt/culibox"); err != nil {
		t.Fatalf("Request: %v", err)
	}
	if len(stop) != 1 || r.Pending() != "/opt/culibox" {
		t.Fatalf("restart not requested: %d signals, Pending %q", len(stop), r.Pending())
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != "upgrade-doctor-pending" || !ents[0].IsDir() {
		t.Fatalf("data dir holds %v, want only the blocking directory (no temp file)", ents)
	}
}

// TestServeWiresStoppingIntoShutdown: serve hands the restarter's Stopping to
// awaitShutdown, so a user stop during an install never becomes an exec.
func TestServeWiresStoppingIntoShutdown(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s*Stopping:\s+restarter\.Stopping,$`).Match(b) {
		t.Fatal("main.go's shutdownSteps lacks Stopping: restarter.Stopping")
	}
}
