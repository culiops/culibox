package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/schedule"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/gitrepo"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/web"
)

// Slice 1g, T5: the seam that starts an Open session (AppsEngine.OpenSession).
// The session layer is the real *session.Manager (no backend: the argv runs
// under a PTY of its own); the runner's part is a fake whose box, principal and
// copy are counted, so "released once" is read off the counters.

const seamOpenID = "00aa00bb00cc00dd"

// fakeOpenBoxes is the runner's side: what PrepareOpen is asked, and how many
// times each end ran.
type fakeOpenBoxes struct {
	mu        sync.Mutex
	reqs      []runner.OpenRequest
	err       error
	argv      []string
	closes    int
	abandons  int
	closeErr  error
	prepCalls int
}

func (f *fakeOpenBoxes) prepare(_ context.Context, req runner.OpenRequest) (*openPrepared, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prepCalls++
	f.reqs = append(f.reqs, req)
	if f.err != nil {
		return nil, f.err
	}
	argv := f.argv
	if argv == nil {
		argv = []string{"/bin/sh", "-c", "exec sleep 60"}
	}
	return &openPrepared{
		ID: seamOpenID, Name: "ab-step-" + seamOpenID, Argv: argv, Env: []string{"CLAUDE_CODE_OAUTH_TOKEN=tok"},
		Close:   func() error { f.mu.Lock(); defer f.mu.Unlock(); f.closes++; return f.closeErr },
		Abandon: func() error { f.mu.Lock(); defer f.mu.Unlock(); f.abandons++; return nil },
	}, nil
}

func (f *fakeOpenBoxes) counts() (closes, abandons int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closes, f.abandons
}

// seamRig is an engine with the seam wired over a real session manager.
type seamRig struct {
	t     *testing.T
	eng   *appsEngine
	mgr   *session.Manager
	boxes *fakeOpenBoxes
	logs  *syncLog
	// disk is what the engine's disk watch does (default: wait for the end).
	diskCalls chan string
}

type syncLog struct {
	mu   sync.Mutex
	rows []string
}

func (l *syncLog) logf(f string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows = append(l.rows, fmt.Sprintf(f, a...))
}

func (l *syncLog) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.rows, "\n")
}

func newSeamRig(t *testing.T) *seamRig {
	t.Helper()
	d, pj, _ := appsTestDeps(t)
	pj.projects["proj"] = config.AgentConfig{Name: "proj", Account: "work", AWSConnections: []string{"main"}}
	mgr := session.NewManager(launcher.New(nil, nil, nil), nil, 1<<16, time.Minute)
	d.opens = mgr
	r := &seamRig{t: t, mgr: mgr, boxes: &fakeOpenBoxes{}, logs: &syncLog{}, diskCalls: make(chan string, 8)}
	d.logf = r.logs.logf
	r.eng = startApps(d)
	r.eng.openPrep = r.boxes.prepare
	r.eng.openSess = mgr
	r.eng.openDisk = func(ctx context.Context, id string, over func()) {
		r.diskCalls <- id
		<-ctx.Done()
	}
	t.Cleanup(func() {
		for _, s := range mgr.List() {
			_ = mgr.Kill(s.ID)
		}
		r.eng.Begin()
		r.eng.Wait(5 * time.Second)
	})
	return r
}

func (r *seamRig) req() web.AppOpenRequest {
	return web.AppOpenRequest{
		Project: "proj", App: "fixture", Instance: "00ff00ff00ff00ff", Run: "0123456789abcdef", Step: "think",
		SessionID: "11111111-2222-3333-4444-555555555555", Model: "sonnet", Cwd: "/work",
	}
}

func (r *seamRig) open() (any, error) { return r.eng.openSession(context.Background(), r.req()) }

func infoOf(t *testing.T, v any) session.Info {
	t.Helper()
	in, ok := v.(session.Info)
	if !ok {
		t.Fatalf("the seam answered %T, want the session's Info", v)
	}
	return in
}

func (r *seamRig) gone(id string) bool {
	for _, s := range r.mgr.List() {
		if s.ID == id {
			return false
		}
	}
	return true
}

// The seam asks the runner for the step's model, tools and conversation, lists the
// session under the project with its words, and hands the session layer the
// runner's argv and env.
func TestOpenSeamSpawnsUnderProject(t *testing.T) {
	r := newSeamRig(t)
	req := r.req()
	req.Tools = "read"
	v, err := r.eng.openSession(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	in := infoOf(t, v)
	if in.Agent != "proj" || in.ID != "proj-1" || !in.AppOpen || in.Account != "work" {
		t.Fatalf("info %+v", in)
	}
	if in.Name != "fixture · think · run 01234567" {
		t.Errorf("name %q", in.Name)
	}
	if len(r.boxes.reqs) != 1 {
		t.Fatalf("prepare called %d times", len(r.boxes.reqs))
	}
	q := r.boxes.reqs[0]
	if q.Instance.ID != "00ff00ff00ff00ff" || q.Instance.Project != "proj" || q.Model != "sonnet" || q.Tools != "read" || q.SessionID != r.req().SessionID {
		t.Errorf("prepare asked %+v", q)
	}
	var listed bool
	for _, s := range r.mgr.List() {
		listed = listed || (s.ID == in.ID && s.Agent == "proj" && s.AppOpen && s.RestartBlocked != "")
	}
	if !listed {
		t.Errorf("the session is not listed under the project: %+v", r.mgr.List())
	}
	if c, a := r.boxes.counts(); c != 0 || a != 0 {
		t.Errorf("a live session was released: close %d abandon %d", c, a)
	}
	// What it ran is what the runner built.
	if live := r.mgr.LiveAppOpens(); !live[seamOpenID] {
		t.Errorf("live open sessions %v", live)
	}
}

// Every refusal arrives as web.AppOpenRefused in its words and nothing is left:
// no session, no box or principal (Abandon once), the copy untouched (the
// endpoint removes it).
func TestOpenSeamRefusalWords(t *testing.T) {
	for name, tc := range map[string]struct {
		prepErr    error
		badArgv    []string
		wantCode   string
		wantReason func(string) bool
		prepared   bool
	}{
		"need_unmet": {
			prepErr:  &runner.OpenRefused{Reason: "the agent account has no token; add one", Code: "need_unmet"},
			wantCode: "need_unmet", wantReason: func(s string) bool { return s == "the agent account has no token; add one" },
		},
		"box_unavailable": {
			prepErr:  &runner.OpenRefused{Reason: "the box layer is not running", Code: "box_unavailable"},
			wantCode: "box_unavailable", wantReason: func(s string) bool { return s == "the box layer is not running" },
		},
		"spawn error": {
			badArgv: []string{"relative-docker", "run"}, prepared: true,
			wantCode: "spawn_failed", wantReason: func(s string) bool {
				return strings.HasPrefix(s, "The session could not be started") || strings.Contains(s, "could not")
			},
		},
	} {
		r := newSeamRig(t)
		r.boxes.err = tc.prepErr
		r.boxes.argv = tc.badArgv
		_, err := r.open()
		var ref *web.AppOpenRefused
		if !errors.As(err, &ref) {
			t.Errorf("%s: err = %v, want a web.AppOpenRefused", name, err)
			continue
		}
		if ref.Code != tc.wantCode || !tc.wantReason(ref.Reason) {
			t.Errorf("%s: refused %+v", name, ref)
		}
		if n := len(r.mgr.List()); n != 0 {
			t.Errorf("%s: %d session(s) left", name, n)
		}
		c, a := r.boxes.counts()
		wantAbandon := 0
		if tc.prepared {
			wantAbandon = 1
		}
		if c != 0 || a != wantAbandon {
			t.Errorf("%s: close %d abandon %d, want 0 and %d", name, c, a, wantAbandon)
		}
	}
	// Any other error of the runner is not worded here: the endpoint logs it and
	// tells the page one fixed line, so it is passed back as it is.
	r := newSeamRig(t)
	r.boxes.err = errors.New("docker: mount /secret/path denied")
	_, err := r.open()
	var ref *web.AppOpenRefused
	if err == nil || errors.As(err, &ref) {
		t.Errorf("a plain error became %v", err)
	}
}

// Nothing is released twice, whichever way the session ends: its own exit, the
// UI's End, the stop, the time limit; and a failed start releases the box and
// principal once and never the copy (the endpoint's).
func TestOpenSeamNoDoubleRelease(t *testing.T) {
	// A failed start.
	r := newSeamRig(t)
	r.boxes.argv = []string{"relative", "x"}
	if _, err := r.open(); err == nil {
		t.Fatal("a relative argv started")
	}
	if c, a := r.boxes.counts(); c != 0 || a != 1 {
		t.Fatalf("failed start: close %d abandon %d", c, a)
	}
	// An ended session: the exit, a kill and the stop together end it once.
	r2 := newSeamRig(t)
	r2.boxes.argv = []string{"/bin/sh", "-c", "exit 0"}
	v, err := r2.open()
	if err != nil {
		t.Fatal(err)
	}
	id := infoOf(t, v).ID
	eventually(t, "End after the process exited", func() bool { c, _ := r2.boxes.counts(); return c == 1 })
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() { defer wg.Done(); _ = r2.mgr.KillAs(id, "culibox"); r2.mgr.EndAppOpens("culibox") }()
	}
	wg.Wait()
	// Every caller has returned and End ran inside them, so a second release would
	// already have happened; wait for the session to be gone and its watchers to
	// return instead of sleeping.
	eventually(t, "the session to leave the list", func() bool { return r2.gone(id) })
	waitWatchers(t, r2.eng)
	if c, a := r2.boxes.counts(); c != 1 || a != 0 {
		t.Fatalf("ended session: close %d abandon %d, want 1 and 0", c, a)
	}
}

// The time limit ends the session through KillAs: the box is removed once, the
// session leaves the list, and the timer and the disk watch both return.
func TestOpenSeamTimeCapEndsTheSession(t *testing.T) {
	r := newSeamRig(t)
	r.eng.openMax = 60 * time.Millisecond
	v, err := r.open()
	if err != nil {
		t.Fatal(err)
	}
	id := infoOf(t, v).ID
	eventually(t, "the time limit to end the session", func() bool { return r.gone(id) })
	eventually(t, "the box to be removed", func() bool { c, _ := r.boxes.counts(); return c == 1 })
	waitWatchers(t, r.eng)
	if c, a := r.boxes.counts(); c != 1 || a != 0 {
		t.Errorf("close %d abandon %d", c, a)
	}
}

// The disk watch ends it too, with the same one release.
func TestOpenSeamDiskCapEndsTheSession(t *testing.T) {
	r := newSeamRig(t)
	var over func()
	ready := make(chan struct{})
	r.eng.openDisk = func(ctx context.Context, id string, o func()) {
		if id != seamOpenID {
			t.Errorf("the disk watch was given %q", id)
		}
		over = o
		close(ready)
		<-ctx.Done()
	}
	v, err := r.open()
	if err != nil {
		t.Fatal(err)
	}
	id := infoOf(t, v).ID
	awaitSeam(t, ready, "the disk watch to start", seamWait)
	over()
	eventually(t, "the session to end over the disk cap", func() bool { return r.gone(id) })
	eventually(t, "the box to be removed", func() bool { c, _ := r.boxes.counts(); return c == 1 })
	waitWatchers(t, r.eng)
	if got := r.logs.all(); strings.Contains(got, "error") {
		t.Errorf("a log line complains: %s", got)
	}
}

// The timer and the watch stop when the session ends first (no goroutine is
// left behind, however long the limit), for every way an end can come.
func TestOpenSeamWatchersStopWhenTheSessionEnds(t *testing.T) {
	for _, how := range []string{"exit", "kill", "stop"} {
		r := newSeamRig(t)
		r.eng.openMax = time.Hour
		if how == "exit" {
			r.boxes.argv = []string{"/bin/sh", "-c", "sleep 0.1"}
		}
		diskDone := make(chan struct{})
		r.eng.openDisk = func(ctx context.Context, id string, over func()) { <-ctx.Done(); close(diskDone) }
		v, err := r.open()
		if err != nil {
			t.Fatal(err)
		}
		id := infoOf(t, v).ID
		switch how {
		case "kill":
			_ = r.mgr.KillAs(id, "web")
		case "stop":
			r.mgr.EndAppOpens("culibox")
		}
		waitWatchers(t, r.eng)
		select {
		case <-diskDone:
		case <-time.After(3 * time.Second):
			t.Errorf("%s: the disk watch kept running", how)
		}
	}
}

// A kill of a session that is gone already (the timer and the watch racing the
// session's own end) is not an error and not a log line.
func TestOpenSeamKillAcceptsNotFound(t *testing.T) {
	r := newSeamRig(t)
	r.eng.killOpen("proj-99", "the time limit")
	if got := r.logs.all(); strings.Contains(got, "proj-99") {
		t.Errorf("a vanished session was logged: %s", got)
	}
}

// The gate: an open that is being made when the stop begins is waited for, and
// the session it makes is ended by the stop's second pass; one that comes after
// the stop began is refused in words and prepares nothing.
//
// The test blocks inside openPrep, so it pins the gate across the prepare step.
// The spawn runs inside the same withOpenAdmitted call as the prepare
// (openSession wraps startOpen whole), so the gate covers it by structure, not
// by a second blocking point.
func TestOpenSeamHoldsTheGateAcrossTheSpawn(t *testing.T) {
	r := newSeamRig(t)
	entered, release := make(chan struct{}), make(chan struct{})
	prep := r.boxes.prepare
	r.eng.openPrep = func(ctx context.Context, req runner.OpenRequest) (*openPrepared, error) {
		close(entered)
		<-release
		return prep(ctx, req)
	}
	opened := make(chan error, 1)
	go func() { _, err := r.open(); opened <- err }()
	awaitSeam(t, entered, "the open to reach prepare", seamWait)
	r.eng.Begin()
	// A second open after the stop began is refused and prepares nothing.
	_, err := r.eng.openSession(context.Background(), r.req())
	var ref *web.AppOpenRefused
	if !errors.As(err, &ref) || ref.Reason != errOpensStopped.Error() || r.boxes.prepCalls != 0 {
		t.Fatalf("an open after the stop began: err %v, prepared %d", err, r.boxes.prepCalls)
	}
	close(release)
	if err := awaitSeam(t, opened, "the open to finish after the stop began", seamWait); err != nil {
		t.Fatal(err)
	}
	r.eng.Wait(10 * time.Second)
	if n := len(r.mgr.List()); n != 0 {
		t.Errorf("%d session(s) outlived the stop", n)
	}
	if c, _ := r.boxes.counts(); c != 1 {
		t.Errorf("close %d, want the one made during the stop ended once", c)
	}
}

// The seam is wired into the page only when everything it needs is there; the
// button is offered then and only then.
func TestRunDetailOffersOpenWhenWired(t *testing.T) {
	d, _, _ := appsTestDeps(t)
	mints := func(string, []string, int) ([]broker.Row, error) { return nil, nil }
	bare := startApps(d)
	defer func() { bare.Begin(); bare.Wait(5 * time.Second) }()
	if w := appsWeb(bare, mints); w.OpenSession != nil {
		t.Fatal("OpenSession is set with no box layer and no session layer: the button would offer what cannot start")
	}
	r := newSeamRig(t)
	if w := appsWeb(r.eng, mints); w.OpenSession == nil {
		t.Fatal("OpenSession is nil with every part wired")
	}
	for name, cut := range map[string]func(*appsEngine){
		"no preparer":      func(e *appsEngine) { e.openPrep = nil },
		"no session layer": func(e *appsEngine) { e.openSess = nil },
		"no disk watch":    func(e *appsEngine) { e.openDisk = nil },
	} {
		r := newSeamRig(t)
		cut(r.eng)
		if w := appsWeb(r.eng, mints); w.OpenSession != nil {
			t.Errorf("%s: OpenSession is set", name)
		}
	}
}

// waitWatchers waits for the timer and the disk watch of every open session.
func waitWatchers(t *testing.T, e *appsEngine) {
	t.Helper()
	done := make(chan struct{})
	go func() { e.openGo.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the timer or the disk watch of a session is still running")
	}
}

// The box layer is readied before anything is prepared, as a Run now readies it (on macOS this
// starts a stopped VM: a person pressed the button; on Linux the daemon and image checks). A
// failure that readying reports (the VM restarting) is a refusal in words, and nothing is
// prepared; one it only logs (appsReady's rule) goes on to the runner's own fences.
func TestOpenSeamReadiesTheBoxLayerFirst(t *testing.T) {
	r := newSeamRig(t)
	var order []string
	var asked []string
	r.eng.openReady = func(_ context.Context, in store.Instance, trigger string) error {
		order = append(order, "ready")
		asked = append(asked, in.ID+"/"+in.Project+"/"+trigger)
		return nil
	}
	prep := r.boxes.prepare
	r.eng.openPrep = func(ctx context.Context, req runner.OpenRequest) (*openPrepared, error) {
		order = append(order, "prepare")
		return prep(ctx, req)
	}
	if _, err := r.open(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(order, []string{"ready", "prepare"}) {
		t.Fatalf("order = %v", order)
	}
	if !slices.Equal(asked, []string{"00ff00ff00ff00ff/proj/" + schedule.TriggerNow}) {
		t.Errorf("ready was asked %v: a person pressed the button", asked)
	}
}

func TestOpenSeamRefusesWhenTheBoxLayerIsNotReady(t *testing.T) {
	r := newSeamRig(t)
	r.eng.openReady = func(context.Context, store.Instance, string) error {
		return fmt.Errorf("readying: %w", box.ErrVMRestarting)
	}
	_, err := r.open()
	var ref *web.AppOpenRefused
	if !errors.As(err, &ref) || ref.Code != "vm_restarting" || ref.Reason == "" {
		t.Fatalf("err = %v, want a refusal in the VM restarting words", err)
	}
	if r.boxes.prepCalls != 0 || len(r.mgr.List()) != 0 {
		t.Errorf("prepared %d, sessions %d: nothing may start", r.boxes.prepCalls, len(r.mgr.List()))
	}
	// The caller going away is not worded: the endpoint's fixed line, and nothing started.
	r2 := newSeamRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	r2.eng.openReady = func(c context.Context, _ store.Instance, _ string) error { cancel(); return c.Err() }
	_, err = r2.eng.openSession(ctx, r2.req())
	if err == nil || errors.As(err, &ref) || r2.boxes.prepCalls != 0 {
		t.Errorf("a cancelled ready: err %v, prepared %d", err, r2.boxes.prepCalls)
	}
}

// After the stop began, the gate refuses before anything is readied: no VM is started for it.
func TestOpenSeamDoesNotReadyAfterTheStopBegan(t *testing.T) {
	r := newSeamRig(t)
	calls := 0
	r.eng.openReady = func(context.Context, store.Instance, string) error { calls++; return nil }
	r.eng.Begin()
	if _, err := r.open(); err == nil || calls != 0 || r.boxes.prepCalls != 0 {
		t.Fatalf("err %v, ready %d, prepared %d", err, calls, r.boxes.prepCalls)
	}
}

// The row is listed under the project the way an ordinary session of it is: by the repository of
// the project's default folder (or its clone source). Display only: no cwd, so the boxed-workspace
// registry is not seeded.
func TestOpenSeamListsUnderTheProjectsWorkspace(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "svc")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	for name, tc := range map[string]struct {
		cfg  config.AgentConfig
		want string
	}{
		"default folder in a repo": {config.AgentConfig{Name: "proj", DefaultCwd: sub}, gitrepo.Normalize(repo)},
		"clone profile":            {config.AgentConfig{Name: "proj", DefaultCwd: sub, CloneOf: src}, gitrepo.Normalize(src)},
		"no folder":                {config.AgentConfig{Name: "proj"}, ""},
	} {
		r := newSeamRig(t)
		pj := r.eng.deps.projects.(*fakeAppsProjects)
		pj.mu.Lock()
		pj.projects["proj"] = tc.cfg
		pj.mu.Unlock()
		v, err := r.open()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		in := infoOf(t, v)
		if in.WorkspaceRoot != tc.want || in.Cwd != "" {
			t.Errorf("%s: workspace_root %q cwd %q, want %q and none", name, in.WorkspaceRoot, in.Cwd, tc.want)
		}
		if got := r.mgr.BoxedCwds(); len(got) != 0 {
			t.Errorf("%s: BoxedCwds = %v", name, got)
		}
	}
}
