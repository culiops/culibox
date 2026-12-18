package schedule

import (
	"errors"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // America/New_York on any host

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
)

func newYork(t *testing.T) *time.Location {
	t.Helper()
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	return ny
}

// dailyRig is a rig in zone loc whose app runs every day at hhmm.
func dailyRig(t *testing.T, loc *time.Location, hhmm, missed string, start time.Time) *rig {
	r := newRig(t, missed, start)
	r.loc, r.hhmm = loc, hhmm
	r.app = fixtureApp("0 7 * * *", missed)
	r.sch = r.newScheduler(Config{})
	return r
}

// On the autumn day the clock falls back, 01:30 happens twice (EDT, then EST).
// It is one slot: one run, not two, in one process and across a restart, and
// a missed day records it once.
func TestDSTFallBackRunsOnce(t *testing.T) {
	ny := newYork(t)
	edt := time.Date(2026, 11, 1, 1, 30, 0, 0, ny) // Go picks the first: EDT
	est := edt.Add(time.Hour)                      // the same wall clock, EST
	if edt.Format("15:04 MST") != "01:30 EDT" || est.Format("15:04 MST") != "01:30 EST" {
		t.Fatalf("zone data: %v / %v", edt, est)
	}
	created := time.Date(2026, 10, 31, 12, 0, 0, 0, ny)

	t.Run("one process", func(t *testing.T) {
		r := dailyRig(t, ny, "01:30", "catch_up_once", edt)
		in := r.addInstance("aaaaaaaaaaaaaaa1", "p", created)
		r.sch.tick()
		r.waitStarted()
		r.sch.runWG.Wait()
		r.clock.set(est)
		r.sch.tick()
		r.noStart()
		next := time.Date(2026, 11, 2, 1, 30, 0, 0, ny)
		r.clock.set(next)
		r.sch.tick()
		if req := r.waitStarted(); !req.Slot.Equal(next) {
			t.Fatalf("next day: %+v", req)
		}
		r.sch.runWG.Wait()
		if rows := r.runs(in.ID); len(rows) != 2 || len(notSkipped(rows)) != 2 {
			t.Fatalf("rows %+v; want two runs, no skipped row", rows)
		}
	})
	t.Run("across a restart", func(t *testing.T) {
		r := dailyRig(t, ny, "01:30", "catch_up_once", edt)
		in := r.addInstance("aaaaaaaaaaaaaaa1", "p", created)
		r.sch.tick()
		r.waitStarted()
		r.sch.runWG.Wait()
		r.clock.set(est.Add(time.Minute))
		r.newScheduler(Config{}).tick()
		r.noStart()
		if rows := r.runs(in.ID); len(rows) != 1 {
			t.Fatalf("rows %+v; want the one run", rows)
		}
	})
	t.Run("missed", func(t *testing.T) {
		r := dailyRig(t, ny, "01:30", "skip", time.Date(2026, 11, 1, 23, 0, 0, 0, ny))
		in := r.addInstance("aaaaaaaaaaaaaaa1", "p", created)
		r.sch.tick()
		if rows := r.runs(in.ID); len(rows) != 1 || !rows[0].Slot.Equal(edt) {
			t.Fatalf("rows %+v; want one skipped_missed at 01:30 EDT", rows)
		}
	})
	got, err := NextSlot(fixtureApp("0 7 * * *", "skip").Manifest.Schedule, "01:30", edt, ny)
	if err != nil || !got.Equal(time.Date(2026, 11, 2, 1, 30, 0, 0, ny)) {
		t.Fatalf("NextSlot after 01:30 EDT = %v, %v; want the next day", got, err)
	}
}

// On the spring day 02:30 does not exist: no run that day, and no double the
// next.
func TestDSTSpringForwardNoRunNoDouble(t *testing.T) {
	ny := newYork(t)
	sat := time.Date(2026, 3, 7, 2, 30, 0, 0, ny)
	mon := time.Date(2026, 3, 9, 2, 30, 0, 0, ny)
	r := dailyRig(t, ny, "02:30", "catch_up_once", sat)
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", time.Date(2026, 3, 6, 12, 0, 0, 0, ny))
	r.sch.tick()
	r.waitStarted()
	r.sch.runWG.Wait()
	for _, at := range []time.Time{
		time.Date(2026, 3, 8, 1, 59, 0, 0, ny),
		time.Date(2026, 3, 8, 3, 0, 0, 0, ny),
		time.Date(2026, 3, 8, 3, 30, 0, 0, ny),
		time.Date(2026, 3, 9, 2, 0, 0, 0, ny),
	} {
		r.clock.set(at)
		r.sch.tick()
		r.noStart()
	}
	r.clock.set(mon)
	r.sch.tick()
	if req := r.waitStarted(); !req.Slot.Equal(mon) {
		t.Fatalf("Monday: %+v", req)
	}
	r.sch.runWG.Wait()
	r.clock.set(mon.Add(time.Hour))
	r.sch.tick()
	r.noStart()
	if rows := r.runs(in.ID); len(rows) != 2 || len(notSkipped(rows)) != 2 {
		t.Fatalf("rows %+v; want Saturday and Monday only", rows)
	}
	if got, _ := NextSlot(r.app.Manifest.Schedule, "02:30", sat, ny); !got.Equal(mon) {
		t.Fatalf("NextSlot after Saturday = %v; want Monday", got)
	}
}

// A paused instance records its skipped rows even while its gate is closed
// (spec §5.2 "never silent"); only an unpaused, unapproved one stays quiet.
func TestPausedBeforeGate(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(time.Minute))
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.st.SetPaused(in.ID, apps.PausedNeedReconfirm, "v1.1.0 asks for more")
	r.gate = func(store.Instance) (bool, string) { return false, "Waiting for your trial and approval" }
	r.sch.tick()
	r.noStart()
	if rec := byClass(r.runs(in.ID), store.ClassSkippedReconf); len(rec) != 1 {
		t.Fatalf("rows %+v; want one skipped_reconfirm", r.runs(in.ID))
	}
}

// A run the runner refused before its claim leaves no row, so the slot gets
// one; a run that fails after its claim already has its row, so the slot gets
// no second one.
func TestRunnerErrorAfterClaimAddsNoRow(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7)
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.run.late = errors.New("the run could not be recorded")
	r.sch.tick()
	r.waitStarted()
	r.sch.runWG.Wait()
	rows := r.runs(in.ID)
	if len(rows) != 1 || rows[0].State == store.StateSkipped {
		t.Fatalf("rows %+v; want only the claimed run", rows)
	}
	// Before the claim: the slot is recorded.
	r.run.mu.Lock()
	r.run.late, r.run.err = nil, runner.ErrVersion
	r.run.mu.Unlock()
	r.clock.set(mon7.Add(week))
	r.sch.tick()
	r.sch.runWG.Wait()
	if missed := byClass(r.runs(in.ID), store.ClassSkippedMissed); len(missed) != 1 || !missed[0].Slot.Equal(mon7.Add(week)) {
		t.Fatalf("refused before the claim: %+v", r.runs(in.ID))
	}
}

// An accepted Run now that never starts gets a second app_run_now row saying
// so: refused by the runner before its claim, or dropped from the queue by Stop.
func TestLostRunNowAudited(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(time.Hour))
	a := r.addInstance("aaaaaaaaaaaaaaa1", "p1", mon7.Add(-24*time.Hour))
	b := r.addInstance("aaaaaaaaaaaaaaa2", "p2", mon7.Add(-24*time.Hour))
	r.run.err = runner.ErrVersion
	if err := r.sch.RunNow(a.ID, "web"); err != nil {
		t.Fatal(err)
	}
	r.sch.runWG.Wait()
	ev := r.audit.events()
	if len(ev) != 2 || !strings.HasPrefix(ev[1].Detail, "not started: ") || ev[1].Action != apps.ActionRunNow || ev[1].Name != "p1/cost" {
		t.Fatalf("audit %+v; want started then not started", ev)
	}

	r.run.mu.Lock()
	r.run.err, r.run.block = nil, make(chan struct{})
	r.run.mu.Unlock()
	s := r.newScheduler(Config{MaxRuns: 1})
	if err := s.RunNow(a.ID, "web"); err != nil {
		t.Fatal(err)
	}
	r.waitStarted()
	if err := s.RunNow(b.ID, "web"); err != nil { // queued behind a
		t.Fatal(err)
	}
	s.Stop()
	ev = r.audit.events()
	last := ev[len(ev)-1]
	if last.Name != "p2/cost" || !strings.HasPrefix(last.Detail, "not started: ") || !strings.Contains(last.Detail, "stopped") {
		t.Fatalf("audit %+v; want b's queued Run now recorded as not started", ev)
	}
}

// However long CuliBox was down, one look catches up once, for the newest
// slot, and the next look and a restart add nothing.
func TestLongDowntimeCatchesUpOnce(t *testing.T) {
	oldMax, oldBack := maxSlotsPerLook, lookBack
	maxSlotsPerLook, lookBack = 5, 30*24*time.Hour
	t.Cleanup(func() { maxSlotsPerLook, lookBack = oldMax, oldBack })
	newest := mon7.Add(39 * week)
	r := newRig(t, "catch_up_once", newest.Add(time.Hour))
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.sch.tick()
	if req := r.waitStarted(); req.Trigger != TriggerCatchUp || !req.Slot.Equal(newest) {
		t.Fatalf("catch-up %+v; want the newest slot %v", req, newest)
	}
	r.sch.runWG.Wait()
	r.sch.tick()
	r.newScheduler(Config{}).tick()
	r.noStart()
	rows := r.runs(in.ID)
	if ran := notSkipped(rows); len(ran) != 1 {
		t.Fatalf("runs %+v; want one catch_up", ran)
	}
	missed := byClass(rows, store.ClassSkippedMissed)
	if len(missed) != 11 || !missed[10].Slot.Equal(newest) {
		t.Fatalf("missed rows %d (newest %v); want 10 + 1 summary ending at the newest slot", len(missed), missed[len(missed)-1].Slot)
	}
	if !strings.Contains(missed[0].Reason, "more earlier slots") {
		t.Fatalf("summary %+v; want the uncounted slots said", missed[0])
	}
}

// Scheduled and caught-up runs do not use the Run now allowance.
func TestScheduledRunsKeepRunNowAllowance(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(week+time.Hour))
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.sch.tick()
	if req := r.waitStarted(); req.Trigger != TriggerCatchUp {
		t.Fatalf("%+v", req)
	}
	r.sch.runWG.Wait()
	if left, err := r.sch.RunNowLeft(in.ID); err != nil || left != 3 {
		t.Fatalf("after a catch_up run: left %d, %v; want 3", left, err)
	}
	r.clock.set(mon7.Add(2 * week))
	r.sch.tick()
	if req := r.waitStarted(); req.Trigger != TriggerSchedule {
		t.Fatalf("%+v", req)
	}
	r.sch.runWG.Wait()
	if left, _ := r.sch.RunNowLeft(in.ID); left != 3 {
		t.Fatalf("after a scheduled run: left %d; want 3", left)
	}
}
