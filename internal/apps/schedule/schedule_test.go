package schedule

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/manifest"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
)

// The schedule runs in the host's zone (D7): "0 7 * * 1" is Monday 07:00 on
// the host's wall clock, and the instance's own time of day (R16) replaces the
// manifest's when the manifest's minute and hour are single numbers.
func TestNextSlotHostZone(t *testing.T) {
	sch := manifest.Schedule{Default: "0 7 * * 1", Timezone: "host", Missed: "catch_up_once"}
	wed := time.Date(2026, 12, 16, 12, 0, 0, 0, ict)
	got, err := NextSlot(sch, "", wed, ict)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 21, 7, 0, 0, 0, ict)
	if !got.Equal(want) || got.Location() != ict {
		t.Fatalf("NextSlot = %v; want %v in the host zone", got, want)
	}
	// The same instant seen from UTC still lands on the host's Monday 07:00
	// (Monday 00:00 UTC), not Monday 07:00 UTC.
	if got, _ := NextSlot(sch, "", wed.UTC(), ict); !got.Equal(want) {
		t.Fatalf("from UTC: %v; want %v", got, want)
	}
	if got, _ := NextSlot(sch, "18:30", wed, ict); !got.Equal(time.Date(2026, 12, 21, 18, 30, 0, 0, ict)) {
		t.Fatalf("instance time 18:30: %v", got)
	}
	// A manifest whose hour is not one number keeps its own line.
	every := manifest.Schedule{Default: "0 */6 * * *", Timezone: "host", Missed: "skip"}
	if got, _ := NextSlot(every, "18:30", wed, ict); !got.Equal(time.Date(2026, 12, 16, 18, 0, 0, 0, ict)) {
		t.Fatalf("ranged hour ignores the instance time: %v", got)
	}
	if _, err := NextSlot(manifest.Schedule{Default: "nope"}, "", wed, ict); err == nil {
		t.Fatal("a broken cron line gives no slot")
	}

	// The scheduler itself uses Config.Location: a run is claimed for the host's
	// Monday 07:00.
	r := newRig(t, "catch_up_once", mon7.Add(-time.Hour))
	r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.sch.tick()
	r.noStart()
	r.clock.set(mon7)
	r.sch.tick()
	req := r.waitStarted()
	if req.Trigger != TriggerSchedule || !req.Slot.Equal(mon7) {
		t.Fatalf("on-time run %+v; want schedule at %v", req, mon7)
	}
}

// Three weekly slots passed while CuliBox was down: one catch_up run (for the
// latest slot), and every missed slot is still recorded as skipped_missed.
// Never once per missed slot, and never again after a restart.
func TestMissedCatchUpOnce(t *testing.T) {
	created := mon7.Add(-6 * 24 * time.Hour) // the Tuesday before
	now := mon7.Add(2*week + 2*24*time.Hour) // the third Monday's Wednesday
	r := newRig(t, "catch_up_once", now)
	r.addInstance("aaaaaaaaaaaaaaa1", "p", created)
	r.sch.tick()
	req := r.waitStarted()
	r.sch.runWG.Wait()
	if req.Trigger != TriggerCatchUp || !req.Slot.Equal(mon7.Add(2*week)) {
		t.Fatalf("catch-up run %+v; want catch_up for the latest missed slot", req)
	}
	rows := r.runs("aaaaaaaaaaaaaaa1")
	missed := byClass(rows, store.ClassSkippedMissed)
	if len(missed) != 3 {
		t.Fatalf("skipped_missed rows = %d; want 3: %+v", len(missed), rows)
	}
	for i, m := range missed {
		if want := mon7.Add(time.Duration(i) * week); !m.Slot.Equal(want) || m.Trigger != TriggerSchedule || m.Reason == "" {
			t.Errorf("missed row %d: %+v; want slot %v with a reason", i, m, want)
		}
	}
	if ran := notSkipped(rows); len(ran) != 1 || ran[0].Trigger != TriggerCatchUp {
		t.Fatalf("runs = %+v; want one catch_up", ran)
	}
	// The same moment again, and after a restart: nothing more.
	r.sch.tick()
	r.newScheduler(Config{}).tick()
	r.noStart()
	if n := len(r.runs("aaaaaaaaaaaaaaa1")); n != 4 {
		t.Fatalf("rows after a second tick and a restart = %d; want 4", n)
	}
	if got := len(r.run.requests()); got != 1 {
		t.Fatalf("runner calls = %d; want 1", got)
	}

	t.Run("rows capped at 10 plus one summary", func(t *testing.T) {
		r := newRig(t, "catch_up_once", mon7.Add(24*week+time.Hour))
		r.addInstance("aaaaaaaaaaaaaaa2", "p", created)
		r.sch.tick()
		r.waitStarted()
		r.sch.runWG.Wait()
		rows := r.runs("aaaaaaaaaaaaaaa2")
		missed := byClass(rows, store.ClassSkippedMissed)
		if len(missed) != 11 {
			t.Fatalf("skipped_missed rows = %d; want 10 + 1 summary: %+v", len(missed), missed)
		}
		// 25 slots: the summary stands for the 15 oldest, then the 10 newest one by one.
		sum := missed[0]
		if !strings.Contains(sum.Reason, "15 earlier") || !sum.Slot.Equal(mon7.Add(14*week)) {
			t.Fatalf("summary row %+v; want 15 earlier slots, slot = the newest of them", sum)
		}
		for i, m := range missed[1:] {
			if want := mon7.Add(time.Duration(15+i) * week); !m.Slot.Equal(want) {
				t.Errorf("row %d slot %v; want %v", i, m.Slot, want)
			}
		}
		if ran := notSkipped(rows); len(ran) != 1 || ran[0].Trigger != TriggerCatchUp || !ran[0].Slot.Equal(mon7.Add(24*week)) {
			t.Fatalf("runs = %+v; want one catch_up for the latest slot", ran)
		}
		// Exactly 10 missed: 10 rows, no summary.
		r2 := newRig(t, "skip", mon7.Add(9*week+time.Hour))
		r2.addInstance("aaaaaaaaaaaaaaa3", "p", created)
		r2.sch.tick()
		if got := byClass(r2.runs("aaaaaaaaaaaaaaa3"), store.ClassSkippedMissed); len(got) != 10 {
			t.Fatalf("10 missed: %d rows; want 10", len(got))
		}
	})
}

// missed: skip records the missed slots and runs nothing.
func TestMissedSkip(t *testing.T) {
	r := newRig(t, "skip", mon7.Add(2*week+2*24*time.Hour))
	r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-6*24*time.Hour))
	r.sch.tick()
	r.noStart()
	rows := r.runs("aaaaaaaaaaaaaaa1")
	if len(byClass(rows, store.ClassSkippedMissed)) != 3 || len(rows) != 3 {
		t.Fatalf("rows = %+v; want 3 skipped_missed only", rows)
	}
	if n := len(r.run.requests()); n != 0 {
		t.Fatalf("runner calls = %d; want 0", n)
	}
	// A slot reached on time still runs: skip is only for missed ones.
	r.clock.set(mon7.Add(3 * week))
	r.sch.tick()
	if req := r.waitStarted(); req.Trigger != TriggerSchedule {
		t.Fatalf("on-time slot: %+v", req)
	}
}

// A slot that comes while the instance's previous run is still running is
// recorded skipped_overlap; the runner is not called for it.
func TestOverlapRecorded(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7)
	r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.run.block = make(chan struct{})
	r.sch.tick()
	r.waitStarted()
	r.clock.set(mon7.Add(week))
	r.sch.tick()
	r.noStart()
	over := byClass(r.runs("aaaaaaaaaaaaaaa1"), store.ClassSkippedOverlap)
	if len(over) != 1 || !over[0].Slot.Equal(mon7.Add(week)) || over[0].Reason == "" {
		t.Fatalf("skipped_overlap rows %+v; want one for the second slot", over)
	}
	close(r.run.block)
	r.sch.runWG.Wait()
	if n := len(r.run.requests()); n != 1 {
		t.Fatalf("runner calls = %d; want 1", n)
	}
	// The store's own claim is the second fence: a run it refuses as busy is
	// recorded the same way.
	r.run.mu.Lock()
	r.run.err, r.run.block = store.ErrBusy, nil
	r.run.mu.Unlock()
	r.clock.set(mon7.Add(2 * week))
	r.sch.tick()
	r.sch.runWG.Wait()
	if over := byClass(r.runs("aaaaaaaaaaaaaaa1"), store.ClassSkippedOverlap); len(over) != 2 {
		t.Fatalf("store busy: %d overlap rows; want 2", len(over))
	}
}

// At most two runs at once across every instance: a third waits for a free
// place, and when its next slot comes first it is recorded skipped_missed.
func TestGlobalCapTwo(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7)
	ids := []string{"aaaaaaaaaaaaaaa1", "aaaaaaaaaaaaaaa2", "aaaaaaaaaaaaaaa3"}
	for i, id := range ids {
		r.addInstance(id, "p"+string(rune('1'+i)), mon7.Add(-24*time.Hour))
	}
	r.run.block = make(chan struct{})
	r.sch.tick()
	first := map[string]bool{}
	first[r.waitStarted().InstanceID] = true
	first[r.waitStarted().InstanceID] = true
	r.noStart()
	var third string
	for _, id := range ids {
		if !first[id] {
			third = id
		}
	}
	if third == "" || len(r.run.requests()) != 2 {
		t.Fatalf("started %v, requests %d; want 2 of 3", first, len(r.run.requests()))
	}
	// The next slot comes while the first two still run.
	r.clock.set(mon7.Add(week))
	r.sch.tick()
	r.noStart()
	missed := byClass(r.runs(third), store.ClassSkippedMissed)
	if len(missed) != 1 || !missed[0].Slot.Equal(mon7) {
		t.Fatalf("queued run's slot: %+v; want skipped_missed at %v", missed, mon7)
	}
	for id := range first {
		if over := byClass(r.runs(id), store.ClassSkippedOverlap); len(over) != 1 {
			t.Fatalf("%s: overlap rows %+v", id, over)
		}
	}
	// A place frees: the third runs for its new slot.
	close(r.run.block)
	req := r.waitStarted()
	if req.InstanceID != third || !req.Slot.Equal(mon7.Add(week)) || req.Trigger != TriggerSchedule {
		t.Fatalf("after a free place: %+v; want %s at the second slot", req, third)
	}
	r.sch.runWG.Wait()
}

// Run now: 3 a day by default, counted in the host's day. The fourth is refused
// before anything starts, with an audited app_run_now refusal naming the limit.
func TestRunNowLimitThreeADay(t *testing.T) {
	r := newRig(t, "catch_up_once", time.Date(2026, 12, 17, 23, 0, 0, 0, ict))
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7)
	for i := 0; i < 3; i++ {
		if left, err := r.sch.RunNowLeft(in.ID); err != nil || left != 3-i {
			t.Fatalf("before run %d: left %d, %v", i+1, left, err)
		}
		if err := r.sch.RunNow(in.ID, "web"); err != nil {
			t.Fatalf("run now %d: %v", i+1, err)
		}
		if req := r.waitStarted(); req.Trigger != TriggerNow || !req.Slot.IsZero() {
			t.Fatalf("run now request %+v", req)
		}
		r.sch.runWG.Wait()
	}
	err := r.sch.RunNow(in.ID, "web")
	var ref *Refused
	if !errors.As(err, &ref) || !strings.Contains(ref.Error(), "3 runs a day") {
		t.Fatalf("fourth: %v; want a refusal naming the limit of 3 a day", err)
	}
	r.noStart()
	if n := len(r.run.requests()); n != 3 {
		t.Fatalf("runner calls = %d; want 3", n)
	}
	if left, _ := r.sch.RunNowLeft(in.ID); left != 0 {
		t.Fatalf("left = %d; want 0", left)
	}
	ev := r.audit.events()
	if len(ev) != 4 {
		t.Fatalf("audit rows %+v; want 3 started + 1 refused", ev)
	}
	for i, e := range ev {
		if e.Action != apps.ActionRunNow || e.Kind != "app" || e.Name != "p/cost" || e.Actor != "web" {
			t.Errorf("row %d: %+v", i, e)
		}
	}
	if d := ev[3].Detail; !strings.HasPrefix(d, "refused") || !strings.Contains(d, "3 runs a day") {
		t.Fatalf("refusal detail %q", d)
	}
	if strings.HasPrefix(ev[0].Detail, "refused") {
		t.Fatalf("started detail %q", ev[0].Detail)
	}
	// Midnight on the host's clock gives three more.
	r.clock.set(time.Date(2026, 12, 18, 0, 0, 1, 0, ict))
	if err := r.sch.RunNow(in.ID, "web"); err != nil {
		t.Fatalf("next host day: %v", err)
	}
	r.waitStarted()
	r.sch.runWG.Wait()

	// A started Run now whose audit row cannot be written does not start.
	r.audit.mu.Lock()
	r.audit.err = errors.New("disk full")
	r.audit.mu.Unlock()
	if err := r.sch.RunNow(in.ID, "web"); err == nil {
		t.Fatal("run now with no audit row started")
	}
	r.noStart()
}

// One run at a time per instance: a Run now while the instance runs is refused.
func TestRunNowRefusedWhileRunning(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7)
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-time.Hour))
	r.run.block = make(chan struct{})
	if err := r.sch.RunNow(in.ID, "web"); err != nil {
		t.Fatal(err)
	}
	r.waitStarted()
	var ref *Refused
	if err := r.sch.RunNow(in.ID, "web"); !errors.As(err, &ref) {
		t.Fatalf("second while running: %v; want refused", err)
	}
	close(r.run.block)
	r.sch.runWG.Wait()
}

// An instance paused for a reconfirm runs nothing; each slot it misses is a
// skipped_reconfirm row (spec §5.2 "never silent"), and Run now is refused.
func TestPausedRecordsSkippedReconfirm(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(week+time.Hour))
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	if err := r.st.SetPaused(in.ID, apps.PausedNeedReconfirm, "v1.1.0 asks for more"); err != nil {
		t.Fatal(err)
	}
	r.sch.tick()
	r.noStart()
	rows := r.runs(in.ID)
	rec := byClass(rows, store.ClassSkippedReconf)
	if len(rec) != 2 || len(rows) != 2 || !rec[0].Slot.Equal(mon7) || !rec[1].Slot.Equal(mon7.Add(week)) {
		t.Fatalf("rows %+v; want skipped_reconfirm for both slots", rows)
	}
	if !strings.Contains(rec[1].Reason, "v1.1.0 asks for more") {
		t.Fatalf("reason %q", rec[1].Reason)
	}
	var ref *Refused
	if err := r.sch.RunNow(in.ID, "web"); !errors.As(err, &ref) {
		t.Fatalf("run now while paused: %v", err)
	}
	// Another pause is not a reconfirm: its rows say paused.
	r2 := newRig(t, "catch_up_once", mon7.Add(time.Hour))
	in2 := r2.addInstance("aaaaaaaaaaaaaaa2", "p", mon7.Add(-24*time.Hour))
	r2.st.SetPaused(in2.ID, apps.PausedBudgetCeiling, "the monthly limit is reached")
	r2.sch.tick()
	if got := byClass(r2.runs(in2.ID), store.ClassSkippedPaused); len(got) != 1 {
		t.Fatalf("budget pause rows %+v", r2.runs(in2.ID))
	}
	if len(r.run.requests())+len(r2.run.requests()) != 0 {
		t.Fatal("a paused instance ran")
	}
}

// Final re-review N1: the pause after a paid step whose charge could not be
// written stays through the next slots and a Run now (each slot a
// skipped_reconfirm row), and the scheduler writes no app_resumed row for it.
func TestUncountedPauseSurvivesSlotsAndRunNow(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(week+time.Hour))
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	if err := r.st.SetPaused(in.ID, apps.PausedNeedReconfirm, store.ReasonPaidUncountedPause); err != nil {
		t.Fatal(err)
	}
	r.sch.tick()
	r.noStart()
	var ref *Refused
	if err := r.sch.RunNow(in.ID, "web"); !errors.As(err, &ref) {
		t.Fatalf("run now while paused: %v", err)
	}
	cur, err := r.st.GetInstance(in.ID)
	if err != nil || cur.Paused != apps.PausedNeedReconfirm || cur.PauseReason != store.ReasonPaidUncountedPause {
		t.Fatalf("instance %+v %v: the pause must hold", cur, err)
	}
	if got := byClass(r.runs(in.ID), store.ClassSkippedReconf); len(got) != 2 {
		t.Fatalf("rows %+v; want skipped_reconfirm for both slots", r.runs(in.ID))
	}
}

// The E5 gate: an instance not approved yet runs no slot and records no row
// for it, and Run now is refused with the gate's words, audited. Its locked
// slots are not "missed" once it opens, also after a restart.
func TestGateClosedRecordsNothing(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7)
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.gate = func(store.Instance) (bool, string) { return false, "Waiting for your trial and approval" }
	r.sch.tick()
	r.noStart()
	if rows := r.runs(in.ID); len(rows) != 0 {
		t.Fatalf("locked slot rows %+v; want none", rows)
	}
	err := r.sch.RunNow(in.ID, "web")
	var ref *Refused
	if !errors.As(err, &ref) || ref.Reason != "Waiting for your trial and approval" {
		t.Fatalf("run now: %v; want the gate's reason", err)
	}
	ev := r.audit.events()
	if len(ev) != 1 || ev[0].Action != apps.ActionRunNow || !strings.Contains(ev[0].Detail, "Waiting for your trial and approval") {
		t.Fatalf("audit %+v", ev)
	}
	// Approved on Tuesday, CuliBox restarts on Wednesday: Monday's locked slot
	// is not caught up.
	r.gate = nil
	r.clock.set(mon7.Add(2 * 24 * time.Hour))
	r.newScheduler(Config{}).tick()
	r.noStart()
	if rows := r.runs(in.ID); len(rows) != 0 {
		t.Fatalf("after approval and restart: %+v; want none", rows)
	}
}

// Slots that pass while an instance is turned off are not missed when it is
// turned on again, also across a restart.
func TestTurnedOffSlotsAreNotMissed(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(-time.Hour))
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.st.SetEnabled(in.ID, false)
	r.sch.tick()
	r.clock.set(mon7.Add(time.Hour))
	r.sch.tick()
	r.st.SetEnabled(in.ID, true)
	r.clock.set(mon7.Add(2 * time.Hour))
	r.newScheduler(Config{}).tick()
	r.noStart()
	if rows := r.runs(in.ID); len(rows) != 0 {
		t.Fatalf("rows %+v; want none", rows)
	}
	var ref *Refused
	r.st.SetEnabled(in.ID, false)
	if err := r.sch.RunNow(in.ID, "web"); !errors.As(err, &ref) {
		t.Fatalf("run now while off: %v", err)
	}
}

// Start runs the ticker on the clock; Stop cancels the running run, records a
// queued slot as skipped_missed, waits for every goroutine and stops its timer.
func TestStartStopLeavesNothing(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(-time.Hour))
	for i, id := range []string{"aaaaaaaaaaaaaaa1", "aaaaaaaaaaaaaaa2", "aaaaaaaaaaaaaaa3"} {
		r.addInstance(id, "p"+string(rune('1'+i)), mon7.Add(-24*time.Hour))
	}
	r.run.block = make(chan struct{}) // never released: only Stop ends them
	before := runtime.NumGoroutine()
	s := r.newScheduler(Config{})
	s.Start()
	s.Start() // a second Start is a no-op
	select {
	case <-r.clock.made:
	case <-time.After(5 * time.Second):
		t.Fatal("Start set no timer")
	}
	if r.clock.live() != 1 {
		t.Fatalf("live timers = %d; want 1", r.clock.live())
	}
	r.clock.set(mon7) // fires the timer
	r.waitStarted()
	r.waitStarted()
	r.noStart()
	s.Stop()
	s.Stop() // idempotent
	if r.clock.live() != 0 {
		t.Fatalf("live timers after Stop = %d", r.clock.live())
	}
	var crashed, queuedMissed int
	for _, id := range []string{"aaaaaaaaaaaaaaa1", "aaaaaaaaaaaaaaa2", "aaaaaaaaaaaaaaa3"} {
		for _, x := range r.runs(id) {
			switch {
			case x.State == store.StateFailed && x.Class == store.ClassCrash:
				crashed++
			case x.State == store.StateSkipped && x.Class == store.ClassSkippedMissed:
				queuedMissed++
			}
		}
	}
	if crashed != 2 || queuedMissed != 1 {
		t.Fatalf("after Stop: %d cancelled runs, %d queued slots recorded; want 2 and 1", crashed, queuedMissed)
	}
	var ref *Refused
	if err := s.RunNow("aaaaaaaaaaaaaaa1", "web"); !errors.As(err, &ref) {
		t.Fatalf("run now after Stop: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Fatalf("goroutines %d after Stop; %d before Start", n, before)
	}
}

var _ Runner = (*runner.Runner)(nil)

// Halt is Stop's first half, done before it returns: no run starts after it
// (a Run now is refused, nothing queued is dispatched) and the running runs
// are cancelled; Stop then only waits. The apps engine halts in its shutdown
// step and waits later, so nothing starts in between.
func TestHaltStopsDispatchAtOnce(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(-time.Hour))
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p1", mon7.Add(-24*time.Hour))
	r.run.block = make(chan struct{}) // only the cancel ends it
	// A failing test must not hang in the rig's Stop: the release runs first.
	t.Cleanup(func() { close(r.run.block) })
	if err := r.sch.RunNow(in.ID, "web"); err != nil {
		t.Fatal(err)
	}
	r.waitStarted()
	r.sch.Halt()
	var ref *Refused
	if err := r.sch.RunNow(in.ID, "web"); !errors.As(err, &ref) || ref.Reason != "CuliBox is stopping" {
		t.Fatalf("Run now after Halt: %v", err)
	}
	r.noStart()
	done := make(chan struct{})
	go func() { r.sch.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop after Halt did not return: the running run was not cancelled")
	}
	rows := r.runs(in.ID)
	if len(rows) != 1 || rows[0].State != store.StateFailed || rows[0].Class != store.ClassCrash {
		t.Fatalf("runs after Halt and Stop: %+v", rows)
	}
}
