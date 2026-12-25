package schedule

import (
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/permission"
)

// endedLive is what the project gives while the app's newest approval is r with
// its end at end; the gate is the real one.
func (r *rig) endedLive(end time.Time) {
	r.live = func(in store.Instance) apps.Live {
		q := permission.Request{Mode: permission.Reusable, State: permission.Approved, Term: permission.Term90Days,
			NeedsHash: in.NeedsHash, TrialRun: in.ApprovedTrialRun, StartsAt: end.Add(-90 * 24 * time.Hour), EndsAt: end}
		return apps.Live{Now: r.clock.Now(), Request: &q}
	}
	r.decide = apps.ApprovalDecision
}

// A slot that comes after the approval ended runs nothing and is in the history,
// once, with the day it ended; a restart does not write it again.
func TestSlotAfterTheApprovalEndedIsRecorded(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7)
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	end := mon7.Add(-time.Hour)
	r.endedLive(end)
	r.sch.tick()
	r.sch.tick()
	r.newScheduler(Config{}).tick()
	r.noStart()
	rows := r.runs(in.ID)
	if len(rows) != 1 || rows[0].State != store.StateSkipped || rows[0].Class != store.ClassSkippedEnded ||
		rows[0].Trigger != TriggerSchedule || !rows[0].Slot.Equal(mon7) {
		t.Fatalf("rows %+v; want one skipped_ended for the slot", rows)
	}
	if want := "the approval ended on " + end.Local().Format("2 Jan 2006"); rows[0].Reason != want {
		t.Fatalf("reason %q; want %q", rows[0].Reason, want)
	}
	// Its record was moved to ended by the minute's work: the same row.
	r.live = func(in store.Instance) apps.Live {
		return apps.Live{Now: r.clock.Now(), Request: &permission.Request{Mode: permission.Reusable, State: permission.Ended,
			Term: permission.Term90Days, NeedsHash: in.NeedsHash, TrialRun: in.ApprovedTrialRun, EndsAt: end}}
	}
	r.clock.set(mon7.Add(week))
	r.sch.tick()
	r.noStart()
	if got := byClass(r.runs(in.ID), store.ClassSkippedEnded); len(got) != 2 || !got[1].Slot.Equal(mon7.Add(week)) || got[1].Reason != rows[0].Reason {
		t.Fatalf("rows %+v; want a second skipped_ended", r.runs(in.ID))
	}
	// Renewed: nothing of before is caught up, and the next slot runs.
	r.live, r.decide = nil, nil
	r.sch.tick()
	r.noStart()
	r.clock.set(mon7.Add(2 * week))
	r.sch.tick()
	if req := r.waitStarted(); req.Trigger != TriggerSchedule {
		t.Fatalf("trigger %q after the renewal", req.Trigger)
	}
	r.sch.runWG.Wait()
}

// CuliBox was off across the end: a slot before it was missed, not refused, and
// none is caught up.
func TestSlotsMissedBeforeTheEndSayMissed(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(3*week+time.Hour))
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.endedLive(mon7.Add(2 * week)) // the end is the slot's own second: it is over
	r.sch.tick()
	r.noStart()
	missed, ended := byClass(r.runs(in.ID), store.ClassSkippedMissed), byClass(r.runs(in.ID), store.ClassSkippedEnded)
	if len(missed) != 2 || !missed[0].Slot.Equal(mon7) || !missed[1].Slot.Equal(mon7.Add(week)) || missed[0].Reason != reasonMissed {
		t.Fatalf("missed %+v; want the two slots before the end", missed)
	}
	if len(ended) != 2 || !ended[0].Slot.Equal(mon7.Add(2*week)) || !ended[1].Slot.Equal(mon7.Add(3*week)) {
		t.Fatalf("ended %+v; want the two slots from the end on", ended)
	}
}

// A slot seen on time by a look that came just after the end was not missed.
func TestSlotJustBeforeTheEndIsNotMissed(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(40*time.Second))
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.endedLive(mon7.Add(20 * time.Second))
	r.sch.tick()
	r.noStart()
	if rows := r.runs(in.ID); len(rows) != 1 || rows[0].Class != store.ClassSkippedEnded {
		t.Fatalf("rows %+v; want one skipped_ended", rows)
	}
}

// Only an end is said: an app in trial, stopped, or whose project changed keeps
// its slots quiet, as before.
func TestOtherClosedGatesStayQuiet(t *testing.T) {
	for _, state := range []permission.State{permission.Trial, permission.Stopped, permission.Void} {
		r := newRig(t, "catch_up_once", mon7)
		in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
		r.decide = apps.ApprovalDecision
		r.live = func(in store.Instance) apps.Live {
			return apps.Live{Now: r.clock.Now(), Request: &permission.Request{Mode: permission.Reusable, State: state, Term: permission.Term90Days,
				NeedsHash: in.NeedsHash, TrialRun: in.ApprovedTrialRun, StartsAt: mon7.Add(-91 * 24 * time.Hour), EndsAt: mon7.Add(-24 * time.Hour)}}
		}
		r.sch.tick()
		r.noStart()
		if rows := r.runs(in.ID); len(rows) != 0 {
			t.Errorf("%s: rows %+v; want none", state, rows)
		}
	}
}

// The approval ended between the look and the claim: the slot has its row too,
// with the day when the record has it.
func TestSlotWhoseClaimFindsTheEndIsRecorded(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7)
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	q, err := r.st.LatestRequest(in.ID)
	if err != nil {
		t.Fatal(err)
	}
	claim := func(at time.Time, want string) {
		t.Helper()
		r.clock.set(at)
		r.sch.tick()
		r.sch.runWG.Wait()
		rows := r.runs(in.ID)
		if got := rows[len(rows)-1]; got.Class != store.ClassSkippedEnded || !got.Slot.Equal(at) || got.Reason != want {
			t.Fatalf("row %+v; want skipped_ended %q", got, want)
		}
	}
	r.run.err = permission.ErrEnded
	claim(mon7, "the approval ended") // the record names no end
	last := q.ID
	if q.ID, err = permission.NewID(); err != nil {
		t.Fatal(err)
	}
	q.Term, q.StartsAt, q.EndsAt = permission.Term90Days, approvedAt, permission.Term90Days.End(approvedAt)
	if err := r.st.ReplaceRequest(in.ID, last, permission.Ended, q); err != nil {
		t.Fatal(err)
	}
	claim(mon7.Add(week), "the approval ended on "+q.EndsAt.Local().Format("2 Jan 2006"))
	if rows := r.runs(in.ID); len(rows) != 2 {
		t.Fatalf("rows %+v; want one for each slot", rows)
	}
}

// 01:30 comes twice on the night the clocks go back: one row, wherever between
// the two the approval ended.
func TestEndedOnTheNightTheClocksGoBack(t *testing.T) {
	ny := newYork(t)
	first := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC) // 01:30 EDT; an hour later it is 01:30 EST
	for _, end := range []time.Time{first.Add(30 * time.Minute), first.Add(12 * time.Hour)} {
		r := dailyRig(t, ny, "01:30", "catch_up_once", first.Add(61*time.Minute))
		if end.After(r.clock.Now()) {
			r.clock.set(end.Add(time.Minute))
		}
		in := r.addInstance("aaaaaaaaaaaaaaa1", "p", first.Add(-time.Hour))
		r.endedLive(end)
		r.sch.tick()
		r.noStart()
		if rows := r.runs(in.ID); len(rows) != 1 || rows[0].Class != store.ClassSkippedMissed || !rows[0].Slot.Equal(first) {
			t.Errorf("end %v: rows %+v; want one skipped_missed", end, rows)
		}
	}
}

// Many slots on both sides of the end: each side has its own summary row.
func TestManySlotsAcrossTheEnd(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(29*week+time.Hour))
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.endedLive(mon7.Add(15 * week))
	r.sch.tick()
	r.noStart()
	for class, first := range map[string]time.Time{store.ClassSkippedMissed: mon7, store.ClassSkippedEnded: mon7.Add(15 * week)} {
		rows := byClass(r.runs(in.ID), class)
		if len(rows) != maxRows+1 || !strings.Contains(rows[0].Reason, "and 5 earlier slots of the same kind, "+first.In(ict).Format("2006-01-02 15:04")) ||
			!rows[maxRows].Slot.Equal(first.Add(14*week)) {
			t.Errorf("%s: rows %+v; want a summary of 5 and the newest %d", class, rows, maxRows)
		}
	}
}

// A slot LateAfter old was missed, as for an app that may run; an end that is
// not known names no day and leaves nothing out.
func TestEndedAtLateAfterAndWithoutADay(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(LateAfter))
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.endedLive(mon7.Add(time.Minute))
	r.sch.tick()
	r.noStart()
	if rows := r.runs(in.ID); len(rows) != 1 || rows[0].Class != store.ClassSkippedMissed {
		t.Fatalf("rows %+v; want one skipped_missed", rows)
	}
	r.live = func(in store.Instance) apps.Live {
		return apps.Live{Now: r.clock.Now(), Request: &permission.Request{Mode: permission.Reusable, State: permission.Ended,
			Term: permission.Term90Days, NeedsHash: in.NeedsHash, TrialRun: in.ApprovedTrialRun, EndsAt: r.clock.Now().Add(week)}}
	}
	r.clock.set(mon7.Add(week))
	r.sch.tick()
	r.noStart()
	if rows := byClass(r.runs(in.ID), store.ClassSkippedEnded); len(rows) != 1 || rows[0].Reason != "the approval ended" {
		t.Fatalf("rows %+v; want one skipped_ended without a day", rows)
	}
}

// A new time of day after the end: still one row for a slot.
func TestRetimeAfterTheEnd(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7)
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.endedLive(mon7.Add(-time.Hour))
	r.sch.tick()
	if err := r.sch.Retime(in.ID, func() error { return r.st.SetScheduleHHMM(in.ID, "09:00") }); err != nil {
		t.Fatal(err)
	}
	r.clock.set(mon7.Add(3 * time.Hour))
	r.sch.tick()
	next := mon7.Add(week + 2*time.Hour)
	r.clock.set(next)
	r.sch.tick()
	r.noStart()
	rows := r.runs(in.ID)
	if len(rows) != 2 || !rows[0].Slot.Equal(mon7) || !rows[1].Slot.Equal(next) {
		t.Fatalf("rows %+v; want this week's old time and next week's new one", rows)
	}
}
