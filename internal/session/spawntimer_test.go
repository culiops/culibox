package session

import (
	"errors"
	"log"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// fakeClock is a clock a test moves by hand: no sleeps.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time         { return c.t }
func (c *fakeClock) add(d time.Duration)    { c.t = c.t.Add(d) }
func newTestTimer(c *fakeClock) *spawnTimer { return newSpawnTimer(c.now) }

func TestSpawnTimerLineListsPhasesInRunOrder(t *testing.T) {
	c := &fakeClock{t: time.Unix(1000, 0)}
	st := newTestTimer(c)
	st.setID("claude-3")
	st.setProfile("work")
	st.setRuntime("box")
	for _, p := range []struct {
		name string
		d    time.Duration
	}{
		{"box-prepare", 100 * time.Millisecond},
		{"clone-prepare", 20 * time.Millisecond},
		{"clone-refresh", 1450 * time.Millisecond},
		{"bundle", 40 * time.Millisecond},
		{"egress", 70 * time.Millisecond},
		{"box", 550 * time.Millisecond},
		{"start", 180 * time.Millisecond},
	} {
		stop := st.mark(p.name)
		c.add(p.d)
		stop()
	}
	want := `session claude-3 (profile "work", box): spawn took 2.41s: box-prepare=0.10s clone-prepare=0.02s clone-refresh=1.45s bundle=0.04s egress=0.07s box=0.55s start=0.18s`
	if got := st.line(nil); got != want {
		t.Fatalf("line:\n got %q\nwant %q", got, want)
	}
}

func TestSpawnTimerTimeOutsidePhasesCountsInTotalOnly(t *testing.T) {
	c := &fakeClock{t: time.Unix(1000, 0)}
	st := newTestTimer(c)
	c.add(500 * time.Millisecond) // checks before any phase
	stop := st.mark("start")
	c.add(250 * time.Millisecond)
	stop()
	c.add(250 * time.Millisecond) // after the last phase
	want := "session - (profile -, -): spawn took 1.00s: start=0.25s"
	if got := st.line(nil); got != want {
		t.Fatalf("line:\n got %q\nwant %q", got, want)
	}
}

func TestSpawnTimerSumsARepeatedPhase(t *testing.T) {
	c := &fakeClock{t: time.Unix(1000, 0)}
	st := newTestTimer(c)
	for _, name := range []string{"bundle", "egress", "bundle"} {
		stop := st.mark(name)
		c.add(100 * time.Millisecond)
		stop()
	}
	want := "session - (profile -, -): spawn took 0.30s: bundle=0.20s egress=0.10s"
	if got := st.line(nil); got != want {
		t.Fatalf("line:\n got %q\nwant %q", got, want)
	}
}

func TestSpawnTimerFailedNamesTheLastPhaseStarted(t *testing.T) {
	c := &fakeClock{t: time.Unix(1000, 0)}
	st := newTestTimer(c)
	st.setID("claude-1")
	st.setProfile("p")
	st.setRuntime("box")
	stop := st.mark("box-prepare")
	c.add(100 * time.Millisecond)
	stop()
	stop = st.mark("bundle")
	c.add(2310 * time.Millisecond)
	stop()
	want := `session claude-1 (profile "p", box): spawn failed after bundle in 2.41s: box-prepare=0.10s bundle=2.31s`
	if got := st.line(errors.New("boom")); got != want {
		t.Fatalf("line:\n got %q\nwant %q", got, want)
	}
}

func TestSpawnTimerFailedBeforeAnyPhase(t *testing.T) {
	c := &fakeClock{t: time.Unix(1000, 0)}
	st := newTestTimer(c)
	st.setProfile("p")
	c.add(30 * time.Millisecond)
	want := `session - (profile "p", -): spawn failed before any phase in 0.03s`
	if got := st.line(errors.New("refused")); got != want {
		t.Fatalf("line:\n got %q\nwant %q", got, want)
	}
}

func TestSpawnTimerStopTwiceCountsOnce(t *testing.T) {
	c := &fakeClock{t: time.Unix(1000, 0)}
	st := newTestTimer(c)
	stop := st.mark("start")
	c.add(100 * time.Millisecond)
	stop()
	c.add(100 * time.Millisecond)
	stop()
	want := "session - (profile -, -): spawn took 0.20s: start=0.10s"
	if got := st.line(nil); got != want {
		t.Fatalf("line:\n got %q\nwant %q", got, want)
	}
}

// timingLine returns the one "spawn took/failed" line in the log.
func timingLine(t *testing.T, logged string) string {
	t.Helper()
	var found []string
	for _, l := range strings.Split(logged, "\n") {
		if strings.Contains(l, ": spawn took ") || strings.Contains(l, ": spawn failed ") {
			found = append(found, l)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want exactly one spawn timing line, got %d in %q", len(found), logged)
	}
	return found[0]
}

func TestSpawnLogsTimingForAHostSpawn(t *testing.T) {
	buf := captureLog(t) // from ownlogin_test.go; it restores the flags
	log.SetFlags(0)
	m := NewManager(tieredLauncher{argv: []string{"sh", "-c", "sleep 30"}, runtime: config.RuntimeHost}, nil, 1<<16, time.Minute)
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: t.TempDir(), Runtime: config.RuntimeHost})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	got := timingLine(t, buf.String())
	re := regexp.MustCompile(`^session ` + regexp.QuoteMeta(s.ID) + ` \(profile "claude", host\): spawn took \d+\.\d\ds: start=\d+\.\d\ds$`)
	if !re.MatchString(got) {
		t.Fatalf("timing line = %q", got)
	}
}

func TestSpawnLogsTimingForARefusedSpawn(t *testing.T) {
	buf := captureLog(t) // from ownlogin_test.go; it restores the flags
	log.SetFlags(0)
	m := NewManager(failingAcctLauncher{
		tieredLauncher: tieredLauncher{argv: []string{"sh", "-c", "sleep 30"}, runtime: config.RuntimeBox},
		err:            launcher.ErrCodexAccount,
	}, nil, 1<<16, time.Minute)
	m.SetBoxes(&fakeBoxes{})
	if _, err := m.Spawn(launcher.SpawnSpec{Agent: "claude", Runtime: config.RuntimeBox}); err == nil {
		t.Fatal("want a refusal")
	}
	got := timingLine(t, buf.String())
	re := regexp.MustCompile(`^session - \(profile "claude", box\): spawn failed before any phase in \d+\.\d\ds$`)
	if !re.MatchString(got) {
		t.Fatalf("timing line = %q", got)
	}
}

func TestSpawnLogsTimingForABoxSpawnThatFailsInWrap(t *testing.T) {
	buf := captureLog(t) // from ownlogin_test.go; it restores the flags
	log.SetFlags(0)
	m := NewManager(tieredLauncher{argv: []string{"sh", "-c", "sleep 30"}, runtime: config.RuntimeBox}, nil, 1<<16, time.Minute)
	m.SetBoxes(&fakeBoxes{wrapErr: box.ErrBoxUnavailable})
	if _, err := m.Spawn(launcher.SpawnSpec{Agent: "claude", Cwd: t.TempDir(), Runtime: config.RuntimeBox}); err == nil {
		t.Fatal("want the Wrap failure")
	}
	got := timingLine(t, buf.String())
	re := regexp.MustCompile(`^session claude-\d+ \(profile "claude", box\): spawn failed after box in \d+\.\d\ds: box-prepare=\d+\.\d\ds( bundle=\d+\.\d\ds)?( egress=\d+\.\d\ds)? box=\d+\.\d\ds$`)
	if !re.MatchString(got) {
		t.Fatalf("timing line = %q", got)
	}
}

func TestSpawnTimerQuotesTheProfile(t *testing.T) {
	c := &fakeClock{t: time.Unix(1000, 0)}
	st := newTestTimer(c)
	st.setProfile("x\nsession 9 (profile y, box): spawn took 0.00s")
	got := st.line(errors.New("refused"))
	if strings.Contains(got, "\n") {
		t.Fatalf("a newline in the profile reached the log line: %q", got)
	}
	want := `session - (profile "x\nsession 9 (profile y, box): spawn took 0.00s", -): spawn failed before any phase in 0.00s`
	if got != want {
		t.Fatalf("line:\n got %q\nwant %q", got, want)
	}
}

func TestSpawnLogsTimingOfAHostSpawnsReturn(t *testing.T) {
	buf := captureLog(t) // from ownlogin_test.go; it restores the flags
	log.SetFlags(0)
	l := cloneLauncher{tieredLauncher: tieredLauncher{argv: []string{"sh", "-c", "sleep 30"}, runtime: config.RuntimeHost}}
	hooks := &fakeCloneHooks{repoSums: []ReturnSummary{{Trigger: ReturnOnHost, Profile: "p"}}}
	m, _ := cloneManager(t, l, hooks)
	s, err := m.Spawn(launcher.SpawnSpec{Agent: "plain", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Kill(s.ID) })
	got := timingLine(t, buf.String())
	re := regexp.MustCompile(`^session ` + regexp.QuoteMeta(s.ID) + ` \(profile "plain", host\): spawn took \d+\.\d\ds: host-return=\d+\.\d\ds start=\d+\.\d\ds$`)
	if !re.MatchString(got) {
		t.Fatalf("timing line = %q", got)
	}
}
