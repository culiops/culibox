package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/stepbox"
)

// Slice 1g, T4: what a crash leaves of an Open session (its box and its copy of
// the conversation), the periodic sweep for the boxes, and the graceful stop.

// openDocker is a docker that lists the open boxes it is given (by `docker ps`
// with the open label) and records every rm. A box it lists is "of this owner":
// the label filters are the real docker's job, and the tests read their args.
type openDocker struct {
	mu    sync.Mutex
	boxes string // the ps rows of open boxes: name \t state \t created
	steps string // the ps rows of step boxes
	psErr error
	args  [][]string
}

func (d *openDocker) Run(_ context.Context, args, _ []string, _ io.Reader, stdout, _ io.Writer) error {
	d.mu.Lock()
	d.args = append(d.args, slices.Clone(args))
	if slices.Contains(args, "rm") { // a removed box is gone from the next listing
		name := args[len(args)-1]
		var keep []string
		for _, row := range strings.SplitAfter(d.boxes, "\n") {
			if row != "" && !strings.HasPrefix(row, name+"\t") {
				keep = append(keep, row)
			}
		}
		d.boxes = strings.Join(keep, "")
	}
	d.mu.Unlock()
	if slices.Contains(args, "ps") {
		if d.psErr != nil {
			return d.psErr
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		// The label filter is the real docker's job; the fake honours the one
		// that tells the two kinds apart.
		switch {
		case slices.Contains(args, "label="+stepbox.LabelOpen):
			_, _ = io.WriteString(stdout, d.boxes)
		case slices.Contains(args, "label="+stepbox.LabelStep):
			_, _ = io.WriteString(stdout, d.steps)
		}
	}
	return nil
}

func (d *openDocker) removed() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, a := range d.args {
		if i := slices.Index(a, "rm"); i >= 0 {
			out = append(out, a[len(a)-1])
		}
	}
	return out
}

func (d *openDocker) listings() [][]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out [][]string
	for _, a := range d.args {
		if slices.Contains(a, "ps") {
			out = append(out, a)
		}
	}
	return out
}

const psTimeLayout = "2006-01-02 15:04:05 -0700 MST"

func psRow(name, state string, created time.Time) string {
	return name + "\t" + state + "\t" + created.Format(psTimeLayout) + "\n"
}

// fakeOpens is the session layer's side. EndAppOpens ends every live session
// (they leave the live set, as a real End removes them) and records which, in
// order; onEnd runs at the start of each call.
type fakeOpens struct {
	mu    sync.Mutex
	live  map[string]bool
	ended []string // session ids, in the order they were ended
	calls int      // EndAppOpens calls
	onEnd func()
}

func (f *fakeOpens) LiveAppOpens() map[string]bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.live)
}

func (f *fakeOpens) start(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.live == nil {
		f.live = map[string]bool{}
	}
	f.live[id] = true
}

func (f *fakeOpens) EndAppOpens(actor string) int {
	f.mu.Lock()
	f.calls++
	onEnd := f.onEnd
	f.mu.Unlock()
	if actor != "culibox" {
		panic("EndAppOpens by " + actor)
	}
	if onEnd != nil {
		onEnd()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := slices.Sorted(maps.Keys(f.live))
	f.ended = append(f.ended, ids...)
	clear(f.live)
	return len(ids)
}

func (f *fakeOpens) endedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ended)
}

func (f *fakeOpens) endCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// eventually polls cond for up to 5 s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s", stuckMessage(what, 5*time.Second))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// seamWait bounds the wait of a test for something the code under test does on
// its own goroutine. The rare 10 minute hang of the OpenSeam tests (final
// review C M5) named no line: a wait that ends in a failure with every
// goroutine's stack names where it stuck.
const seamWait = 10 * time.Second

// stuckMessage is what a failed wait reports: what was awaited and every
// goroutine's stack at that moment.
func stuckMessage(what string, wait time.Duration) string {
	var b strings.Builder
	fmt.Fprintf(&b, "timed out after %s waiting for %s; goroutines:\n", wait, what)
	pprof.Lookup("goroutine").WriteTo(&b, 2)
	return b.String()
}

// awaitSeam receives from ch, or fails the test with stuckMessage after wait.
func awaitSeam[T any](t *testing.T, ch <-chan T, what string, wait time.Duration) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(wait):
		t.Fatalf("%s", stuckMessage(what, wait))
		panic("unreachable")
	}
}

// A wait that never ends fails with the goroutine dump instead of hanging.
func TestAwaitSeamFailsWithAGoroutineDump(t *testing.T) {
	msg := stuckMessage("the thing", time.Second)
	for _, want := range []string{"waiting for the thing", "goroutine ", "TestAwaitSeamFailsWithAGoroutineDump"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the message lacks %q:\n%.300s", want, msg)
		}
	}
	ch := make(chan int, 1)
	ch <- 7
	if got := awaitSeam(t, ch, "a ready value", time.Second); got != 7 {
		t.Errorf("got %d", got)
	}
}

func newOpenSweepRunner(t *testing.T, d stepbox.Docker, now time.Time) (*stepbox.Runner, string) {
	t.Helper()
	state := t.TempDir()
	sb, err := stepbox.New(stepbox.Options{Docker: d, DockerBin: "/bin/false", DataDir: state, Image: "img:test", Instance: "TEST",
		Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	return sb, state
}

// A crash leaves the open box and the open folder of every Open session. The
// boot sweep (after Reconcile dropped every session) removes every open box of
// this owner whatever its age, and every open-<hex> folder. A run folder, any
// other name and a link named like an open folder stay, and nothing is
// followed out.
func TestBootSweepRemovesOpenFoldersAndBoxes(t *testing.T) {
	now := time.Now()
	d := &openDocker{}
	sb, state := newOpenSweepRunner(t, d, now)
	id1, dir1, _ := stepbox.NewOpenFolder(state)
	id2, dir2, _ := stepbox.NewOpenFolder(state)
	box1, box2 := "ab-step-"+id1, "ab-step-"+id2
	// Two of ours, and two whose folder is not here: the other CuliBox's live
	// box (same owner label), and one named like the link below.
	foreign, foreignLinked := "ab-step-00000000000000f9", "ab-step-00000000000000c3"
	d.boxes = psRow(box1, "running", now.Add(-time.Minute)) + psRow(box2, "exited", now.Add(-time.Second)) +
		psRow(foreign, "running", now.Add(-time.Minute)) + psRow(foreignLinked, "running", now.Add(-time.Minute))
	for _, dir := range []string{dir1, dir2} {
		mkdirAll(t, filepath.Join(dir, "conv", "sub"), filepath.Join(dir, "home"))
	}
	// A step made the copy unreadable, and a link inside points out of it.
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "keep"), "x")
	if err := os.Symlink(outside, filepath.Join(dir1, "home", "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir2, "conv", "sub"), 0); err != nil {
		t.Fatal(err)
	}
	steps := filepath.Join(state, "boxstate", ".appsteps")
	run, other, notOpen := filepath.Join(steps, "00000000000000a1"), filepath.Join(steps, "keep-me"), filepath.Join(steps, "open-xyz")
	linked := filepath.Join(steps, "open-00000000000000c3")
	mkdirAll(t, filepath.Join(run, "collect", "out"), other, notOpen)
	if err := os.Symlink(outside, linked); err != nil {
		t.Fatal(err)
	}

	sweepAppOpens(context.Background(), sb, &fakeOpens{}, t.Logf)

	if got := d.removed(); !slices.Equal(got, []string{box1, box2}) {
		t.Errorf("removed boxes %v, want both of this root's open boxes (a fresh one too: no session survives a restart) and not %s or %s (no folder here)", got, foreign, foreignLinked)
	}
	for _, id := range []string{id1, id2} {
		if present(filepath.Join(steps, "open-"+id)) {
			t.Errorf("open folder %s is left", id)
		}
	}
	for _, p := range []string{run, filepath.Join(run, "collect", "out"), other, notOpen} {
		if !present(p) {
			t.Errorf("removed %s, which is not an open folder", p)
		}
	}
	if !present(linked) || !present(filepath.Join(outside, "keep")) {
		t.Error("followed or removed a link named like an open folder")
	}
	// The listing is by the open label and this owner, not by name alone.
	ls := d.listings()
	if len(ls) != 1 || !slices.Contains(ls[0], "label="+stepbox.LabelOpen) ||
		!slices.Contains(ls[0], "label="+stepbox.LabelOwner+"=TEST") {
		t.Errorf("listings %v", ls)
	}
}

// DEV and PROD share one docker daemon, and env_label may be unset on both, so
// both own the label "default". Each one's boot sweep removes the boxes whose
// open folder is in its own data root and leaves the other's, live ones.
func TestBootSweepKeepsAnotherCuliBoxsBoxes(t *testing.T) {
	now := time.Now()
	d := &openDocker{} // the one daemon
	mk := func() (*stepbox.Runner, string, string) {
		state := t.TempDir()
		sb, err := stepbox.New(stepbox.Options{Docker: d, DockerBin: "/bin/false", DataDir: state, Image: "img:test", Instance: "default",
			Now: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		id, _, err := stepbox.NewOpenFolder(state)
		if err != nil {
			t.Fatal(err)
		}
		return sb, state, id
	}
	sbA, stateA, idA := mk()
	sbB, stateB, idB := mk()
	d.boxes = psRow("ab-step-"+idA, "running", now.Add(-time.Minute)) + psRow("ab-step-"+idB, "running", now.Add(-time.Minute))
	folder := func(state, id string) string { return filepath.Join(state, "boxstate", ".appsteps", "open-"+id) }

	sweepAppOpens(context.Background(), sbA, nil, t.Logf)
	if got := d.removed(); !slices.Equal(got, []string{"ab-step-" + idA}) {
		t.Fatalf("A's boot sweep removed %v, want only its own box", got)
	}
	if present(folder(stateA, idA)) || !present(folder(stateB, idB)) {
		t.Error("A's boot sweep: its own folder must go and B's must stay")
	}
	sweepAppOpens(context.Background(), sbB, nil, t.Logf)
	if got := d.removed(); !slices.Equal(got, []string{"ab-step-" + idA, "ab-step-" + idB}) {
		t.Fatalf("after B's boot sweep removed %v", got)
	}
	if present(folder(stateB, idB)) {
		t.Error("B's folder is left")
	}
}

// The order guard: the sweep removes boxes that no session holds, so it runs
// only once Reconcile has dropped every Open session. If a session is live (the
// boot order changed), it removes nothing, boxes or folders, and says so.
func TestBootSweepKeepsLiveOpen(t *testing.T) {
	now := time.Now()
	live, stale := "00000000000000d1", "00000000000000d2"
	d := &openDocker{boxes: psRow("ab-step-"+live, "running", now.Add(-time.Minute)) + psRow("ab-step-"+stale, "running", now.Add(-time.Hour))}
	sb, state := newOpenSweepRunner(t, d, now)
	steps := filepath.Join(state, "boxstate", ".appsteps")
	mkdirAll(t, filepath.Join(steps, "open-"+live, "conv"), filepath.Join(steps, "open-"+stale, "conv"))
	var said []string
	sweepAppOpens(context.Background(), sb, &fakeOpens{live: map[string]bool{live: true}}, func(f string, a ...any) {
		said = append(said, f)
	})
	if got := d.removed(); len(got) != 0 {
		t.Errorf("removed boxes %v while a session is live", got)
	}
	if len(d.listings()) != 0 {
		t.Error("asked docker for the open boxes while a session is live")
	}
	if !present(filepath.Join(steps, "open-"+live, "conv")) || !present(filepath.Join(steps, "open-"+stale, "conv")) {
		t.Error("removed an open folder while a session is live")
	}
	if len(said) != 1 {
		t.Errorf("log lines = %q, want one line naming the refusal", said)
	}
}

// A run's step folders are the run sweep's, not the open sweep's, and the run
// sweep leaves open folders alone: the two never take each other's folders.
func TestBootSweepKeepsRunFolders(t *testing.T) {
	now := time.Now()
	sb, state := newOpenSweepRunner(t, &openDocker{}, now)
	steps := filepath.Join(state, "boxstate", ".appsteps")
	run := filepath.Join(steps, "00000000000000a2")
	id, _, _ := stepbox.NewOpenFolder(state)
	mkdirAll(t, filepath.Join(run, "collect", "out"))
	sweepAppOpens(context.Background(), sb, nil, t.Logf) // no session layer: none is live
	if !present(run) {
		t.Error("the open sweep removed a run folder")
	}
	if present(filepath.Join(steps, "open-"+id)) {
		t.Error("a nil session layer left the open folder")
	}
}

// A listing that fails (docker down) removes no box; the folders still go (no
// session holds them), and the periodic sweep catches the box later.
func TestBootSweepDockerDownStillClearsFolders(t *testing.T) {
	d := &openDocker{psErr: errors.New("docker down")}
	sb, state := newOpenSweepRunner(t, d, time.Now())
	id, _, _ := stepbox.NewOpenFolder(state)
	var said int
	sweepAppOpens(context.Background(), sb, &fakeOpens{}, func(string, ...any) { said++ })
	if present(filepath.Join(state, "boxstate", ".appsteps", "open-"+id)) {
		t.Error("the open folder is left because docker was down")
	}
	if said == 0 {
		t.Error("a failed listing was not logged")
	}
}

// The periodic pass sweeps open boxes next to the step boxes, by age: a running
// open box older than twice OpenMaxTime has lost its session; a younger one is
// a live session's. It never touches folders.
func TestPeriodicSweepRemovesOnlyOldOpenBoxes(t *testing.T) {
	now := time.Now()
	old, young := "ab-step-00000000000000e1", "ab-step-00000000000000e2"
	d := &openDocker{boxes: psRow(old, "running", now.Add(-2*stepbox.OpenMaxTime-time.Minute)) +
		psRow(young, "running", now.Add(-2*stepbox.OpenMaxTime+time.Minute))}
	// A step box the step sweep owns, old enough to go: the open sweep must not
	// list it, and the step sweep goes on as before.
	stepOld := "ab-step-00000000000000f1"
	d.steps = psRow(stepOld, "running", now.Add(-2*stepbox.MaxStepTime-time.Minute))
	sb, state := newOpenSweepRunner(t, d, now)
	id, _, _ := stepbox.NewOpenFolder(state)
	var said, saidOpen logOnChange
	sweepAppBoxes(context.Background(), sb, &said, &saidOpen, t.Logf)
	if got := d.removed(); !slices.Equal(got, []string{stepOld, old}) {
		t.Errorf("removed %v, want the old step box, then only the old open box %s", got, old)
	}
	if !present(filepath.Join(state, "boxstate", ".appsteps", "open-"+id)) {
		t.Error("the periodic sweep removed an open folder")
	}
	// Both sweeps ran: the step listing and the open listing, each by its label.
	var step, open int
	for _, a := range d.listings() {
		switch {
		case slices.Contains(a, "label="+stepbox.LabelStep):
			step++
		case slices.Contains(a, "label="+stepbox.LabelOpen):
			open++
		}
	}
	if step != 1 || open != 1 {
		t.Errorf("step listings %d, open listings %d, want 1 and 1", step, open)
	}
}

// A failing listing is logged once, not every pass, for the open sweep too.
func TestPeriodicSweepLogsAFailureOnce(t *testing.T) {
	d := &openDocker{psErr: errors.New("docker down")}
	sb, _ := newOpenSweepRunner(t, d, time.Now())
	var said, saidOpen logOnChange
	var lines []string
	logf := func(f string, a ...any) { lines = append(lines, f) }
	for range 3 {
		sweepAppBoxes(context.Background(), sb, &said, &saidOpen, logf)
	}
	if len(lines) != 2 {
		t.Errorf("log lines %d, want 2 (step sweep once, open sweep once)", len(lines))
	}
}

// Graceful stop in two passes. Begin refuses new Open sessions (the gate), ends
// the live ones at once without waiting for an open that is being made, then
// waits for those opens and ends anything they made.
//
// One slow open does not delay the others: the live session is ended while the
// open is still in flight.
func TestStopEndsLiveOnesWithoutWaitingForASlowOpen(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	opens := &fakeOpens{live: map[string]bool{"a": true}}
	d.opens = opens
	eng := startApps(d)
	inFlight, release := make(chan struct{}), make(chan struct{})
	opened := make(chan error, 1)
	go func() {
		opened <- eng.withOpenAdmitted(func() error {
			close(inFlight)
			<-release        // a macOS VM start, say
			opens.start("b") // the session this open makes
			return nil
		})
	}()
	<-inFlight
	eng.Begin()
	eventually(t, "the live session to be ended while the open is in flight", func() bool {
		return slices.Equal(opens.endedIDs(), []string{"a"})
	})
	select {
	case err := <-opened:
		t.Fatalf("the open returned early: %v", err)
	default:
	}
	// The open ends, and what it made is ended by the second pass.
	close(release)
	if err := <-opened; err != nil {
		t.Fatal(err)
	}
	eng.Wait(5 * time.Second)
	if got := opens.endedIDs(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("ended %v, want a (first pass) then b (made by the open that finished during the wait)", got)
	}
}

// With no open in flight, nothing waits: the sessions are ended and the stop is
// done. And an open that never returns (a seam that hung) is waited for only up
// to the bound, so the engine still finishes its stop.
func TestStopWaitForOpensIsBounded(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	opens := &fakeOpens{live: map[string]bool{"a": true}}
	d.opens = opens
	eng := startApps(d)
	eng.openWait = 50 * time.Millisecond
	hold := make(chan struct{})
	defer close(hold)
	inFlight := make(chan struct{})
	go eng.withOpenAdmitted(func() error { close(inFlight); <-hold; return nil })
	<-inFlight
	eng.Begin()
	done := make(chan struct{})
	go func() { eng.Wait(5 * time.Second); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the stop waited for an open that never returned")
	}
	if got := opens.endedIDs(); !slices.Equal(got, []string{"a"}) {
		t.Errorf("ended %v", got)
	}
}

// The gate is one helper, so the release cannot be forgotten: it refuses once
// the stop has begun (without running the function), and until then it runs the
// function and releases when it returns, whatever it returns or panics.
func TestWithOpenAdmittedRefusesAfterStopBegins(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	opens := &fakeOpens{}
	d.opens = opens
	eng := startApps(d)
	want := errors.New("the seam's own error")
	if err := eng.withOpenAdmitted(func() error { return want }); !errors.Is(err, want) {
		t.Fatalf("before the stop: %v, want the function's error back", err)
	}
	func() {
		defer func() { _ = recover() }()
		_ = eng.withOpenAdmitted(func() error { panic("seam bug") })
	}()
	eng.openWait = time.Minute // a missed release would hold the stop for this long
	start := time.Now()
	eng.Begin()
	eng.Wait(10 * time.Second)
	if time.Since(start) > 3*time.Second {
		t.Fatalf("the stop waited %s: an open's release was missed", time.Since(start))
	}
	ran := false
	err := eng.withOpenAdmitted(func() error { ran = true; return nil })
	if !errors.Is(err, errOpensStopped) || ran {
		t.Fatalf("after Begin: err %v, ran %v; want errOpensStopped and no call", err, ran)
	}
	for _, w := range []string{"CuliBox is stopping", "open it again"} {
		if !strings.Contains(errOpensStopped.Error(), w) {
			t.Errorf("refusal %q lacks %q", errOpensStopped, w)
		}
	}
	if opens.endCalls() != 2 {
		t.Errorf("EndAppOpens ran %d times, want 2 (two passes)", opens.endCalls())
	}
	// Begin twice stops once.
	eng.Begin()
	eng.Wait(time.Second)
	if opens.endCalls() != 2 {
		t.Errorf("a second Begin ran EndAppOpens again: %d", opens.endCalls())
	}
}

// Graceful stop in the real shutdown: the Open sessions are ended before egress
// stops (their End removes the principal through the proxy), and while they are
// ended the gate already refuses a new one.
func TestStopEndsOpenSessions(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	var steps []string
	var mu sync.Mutex
	add := func(s string) { mu.Lock(); steps = append(steps, s); mu.Unlock() }
	opens := &fakeOpens{live: map[string]bool{"x": true}}
	d.opens = opens
	eng := startApps(d)
	opens.onEnd = func() {
		if err := eng.withOpenAdmitted(func() error { return nil }); !errors.Is(err, errOpensStopped) {
			t.Errorf("a new open was admitted while the sessions are being ended: %v", err)
		}
		if len(opens.LiveAppOpens()) > 0 {
			time.Sleep(150 * time.Millisecond) // a docker rm -f
			add("end-opens")
		}
	}
	stop := make(chan os.Signal, 1)
	stop <- syscall.SIGTERM
	awaitShutdown(stop, shutdownSteps{
		BeginShutdown: func() { add("begin") },
		StopApps:      eng.Begin,
		WaitApps:      func() { eng.Wait(5 * time.Second) },
		DetachAll:     func() int { return 0 },
		StopAnalytics: func() {},
		StopEgress:    func(context.Context) { add("egress") },
		StopBroker:    func(context.Context) { add("broker") },
		ShutdownHTTP:  func(context.Context) error { add("http"); return nil },
	}, func(string, ...any) {})
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(steps, ","); got != "begin,end-opens,egress,broker,http" {
		t.Errorf("steps = %s, want the sessions ended before egress and the broker stop", got)
	}
}

// An engine with no session layer (tests) stops as before, and refuses an
// open once it has stopped.
func TestStopWithoutASessionLayer(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	eng := startApps(d)
	eng.Begin()
	eng.Wait(5 * time.Second)
	if err := eng.withOpenAdmitted(func() error { return nil }); !errors.Is(err, errOpensStopped) {
		t.Errorf("an open after a stop = %v", err)
	}
}

// main.go hands the engine the session manager and starts it after Reconcile:
// Reconcile is what drops every Open session, so the boot sweep that removes
// their boxes and folders must come after it.
func TestServeStartsAppsAfterReconcileWithTheManager(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	const restore = "restoreSessions(mgr, " // which calls Reconcile
	rec := strings.Index(src, restore)
	start := strings.Index(src, "appsEng := startApps(appsDeps{")
	if rec < 0 || start < 0 || rec > start {
		t.Fatalf("restoreSessions at %d, startApps at %d: Reconcile must come first", rec, start)
	}
	end := strings.Index(src[start:], "})")
	if !regexp.MustCompile(`\bopens:\s*mgr,`).MatchString(src[start : start+end]) {
		t.Error("main.go's startApps call does not hand the session manager (opens: mgr)")
	}
	if n := strings.Count(src, restore) + strings.Count(src, "mgr.Reconcile()"); n != 1 {
		t.Errorf("Reconcile is called %d times; a second call after startApps would drop a live Open session", n)
	}
	// And inside startApps the open sweep follows the step sweep.
	w, err := os.ReadFile("appswire.go")
	if err != nil {
		t.Fatal(err)
	}
	ws := string(w)
	a, o := strings.Index(ws, "\t\tsweepAppSteps(st, sb, logf)"), strings.Index(ws, "\t\tsweepAppOpens(")
	if a < 0 || o < 0 || o < a {
		t.Errorf("startApps: sweepAppSteps at %d, sweepAppOpens at %d; the open sweep follows the step sweep", a, o)
	}
}
