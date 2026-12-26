package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // America/New_York on any computer

	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/permission"
)

// needsRig is an app with notify: needs_you, and a phone that gets one message
// for each id, as the channel sends it.
type needsRig struct {
	*channelAppsRig
	src  *channelApps
	seen map[string]bool
	got  []string // "01-02 15:04 cost · run failed", oldest first
	n    int
	ids  int
	// short asks only for the last 35 minutes before each time, for a test over
	// many days: enough for anything that is said after 30 minutes to be said.
	short bool
}

// newNeedsRig turns the app on at midnight of from; approved also approves it.
// It runs every 4 hours.
func newNeedsRig(t *testing.T, from time.Time, approved bool) *needsRig {
	t.Helper()
	return newScheduledRig(t, from, approved, "0 */4 * * *")
}

// newScheduledRig is newNeedsRig with the manifest's schedule.
func newScheduledRig(t *testing.T, from time.Time, approved bool, cron string) *needsRig {
	t.Helper()
	g := &channelAppsRig{t: t, now: from, dataDir: t.TempDir()}
	st, err := store.Open(filepath.Join(g.dataDir, "apps", "apps.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	st.SetClock(func() time.Time { return g.now })
	needs, err := json.Marshal(manifest.Manifest{App: "cost", Notify: manifest.NotifyNeedsYou,
		Schedule: manifest.Schedule{Default: cron, Timezone: "host", Missed: "catch_up_once"}, Steps: []manifest.Step{
			{ID: "fetch"}, {ID: "report", Files: []string{"report.md", "report.json"}}}})
	if err != nil {
		t.Fatal(err)
	}
	g.in = store.Instance{ID: "0123456789abcdef", Project: "proj", App: "cost", Version: "1.0.0", Enabled: true,
		ConfirmedNeeds: string(needs), NeedsHash: "h", ScheduleHHMM: "07:00"}
	if err := st.InsertInstanceRequest(g.in, needsTrial(g.in, "req-1")); err != nil {
		t.Fatal(err)
	}
	g.eng = &appsEngine{Store: st, logf: t.Logf, deps: appsDeps{dataDir: g.dataDir}}
	r := &needsRig{channelAppsRig: g, src: newChannelApps(g.eng).(*channelApps), seen: map[string]bool{}}
	r.src.now = func() time.Time { return g.now }
	if approved {
		r.approve()
	}
	return r
}

func needsTrial(in store.Instance, id string) permission.Request {
	return permission.Request{ID: id, Project: in.Project, App: in.App, InstanceID: in.ID, Mode: permission.Reusable,
		State: permission.Trial, Term: permission.Term90Days, NeedsHash: "h", Power: permission.Power{Format: permission.ReadFormat}}
}

func (r *needsRig) approve() {
	r.t.Helper()
	if ok, err := r.eng.Store.ApproveTrial(r.in.ID, "1.0.0", "h", "trial", "you", "culibox", r.now); !ok || err != nil {
		r.t.Fatalf("ApproveTrial = %v %v", ok, err)
	}
}

// at moves the clock forward to to, looking every 5 minutes on the way: CuliBox
// is on all the time.
func (r *needsRig) at(to time.Time) {
	r.t.Helper()
	if early := to.Add(-35 * time.Minute); r.short && early.After(r.now) {
		r.look()
		r.now = early
	}
	for r.look(); r.now.Add(5 * time.Minute).Before(to); r.look() {
		r.now = r.now.Add(5 * time.Minute)
	}
	r.now = to
}

// asleep moves the clock with nobody looking: the computer sleeps, or is off.
func (r *needsRig) asleep(d time.Duration) { r.now = r.now.Add(d) }

// restart is CuliBox starting again: what it kept in memory is gone, what was
// sent stays sent.
func (r *needsRig) restart() {
	r.src = newChannelApps(r.eng).(*channelApps)
	r.src.now = func() time.Time { return r.now }
}

// after is at, from now.
func (r *needsRig) after(d time.Duration) { r.t.Helper(); r.at(r.now.Add(d)) }

func (r *needsRig) look() {
	r.t.Helper()
	for _, e := range r.src.Entries() {
		if r.seen[e.Ref+" "+e.Prompt] {
			continue
		}
		r.seen[e.Ref+" "+e.Prompt] = true
		r.got = append(r.got, r.now.Format("01-02 15:04")+" "+e.Title)
		r.entry(r.src.Entries(), e.Title) // checks the fixed fields
		c, err := r.src.Read(e.Ref, e.Prompt)
		if err != nil || strings.Contains(c.Text, "SECRETWORD") {
			r.t.Errorf("Read(%s) = %+v, %v", e.Title, c, err)
		}
		want := "Open CuliBox to see what it is."
		switch {
		case strings.HasSuffix(e.Title, "run failed"):
			want = "Open CuliBox to read the whole reason."
		case strings.HasSuffix(e.Title, "approval ended"):
			want = "renew it to let the app run again."
		}
		if !strings.HasSuffix(c.Text, want) || (want == "Open CuliBox to see what it is." && c.Text != want) {
			r.t.Errorf("Read(%s) = %q, want %q", e.Title, c.Text, want)
		}
	}
}

// want checks the messages since the last call, by their titles.
func (r *needsRig) want(when string, titles ...string) {
	r.t.Helper()
	r.look()
	var got []string
	for _, m := range r.got[r.n:] {
		got = append(got, m[strings.Index(m, "cost · ")+len("cost · "):])
	}
	r.n = len(r.got)
	if !slices.Equal(got, titles) {
		r.t.Errorf("%s: got %q, want %q\nall: %q", when, got, titles, r.got)
	}
}

func (r *needsRig) add(run store.Run) string {
	r.t.Helper()
	r.ids++
	run.ID = fmt.Sprintf("%016x", r.ids)
	run.InstanceID, run.AppVersion, run.CreatedAt = r.in.ID, "1.0.0", r.now
	if run.Trigger == "" {
		run.Trigger = "schedule"
	}
	if run.State != store.StateSkipped {
		run.StartedAt, run.EndedAt = r.now, r.now
	}
	if err := r.eng.Store.InsertRun(run); err != nil {
		r.t.Fatal(err)
	}
	return run.ID
}

// ok is a run that succeeded and reported needs as needing the person.
func (r *needsRig) ok(needs ...string) {
	r.t.Helper()
	id := r.add(store.Run{State: store.StateSucceeded, Class: "ok"})
	if err := r.eng.Store.InsertStep(store.Step{RunID: id, Step: "report", Attempt: 1, State: store.StateSucceeded}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.eng.Store.NoteNeedsYou(r.in.ID, id, needs, r.now); err != nil {
		r.t.Fatal(err)
	}
}

// fail is a run that failed at step, "" for no step.
func (r *needsRig) fail(class runner.Class, step string) {
	r.t.Helper()
	why := "SECRETWORD at " + r.now.Format(time.RFC3339)
	id := r.add(store.Run{State: store.StateFailed, Class: string(class), Reason: why})
	if step == "" {
		return
	}
	if err := r.eng.Store.InsertStep(store.Step{RunID: id, Step: step, Attempt: 1, State: store.StateFailed, Reason: why}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *needsRig) skip(class string) {
	r.t.Helper()
	r.add(store.Run{State: store.StateSkipped, Class: class, Reason: "SECRETWORD", Slot: r.now})
}

var needsDay = time.Date(2026, 6, 1, 0, 0, 0, 0, time.Local)

const (
	needsRunFailed = "run failed"
	needsConfirm   = "waiting for you to confirm it"
	needsSilent    = "has not looked for 24 hours"
)

func TestSixQuietRuns(t *testing.T) {
	r := newNeedsRig(t, needsDay, true)
	for range 6 * 3 {
		r.after(4 * time.Hour)
		r.ok()
		r.want("a quiet run")
	}
}

func TestOneLeavesOneComes(t *testing.T) {
	r := newNeedsRig(t, needsDay, true)
	r.after(4 * time.Hour)
	r.ok("a")
	r.want("the first one", "1 thing needs you")
	r.after(4 * time.Hour)
	r.ok("b")
	r.want("one leaves, another comes", "1 thing needs you")
	r.after(4 * time.Hour)
	r.ok("b")
	r.want("the same again")
	r.after(4 * time.Hour)
	r.ok("b", "c", "d", "e")
	r.want("three new", "3 things need you")
}

func TestFailsAgain(t *testing.T) {
	r := newNeedsRig(t, needsDay, true)
	r.short = true
	day := func(n, hour int) time.Time { return needsDay.AddDate(0, 0, n).Add(time.Duration(hour) * time.Hour) }
	// Six runs a day fail alike, each with its own time in the reason, for 40 days.
	for d := range 40 {
		for h := range 6 {
			r.at(day(d, 4*h+1).Add(time.Duration((d+h)%7) * time.Minute))
			r.fail(runner.ClassCrash, "report")
			if h == 0 {
				r.want(fmt.Sprintf("day %d, the first", d), needsRunFailed)
			} else {
				r.want(fmt.Sprintf("day %d, run %d", d, h))
			}
		}
	}
	r.at(day(40, 1))
	r.fail(runner.ClassCrash, "report")
	r.want("day 40", needsRunFailed)
	r.after(time.Hour)
	r.fail(runner.ClassTimeout, "report")
	r.want("another class", needsRunFailed)
	r.after(time.Hour)
	r.fail(runner.ClassTimeout, "fetch")
	r.want("another step", needsRunFailed)
	r.after(time.Hour)
	r.fail(runner.ClassTimeout, "fetch")
	r.want("the same")
	r.after(time.Hour)
	r.ok()
	r.after(time.Hour)
	r.fail(runner.ClassTimeout, "fetch")
	r.want("after a success", needsRunFailed)
	// The checks of the findings fail a run with no failed step.
	r.after(time.Hour)
	r.fail(runner.ClassCrash, "")
	r.want("no step", needsRunFailed)
	r.after(time.Hour)
	r.fail(runner.ClassCrash, "")
	r.want("no step again")
	// A trial between two is not looked at.
	r.after(time.Hour)
	r.add(store.Run{Trigger: store.TriggerTrial, State: store.StateSucceeded, Class: "ok"})
	r.after(time.Hour)
	r.fail(runner.ClassCrash, "")
	r.want("after a trial")
}

// The scheduler writes a missed slot just before each catch-up, and an overlap
// row beside a long run. Neither is a look: the failure that goes on is the same.
func TestFailsAgainAfterSleep(t *testing.T) {
	r := newNeedsRig(t, needsDay, true)
	r.after(time.Hour)
	r.fail(runner.ClassCrash, "report")
	r.want("the first", needsRunFailed)
	for _, class := range []string{store.ClassSkippedMissed, store.ClassSkippedOverlap} {
		r.after(5 * time.Hour)
		r.skip(class)
		r.fail(runner.ClassCrash, "report")
		r.want(class + " between")
	}
}

// A day is the host's calendar day, also the one of 23 or 25 hours.
func TestFailsAgainOverSummerTime(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, from := range []time.Time{time.Date(2026, 3, 6, 0, 0, 0, 0, zone), time.Date(2026, 10, 30, 0, 0, 0, 0, zone)} {
		r := newNeedsRig(t, from, true)
		r.short = true
		for d := range 5 {
			for _, hm := range [][2]int{{0, 5}, {4, 0}, {12, 0}, {23, 55}} {
				y, m, dd := from.AddDate(0, 0, d).Date()
				r.at(time.Date(y, m, dd, hm[0], hm[1], 0, 0, zone))
				r.fail(runner.ClassCrash, "report")
				if hm[0] == 0 {
					r.want(r.now.Format("01-02 15:04"), needsRunFailed)
				} else {
					r.want(r.now.Format("01-02 15:04"))
				}
			}
		}
	}
}

func TestPauseIsTold(t *testing.T) {
	r := newNeedsRig(t, needsDay, true)
	r.after(4 * time.Hour)
	r.ok()
	if err := r.eng.Store.SetPausedClearingApproval(r.in.ID, "need_reconfirm", "SECRETWORD"); err != nil {
		t.Fatal(err)
	}
	r.want("the pause itself has no slot yet")
	r.after(4 * time.Hour)
	r.skip(store.ClassSkippedReconf)
	r.want("at the next slot", needsConfirm)
	for i := 2; i < 18; i++ { // slots at 12:00 of day 0 to 04:00 of day 3
		r.after(4 * time.Hour)
		r.skip(store.ClassSkippedReconf)
		if r.now.Hour() == 0 {
			r.want("the next day", needsConfirm)
		} else {
			r.want(r.now.Format("01-02 15:04"))
		}
	}
}

// A pause before the first approval is not told: the person is setting it up.
func TestPauseBeforeTheFirstApproval(t *testing.T) {
	r := newNeedsRig(t, needsDay, false)
	if err := r.eng.Store.SetPaused(r.in.ID, "need_reconfirm", "why"); err != nil {
		t.Fatal(err)
	}
	for range 12 {
		r.after(4 * time.Hour)
		r.skip(store.ClassSkippedReconf)
	}
	r.want("never approved")
}

// An app without notify is told what it was told before, and nothing else.
func TestNoNotifyNothingNew(t *testing.T) {
	g, src := newChannelAppsRig(t)
	if ok, err := g.eng.Store.ApproveTrial(g.in.ID, "1.0.0", "h", "trial", "you", "culibox", g.now.Add(-72*time.Hour)); !ok || err != nil {
		t.Fatalf("ApproveTrial = %v %v", ok, err)
	}
	g.run(chanRun1, "schedule", store.StateSkipped, store.ClassSkippedReconf, "why", "")
	if list := src.Entries(); len(list) != 0 {
		t.Errorf("a pause, or three days without a run: %+v", list)
	}
	g.run(chanRun2, "schedule", store.StateSucceeded, "ok", "", "")
	if err := g.eng.Store.NoteNeedsYou(g.in.ID, chanRun2, []string{"a"}, g.now); err != nil {
		t.Fatal(err)
	}
	if list := src.Entries(); len(list) != 1 || list[0].Title != "cost · report ready" {
		t.Errorf("rows of what needs the person: %+v, want only the report", list)
	}
}

func TestSilentIsTold(t *testing.T) {
	// slots adds a skipped row every 4 hours for n slots, and returns the
	// messages that came.
	slots := func(r *needsRig, class string, n int) {
		r.t.Helper()
		for range n {
			r.after(4 * time.Hour)
			r.skip(class)
			r.look()
		}
	}
	t.Run("boxes do not start", func(t *testing.T) {
		r := newNeedsRig(t, needsDay, true)
		r.after(4 * time.Hour)
		r.ok()
		slots(r, store.ClassSkippedMissed, 5)
		r.want("20 hours")
		slots(r, store.ClassSkippedMissed, 1)
		r.want("24 hours, seen for no time yet")
		r.after(30 * time.Minute)
		r.want("24 hours and a half", needsSilent)
		slots(r, store.ClassSkippedMissed, 5)
		r.want("44 hours")
		slots(r, store.ClassSkippedMissed, 13)
		r.want("96 hours", needsSilent, needsSilent, needsSilent)
		r.after(time.Hour)
		r.ok()
		slots(r, store.ClassSkippedMissed, 5)
		r.want("a success starts the 24 hours again")
	})
	t.Run("no row at all, never ran", func(t *testing.T) {
		r := newNeedsRig(t, needsDay, true)
		r.at(needsDay.Add(23*time.Hour + 59*time.Minute))
		r.want("23 hours after the approval")
		r.after(40 * time.Minute)
		r.want("24 hours and a half after the approval", needsSilent)
		r.after(24 * time.Hour)
		r.want("48 hours", needsSilent)
	})
	t.Run("a trial is no look", func(t *testing.T) {
		r := newNeedsRig(t, needsDay, true)
		r.after(20 * time.Hour)
		r.add(store.Run{Trigger: store.TriggerTrial, State: store.StateSucceeded, Class: "ok"})
		r.after(4*time.Hour + 30*time.Minute)
		r.want("24 hours after the approval", needsSilent)
	})
	t.Run("a failed migration", func(t *testing.T) {
		r := newNeedsRig(t, needsDay, true)
		r.after(4 * time.Hour)
		r.ok()
		r.after(4 * time.Hour)
		r.fail(runner.ClassCrash, manifest.MigrateStepID)
		r.want("the failed run", needsRunFailed)
		if err := r.eng.Store.SetPaused(r.in.ID, "migration_failed", "SECRETWORD"); err != nil {
			t.Fatal(err)
		}
		slots(r, store.ClassSkippedPaused, 6)
		r.want("24 hours, the failure was told in them")
		slots(r, store.ClassSkippedPaused, 12)
		r.want("72 hours", needsSilent, needsSilent)
	})
	t.Run("an approval that ended", func(t *testing.T) {
		r := newNeedsRig(t, needsDay, true)
		end := permission.Term90Days.End(needsDay)
		r.now = end.Add(-4 * time.Hour)
		r.ok()
		slots(r, store.ClassSkippedEnded, 1)
		r.want("the end", "approval ended")
		slots(r, store.ClassSkippedEnded, 11)
		r.want("two days", needsSilent, needsSilent)
	})
	t.Run("stopped by the person", func(t *testing.T) {
		r := newNeedsRig(t, needsDay, true)
		r.after(4 * time.Hour)
		r.ok()
		if err := r.eng.Store.SetEnabled(r.in.ID, false); err != nil {
			t.Fatal(err)
		}
		r.after(72 * time.Hour)
		r.want("off")
		// On again: nothing until the new approval, and the last look from before
		// the stop does not count.
		if err := r.eng.Store.SetEnabled(r.in.ID, true); err != nil {
			t.Fatal(err)
		}
		if err := r.eng.Store.ReplaceRequest(r.in.ID, "req-1", permission.Void, needsTrial(r.in, "req-2")); err != nil {
			t.Fatal(err)
		}
		r.after(72 * time.Hour)
		r.want("on, in trial")
		r.approve()
		r.after(23 * time.Hour)
		r.want("23 hours after the new approval")
		r.after(90 * time.Minute)
		r.want("24 hours after it", needsSilent)
	})
	t.Run("the box VM is off by hand", func(t *testing.T) {
		r := newNeedsRig(t, needsDay, true)
		r.after(4 * time.Hour)
		r.ok()
		slots(r, store.ClassSkippedVMOff, 18)
		r.want("three days")
	})
	t.Run("before the first approval", func(t *testing.T) {
		r := newNeedsRig(t, needsDay, false)
		r.add(store.Run{Trigger: store.TriggerTrial, State: store.StateFailed, Class: "crash"})
		r.after(72 * time.Hour)
		r.want("never approved")
	})
}

// A weekly app has nothing to look at between its slots. needsDay is a Monday.
func TestSilentWaitsForASlot(t *testing.T) {
	r := newScheduledRig(t, needsDay, true, "0 7 * * 1")
	r.after(7*time.Hour + 5*time.Minute)
	r.ok()
	r.after(4 * 24 * time.Hour)
	r.want("four days after its last success")
	r.at(needsDay.AddDate(0, 0, 7).Add(7 * time.Hour))
	r.want("until its slot")
	r.skip(store.ClassSkippedMissed)
	r.after(25 * time.Hour)
	r.want("its slot was missed", needsSilent, needsSilent)
}

// A daily run that ends later than the day before is not an app that stopped
// looking, and a failure of it is told once.
func TestSilentDailyApp(t *testing.T) {
	r := newScheduledRig(t, needsDay, true, "0 7 * * *")
	day := func(n, h, m int) time.Time {
		return needsDay.AddDate(0, 0, n).Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
	}
	r.at(day(0, 7, 5))
	r.ok()
	r.at(day(1, 7, 0))
	running := r.add(store.Run{State: store.StateRunning, NeedsHash: "h"})
	r.at(day(1, 8, 0))
	r.want("the run of the day is going on")
	if err := r.eng.Store.UpdateRun(store.Run{ID: running, State: store.StateSucceeded, Class: "ok", StartedAt: day(1, 7, 0), EndedAt: r.now}); err != nil {
		t.Fatal(err)
	}
	r.at(day(2, 8, 10))
	r.fail(runner.ClassCrash, "report")
	r.after(2 * time.Hour)
	r.want("the failure, and nothing else", needsRunFailed)
}

func TestSilentScheduleUnread(t *testing.T) {
	r := newScheduledRig(t, needsDay, true, "")
	r.after(25 * time.Hour)
	r.want("a schedule that cannot be read counts as due", needsSilent)
}

func TestSilentAfterSleep(t *testing.T) {
	t.Run("the catch-up run succeeds", func(t *testing.T) {
		r := newNeedsRig(t, needsDay, true)
		r.after(4 * time.Hour)
		r.ok()
		r.after(time.Hour)
		r.asleep(72 * time.Hour)
		r.want("at waking")
		r.after(10 * time.Minute)
		r.skip(store.ClassSkippedMissed)
		r.ok()
		r.after(2 * time.Hour)
		r.want("it looked")
	})
	t.Run("the 30 minutes start again", func(t *testing.T) {
		r := newNeedsRig(t, needsDay, true)
		r.after(24*time.Hour + 20*time.Minute)
		r.asleep(6 * time.Minute)
		r.after(29 * time.Minute)
		r.want("29 minutes since the gap")
		r.after(time.Minute)
		r.want("30 minutes since the gap", needsSilent)
	})
}

// A server that is always on, with boxes that do not start for two days.
func TestSilentOverRestarts(t *testing.T) {
	r := newNeedsRig(t, needsDay, true)
	r.after(4 * time.Hour)
	r.ok()
	for h := 8; h <= 56; h += 4 {
		r.at(needsDay.Add(time.Duration(h) * time.Hour))
		r.skip(store.ClassSkippedMissed)
		if h == 32 || h == 52 {
			r.restart()
		}
	}
	r.want("two days", needsSilent, needsSilent)
}

// The remembered times are wall clock times: Go's other clock stands still
// while the computer sleeps, so a sleep would not be a gap.
func TestSilentMemoryIsWallClock(t *testing.T) {
	r := newNeedsRig(t, time.Now().Add(-48*time.Hour), true)
	r.src.now = time.Now
	r.src.Entries()
	h, ok := r.src.silent[r.in.ID]
	if !ok || h.since != h.since.Round(0) || h.last != h.last.Round(0) {
		t.Errorf("held %+v, %v", h, ok)
	}
	// An app that is gone is forgotten.
	if err := r.eng.Store.SetEnabled(r.in.ID, false); err != nil {
		t.Fatal(err)
	}
	r.src.Entries()
	if len(r.src.silent) != 0 {
		t.Errorf("still held: %+v", r.src.silent)
	}
}
