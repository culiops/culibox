package stepbox_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/stepbox"
)

// Review C minor 3 (ruling): a step's writable folders have a disk cap, checked
// while the step runs. Over it, the box is stopped and the step is a crash.

func diskRunner(t *testing.T, f *fakeDocker, capBytes int64) (*stepbox.Runner, *stepbox.Folder) {
	t.Helper()
	r, _ := newRunner(t, f, func(o *stepbox.Options) {
		o.DiskCap, o.DiskPoll = capBytes, 5*time.Millisecond
	})
	fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles(), State: true})
	if err != nil {
		t.Fatal(err)
	}
	return r, fo
}

func runDisk(t *testing.T, r *stepbox.Runner, fo *stepbox.Folder, timeout time.Duration) stepbox.Result {
	t.Helper()
	if timeout == 0 {
		timeout = 2 * time.Second // a failing test must not wait an hour
	}
	res, err := r.Run(context.Background(), fo, stepbox.Step{
		Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}, Timeout: timeout,
	})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestDiskCapStopsTheStep(t *testing.T) {
	var fo *stepbox.Folder
	f := &fakeDocker{}
	f.run = func(ctx context.Context, _ io.Writer) error {
		// The step fills its home and its state, below folders.
		if err := os.MkdirAll(filepath.Join(fo.Dir(), "home", "x", "y"), 0o700); err != nil {
			t.Error(err)
		}
		os.WriteFile(filepath.Join(fo.Dir(), "home", "x", "y", "big"), make([]byte, 700), 0o600)
		os.WriteFile(filepath.Join(fo.Dir(), "state", "big"), make([]byte, 700), 0o600)
		select {
		case <-ctx.Done():
			return exitErr{-1}
		case <-time.After(10 * time.Second):
			t.Error("the step was never stopped")
			return nil
		}
	}
	var r *stepbox.Runner
	r, fo = diskRunner(t, f, 1000)
	res := runDisk(t, r, fo, 0)
	if res.Fail != stepbox.FailCrash || res.Reason != "the step wrote more than 1000 bytes" || res.Stopped {
		t.Fatalf("res %+v", res)
	}
	if rms := f.byCmd("rm"); len(rms) != 1 {
		t.Fatalf("the box must be removed by name: %v", rms)
	}
}

func TestDiskCapReasonInGiB(t *testing.T) {
	var fo *stepbox.Folder
	f := &fakeDocker{}
	f.run = func(ctx context.Context, _ io.Writer) error {
		// A sparse file counts by its size.
		fh, _ := os.Create(filepath.Join(fo.Dir(), "out", "sparse"))
		fh.Truncate(3 << 20)
		fh.Close()
		<-ctx.Done()
		return exitErr{-1}
	}
	var r *stepbox.Runner
	r, fo = diskRunner(t, f, 2<<20)
	if res := runDisk(t, r, fo, 0); res.Fail != stepbox.FailCrash || res.Reason != "the step wrote more than 2 MiB" {
		t.Fatalf("res %+v", res)
	}
	if got := stepbox.DefaultDiskCap; got != 4<<30 {
		t.Fatalf("default cap %d", got)
	}
}

// Under the cap nothing happens, and a link is never followed or counted.
func TestDiskCapUnderCapAndLinks(t *testing.T) {
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "huge"), make([]byte, 5000), 0o600)
	var fo *stepbox.Folder
	f := &fakeDocker{}
	f.run = func(ctx context.Context, _ io.Writer) error {
		os.Symlink(outside, filepath.Join(fo.Dir(), "out", "dir"))
		os.Symlink(filepath.Join(outside, "huge"), filepath.Join(fo.Dir(), "out", "file"))
		os.WriteFile(filepath.Join(fo.Dir(), "out", "small"), make([]byte, 100), 0o600)
		time.Sleep(100 * time.Millisecond) // many polls
		return nil
	}
	var r *stepbox.Runner
	r, fo = diskRunner(t, f, 4000)
	if res := runDisk(t, r, fo, 0); res.Fail != "" || res.ExitCode != 0 {
		t.Fatalf("res %+v", res)
	}
	if rms := f.byCmd("rm"); len(rms) != 0 {
		t.Fatalf("a clean step's box was removed: %v", rms)
	}
}

// A folder the step made unreadable does not hide what it holds.
func TestDiskCapSeesInsideAFolderWithNoPermissions(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores folder modes")
	}
	var fo *stepbox.Folder
	f := &fakeDocker{}
	f.run = func(ctx context.Context, _ io.Writer) error {
		d := filepath.Join(fo.Dir(), "home", "hide")
		os.MkdirAll(d, 0o700)
		os.WriteFile(filepath.Join(d, "big"), make([]byte, 2000), 0o600)
		os.Chmod(d, 0)
		<-ctx.Done()
		return exitErr{-1}
	}
	var r *stepbox.Runner
	r, fo = diskRunner(t, f, 1000)
	t.Cleanup(func() { os.Chmod(filepath.Join(fo.Dir(), "home", "hide"), 0o700) })
	if res := runDisk(t, r, fo, 0); res.Fail != stepbox.FailCrash || !strings.Contains(res.Reason, "wrote more than") {
		t.Fatalf("res %+v", res)
	}
}

// The poller stops on every way out: a clean end, a failure, the time limit,
// the caller's cancel, the cap itself.
func TestDiskCapPollerNeverLeaks(t *testing.T) {
	base := settledGoroutines()
	for _, how := range []string{"clean", "exit1", "timeout", "cancel", "cap", "refused"} {
		var fo *stepbox.Folder
		f := &fakeDocker{}
		ctx, cancel := context.WithCancel(context.Background())
		f.run = func(c context.Context, _ io.Writer) error {
			switch how {
			case "exit1":
				return exitErr{1}
			case "timeout":
				<-c.Done()
				return exitErr{-1}
			case "cancel":
				cancel()
				<-c.Done()
				return exitErr{-1}
			case "cap":
				os.WriteFile(filepath.Join(fo.Dir(), "out", "big"), make([]byte, 2000), 0o600)
				<-c.Done()
				return exitErr{-1}
			}
			return nil
		}
		var r *stepbox.Runner
		r, fo = diskRunner(t, f, 1000)
		timeout := 2 * time.Second
		if how == "timeout" {
			timeout = 30 * time.Millisecond
		}
		step := stepbox.Step{Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}, Timeout: timeout}
		if how == "refused" {
			step.Argv = []string{"relative"} // refused before any box
		}
		r.Run(ctx, fo, step)
		cancel()
		if got := settledGoroutines(); got > base {
			t.Fatalf("%s: %d goroutines, was %d", how, got, base)
		}
		os.RemoveAll(fo.Dir())
	}
}

// settledGoroutines is the goroutine count once the short-lived ones are gone.
func settledGoroutines() int {
	n := runtime.NumGoroutine()
	for i := 0; i < 50; i++ {
		time.Sleep(10 * time.Millisecond)
		runtime.GC()
		if m := runtime.NumGoroutine(); m < n {
			n = m
		}
	}
	return n
}

// Review C minor 7: a Run that ends because the caller's context was already
// done, with no exit status from the docker CLI (it never started), says so. A
// CLI that was started and killed has an exit status, and is not that.
func TestNeverStartedMeansNoExitStatusAndDoneContext(t *testing.T) {
	step := stepbox.Step{Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}, Timeout: 2 * time.Second}
	cases := []struct {
		name    string
		cancel  bool
		err     func(ctx context.Context) error
		want    bool
		stopped bool
	}{
		{"never started", true, func(ctx context.Context) error { return ctx.Err() }, true, true},
		{"started then killed", true, func(ctx context.Context) error { return exitErr{-1} }, false, true},
		{"started and ended on its own", false, func(ctx context.Context) error { return exitErr{3} }, false, false},
		{"a start error with a live context", false, func(ctx context.Context) error { return os.ErrPermission }, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeDocker{run: func(ctx context.Context, _ io.Writer) error { return c.err(ctx) }}
			r, fo := diskRunner(t, f, 1<<30)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.cancel {
				cancel()
			}
			res, err := r.Run(ctx, fo, step)
			if err != nil {
				t.Fatal(err)
			}
			if res.NeverStarted != c.want || res.Stopped != c.stopped {
				t.Fatalf("NeverStarted %v Stopped %v, want %v %v (%+v)", res.NeverStarted, res.Stopped, c.want, c.stopped, res)
			}
		})
	}
}

// The real docker CLI wrapper: a context that is done before the call starts
// nothing, and returns no exit status.
func TestNeverStartedWithTheRealExec(t *testing.T) {
	r, _ := newRunner(t, nil, func(o *stepbox.Options) { o.Docker, o.DockerBin = stepbox.Exec{Bin: "/bin/true"}, "/bin/true" })
	fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := r.Run(ctx, fo, stepbox.Step{Argv: []string{"/usr/bin/python3", "x"}})
	if err != nil || !res.NeverStarted {
		t.Fatalf("res %+v err %v", res, err)
	}
}
