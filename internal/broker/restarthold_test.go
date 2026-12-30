package broker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"
)

var t0Restart = time.Unix(1_800_000_000, 0)

// restartRun is one run of CuliBox after another over the same data folder.
type restartRun struct {
	t   *testing.T
	dir string
	a   *Audit
}

func newRestartRun(t *testing.T) *restartRun {
	t.Helper()
	r := &restartRun{t: t, dir: t.TempDir()}
	r.open()
	t.Cleanup(func() { r.a.Close() })
	return r
}

func (r *restartRun) path() string { return filepath.Join(r.dir, "audit.db") }
func (r *restartRun) mark() string { return filepath.Join(r.dir, "audit.mark") }

func (r *restartRun) open() {
	r.t.Helper()
	a, err := OpenAudit(r.path())
	if err != nil {
		r.t.Fatal(err)
	}
	r.a = a
}

// start is what the daemon does when it starts: the question, then the rows
// that close what was open.
func (r *restartRun) start(now time.Time) (bool, string) {
	r.t.Helper()
	clear, why := r.a.RestartClear(now)
	if clear != (why == "") {
		r.t.Fatalf("clear=%v with why %q", clear, why)
	}
	if _, err := r.a.EndOpenWindows(now); err != nil {
		r.t.Logf("EndOpenWindows: %v", err)
	}
	return clear, why
}

func (r *restartRun) wantHeld(now time.Time, word string) {
	r.t.Helper()
	if clear, why := r.start(now); clear || !strings.Contains(why, word) {
		r.t.Fatalf("clear=%v why=%q, want it held for %q", clear, why, word)
	}
}

func (r *restartRun) wantClear(now time.Time) {
	r.t.Helper()
	if clear, why := r.start(now); !clear {
		r.t.Fatalf("held (%s), want it clear", why)
	}
}

// known is a run that has started before, long enough ago for its own first hold
// to be over: the record of what follows counts.
func known(t *testing.T) *restartRun {
	t.Helper()
	r := newRestartRun(t)
	r.wantHeld(t0Restart.Add(-24*time.Hour), "no mark")
	return r
}

func (r *restartRun) reopen() {
	r.t.Helper()
	if err := r.a.Close(); err != nil {
		r.t.Fatal(err)
	}
	r.open()
}

func (r *restartRun) minted(at, exp time.Time, elevated bool) {
	r.t.Helper()
	if err := r.a.Record(Row{Time: at, SessionID: "s1", RoleARN: "arn:aws:iam::123456789012:role/w", Expires: exp, Outcome: OutcomeMinted, Elevated: elevated}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *restartRun) window(action Action, at, until time.Time) {
	r.t.Helper()
	if err := r.a.RecordApproval(grantRow("s1", action, at, until)); err != nil {
		r.t.Fatal(err)
	}
}

func TestRestartClearAsksTheRecord(t *testing.T) {
	now := t0Restart
	for _, tc := range []struct {
		name string
		run  func(r *restartRun)
		want string // "" = clear
	}{
		{"nothing was ever granted", func(*restartRun) {}, ""},
		{"a window open at the restart", func(r *restartRun) {
			r.window(ActionGranted, now.Add(-20*time.Minute), now.Add(40*time.Minute))
		}, "window"},
		{"an extended one", func(r *restartRun) {
			r.window(ActionGranted, now.Add(-50*time.Minute), now.Add(-10*time.Minute))
			r.window(ActionExtended, now.Add(-15*time.Minute), now.Add(15*time.Minute))
		}, "window"},
		{"one that ended less than the clock margin ago", func(r *restartRun) {
			r.window(ActionGranted, now.Add(-30*time.Minute), now.Add(-30*time.Second))
		}, "window"},
		{"one that ran out while CuliBox was down", func(r *restartRun) {
			r.window(ActionGranted, now.Add(-60*time.Minute), now.Add(-10*time.Minute))
		}, ""},
		{"dropped, and nothing was handed out", func(r *restartRun) {
			r.window(ActionGranted, now.Add(-20*time.Minute), now.Add(40*time.Minute))
			r.window(ActionDropped, now.Add(-19*time.Minute), now.Add(40*time.Minute))
		}, ""},
		{"dropped, and granted again", func(r *restartRun) {
			r.window(ActionGranted, now.Add(-20*time.Minute), now.Add(40*time.Minute))
			r.window(ActionDropped, now.Add(-19*time.Minute), now.Add(40*time.Minute))
			r.window(ActionGranted, now.Add(-18*time.Minute), now.Add(20*time.Minute))
		}, "window"},
		{"a refused row after the window hides nothing", func(r *restartRun) {
			r.window(ActionGranted, now.Add(-20*time.Minute), now.Add(40*time.Minute))
			r.window(ActionRefused, now.Add(-10*time.Minute), time.Time{})
		}, "window"},
		{"dropped, a credential of it still valid", func(r *restartRun) {
			r.window(ActionGranted, now.Add(-20*time.Minute), now.Add(40*time.Minute))
			r.minted(now.Add(-10*time.Minute), now.Add(5*time.Minute), true)
			r.window(ActionDropped, now.Add(-9*time.Minute), now.Add(40*time.Minute))
		}, "credential"},
		{"a credential that ended less than the clock margin ago", func(r *restartRun) {
			r.minted(now.Add(-40*time.Minute), now.Add(-30*time.Second), true)
		}, "credential"},
		{"a credential of a clock that ran behind AWS's", func(r *restartRun) {
			r.minted(now.Add(-30*24*time.Hour), now.Add(5*time.Minute), true)
		}, "credential"},
		{"a credential of a clock that runs ahead of AWS's", func(r *restartRun) {
			r.minted(now.Add(-10*time.Minute), now.Add(-5*time.Minute), true)
		}, "credential"},
		{"a credential that has expired", func(r *restartRun) {
			r.minted(now.Add(-40*time.Minute), now.Add(-25*time.Minute), true)
		}, ""},
		{"a credential of the base role", func(r *restartRun) {
			r.minted(now.Add(-time.Minute), now.Add(14*time.Minute), false)
		}, ""},
		{"a write credential that was not made", func(r *restartRun) {
			if err := r.a.Record(Row{Time: now.Add(-time.Minute), SessionID: "s1", Outcome: OutcomeSTSError, Elevated: true}); err != nil {
				r.t.Fatal(err)
			}
		}, ""},
		{"a write credential under an outcome of a later build", func(r *restartRun) {
			if err := r.a.Record(Row{Time: now.Add(-time.Minute), SessionID: "s1", Outcome: "minted_v2", Elevated: true, Expires: now.Add(14 * time.Minute)}); err != nil {
				r.t.Fatal(err)
			}
		}, "credential"},
		{"a credential row from after now", func(r *restartRun) {
			r.minted(now.Add(time.Hour), now.Add(2*time.Hour), false)
		}, "after now"},
		{"an approval row from after now", func(r *restartRun) {
			r.window(ActionDropped, now.Add(time.Hour), now.Add(2*time.Hour))
		}, "after now"},
		{"the store cannot be read", func(r *restartRun) { r.a.Close() }, "read"},
		{"a table is gone", func(r *restartRun) {
			if _, err := r.a.db.Exec(`DROP TABLE credential_audit`); err != nil {
				r.t.Fatal(err)
			}
		}, "read"},
		{"the file with the mark is gone", func(r *restartRun) {
			if err := os.Remove(r.mark()); err != nil {
				r.t.Fatal(err)
			}
		}, "no mark"},
		{"the file with the mark is empty", func(r *restartRun) { writeMark(r, "") }, "no mark"},
		{"the marks differ", func(r *restartRun) { writeMark(r, strings.Repeat("ab", 16)) }, "mark"},
		{"both marks are empty", func(r *restartRun) {
			writeMark(r, "")
			if _, err := r.a.db.Exec(`UPDATE start_mark SET mark = ''`); err != nil {
				r.t.Fatal(err)
			}
		}, "no mark"},
		{"the mark's file is a link", func(r *restartRun) {
			real := filepath.Join(r.dir, "elsewhere")
			b, _ := os.ReadFile(r.mark())
			if err := os.WriteFile(real, b, 0o600); err != nil {
				r.t.Fatal(err)
			}
			_ = os.Remove(r.mark())
			if err := os.Symlink(real, r.mark()); err != nil {
				r.t.Fatal(err)
			}
		}, "mark"},
		{"the store was replaced by an empty one", func(r *restartRun) {
			r.a.Close()
			for _, s := range []string{"", "-wal", "-shm"} {
				_ = os.Remove(r.path() + s)
			}
			r.open()
		}, "no mark"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := known(t)
			r.wantClear(now.Add(-12 * time.Hour)) // the run before this one
			tc.run(r)
			if tc.want == "" {
				r.wantClear(now)
				return
			}
			r.wantHeld(now, tc.want)
		})
	}
}

func writeMark(r *restartRun, s string) {
	r.t.Helper()
	if err := os.WriteFile(r.mark(), []byte(s), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// The copy of an earlier run says nothing of what this one gave.
func TestRestartClearSeesAnOlderCopyOfTheStore(t *testing.T) {
	r := known(t)
	r.wantClear(t0Restart.Add(-12 * time.Hour))
	if _, err := r.a.db.Exec(`VACUUM INTO ?`, filepath.Join(r.dir, "copy.db")); err != nil {
		t.Fatal(err)
	}
	r.reopen()
	r.wantClear(t0Restart.Add(-6 * time.Hour))
	r.window(ActionGranted, t0Restart.Add(-20*time.Minute), t0Restart.Add(40*time.Minute))
	r.a.Close()
	for _, s := range []string{"-wal", "-shm"} {
		_ = os.Remove(r.path() + s)
	}
	if err := os.Rename(filepath.Join(r.dir, "copy.db"), r.path()); err != nil {
		t.Fatal(err)
	}
	r.open()
	r.wantHeld(t0Restart, "mark")
}

// A start that holds writes new marks and closes the open windows, so the next
// one, minutes later, would find nothing: it is told how long the hold is.
func TestRestartClearHoldsAgainForASecondRestartSoonAfter(t *testing.T) {
	now := t0Restart
	r := known(t)
	r.wantClear(now.Add(-12 * time.Hour))
	if err := os.Remove(r.mark()); err != nil {
		t.Fatal(err)
	}
	r.wantHeld(now, "no mark")
	r.reopen()
	r.wantHeld(now.Add(5*time.Minute), "earlier restart")
	r.reopen()
	// Counted from the first of them: a third restart does not make it longer.
	r.wantHeld(now.Add(minElevatedRemaining-time.Second), "earlier restart")
	r.reopen()
	r.wantClear(now.Add(minElevatedRemaining + time.Second))
}

// A clock that was years ahead at one start must not hold every later one.
func TestRestartClearHoldsNoLongerThanOneHoldForAClockSetBack(t *testing.T) {
	now := t0Restart
	r := newRestartRun(t)
	r.wantHeld(now.Add(10*365*24*time.Hour), "no mark")
	r.reopen()
	r.wantHeld(now, "earlier restart")
	r.reopen()
	r.wantClear(now.Add(minElevatedRemaining + time.Second))
}

// Marks that cannot be renewed must not vouch for the next run.
func TestRestartClearWithoutANewMark(t *testing.T) {
	now := t0Restart
	t.Run("the store refuses the write", func(t *testing.T) {
		r := known(t)
		if _, err := r.a.db.Exec(`CREATE TRIGGER no_mark BEFORE INSERT ON start_mark BEGIN SELECT RAISE(ABORT, 'full'); END`); err != nil {
			t.Fatal(err)
		}
		r.wantHeld(now, "written")
		if _, err := os.Lstat(r.mark()); !os.IsNotExist(err) {
			t.Fatalf("the old mark is still there: %v", err)
		}
		if _, err := r.a.db.Exec(`DROP TRIGGER no_mark`); err != nil {
			t.Fatal(err)
		}
		r.reopen()
		r.wantHeld(now.Add(time.Hour), "no mark")
		r.reopen()
		r.wantClear(now.Add(2 * time.Hour))
	})
	t.Run("the file cannot be written", func(t *testing.T) {
		r := known(t)
		if err := os.Remove(r.mark()); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(r.mark(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r.mark(), "x"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		r.wantHeld(now, "mark")
		r.reopen()
		r.wantHeld(now.Add(time.Hour), "mark")
	})
}

func TestRestartMarkIsPrivateAndNew(t *testing.T) {
	r := known(t)
	fi, err := os.Lstat(r.mark())
	if err != nil || fi.Mode() != 0o600 {
		t.Fatalf("%v %v", fi, err)
	}
	one, _ := os.ReadFile(r.mark())
	r.wantClear(t0Restart)
	two, _ := os.ReadFile(r.mark())
	if len(strings.TrimSpace(string(one))) < 32 || string(one) == string(two) {
		t.Fatalf("marks %q then %q", one, two)
	}
}

// What the next start is judged from is on the disk before the write credential
// leaves, or the window stands: a power cut must not take it back.
func TestWhatARestartIsJudgedFromIsWrittenThrough(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.db.SetMaxOpenConns(1) // so the pragmas read below are those of the connection that wrote
	if _, err := a.db.Exec(`CREATE TABLE seen (what TEXT, sync INTEGER, full INTEGER);
		CREATE TRIGGER c AFTER INSERT ON credential_audit BEGIN INSERT INTO seen SELECT NEW.outcome || NEW.elevated, (SELECT synchronous FROM pragma_synchronous), (SELECT fullfsync FROM pragma_fullfsync); END;
		CREATE TRIGGER w AFTER INSERT ON approval_audit BEGIN INSERT INTO seen SELECT NEW.action, (SELECT synchronous FROM pragma_synchronous), (SELECT fullfsync FROM pragma_fullfsync); END`); err != nil {
		t.Fatal(err)
	}
	const normal, full = 1, 2
	now := t0Restart
	for _, tc := range []struct {
		what  string
		write func() error
		want  int
	}{
		{"minted1", func() error { return a.Record(Row{Time: now, SessionID: "s", Outcome: OutcomeMinted, Elevated: true}) }, full},
		{"minted0", func() error { return a.Record(Row{Time: now, SessionID: "s", Outcome: OutcomeMinted}) }, normal},
		{"sts_error1", func() error {
			return a.Record(Row{Time: now, SessionID: "s", Outcome: OutcomeSTSError, Elevated: true})
		}, normal},
		{"granted", func() error { return a.RecordApproval(grantRow("s", ActionGranted, now, now)) }, full},
		{"extended", func() error { return a.RecordApproval(grantRow("s", ActionExtended, now, now)) }, full},
		{"dropped", func() error { return a.RecordApproval(grantRow("s", ActionDropped, now, now)) }, normal},
	} {
		if err := tc.write(); err != nil {
			t.Fatalf("%s: %v", tc.what, err)
		}
		var sync, fsync int
		if err := a.db.QueryRow(`SELECT sync, full FROM seen WHERE what = ? LIMIT 1`, tc.what).Scan(&sync, &fsync); err != nil {
			t.Fatalf("%s: %v", tc.what, err)
		}
		if sync != tc.want || (fsync == 1) != (tc.want == full) {
			t.Errorf("%s was written with synchronous=%d fullfsync=%d", tc.what, sync, fsync)
		}
		if err := a.db.QueryRow(`PRAGMA synchronous`).Scan(&sync); err != nil || sync != normal {
			t.Errorf("after %s the connection has synchronous=%d (%v)", tc.what, sync, err)
		}
	}
}

// The broker holds what it is not told to let go (SetRestartClear), and lets go of
// nothing it knows of itself.
func TestWriteHoldWhenTheRecordIsClear(t *testing.T) {
	const m16 = minElevatedRemaining
	type tcase struct {
		name  string
		clear bool
		sid   string
		run   func(b *Broker, now *time.Time)
		until time.Duration // after the adoption; 0 = not held
	}
	open := func(b *Broker, _ *time.Time) {
		if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
			t.Fatal(err)
		}
	}
	gave := func(d time.Duration) func(*Broker, *time.Time) {
		return func(b *Broker, now *time.Time) {
			open(b, now)
			b.mu.Lock()
			b.noteElevatedExp("aws-1", now.Add(d))
			b.mu.Unlock()
			b.Forget("aws-1")
		}
	}
	ranFor := func(d time.Duration) func(*Broker, *time.Time) {
		return func(b *Broker, now *time.Time) { b.started = now.Add(-d) }
	}
	granting := func(b *Broker, _ *time.Time) { b.mu.Lock(); b.granting["aws-1"]++; b.mu.Unlock() }
	for _, tc := range []tcase{
		{"not told: a known session", false, "old-1", nil, m16},
		{"not told: nobody can name it", false, "", nil, m16},
		{"clear: a known session", true, "old-1", nil, 0},
		{"clear: nobody can name it", true, "", nil, 0},
		// Only the box VM restarted: the box is one of this run.
		{"clear, and a window is open", true, "", open, m16},
		{"clear, and a grant is under way", true, "", granting, m16},
		{"clear, and a credential of a dropped window is still valid", true, "", gave(10 * time.Minute), m16},
		{"clear, and it has expired", true, "", gave(-2 * time.Minute), 0},
		{"clear, and the window is another, known session's", true, "old-1", open, 0},
		// The box VM alone restarts later in a run: what was given before the run is over.
		{"not told, ten minutes into the run", false, "old-1", ranFor(10 * time.Minute), 6 * time.Minute},
		{"not told, hours into the run: a known session", false, "old-1", ranFor(5 * time.Hour), 0},
		{"not told, hours into the run: nobody can name it", false, "", ranFor(5 * time.Hour), 0},
		{"not told, hours into the run, and a window is open", false, "", func(b *Broker, now *time.Time) { ranFor(5*time.Hour)(b, now); open(b, now) }, m16},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, _, _, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
			withTimers(b)
			b.started = *now
			if tc.clear {
				b.SetRestartClear()
			}
			if tc.run != nil {
				tc.run(b, now)
			}
			why, until := b.WriteHold(tc.sid, *now)
			if tc.until == 0 {
				if why != "" || !until.IsZero() {
					t.Fatalf("held: %q until %v", why, until)
				}
				return
			}
			if !strings.Contains(why, "restarted") || !until.Equal(now.Add(tc.until)) {
				t.Fatalf("%q until %v, want it held until %v", why, until, now.Add(tc.until))
			}
		})
	}
}

// asleep is t with the clock on the wall d further, and the machine's own where it was:
// how time.Now looks after a sleep.
func asleep(t *testing.T, at time.Time, d time.Duration) time.Time {
	t.Helper()
	out := at
	*(*uint64)(unsafe.Pointer(&out)) += uint64(d/time.Second) << 30 // time.Time.wall: the seconds are above 30 bits of nanoseconds
	if out.Sub(at) != 0 || !out.Round(0).Equal(at.Round(0).Add(d)) {
		t.Fatalf("time.Time is laid out another way now: %v, %v", at, out)
	}
	return out
}

// The hold goes by the machine's own clock, which stands while it sleeps, and says its
// end by the clock a person reads.
func TestWriteHoldEndsLaterAfterASleep(t *testing.T) {
	b, _, _, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	start := time.Now()
	b.started = start
	*now = asleep(t, start.Add(5*time.Minute), time.Hour)
	why, until := b.WriteHold("aws-1", start)
	want := now.Round(0).Add(11 * time.Minute)
	if got := until.Round(0); !got.Equal(want) || !strings.Contains(why, ClockAt(want)) {
		t.Fatalf("%q until %v, want %v", why, got, want)
	}
	if left := until.Sub(*now); left != 11*time.Minute {
		t.Fatalf("%v left, want 11 minutes", left)
	}
}

// Only what is over by itself has an end: a window can be extended.
func TestWriteHoldEnds(t *testing.T) {
	b, _, _, now := setup(t, map[string]SessionView{"aws-1": liveElev()})
	withTimers(b)
	b.mu.Lock()
	b.granting["aws-1"]++
	b.mu.Unlock()
	if why, until := b.WriteHold("aws-1", time.Time{}); why == "" || !until.IsZero() {
		t.Fatalf("a grant: %q until %v", why, until)
	}
	b.endGranting("aws-1")
	if _, err := b.Elevate("aws-1", cookie(60)); err != nil {
		t.Fatal(err)
	}
	if why, until := b.WriteHold("aws-1", time.Time{}); why == "" || !until.IsZero() {
		t.Fatalf("a window: %q until %v", why, until)
	}
	b.mu.Lock()
	b.noteElevatedExp("aws-1", now.Add(10*time.Minute))
	b.mu.Unlock()
	b.Drop("aws-1", CredCookie)
	if why, until := b.WriteHold("aws-1", time.Time{}); why == "" || !until.Equal(now.Add(11*time.Minute)) {
		t.Fatalf("a dropped window: %q until %v", why, until)
	}
}

func TestClockAtIsNeverTooEarly(t *testing.T) {
	at := time.Date(2026, 12, 30, 14, 32, 0, 0, time.Local)
	for d, want := range map[time.Duration]string{0: "14:32", time.Nanosecond: "14:33", time.Second: "14:33", 59 * time.Second: "14:33", time.Minute: "14:33"} {
		if got := ClockAt(at.Add(d)); got != want {
			t.Errorf("%v: %s, want %s", d, got, want)
		}
	}
}

// What a session's own box is told of a restart goes with the hold.
func TestWindowSaysNothingOfARestartThatIsClear(t *testing.T) {
	b, _, now := windowSetup(t, map[string]SessionView{"c-1": elevConns()})
	b.started = *now
	if r := windowRows(t, b, "c-1"); r.RestartHoldUntil.IsZero() {
		t.Fatalf("%+v", r)
	}
	b.SetRestartClear()
	if r := windowRows(t, b, "c-1"); !r.RestartedAt.IsZero() || !r.RestartHoldUntil.IsZero() {
		t.Fatalf("%+v", r)
	}
}
