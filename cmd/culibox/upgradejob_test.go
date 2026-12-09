package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/boxattest"
	"github.com/culiops/culibox/internal/selfupgrade"
	"github.com/culiops/culibox/internal/web"
)

// upgradeHarness is a job over a fake installer and a fake restart. The test
// holds the install mid-run with channels, never with sleeps.
type upgradeHarness struct {
	dir           string
	jobs          *upgradeJobs
	report        selfupgrade.Report
	same          atomic.Bool
	installs      atomic.Int32
	restarts      []string
	restartStates []string // the job's state at the moment restart was called
	rmu           sync.Mutex
	restErr       error
	grace         func(time.Duration) // the restart grace; nil: no wait

	entered chan struct{} // the install began
	release chan struct{} // let the install go on
	install func(ctx context.Context, want string, step func(string), logf func(string, ...any)) (selfupgrade.Result, error)
	gotWant atomic.Value
}

func newUpgradeHarness(t *testing.T) *upgradeHarness {
	t.Helper()
	h := &upgradeHarness{
		dir:     t.TempDir(),
		report:  selfupgrade.Report{Current: "v1.0.0", Latest: "v1.1.0", Newer: true, CanUpgrade: true},
		entered: make(chan struct{}, 4),
		release: make(chan struct{}),
	}
	h.same.Store(true)
	h.install = func(ctx context.Context, want string, step func(string), logf func(string, ...any)) (selfupgrade.Result, error) {
		step("checking")
		step("downloading")
		h.entered <- struct{}{}
		<-h.release
		step("installing")
		logf("installed %s", want)
		return selfupgrade.Result{From: "v1.0.0", To: want, Exe: "/opt/culibox", Prev: "/opt/culibox.prev"}, nil
	}
	var nmu sync.Mutex
	next := time.UnixMilli(1_000_000)
	h.jobs = newUpgradeJobs(upgradeDeps{
		dataDir: h.dir,
		report:  func() selfupgrade.Report { return h.report },
		restart: func(exe string) error {
			h.rmu.Lock()
			defer h.rmu.Unlock()
			h.restarts = append(h.restarts, exe)
			st, _ := h.jobs.Status()
			h.restartStates = append(h.restartStates, st.State)
			return h.restErr
		},
		exeSame: h.same.Load,
		wait: func(d time.Duration) {
			if h.grace != nil {
				h.grace(d)
			}
		},
		now: func() time.Time {
			nmu.Lock()
			defer nmu.Unlock()
			t := next
			next = next.Add(time.Second) // every reading is a second later
			return t
		},
		install: func(ctx context.Context, want string, step func(string), _ func(selfupgrade.Release), logf func(string, ...any)) (selfupgrade.Result, error) {
			h.installs.Add(1)
			h.gotWant.Store(want)
			return h.install(ctx, want, step, logf)
		},
	})
	return h
}

func (h *upgradeHarness) restartCalls() []string {
	h.rmu.Lock()
	defer h.rmu.Unlock()
	return append([]string(nil), h.restarts...)
}

// waitState polls Status until the job leaves running (a channel-free signal is
// the job's own state), bounded by the test timeout.
func (h *upgradeHarness) waitState(t *testing.T, want string) web.UpgradeJob {
	t.Helper()
	return h.waitJobState(t, 0, want)
}

// waitJobState is waitState for the job with this ID (0: whichever is last).
func (h *upgradeHarness) waitJobState(t *testing.T, id int, want string) web.UpgradeJob {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if j, ok := h.jobs.Status(); ok && j.State == want && (id == 0 || j.ID == id) {
			return j
		}
		time.Sleep(time.Millisecond)
	}
	j, _ := h.jobs.Status()
	t.Fatalf("job never reached %q: %+v", want, j)
	return j
}

// TestUpgradeJobRestartGrace: after the install the job is "restarting" with the
// target, exe and prev, and restart is not called until the 3 s grace has
// elapsed. The grace is a channel here, never a sleep.
func TestUpgradeJobRestartGrace(t *testing.T) {
	h := newUpgradeHarness(t)
	var got atomic.Int64
	inGrace := make(chan struct{})
	hold := make(chan struct{})
	h.grace = func(d time.Duration) {
		got.Store(int64(d))
		close(inGrace)
		<-hold
	}
	if _, err := h.jobs.Start("v1.1.0"); err != nil {
		t.Fatal(err)
	}
	<-h.entered
	close(h.release)
	<-inGrace // the job is waiting out the grace
	if time.Duration(got.Load()) != upgradeRestartGrace || upgradeRestartGrace != 3*time.Second {
		t.Fatalf("grace = %v, want 3s", time.Duration(got.Load()))
	}
	j, _ := h.jobs.Status()
	if j.State != "restarting" || j.Target != "v1.1.0" || j.Exe != "/opt/culibox" || j.Prev != "/opt/culibox.prev" {
		t.Fatalf("during the grace = %+v", j)
	}
	if calls := h.restartCalls(); len(calls) != 0 {
		t.Fatalf("restart called before the grace elapsed: %v", calls)
	}
	close(hold)
	deadline := time.Now().Add(10 * time.Second)
	for len(h.restartCalls()) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if calls := h.restartCalls(); len(calls) != 1 || calls[0] != "/opt/culibox" {
		t.Fatalf("restart calls after the grace = %v", calls)
	}
}

func TestUpgradeJobLifecycle(t *testing.T) {
	h := newUpgradeHarness(t)
	if _, ok := h.jobs.Status(); ok {
		t.Fatal("a job before any Start")
	}
	job, err := h.jobs.Start("v1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	if job.ID != 1 || job.State != "running" || job.Target != "v1.1.0" || job.StartedMs == 0 {
		t.Fatalf("Start = %+v", job)
	}
	<-h.entered
	// The steps so far are mirrored into the job; the elapsed time is live.
	j, _ := h.jobs.Status()
	if j.State != "running" || j.Step != "downloading" {
		t.Fatalf("mid-run = %+v", j)
	}
	j2, _ := h.jobs.Status()
	if j2.ElapsedMs <= j.ElapsedMs {
		t.Fatalf("elapsed is not live: %d then %d", j.ElapsedMs, j2.ElapsedMs)
	}
	if len(h.restartCalls()) != 0 {
		t.Fatal("restart before the install ended")
	}
	close(h.release)
	j = h.waitState(t, "restarting")
	if j.Step != "installing" || j.Exe != "/opt/culibox" || j.Prev != "/opt/culibox.prev" || j.Error != "" || j.LogPath != filepath.Join(h.dir, "upgrade.log") {
		t.Fatalf("restarting = %+v", j)
	}
	// restart is called exactly once, with the resolved exe, after the state change.
	deadline := time.Now().Add(5 * time.Second)
	for len(h.restartCalls()) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := h.restartCalls(); len(got) != 1 || got[0] != "/opt/culibox" {
		t.Fatalf("restart calls = %v", got)
	}
	h.rmu.Lock()
	states := append([]string(nil), h.restartStates...)
	h.rmu.Unlock()
	if len(states) != 1 || states[0] != "restarting" {
		t.Fatalf("job state when restart was called = %v, want [restarting]", states)
	}
	// Elapsed time is frozen after the install ended.
	a, _ := h.jobs.Status()
	b, _ := h.jobs.Status()
	if a.ElapsedMs != b.ElapsedMs || a.ElapsedMs == 0 {
		t.Fatalf("elapsed not frozen: %d, %d", a.ElapsedMs, b.ElapsedMs)
	}
	// A restarting job still counts as busy.
	if _, err := h.jobs.Start("v1.1.0"); !errors.Is(err, web.ErrUpgradeRunning) {
		t.Fatalf("Start while restarting = %v", err)
	}
	// The log: one header line (time, from, want), then the install's lines, 0600.
	path := filepath.Join(h.dir, "upgrade.log")
	b2, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b2)), "\n")
	if len(lines) < 2 || !strings.Contains(lines[0], "v1.0.0") || !strings.Contains(lines[0], "v1.1.0") || !strings.Contains(string(b2), "installed v1.1.0") {
		t.Fatalf("log = %q", b2)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("log mode = %v", fi.Mode())
	}
}

func TestUpgradeJobRestartFails(t *testing.T) {
	h := newUpgradeHarness(t)
	h.restErr = errors.New("exec: no such file")
	close(h.release)
	if _, err := h.jobs.Start("v1.1.0"); err != nil {
		t.Fatal(err)
	}
	j := h.waitState(t, "failed")
	want := "Installed v1.1.0, but CuliBox could not restart itself (exec: no such file). Restart CuliBox to finish."
	if j.Error != want || j.NothingChanged || j.Exe != "/opt/culibox" || j.Prev != "/opt/culibox.prev" {
		t.Fatalf("job = %+v", j)
	}
	if got := h.restartCalls(); len(got) != 1 {
		t.Fatalf("restart calls = %v", got)
	}
}

func TestUpgradeJobFailure(t *testing.T) {
	for _, nothing := range []bool{true, false} {
		h := newUpgradeHarness(t)
		h.install = func(ctx context.Context, want string, step func(string), logf func(string, ...any)) (selfupgrade.Result, error) {
			step("verifying")
			return selfupgrade.Result{}, &selfupgrade.Error{Kind: selfupgrade.Provenance, NothingChanged: nothing, Err: errors.New("no attestation")}
		}
		if _, err := h.jobs.Start("v1.1.0"); err != nil {
			t.Fatal(err)
		}
		j := h.waitState(t, "failed")
		if j.NothingChanged != nothing || !strings.Contains(j.Error, "no attestation") || j.Step != "verifying" ||
			j.LogPath != filepath.Join(h.dir, "upgrade.log") || j.Exe != "" {
			t.Fatalf("job = %+v", j)
		}
		if got := h.restartCalls(); len(got) != 0 {
			t.Fatalf("restart after a failure: %v", got)
		}
		// A failed job is not busy: the next Start runs.
		h.install = func(context.Context, string, func(string), func(string, ...any)) (selfupgrade.Result, error) {
			return selfupgrade.Result{}, errors.New("again")
		}
		j2, err := h.jobs.Start("v1.1.0")
		if err != nil || j2.ID != 2 {
			t.Fatalf("second Start = %+v, %v", j2, err)
		}
		h.waitJobState(t, 2, "failed") // its goroutine ends before the test does
	}
}

func TestUpgradeJobBinaryReplaced(t *testing.T) {
	h := newUpgradeHarness(t)
	h.same.Store(false)
	if _, err := h.jobs.Start("v1.1.0"); !errors.Is(err, web.ErrUpgradeBinaryReplaced) {
		t.Fatalf("Start = %v", err)
	}
	if h.installs.Load() != 0 {
		t.Fatal("an install started on a replaced binary")
	}
	if _, ok := h.jobs.Status(); ok {
		t.Fatal("a refused Start left a job")
	}
	// Report says so too: not upgradable, with the fixed text.
	r := h.jobs.Report()
	if r.CanUpgrade || r.Reason != web.ErrUpgradeBinaryReplaced.Error() || r.Latest != "v1.1.0" || !r.Newer {
		t.Fatalf("Report = %+v", r)
	}
	h.same.Store(true)
	if r := h.jobs.Report(); !r.CanUpgrade || r.Reason != "" {
		t.Fatalf("Report after restore = %+v", r)
	}
}

func TestUpgradeJobRefusesBadTag(t *testing.T) {
	h := newUpgradeHarness(t)
	for _, want := range []string{"", "latest", "1.1.0", "v1.1.0-rc1", "v1.1.0\n", "v1.1"} {
		_, err := h.jobs.Start(want)
		if err == nil || errors.Is(err, web.ErrUpgradeRunning) || errors.Is(err, web.ErrNotUpgradable) || errors.Is(err, web.ErrUpgradeBinaryReplaced) {
			t.Errorf("Start(%q) = %v, want a plain tag error", want, err)
		}
	}
	if h.installs.Load() != 0 {
		t.Fatal("an install started for a bad tag")
	}
	if _, ok := h.jobs.Status(); ok {
		t.Fatal("a refused Start left a job")
	}
}

// A panic in the install fails the job, and the stack goes to the CuliBox log only.
func TestUpgradeJobPanicLogsStack(t *testing.T) {
	var buf lockedBuffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	h := newUpgradeHarness(t)
	h.install = func(context.Context, string, func(string), func(string, ...any)) (selfupgrade.Result, error) {
		panic("boom in install")
	}
	if _, err := h.jobs.Start("v1.1.0"); err != nil {
		t.Fatal(err)
	}
	j := h.waitState(t, "failed")
	if j.Error != "The upgrade stopped unexpectedly." || strings.Contains(j.Error, "boom") {
		t.Fatalf("job = %+v", j)
	}
	out := buf.String()
	if !strings.Contains(out, "boom in install") || !strings.Contains(out, "goroutine ") || !strings.Contains(out, "upgradejob") {
		t.Fatalf("log has no stack: %q", out)
	}
	if got := h.restartCalls(); len(got) != 0 {
		t.Fatalf("restart after a panic: %v", got)
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestUpgradeJobNotUpgradable(t *testing.T) {
	h := newUpgradeHarness(t)
	h.report = selfupgrade.Report{Current: "v1.0.0", Reason: "CuliBox cannot replace itself here."}
	_, err := h.jobs.Start("v1.1.0")
	if !errors.Is(err, web.ErrNotUpgradable) || err.Error() != "CuliBox cannot replace itself here." {
		t.Fatalf("Start = %v", err)
	}
	if h.installs.Load() != 0 {
		t.Fatal("an install started on a report that says no")
	}
}

func TestUpgradeJobOneAtATime(t *testing.T) {
	h := newUpgradeHarness(t)
	first, err := h.jobs.Start("v1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	<-h.entered // the install is held mid-run
	for i := 0; i < 3; i++ {
		if _, err := h.jobs.Start("v1.1.0"); !errors.Is(err, web.ErrUpgradeRunning) {
			t.Fatalf("Start #%d while running = %v", i+2, err)
		}
	}
	if n := h.installs.Load(); n != 1 {
		t.Fatalf("installs = %d, want 1", n)
	}
	if j, _ := h.jobs.Status(); j.ID != first.ID {
		t.Fatalf("a refused Start replaced the job: %+v", j)
	}
	close(h.release)
	h.waitState(t, "restarting")
}

// The job is bounded by its own deadline, which also bounds the download.
func TestUpgradeJobTimeout(t *testing.T) {
	h := newUpgradeHarness(t)
	h.jobs.timeout = 20 * time.Millisecond
	h.install = func(ctx context.Context, want string, step func(string), logf func(string, ...any)) (selfupgrade.Result, error) {
		<-ctx.Done()
		return selfupgrade.Result{}, &selfupgrade.Error{Kind: selfupgrade.Download, NothingChanged: true, Err: ctx.Err()}
	}
	if _, err := h.jobs.Start("v1.1.0"); err != nil {
		t.Fatal(err)
	}
	if j := h.waitState(t, "failed"); !j.NothingChanged {
		t.Fatalf("job = %+v", j)
	}
}

func TestUpgradeJobRefusesLinkedLogPath(t *testing.T) {
	h := newUpgradeHarness(t)
	victim := filepath.Join(h.dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(h.dir, "upgrade.log")); err != nil {
		t.Fatal(err)
	}
	close(h.release)
	if _, err := h.jobs.Start("v1.1.0"); err != nil {
		t.Fatal(err)
	}
	h.waitState(t, "restarting")
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("the log was written through a symlink: %q", b)
	}
	if j, _ := h.jobs.Status(); j.LogPath != "" {
		t.Fatalf("LogPath = %q with no log", j.LogPath)
	}
}

func TestUpgradeHookAndNilChecker(t *testing.T) {
	oldC, oldV := channel, version
	defer func() { channel, version = oldC, oldV }()

	channel, version = "", "v1.0.0"
	if upgradeHook(t.TempDir(), nil, func(string) error { return nil }, nil) != nil {
		t.Fatal("a hook on a non-release build")
	}
	channel = "release"
	hook := upgradeHook(t.TempDir(), nil, func(string) error { return nil }, nil)
	if hook == nil {
		t.Fatal("no hook on a release build")
	}
	r := hook.Report()
	if r.Current != "v1.0.0" || r.Newer || r.CanUpgrade || r.Reason != "The daily release check is off (update_check: false); run culibox upgrade in a terminal." {
		t.Fatalf("nil-checker Report = %+v", r)
	}
	if _, err := hook.Start("v1.1.0"); !errors.Is(err, web.ErrNotUpgradable) {
		t.Fatalf("Start with no checker = %v", err)
	}
	if hook.DoctorFailures() != nil {
		t.Fatal("doctor failures before Task 8")
	}
}

type fakeBoxCounts map[string]int

func (f fakeBoxCounts) LiveBoxCounts() map[string]int { return f }

func TestBoxedSessionCount(t *testing.T) {
	if n := boxedSessionCount(fakeBoxCounts{"a": 2, "b": 3})(); n != 5 {
		t.Fatalf("count = %d", n)
	}
	if n := boxedSessionCount(fakeBoxCounts{})(); n != 0 {
		t.Fatalf("count = %d", n)
	}
}

func TestNewInstallerFields(t *testing.T) {
	oldC, oldV := channel, version
	defer func() { channel, version = oldC, oldV }()
	channel, version = "release", "v1.0.0"
	var seen []string
	in := newInstaller(t.TempDir(), "/opt/culibox", "v1.1.0", func(string) {}, func(r selfupgrade.Release) { seen = append(seen, r.Tag) }, func(string, ...any) {})
	if in.Client == nil || in.Client.Timeout != 0 || in.API != selfupgrade.DefaultAPI || in.Current != "v1.0.0" || !in.Release ||
		in.Exe != "/opt/culibox" || in.GOOS == "" || in.GOARCH == "" || in.Want != "v1.1.0" || in.Verify == nil || in.Exec == nil || in.Seen == nil {
		t.Fatalf("installer = %+v", in)
	}
	in.Seen(selfupgrade.Release{Tag: "v1.1.0"})
	if len(seen) != 1 || seen[0] != "v1.1.0" {
		t.Fatalf("Seen is not the caller's: %v", seen)
	}
	if newInstaller(t.TempDir(), "/opt/culibox", "", func(string) {}, nil, func(string, ...any) {}).Seen != nil {
		t.Fatal("a nil seen became a Seen")
	}
	// Exec runs a command, with the output capped.
	out, err := in.Exec(context.Background(), "sh", "-c", "head -c 100000 /dev/zero | tr '\\0' x")
	if err != nil || len(out) == 0 || len(out) > 8<<10 {
		t.Fatalf("Exec: %d bytes, %v", len(out), err)
	}
	if _, err := in.Exec(context.Background(), "sh", "-c", "exit 3"); err == nil {
		t.Fatal("Exec hid a failing exit")
	}
}

func TestRealReleaseProvenanceBadTag(t *testing.T) {
	// A tag that is not vMAJOR.MINOR.PATCH is refused before any network call.
	if err := realReleaseProvenance(context.Background(), "main", "sha256:"+strings.Repeat("a", 64), t.TempDir()); err == nil {
		t.Fatal("a branch name passed as a tag")
	}
}

func TestRealReleaseProvenanceArgs(t *testing.T) {
	old := newReleaseVerifier
	defer func() { newReleaseVerifier = old }()
	var gotDir, gotTag string
	var gotTimeout time.Duration
	newReleaseVerifier = func(cacheDir string, timeout time.Duration, tag string) (*boxattest.Verifier, error) {
		gotDir, gotTimeout, gotTag = cacheDir, timeout, tag
		return nil, errors.New("no verifier")
	}
	dir := t.TempDir()
	if err := realReleaseProvenance(context.Background(), "v1.2.3", "sha256:x", dir); err == nil || err.Error() != "no verifier" {
		t.Fatalf("err = %v", err)
	}
	if gotDir != filepath.Join(dir, "sigstore-tuf") || gotTag != "v1.2.3" || gotTimeout != provenanceClientTimeout {
		t.Fatalf("args = %q %q %v", gotDir, gotTag, gotTimeout)
	}
}

// TestUpgradeJobStaleRefreshesReport: the install's fresh lookup finds v0.63.0
// while the page confirmed v0.62.0. The job fails Stale, and the report (what GET
// /api/upgrade returns) already offers v0.63.0, with the cache saying so, instead
// of offering v0.62.0 until the next daily lookup.
func TestUpgradeJobStaleRefreshesReport(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(t.TempDir(), "culibox")
	if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(dir, "upgrade-check.json")
	seed := `{"latest":"v0.62.0","notes_url":"https://github.com/culiops/culibox/releases/tag/v0.62.0","checked_ms":` +
		strconv.FormatInt(time.Now().Add(-time.Hour).UnixMilli(), 10) + `}`
	if err := os.WriteFile(cache, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	checker := &selfupgrade.Checker{
		Current: "v0.61.0", Exe: exe, CachePath: cache, Release: true, Interval: 24 * time.Hour,
		Lookup: func(context.Context) (selfupgrade.Release, error) {
			t.Error("the report looked up")
			return selfupgrade.Release{}, errors.New("no")
		},
	}
	jobs := newUpgradeJobs(upgradeDeps{
		dataDir: dir,
		report:  checker.Report,
		observe: checker.Observe,
		restart: func(string) error { t.Error("a refused install restarted"); return nil },
		install: func(ctx context.Context, want string, step func(string), seen func(selfupgrade.Release), logf func(string, ...any)) (selfupgrade.Result, error) {
			step("checking")
			seen(selfupgrade.Release{Tag: "v0.63.0", NotesURL: "https://github.com/culiops/culibox/releases/tag/v0.63.0"})
			return selfupgrade.Result{}, &selfupgrade.Error{Kind: selfupgrade.Stale, NothingChanged: true,
				Err: errors.New("the latest release is v0.63.0, not the confirmed " + want)}
		},
	})
	if r := jobs.Report(); r.Latest != "v0.62.0" {
		t.Fatalf("seeded report = %+v", r)
	}
	if _, err := jobs.Start("v0.62.0"); err != nil {
		t.Fatal(err)
	}
	j := waitUpgradeJob(t, jobs, "failed")
	if j.Error != "stale: the latest release is v0.63.0, not the confirmed v0.62.0" || !j.NothingChanged {
		t.Fatalf("job = %+v", j)
	}
	r := jobs.Report()
	if r.Latest != "v0.63.0" || r.NotesURL != "https://github.com/culiops/culibox/releases/tag/v0.63.0" || !r.Newer || !r.CanUpgrade {
		t.Fatalf("report after the Stale refusal = %+v", r)
	}
	if b, _ := os.ReadFile(cache); !strings.Contains(string(b), `"latest":"v0.63.0"`) {
		t.Fatalf("cache = %s", b)
	}
}

// TestUpgradeJobSeenWithoutChecker: with update_check off there is no checker to
// tell; a release the install saw changes nothing and does not panic.
func TestUpgradeJobSeenWithoutChecker(t *testing.T) {
	jobs := newUpgradeJobs(upgradeDeps{
		dataDir: t.TempDir(),
		report:  func() selfupgrade.Report { return selfupgrade.Report{Current: "v0.61.0", CanUpgrade: true} },
		restart: func(string) error { return nil },
		install: func(ctx context.Context, want string, step func(string), seen func(selfupgrade.Release), logf func(string, ...any)) (selfupgrade.Result, error) {
			seen(selfupgrade.Release{Tag: "v0.63.0"})
			return selfupgrade.Result{}, &selfupgrade.Error{Kind: selfupgrade.Stale, NothingChanged: true}
		},
	})
	if _, err := jobs.Start("v0.62.0"); err != nil {
		t.Fatal(err)
	}
	waitUpgradeJob(t, jobs, "failed")
}

// TestUpgradeHookWiresObserve: the page's job hands what its install saw to the
// daily check, when there is one.
func TestUpgradeHookWiresObserve(t *testing.T) {
	oldC, oldV := channel, version
	defer func() { channel, version = oldC, oldV }()
	channel, version = "release", "v1.0.0"
	hook := upgradeHook(t.TempDir(), &selfupgrade.Checker{}, func(string) error { return nil }, nil)
	if j, ok := hook.(*upgradeJobs); !ok || j.observe == nil {
		t.Fatalf("hook = %#v, want an observe", hook)
	}
	hook = upgradeHook(t.TempDir(), nil, func(string) error { return nil }, nil)
	if j, ok := hook.(*upgradeJobs); !ok || j.observe != nil {
		t.Fatalf("nil-checker hook = %#v, want no observe", hook)
	}
}

// waitUpgradeJob polls jobs until the last job is in state want.
func waitUpgradeJob(t *testing.T, jobs *upgradeJobs, want string) web.UpgradeJob {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if j, ok := jobs.Status(); ok && j.State == want {
			return j
		}
		time.Sleep(time.Millisecond)
	}
	j, _ := jobs.Status()
	t.Fatalf("job never reached %q: %+v", want, j)
	return j
}

// TestReleaseTagRulesAgree: boxattest repeats selfupgrade.ValidTag's expression
// (it does not import selfupgrade). Both must take exactly the same tags: one
// offers and installs a version, the other builds the SAN its provenance must
// carry.
func TestReleaseTagRulesAgree(t *testing.T) {
	valid := []string{"v0.0.0", "v0.61.0", "v1.0.0", "v10.20.30", "v123456789012345678901234567890.0.0"}
	invalid := []string{"", "v", "v1", "v1.2", "v1.2.3.4", "1.2.3", "V1.2.3", "v01.2.3", "v1.02.3", "v1.2.03",
		"v1.2.3-rc1", "v1.2.3+meta", "v0.61.0-3-gabc123-dirty", "v1.2.3\n", "\nv1.2.3", " v1.2.3", "v1.2.3 ",
		"v1.2.3/../x", "v\uff11.2.3", "v-1.2.3", "v1..3", "main", "refs/tags/v1.2.3", "v1.2.3\x00"}
	check := func(tag string, want bool) {
		_, err := boxattest.ReleaseIdentity(tag)
		if got := selfupgrade.ValidTag(tag); got != want {
			t.Errorf("selfupgrade.ValidTag(%q) = %v, want %v", tag, got, want)
		}
		if got := err == nil; got != want {
			t.Errorf("boxattest.ReleaseIdentity(%q) accepted = %v, want %v (%v)", tag, got, want, err)
		}
	}
	for _, tag := range valid {
		check(tag, true)
	}
	for _, tag := range invalid {
		check(tag, false)
	}
}
