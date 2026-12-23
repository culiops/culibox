package session

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/culiops/culibox/internal/launcher"
)

var stT0 = time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

func at(sec int) time.Time { return stT0.Add(time.Duration(sec) * time.Second) }

// spawned is a session this process started at stT0.
func spawned() *Session { return &Session{Created: stT0, lastActivityAt: stT0} }

func restoredSession() *Session {
	s := spawned()
	s.restored = true
	s.settleUntil = at(30)
	return s
}

type stStep struct {
	sec   int
	word  string
	void  bool
	act   int // lastActivityAt before the observation, 0 = unchanged
	work  int // workStart before the observation, 0 = unchanged
	want  int // expected time in seconds after stT0; -1 = unknown
	label string
}

func runStamps(t *testing.T, s *Session, steps []stStep) {
	t.Helper()
	for _, st := range steps {
		if st.act != 0 {
			s.lastActivityAt = at(st.act)
		}
		if st.work != 0 {
			s.workStart = at(st.work)
		}
		got := s.stampState(st.word, st.void, at(st.sec), at(st.sec))
		var want time.Time
		if st.want >= 0 {
			want = at(st.want)
		}
		if !got.Equal(want) {
			t.Fatalf("%s (t=%d %s): got %v, want %v", st.label, st.sec, st.word, got, want)
		}
	}
}

func TestStateStampRules(t *testing.T) {
	cases := []struct {
		name  string
		s     *Session
		steps []stStep
	}{
		{"first sight of a spawned session is its start; same word keeps it", spawned(), []stStep{
			{sec: 5, word: "idle", want: 0},
			{sec: 500, word: "idle", act: 400, want: 0},
		}},
		{"a change takes the last activity, working takes the work start", spawned(), []stStep{
			{sec: 5, word: "idle", want: 0},
			{sec: 100, word: "working", void: true, act: 99, work: 92, want: 92},
			{sec: 130, word: "done", act: 118, want: 118},
		}},
		{"a change is clamped between the last observation and now", spawned(), []stStep{
			{sec: 50, word: "idle", want: 0},
			{sec: 60, word: "working", void: true, work: 10, want: 50},
			{sec: 70, word: "block", act: 900, want: 70},
		}},
		{"a covered finished turn keeps its time", spawned(), []stStep{
			{sec: 5, word: "working", void: true, want: 0},
			{sec: 40, word: "done", act: 30, want: 30},
			{sec: 100, word: "block", act: 95, want: 95},
			{sec: 200, word: "done", act: 190, want: 30},
		}},
		{"work after done moves it", spawned(), []stStep{
			{sec: 40, word: "done", want: 0},
			{sec: 60, word: "working", void: true, work: 55, want: 55},
			{sec: 90, word: "done", act: 80, want: 80},
		}},
		{"a background task or an ask voids the finished time", spawned(), []stStep{
			{sec: 40, word: "done", want: 0},
			{sec: 60, word: "block", void: true, act: 55, want: 55},
			{sec: 90, word: "done", act: 80, want: 80},
			{sec: 100, word: "background", void: true, act: 95, want: 95},
			{sec: 120, word: "done", act: 110, want: 110},
		}},
		{"work hidden under an unchanged block voids the finished time", spawned(), []stStep{
			{sec: 40, word: "done", want: 0},
			{sec: 60, word: "block", act: 55, want: 55},
			{sec: 70, word: "block", void: true, want: 55},
			{sec: 90, word: "done", act: 80, want: 80},
		}},
		{"restored: unknown until a change after the settle time", restoredSession(), []stStep{
			{sec: 1, word: "idle", want: -1},
			{sec: 5, word: "working", void: true, act: 4, work: 4, want: -1},
			{sec: 20, word: "done", act: 6, want: -1},
			{sec: 100, word: "done", act: 90, want: -1},
			{sec: 110, word: "block", act: 105, want: 105},
			// the finished turn's time is unknown, and stays unknown when uncovered
			{sec: 120, word: "done", act: 115, want: -1},
			{sec: 130, word: "working", void: true, work: 125, want: 125},
			{sec: 150, word: "done", act: 140, want: 140},
		}},
		{"restored: first sight after the settle time is still unknown", restoredSession(), []stStep{
			{sec: 300, word: "done", want: -1},
			{sec: 310, word: "done", want: -1},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { runStamps(t, tc.s, tc.steps) })
	}
}

func TestStateStampExited(t *testing.T) {
	s := spawned()
	s.exitAt = at(20)
	runStamps(t, s, []stStep{{sec: 100, word: "exited", want: 20}})

	s = restoredSession() // ended_at on disk: known, even inside the settle time
	s.exitAt = at(-3600)
	got := s.stampState("exited", false, at(1), at(1))
	if !got.Equal(at(-3600)) {
		t.Fatalf("restored with a recorded end: got %v", got)
	}

	s = restoredSession()
	s.exitAt, s.exitGuessed = at(0), true
	runStamps(t, s, []stStep{{sec: 100, word: "exited", want: -1}, {sec: 200, word: "exited", want: -1}})
}

// A List that started before the latest stamp may carry an older reading: it
// must neither move a time back nor undo a transition.
func TestStateStampStaleListIsIgnored(t *testing.T) {
	s := spawned()
	s.stampState("working", true, at(10), at(10))
	s.lastActivityAt = at(18)
	s.stampState("done", false, at(21), at(22))
	if got := s.stampState("working", true, at(20), at(23)); !got.IsZero() {
		t.Fatalf("stale other word got a time: %v", got)
	}
	if got := s.stampState("done", false, at(20), at(24)); !got.Equal(at(18)) {
		t.Fatalf("stale same word: got %v", got)
	}
	s.lastActivityAt = at(40)
	if got := s.stampState("done", false, at(50), at(50)); !got.Equal(at(18)) {
		t.Fatalf("after the stale call: got %v, want %v", got, at(18))
	}
}

func TestStateWordAndVoid(t *testing.T) {
	for _, tc := range []struct {
		in   Info
		word string
		void bool
	}{
		{Info{Exited: true, Activity: "done"}, "exited", false},
		{Info{Activity: "waiting", Need: "turn", Attention: "done"}, "done", false},
		{Info{Activity: "waiting", Need: "turn", Attention: "background"}, "background", true},
		{Info{Activity: "waiting", Need: "ask", Attention: "block"}, "block", true},
		{Info{Activity: "waiting", Need: "store_locked", Attention: "block"}, "block", false},
		{Info{Activity: "working", Need: "sso", Attention: "block"}, "block", true},
		{Info{Activity: "working"}, "working", true},
		{Info{Activity: "idle"}, "idle", false},
	} {
		if got := stateWord(tc.in); got != tc.word {
			t.Errorf("stateWord(%+v) = %q, want %q", tc.in, got, tc.word)
		}
		if got := voidsDone(tc.in); got != tc.void {
			t.Errorf("voidsDone(%+v) = %v, want %v", tc.in, got, tc.void)
		}
	}
}

func TestStateWorkStartNeedsAQuietGap(t *testing.T) {
	s := spawned()
	s.noteOutput(at(5))
	if !s.workStart.IsZero() {
		t.Fatalf("workStart set without a gap: %v", s.workStart)
	}
	s.noteOutput(at(15))
	s.noteOutput(at(16))
	if !s.workStart.Equal(at(15)) {
		t.Fatalf("workStart = %v, want %v", s.workStart, at(15))
	}
	s.activityMutedUntil = at(100)
	s.noteOutput(at(50)) // our own repaint
	if !s.workStart.Equal(at(15)) {
		t.Fatalf("muted output moved workStart: %v", s.workStart)
	}
}

// stateHandSession puts a PTY-less agent session in m, for the fake clock.
func stateHandSession(m *Manager) *Session {
	now := time.Now()
	s := &Session{ID: "a-1", Agent: "a", Created: now, lastActivityAt: now,
		rb: newRing(64), status: statusLive, agentKind: true, submitted: true}
	m.mu.Lock()
	m.sessions[s.ID] = s
	m.mu.Unlock()
	return s
}

func output(s *Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noteOutput(time.Now())
}

func listedSince(t *testing.T, m *Manager) (Info, time.Time) {
	t.Helper()
	l := m.List()
	if len(l) != 1 || l[0].StateSince == nil {
		t.Fatalf("list = %+v, want one session with state_since", l)
	}
	return l[0], *l[0].StateSince
}

func TestWatchStatesSeesTwoFinishes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(launcher.New(nil, nil, nil), nil, 64, time.Minute)
		s := stateHandSession(m)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go m.WatchStates(ctx, 10*time.Second)

		time.Sleep(25 * time.Second) // first finish: quiet since the start
		synctest.Wait()
		output(s) // a second turn, over before any browser looks
		second := time.Now()
		time.Sleep(60 * time.Second)
		synctest.Wait()

		in, since := listedSince(t, m)
		// Timed from the second turn's end, not from the first finish or the start.
		if in.Activity != "waiting" || since.Before(second) || since.After(second.Add(idleThreshold)) {
			t.Fatalf("activity %q since %v, want waiting since about %v", in.Activity, since, second)
		}
	})
}

func TestWatchStatesSkipsAfterAListAndStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(launcher.New(nil, nil, nil), nil, 64, time.Minute)
		s := stateHandSession(m)
		seen := func() time.Time {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.stateSeenAt
		}
		m.List()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { m.WatchStates(ctx, 10*time.Second); close(done) }()

		for range 4 { // a browser polling faster than the beat
			time.Sleep(8 * time.Second)
			synctest.Wait()
			polled := time.Now().Add(-8 * time.Second)
			if got := seen(); !got.Equal(polled) {
				t.Fatalf("the watch listed at %v although a poll ran at %v", got, polled)
			}
			m.List()
		}
		last := time.Now()
		time.Sleep(25 * time.Second) // no browser: one beat every 10 s
		synctest.Wait()
		if got, want := seen(), last.Add(20*time.Second); !got.Equal(want) {
			t.Fatalf("last beat at %v, want %v", got, want)
		}
		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("WatchStates did not stop with its context")
		}
	})
}

func TestListStateSinceOfRestoredSessions(t *testing.T) {
	dir := t.TempDir()
	be := newFakeBackend()
	be.alive["bash-1"] = true
	be.list = []string{"bash-1"}
	m := NewManager(launcher.New(nil, nil, nil), be, 1<<16, time.Minute)
	if err := m.SetSidecarPath(filepath.Join(t.TempDir(), "sessions.json")); err != nil {
		t.Fatal(err)
	}
	ended := time.Now().Add(-time.Hour).Round(0)
	born := time.Now().Add(-2 * time.Hour)
	m.sidecar.put("bash-1", sessionMeta{Agent: "bash", Cwd: dir, Created: born})
	m.sidecar.put("bash-2", sessionMeta{Agent: "bash", Cwd: dir, Created: born, EndedAt: &ended})
	m.sidecar.put("bash-3", sessionMeta{Agent: "bash", Cwd: dir, Created: born})                    // neither ended nor stopped
	m.sidecar.put("bash-4", sessionMeta{Agent: "bash", Cwd: dir, Created: born, StoppedAt: &ended}) // found stopped by an earlier boot
	before := time.Now()
	if err := m.Reconcile(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill("bash-1") })

	list := func() map[string]Info {
		out := map[string]Info{}
		for _, in := range m.List() {
			out[in.ID] = in
		}
		return out
	}
	l := list()
	if got := l["bash-2"].StateSince; got == nil || !got.Equal(ended) {
		t.Fatalf("ended row: state_since = %v, want %v", got, ended)
	}
	for _, id := range []string{"bash-1", "bash-3", "bash-4"} {
		if got := l[id].StateSince; got != nil {
			t.Fatalf("%s: state_since = %v, want none", id, got)
		}
		b, err := json.Marshal(l[id])
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "state_since") {
			t.Fatalf("%s: unknown state_since is on the wire: %s", id, b)
		}
	}
	if b, _ := json.Marshal(l["bash-2"]); !strings.Contains(string(b), `"state_since":"`) {
		t.Fatalf("ended row's wire shape: %s", b)
	}

	s, ok := m.Get("bash-1")
	if !ok {
		t.Fatal("bash-1 was not reattached")
	}
	s.mu.Lock()
	settle := s.settleUntil
	s.mu.Unlock()
	if settle.Before(before.Add(30*time.Second)) || settle.After(time.Now().Add(30*time.Second)) {
		t.Fatalf("settleUntil = %v, want reattach + 30 s", settle)
	}
	quietFor := func(d time.Duration) {
		s.mu.Lock()
		s.lastActivityAt = time.Now().Add(-d)
		s.mu.Unlock()
	}
	for _, d := range []time.Duration{0, time.Minute} { // a repaint: working, then quiet
		quietFor(d)
		if got := list()["bash-1"].StateSince; got != nil {
			t.Fatalf("inside the settle time (quiet %v): state_since = %v", d, got)
		}
	}
	s.mu.Lock()
	s.settleUntil = time.Now()
	s.mu.Unlock()
	quietFor(0) // a real change
	if in := list()["bash-1"]; in.Activity != "working" || in.StateSince == nil {
		t.Fatalf("after a real change: activity %q state_since %v", in.Activity, in.StateSince)
	}
}
