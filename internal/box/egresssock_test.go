package box

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// fakeSockets is the egress service as the box manager sees it, with real
// folders under root.
type fakeSockets struct {
	root string
	mu   sync.Mutex
	open map[string]bool
	log  []string
	err  error
}

func newFakeSockets(t *testing.T) *fakeSockets {
	return &fakeSockets{root: t.TempDir(), open: map[string]bool{}}
}

func (s *fakeSockets) BoxDir(name string) string {
	return filepath.Join(s.root, strings.TrimPrefix(name, namePrefix))
}

func (s *fakeSockets) OpenBox(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, "open "+name)
	if s.err != nil {
		return s.err
	}
	s.open[name] = true
	return os.MkdirAll(s.BoxDir(name), 0o700)
}

func (s *fakeSockets) CloseBox(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, "close "+name)
	delete(s.open, name)
}

func (s *fakeSockets) BoxOpen(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open[name]
}

func (s *fakeSockets) RemoveBoxDir(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open[name] {
		return errors.New("open")
	}
	return os.RemoveAll(s.BoxDir(name))
}

// newSocketManager is a Linux manager: every box fenced, by a socket of its own.
func newSocketManager(t *testing.T, verify func(context.Context, string) error) (*Manager, *fakeClient, *fakeSockets) {
	t.Helper()
	m, f := newFencedManager(t, nil)
	s := newFakeSockets(t)
	if verify == nil {
		verify = okVerify
	}
	m.SetEgress(Egress{Sockets: s, Port: 9072, Verify: verify})
	return m, f, s
}

// seedRunning makes name a running box of this build that mounts egressDir at
// EgressMountDest ("" = a box from before the sockets).
func seedRunning(f *fakeClient, name, ws, egressDir string) {
	f.running[name] = true
	f.mounts[name] = []string{ws, boxHome, PlaywrightOutBox}
	f.seedRecord(name)
	if egressDir != "" {
		f.mounts[name] = append(f.mounts[name], EgressMountDest)
		if f.sources[name] == nil {
			f.sources[name] = map[string]string{}
		}
		f.sources[name][EgressMountDest] = egressDir
	}
}

func wrapSock(m *Manager, dir, sid string) error {
	_, _, _, err := m.Wrap(context.Background(), dir, sid, BoxKey{}, []string{"sh"}, nil, nil)
	return err
}

func TestBoxRunsWithNoNetwork(t *testing.T) {
	m, f, s := newSocketManager(t, nil)
	dir := t.TempDir()
	if err := wrapSock(m, dir, "s1"); err != nil {
		t.Fatal(err)
	}
	name, _ := m.boxName(dir, BoxKey{})
	args := f.runArgs[0]
	for _, p := range [][2]string{
		{"--network", "none"}, {"--hostname", name}, {"--add-host", name + ":127.0.0.1"},
		{"--mount", "type=bind,src=" + s.BoxDir(name) + ",dst=/opt/agentbox-egress,readonly"},
	} {
		if !containsPair(args, p[0], p[1]) {
			t.Errorf("no %s %s in %q", p[0], p[1], args)
		}
	}
	if n := strings.Count(strings.Join(args, " "), "--network"); n != 1 {
		t.Errorf("%d --network flags", n)
	}
	if tail := args[len(args)-4:]; !slices.Equal(tail, []string{"/bin/sh", "/opt/agentbox-egress/run", "/bin/sleep", "infinity"}) {
		t.Errorf("the box runs %q", tail)
	}
}

func TestMacArgvUnchanged(t *testing.T) {
	m, f := newFencedManager(t, okVerify)
	if err := wrapSock(m, t.TempDir(), "s1"); err != nil {
		t.Fatal(err)
	}
	args := f.runArgs[0]
	if !containsPair(args, "--network", "agentbox-egress-TEST") || slices.Contains(args, "--hostname") ||
		strings.Contains(strings.Join(args, " "), EgressMountDest) || !slices.Equal(args[len(args)-2:], []string{"/bin/sleep", "infinity"}) {
		t.Fatalf("argv = %q", args)
	}
}

func TestSocketOpensBeforeRun(t *testing.T) {
	m, f, s := newSocketManager(t, nil)
	dir := t.TempDir()
	name, _ := m.boxName(dir, BoxKey{})
	f.runHook = func(args []string) (string, bool, error) {
		if args[0] == "run" && !s.BoxOpen(name) {
			t.Error("docker run before the socket is open")
		}
		return "", false, nil
	}
	if err := wrapSock(m, dir, "s1"); err != nil {
		t.Fatal(err)
	}
}

func TestNoSocketNoBox(t *testing.T) {
	m, f, s := newSocketManager(t, nil)
	s.err = errors.New("no space left on device")
	err := wrapSock(m, t.TempDir(), "s1")
	if !errors.Is(err, ErrBoxUnavailable) || !strings.Contains(err.Error(), "no space left on device") {
		t.Fatalf("err = %v", err)
	}
	if f.runs() != 0 {
		t.Fatal("a box was started without its way out")
	}
}

func TestFailedRunClosesTheSocket(t *testing.T) {
	m, f, s := newSocketManager(t, nil)
	f.runHook = func(args []string) (string, bool, error) {
		return "", args[0] == "run", errors.New("docker run: no such image")
	}
	dir := t.TempDir()
	if err := wrapSock(m, dir, "s1"); err == nil {
		t.Fatal("no error")
	}
	if name, _ := m.boxName(dir, BoxKey{}); s.BoxOpen(name) {
		t.Fatal("the socket of a box that never came to be is open")
	}
}

func TestFailedCheckClosesTheSocket(t *testing.T) {
	m, f, s := newSocketManager(t, func(context.Context, string) error { return errors.New("open") })
	dir := t.TempDir()
	if err := wrapSock(m, dir, "s1"); !errors.Is(err, ErrBoxUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if name, _ := m.boxName(dir, BoxKey{}); s.BoxOpen(name) || f.stops() != 1 {
		t.Fatalf("open=%v stops=%d, want the box and its socket gone", s.BoxOpen(name), f.stops())
	}
}

// A box that went away by itself (docker rm by hand, a docker restart) is not
// seen by any removal here: the sweep closes its socket.
func TestSweepClosesARemovedBoxsSocket(t *testing.T) {
	m, f, s := newSocketManager(t, nil)
	gone, kept := t.TempDir(), t.TempDir()
	for i, d := range []string{gone, kept} {
		if err := wrapSock(m, d, fmt.Sprint("s", i)); err != nil {
			t.Fatal(err)
		}
	}
	goneName, _ := m.boxName(gone, BoxKey{})
	keptName, _ := m.boxName(kept, BoxKey{})
	f.mu.Lock()
	delete(f.running, goneName)
	f.mu.Unlock()
	if _, err := m.Sweep(context.Background(), map[string]int{goneName: 1, keptName: 1}); err != nil {
		t.Fatal(err)
	}
	if s.BoxOpen(goneName) || !s.BoxOpen(keptName) {
		t.Fatalf("gone open=%v, kept open=%v", s.BoxOpen(goneName), s.BoxOpen(keptName))
	}
}

func TestAdoptedBoxGetsItsSocketBack(t *testing.T) {
	m, f, s := newSocketManager(t, nil)
	name := namePrefix + "0123456789ab"
	seedRunning(f, name, t.TempDir(), s.BoxDir(name))
	if err := os.Mkdir(s.BoxDir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	m.AdoptBox(name)
	if !s.BoxOpen(name) {
		t.Fatal("a box that outlived the restart has no way out")
	}
}

// Adopting must not fail, and a box from before the sockets has no folder: none
// is made, it would say the box can be reached.
func TestAdoptedOldBoxGetsNone(t *testing.T) {
	m, f, s := newSocketManager(t, nil)
	name := namePrefix + "0123456789ab"
	m.AdoptBox(name)
	if len(s.log) != 0 {
		t.Fatalf("calls: %v", s.log)
	}
	s.err = errors.New("no")
	os.Mkdir(s.BoxDir(name), 0o700)
	seedRunning(f, name, t.TempDir(), s.BoxDir(name))
	m.AdoptBox(name)
	if m.active[name] != 2 {
		t.Fatal("a box whose socket does not open was not adopted")
	}
}

func TestOldBoxIsRefusedWhileLive(t *testing.T) {
	m, f, s := newSocketManager(t, nil)
	dir := t.TempDir()
	name, _ := m.boxName(dir, BoxKey{})
	seedRunning(f, name, dir, "")
	m.AdoptBox(name)
	err := wrapSock(m, dir, "s2")
	if !errors.Is(err, ErrBoxUnavailable) || !strings.Contains(err.Error(), "was started by an earlier CuliBox and still runs 1 session(s); end them, then spawn again") {
		t.Fatalf("err = %v", err)
	}
	wantNext(t, err, NextEndSessions, "")
	if f.stops() != 0 || s.BoxOpen(name) {
		t.Fatal("the old box was touched")
	}
}

func TestOldIdleBoxIsRecreated(t *testing.T) {
	m, f, s := newSocketManager(t, nil)
	dir := t.TempDir()
	name, _ := m.boxName(dir, BoxKey{})
	seedRunning(f, name, dir, "")
	if err := wrapSock(m, dir, "s1"); err != nil {
		t.Fatal(err)
	}
	if f.stops() != 1 || f.runs() != 1 || !containsPair(f.runArgs[0], "--network", "none") || !s.BoxOpen(name) {
		t.Fatalf("stops=%d runs=%d open=%v", f.stops(), f.runs(), s.BoxOpen(name))
	}
}

// A box of this CuliBox that outlived a restart: the socket is open again before
// its containment check, and the box is kept.
func TestRunningBoxIsReusedWithItsSocketOpen(t *testing.T) {
	m, f, s := newSocketManager(t, nil)
	dir := t.TempDir()
	name, _ := m.boxName(dir, BoxKey{})
	seedRunning(f, name, dir, s.BoxDir(name))
	checked := false
	m.SetEgress(Egress{Sockets: s, Verify: okVerify, Recheck: func(context.Context, string) error {
		checked = true
		if !s.BoxOpen(name) {
			t.Error("checked before its socket is open")
		}
		return nil
	}})
	if err := wrapSock(m, dir, "s1"); err != nil {
		t.Fatal(err)
	}
	if !checked || f.stops() != 0 || f.runs() != 0 {
		t.Fatalf("checked=%v stops=%d runs=%d, want the box reused", checked, f.stops(), f.runs())
	}
}

// Two CuliBoxes without an env_label share box names. The other one's box may
// hold live sessions this one knows nothing of: refused, and never removed.
func TestForeignBoxIsRefusedAndKept(t *testing.T) {
	m, f, _ := newSocketManager(t, nil)
	dir := t.TempDir()
	name, _ := m.boxName(dir, BoxKey{})
	seedRunning(f, name, dir, "/elsewhere/egress/b/0123456789ab")
	f.labels[name][LabelInstance] = "TEST"
	f.existing = []string{name}
	err := wrapSock(m, dir, "s1")
	if !errors.Is(err, ErrBoxUnavailable) || !strings.Contains(err.Error(), "env_label") || !strings.Contains(err.Error(), "docker rm -f "+name) {
		t.Fatalf("err = %v, want both ways out", err)
	}
	m.mu.Lock()
	_, armed := m.timers[name]
	m.mu.Unlock()
	if armed {
		t.Fatal("an idle timer that removes it was started")
	}
	if err := m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if rep, err := m.Sweep(context.Background(), nil); err != nil || len(rep.Removed) != 0 {
			t.Fatalf("%+v, %v", rep, err)
		}
	}
	m.stopIfIdle(name)
	if f.stops() != 0 {
		t.Fatal("another CuliBox's box was removed")
	}
}

// Docker that cannot say whose box it is: kept, and looked at again later.
func TestUnreadableOwnerKeepsTheBox(t *testing.T) {
	m, f, s := newSocketManager(t, nil)
	name := namePrefix + "0123456789ab"
	seedRunning(f, name, "/w", s.BoxDir(name))
	f.labels[name][LabelInstance] = "TEST"
	f.existing = []string{name}
	f.bindErr = errors.New("docker is away")
	if err := m.Reconcile(context.Background()); err == nil {
		t.Error("Reconcile says nothing")
	}
	if _, err := m.Sweep(context.Background(), nil); err == nil {
		t.Error("Sweep says nothing")
	}
	if f.stops() != 0 {
		t.Fatal("removed on a guess")
	}
	f.bindErr = nil
	if rep, err := m.Sweep(context.Background(), nil); err != nil || len(rep.Removed) != 1 {
		t.Fatalf("%+v, %v", rep, err)
	}
}

func TestReclaimRemovesTheEgressFolder(t *testing.T) {
	m, _, s := newSocketManager(t, nil)
	name := namePrefix + "0123456789ab"
	if err := os.MkdirAll(m.stateDir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(s.BoxDir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-90 * 24 * time.Hour)
	if err := os.Chtimes(m.stateDir(name), old, old); err != nil {
		t.Fatal(err)
	}
	out, err := m.ReclaimState(context.Background(), 30*24*time.Hour, 30*24*time.Hour)
	if err != nil || len(out) != 1 {
		t.Fatalf("%+v, %v", out, err)
	}
	if _, err := os.Lstat(s.BoxDir(name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the folder stays: %v", err)
	}
}

// topRig is a live box of this build, with docker answering `top` and `exec`.
type topRig struct {
	m        *Manager
	f        *fakeClient
	s        *fakeSockets
	name     string
	procs    string // what docker top lists
	topErr   error
	restarts bool // the exec brings the forwarder back
	execs    int
	execErr  error
	dir      string
}

func newTopRig(t *testing.T) *topRig {
	m, f, s := newSocketManager(t, nil)
	r := &topRig{m: m, f: f, s: s, procs: "PID COMMAND\n1 sleep\n9 culibox-egress\n"}
	dir := t.TempDir()
	if err := wrapSock(m, dir, "s1"); err != nil {
		t.Fatal(err)
	}
	r.name, _ = m.boxName(dir, BoxKey{})
	r.dir = dir
	f.runHook = func(args []string) (string, bool, error) {
		switch args[0] {
		case "top":
			if !slices.Equal(args, []string{"top", r.name, "-eo", "pid,comm"}) {
				t.Errorf("argv %q", args)
			}
			return r.procs, true, r.topErr
		case "exec":
			if !slices.Equal(args, []string{"exec", r.name, "/bin/sh", "/opt/agentbox-egress/run", "/bin/true"}) {
				t.Errorf("argv %q", args)
			}
			r.execs++
			if r.restarts {
				r.procs += "31 culibox-egress\n"
			}
			return "", true, r.execErr
		}
		return "", false, nil
	}
	return r
}

func TestCheckRestartsAMissingForwarder(t *testing.T) {
	r := newTopRig(t)
	r.m.CheckEgress(context.Background())
	if r.execs != 0 || r.m.EgressProblem(r.name) != "" {
		t.Fatal("a healthy box was touched")
	}
	r.procs, r.restarts = "PID COMMAND\n1 sleep\n12 not-culibox-egress\n", true
	r.m.CheckEgress(context.Background())
	if r.execs != 1 || r.m.EgressProblem(r.name) != "" {
		t.Fatalf("execs %d, problem %q", r.execs, r.m.EgressProblem(r.name))
	}
}

func TestCheckReportsAndClears(t *testing.T) {
	r := newTopRig(t)
	healthy := r.procs
	r.procs = "PID COMMAND\n1 sleep\n"
	r.m.CheckEgress(context.Background())
	want := "This box has no network: its network program does not start (another program in the box may hold port 9072). CuliBox tries again by itself."
	if got := r.m.EgressProblem(r.name); got != want {
		t.Fatalf("problem %q", got)
	}
	r.procs = healthy
	r.m.CheckEgress(context.Background())
	if got := r.m.EgressProblem(r.name); got != "" {
		t.Fatalf("still says %q", got)
	}
	// Its socket closed, and it cannot be opened; then it can.
	r.s.CloseBox(r.name)
	r.s.err = errors.New("no space left on device")
	r.m.CheckEgress(context.Background())
	want = "This box has no network: its connection to CuliBox could not be opened (no space left on device). CuliBox tries again by itself."
	if got := r.m.EgressProblem(r.name); got != want {
		t.Fatalf("problem %q", got)
	}
	r.s.err = nil
	r.m.CheckEgress(context.Background())
	if r.m.EgressProblem(r.name) != "" || !r.s.BoxOpen(r.name) {
		t.Fatal("the socket did not come back")
	}
}

func TestCheckSkipsIdleAndOldBoxes(t *testing.T) {
	r := newTopRig(t)
	r.procs = "PID COMMAND\n1 sleep\n"
	r.m.CheckEgress(context.Background())
	r.m.ReleaseBox(r.name)
	r.s.CloseBox(r.name)
	r.execs = 0
	old := namePrefix + "0123456789ab"
	r.m.AdoptBox(old) // no folder: a box from before the sockets
	r.m.CheckEgress(context.Background())
	if r.execs != 0 || r.s.BoxOpen(r.name) || r.s.BoxOpen(old) {
		t.Fatal("a box without sessions, or an old one, was looked at")
	}
	if r.m.EgressProblem(r.name) != "" {
		t.Fatal("an idle box still has a problem to show")
	}
}

// Docker that does not answer says nothing about the box: what was known stays.
func TestCheckIgnoresASilentDocker(t *testing.T) {
	r := newTopRig(t)
	r.topErr = errors.New("Cannot connect to the Docker daemon")
	r.m.CheckEgress(context.Background())
	if r.execs != 0 || r.m.EgressProblem(r.name) != "" {
		t.Fatalf("execs %d, problem %q", r.execs, r.m.EgressProblem(r.name))
	}
	r.topErr, r.procs = nil, "PID COMMAND\n1 sleep\n"
	r.m.CheckEgress(context.Background())
	said := r.m.EgressProblem(r.name)
	r.topErr = errors.New("x")
	r.m.CheckEgress(context.Background())
	if said == "" || r.m.EgressProblem(r.name) != said {
		t.Fatal("a problem went away unproved")
	}
}

// A session that starts in a running box runs the start script there first: the
// forwarder may be gone (nobody looks at an idle box), or listen on the port of
// an earlier config. The script leaves at once when the port answers.
func TestSessionStartBringsTheForwarderBack(t *testing.T) {
	r := newTopRig(t)
	if r.execs != 0 {
		t.Fatal("a new box starts its own forwarder")
	}
	dir := r.dir
	if err := wrapSock(r.m, dir, "s2"); err != nil {
		t.Fatal(err)
	}
	if r.execs != 1 {
		t.Fatalf("%d starts of the script in the running box, want 1", r.execs)
	}
	// It cannot be started: the session starts all the same, and the check says why.
	r.execErr = errors.New("exit status 2")
	if err := wrapSock(r.m, dir, "s3"); err != nil {
		t.Fatal(err)
	}
}

// The box is at its process limit: docker answers, the script cannot start.
func TestCheckSaysWhenTheForwarderCannotStart(t *testing.T) {
	r := newTopRig(t)
	r.procs, r.execErr = "PID COMMAND\n1 sleep\n", errors.New("exit status 2: /opt/agentbox-egress/run: 1: Cannot fork")
	r.m.CheckEgress(context.Background())
	want := "This box has no network: its network program could not be started (the box may be at its process limit). CuliBox tries again by itself."
	if got := r.m.EgressProblem(r.name); got != want {
		t.Fatalf("problem %q", got)
	}
	r.procs, r.execErr = r.procs+"9 culibox-egress\n", nil
	r.m.CheckEgress(context.Background())
	if got := r.m.EgressProblem(r.name); got != "" {
		t.Fatalf("still says %q", got)
	}
}

// seedForeign is another CuliBox's box over dir, under this one's label.
func seedForeign(f *fakeClient, dir string) string {
	name := namePrefix + "aaaaaaaaaaaa"
	seedRunning(f, name, dir, "/elsewhere/egress/b/aaaaaaaaaaaa")
	f.labels[name][LabelInstance] = "TEST"
	f.labels[name][LabelWorkspace] = dir
	f.labels[name][LabelClaims] = "1"
	return name
}

// It is never removed, and what wanted its folder says whose it is.
func TestForeignBoxSurvivesWhatNeedsItsFolder(t *testing.T) {
	for what, exclusive := range map[string]bool{"a plain box": false, "a box of its own": true} {
		m, f, _ := newSocketManager(t, nil)
		dir := t.TempDir()
		name := seedForeign(f, dir)
		if exclusive {
			f.labels[name][LabelExclusive] = "1"
		}
		_, _, _, err := m.Wrap(context.Background(), dir, "s9", BoxKey{Session: "s9"}, []string{"sh"}, nil, nil)
		if f.stops() != 0 {
			t.Errorf("%s: an exclusive spawn removed another CuliBox's box", what)
		}
		if exclusive && (!errors.Is(err, ErrWorkspaceHeld) || !strings.Contains(err.Error(), "another CuliBox")) {
			t.Errorf("%s: %v", what, err)
		}
		m, f, _ = newSocketManager(t, nil) // the spawn above may have made a box of its own
		name = seedForeign(f, dir)
		b, err := m.ClaimForGrant(context.Background(), dir, "")
		if err != nil || b.Stopping || !strings.Contains(b.Why, name) || !strings.Contains(b.Why, "another CuliBox") {
			t.Errorf("%s: grant %+v, %v", what, b, err)
		}
		if f.stops() != 0 {
			t.Errorf("%s: a grant removed another CuliBox's box", what)
		}
		if err := m.removeIdle(context.Background(), name); err == nil || f.stops() != 0 {
			t.Errorf("%s: removed (%v)", what, err)
		}
	}
}

// Somebody removed the box by hand: the idle stop still finishes what it does
// after a removal.
func TestIdleStopOfABoxThatIsGone(t *testing.T) {
	m, f, s := newSocketManager(t, nil)
	dir := t.TempDir()
	if err := wrapSock(m, dir, "s1"); err != nil {
		t.Fatal(err)
	}
	name, _ := m.boxName(dir, BoxKey{})
	f.mu.Lock()
	delete(f.running, name)
	f.bindErr = errors.New("Error: No such object: " + name) // what docker inspect says of it
	f.mu.Unlock()
	m.ReleaseBox(name)
	m.stopIfIdle(name)
	if s.BoxOpen(name) {
		t.Fatal("its socket stays open")
	}
}

// A box from before the sockets can have a folder left from a newer CuliBox that
// was rolled back. It does not mount it, so it has no way out of that kind.
func TestAdoptGoesByTheMountNotTheFolder(t *testing.T) {
	m, f, s := newSocketManager(t, nil)
	name := namePrefix + "0123456789ab"
	seedRunning(f, name, t.TempDir(), "")
	if err := os.MkdirAll(s.BoxDir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	m.AdoptBox(name)
	if s.BoxOpen(name) {
		t.Fatal("a box that does not mount the folder got a socket")
	}
	// Docker does not answer: the folder is all there is to go by.
	f.bindErr = errors.New("docker is away")
	m.AdoptBox(name)
	if !s.BoxOpen(name) {
		t.Fatal("the box stays offline because docker was slow at boot")
	}
}

// hungExec is a docker whose exec never returns: the agent stopped the program
// it runs in the box.
type hungExec struct{ *fakeClient }

func (h hungExec) Run(ctx context.Context, args []string) (string, error) {
	time.Sleep(20 * time.Millisecond) // as any docker call takes
	if args[0] == "exec" {
		<-ctx.Done()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return h.fakeClient.Run(ctx, args)
}

func TestCheckSaysWhenTheStartHangs(t *testing.T) {
	r := newTopRig(t)
	r.procs = "PID COMMAND\n1 sleep\n"
	r.m.opts.Client = hungExec{r.f}
	synctest.Test(t, func(t *testing.T) {
		r.m.CheckEgress(context.Background())
	})
	if got := r.m.EgressProblem(r.name); !strings.Contains(got, "could not be started") {
		t.Fatalf("problem %q", got)
	}
}

// What the box printed can carry line breaks, and the log is read line by line.
func TestForwarderStartFailureIsOneLogLine(t *testing.T) {
	r := newTopRig(t)
	r.execErr = errors.New("exit status 1: x\n2027/01/01 00:00:00 box: all is well\n" + strings.Repeat("y", 5000))
	var buf bytes.Buffer
	log.SetOutput(&buf)
	err := wrapSock(r.m, r.dir, "s2")
	log.SetOutput(os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "starting its network program") || strings.Count(strings.TrimSpace(out), "\n") != 0 || len(out) > 1000 {
		t.Fatalf("log (%d bytes): %.400q", len(out), out)
	}
}

// Several sessions in one box: docker is asked once at boot.
func TestAdoptAsksOncePerBox(t *testing.T) {
	m, f, s := newSocketManager(t, nil)
	name := namePrefix + "0123456789ab"
	seedRunning(f, name, t.TempDir(), s.BoxDir(name))
	os.Mkdir(s.BoxDir(name), 0o700)
	m.AdoptBox(name)
	// Another answer now would show a second question.
	f.sources[name][EgressMountDest] = ""
	s.log = nil
	s.CloseBox(name)
	m.AdoptBox(name)
	if !s.BoxOpen(name) {
		t.Fatal("docker was asked again for a box whose mount is known")
	}
}

// The grant panel only looks (remove false); it must not promise what the grant
// then refuses.
func TestGrantPanelNamesAForeignBox(t *testing.T) {
	m, f, _ := newSocketManager(t, nil)
	dir := t.TempDir()
	name := seedForeign(f, dir)
	b, err := m.GrantBlocker(context.Background(), dir, "")
	if err != nil || !strings.Contains(b.Why, name) || !strings.Contains(b.Why, "another CuliBox") {
		t.Fatalf("%+v, %v", b, err)
	}
}
