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

// The approval ended between the look and the claim: the slot has its row too.
func TestSlotWhoseClaimFindsTheEndIsRecorded(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7)
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.run.err = permission.ErrEnded
	r.sch.tick()
	r.sch.runWG.Wait()
	rows := r.runs(in.ID)
	if len(rows) != 1 || rows[0].Class != store.ClassSkippedEnded || !strings.HasPrefix(rows[0].Reason, "the approval ended") {
		t.Fatalf("rows %+v; want one skipped_ended", rows)
	}
}
