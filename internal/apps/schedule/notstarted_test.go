package schedule

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/permission"
)

// Slice E review m7: the "not started" row of an accepted Run now or Run
// trial that the runner refused before its claim says why in the person's
// words, as an up-front refusal does: never an internal error's text with its
// "apps store:" or "runner:" prefix.
func TestNotStartedAuditUsesThePersonsWords(t *testing.T) {
	for _, c := range []struct {
		name  string
		err   error
		setup func(r *rig, in store.Instance)
		want  string
	}{
		{"turned off since", store.ErrNotRunnable, func(r *rig, in store.Instance) { r.st.SetEnabled(in.ID, false) },
			"this app is turned off in this project"},
		{"paused since", store.ErrNotRunnable, func(r *rig, in store.Instance) {
			r.st.SetPaused(in.ID, apps.PausedBudgetCeiling, ceilingReason)
		}, "this app is paused: " + ceilingReason},
		{"back in trial", store.ErrNotApproved, nil, apps.ReasonWaitingApproval},
		{"no record", store.ErrNoRequest, nil, apps.ReasonWaitingApproval},
		{"in trial", permission.ErrTrialOnly, nil, apps.ReasonWaitingApproval},
		{"ended since", fmt.Errorf("claim: %w", permission.ErrEnded), nil, "The approval ended: renew it to let the app run again"},
		{"the clock went back", permission.ErrNotYet, nil, apps.ReasonNotYet},
		{"trial approved since", store.ErrAlreadyApproved, nil, reasonApproved},
		{"already running", store.ErrBusy, nil, "this app is already running"},
		{"not in the catalog", runner.ErrNoApp, nil, "the app is no longer in the catalog"},
		{"another version", runner.ErrVersion, nil, "the app's version is not the one confirmed for this project"},
		{"wrapped store error", fmt.Errorf("claim: %w", errors.New("apps store: disk I/O error")), nil, "claim: disk I/O error"},
		{"wrapped runner error", fmt.Errorf("readying: %w", errors.New("runner: no egress service")), nil, "readying: no egress service"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, "catch_up_once", mon7.Add(time.Hour))
			in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
			if c.setup != nil {
				c.setup(r, in)
			}
			r.sch.mu.Lock()
			r.sch.refusedByRunner(&job{instanceID: in.ID, trigger: TriggerNow}, c.err)
			r.sch.mu.Unlock()
			ev := r.audit.events()
			if len(ev) != 1 {
				t.Fatalf("audit %+v; want one not-started row", ev)
			}
			d := ev[0].Detail
			if strings.Contains(d, "apps store:") || strings.Contains(d, "runner:") || d != "not started: "+c.want {
				t.Fatalf("detail %q; want %q", d, "not started: "+c.want)
			}
		})
	}
}

// Through Run now: the runner's refusal reaches the row in the person's words.
func TestRunNowNotStartedHasNoInternalPrefix(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(time.Hour))
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	r.run.err = runner.ErrVersion
	if err := r.sch.RunNow(in.ID, "web"); err != nil {
		t.Fatal(err)
	}
	r.sch.runWG.Wait()
	ev := r.audit.events()
	if len(ev) != 2 || ev[1].Detail != "not started: the app's version is not the one confirmed for this project" {
		t.Fatalf("audit %+v", ev)
	}
}

// Slice E re-review: a scheduled slot the runner refused before its claim
// records its missed row in the person's words too (the row reaches the
// card), never with the "runner:" or "apps store:" prefix.
func TestScheduledMissedRowHasNoInternalPrefix(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{runner.ErrNoApp, "missed: the run could not start: the app is no longer in the catalog"},
		{runner.ErrVersion, "missed: the run could not start: the app's version is not the one confirmed for this project"},
		{fmt.Errorf("claim: %w", errors.New("apps store: disk I/O error")), "missed: the run could not start: claim: disk I/O error"},
	} {
		r := newRig(t, "catch_up_once", mon7) // on time: a schedule run
		in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
		r.run.err = c.err
		r.sch.tick()
		r.sch.runWG.Wait()
		missed := byClass(r.runs(in.ID), store.ClassSkippedMissed)
		if len(missed) != 1 || missed[0].Reason != c.want {
			t.Fatalf("%v: rows %+v; want one skipped_missed %q", c.err, r.runs(in.ID), c.want)
		}
	}
}

// A slot that finds no approval in force at its claim stays quiet, as the
// closed gate would have left it; one that finds it ended does not
// (TestSlotWhoseClaimFindsTheEndIsRecorded).
func TestSlotWithoutAnApprovalInForceIsQuiet(t *testing.T) {
	for _, err := range []error{store.ErrNotApproved, store.ErrNoRequest, permission.ErrTrialOnly, permission.ErrNotYet} {
		r := newRig(t, "catch_up_once", mon7)
		in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
		r.run.err = err
		r.sch.tick()
		r.sch.runWG.Wait()
		if rows := r.runs(in.ID); len(rows) != 0 {
			t.Errorf("%v: rows %+v", err, rows)
		}
	}
}

// A run that was taken and then could not start is kept for the card until a run is
// asked for again.
func TestNotStartedIsKeptUntilTheNextRun(t *testing.T) {
	r := newRig(t, "catch_up_once", mon7.Add(time.Hour))
	in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
	other := r.addInstance("aaaaaaaaaaaaaaa2", "q", mon7.Add(-24*time.Hour))
	press := func(err error) {
		t.Helper()
		r.run.mu.Lock()
		r.run.err = err
		r.run.mu.Unlock()
		if err := r.sch.RunNow(in.ID, "web"); err != nil {
			t.Fatal(err)
		}
		r.sch.runWG.Wait()
	}
	if n, ok := r.sch.NotStarted(in.ID); ok {
		t.Fatalf("nothing was asked for: %+v", n)
	}
	press(fmt.Errorf("readying: %w", &runner.Unready{Words: "the box VM is restarting"}))
	want := NotStart{At: mon7.Add(time.Hour), Trigger: TriggerNow, Text: "the box VM is restarting"}
	if n, ok := r.sch.NotStarted(in.ID); !ok || !n.At.Equal(want.At) || n.Trigger != want.Trigger || n.Text != want.Text {
		t.Errorf("%+v, %v; want %+v", n, ok, want)
	}
	if ev := r.audit.events(); ev[len(ev)-1].Detail != "not started: "+want.Text {
		t.Errorf("the Activity log says %q", ev[len(ev)-1].Detail)
	}
	if n, ok := r.sch.NotStarted(other.ID); ok {
		t.Errorf("another app: %+v", n)
	}
	press(nil)
	if n, ok := r.sch.NotStarted(in.ID); ok {
		t.Errorf("a run has started since: %+v", n)
	}
}

// An error with no words for a person can name a path: the card gets a fixed sentence.
// What the card says by itself while it lasts (turned off, paused, no approval) is not
// kept: it would come back when the app is on again. The Activity log keeps its row.
func TestNotStartedOfAPress(t *testing.T) {
	const path = "open /srv/data/apps/x.json: permission denied"
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"an unknown error": {errors.New(path), reasonUnknown},
		"another version":  {runner.ErrVersion, "the app's version is not the one confirmed for this project"},
		"turned off":       {store.ErrNotRunnable, ""},
		"stopped":          {store.ErrNotApproved, ""},
		"ended":            {permission.ErrEnded, ""},
		"another run":      {store.ErrBusy, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, "catch_up_once", mon7.Add(time.Hour))
			in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
			r.sch.mu.Lock()
			r.sch.refusedByRunner(&job{instanceID: in.ID, trigger: TriggerNow}, tc.err)
			r.sch.mu.Unlock()
			if n, ok := r.sch.NotStarted(in.ID); ok != (tc.want != "") || n.Text != tc.want || !n.Slot.IsZero() {
				t.Errorf("%+v, %v; want %q", n, ok, tc.want)
			}
			if ev := r.audit.events(); len(ev) != 1 || !strings.HasPrefix(ev[0].Detail, "not started: ") {
				t.Errorf("audit %+v", ev)
			}
		})
	}
}

// A run of the schedule that could not start is kept too; a slot that stays quiet, or
// is skipped for what the card says already, is not.
func TestNotStartedOfASlot(t *testing.T) {
	for name, tc := range map[string]struct {
		start time.Time
		err   error
		want  NotStart
	}{
		"on time":          {mon7, runner.ErrVersion, NotStart{Trigger: TriggerSchedule, Text: "the app's version is not the one confirmed for this project"}},
		"caught up":        {mon7.Add(time.Hour), runner.ErrVersion, NotStart{Trigger: TriggerCatchUp, Text: "the app's version is not the one confirmed for this project"}},
		"the VM is off":    {mon7, runner.ErrVMOff, NotStart{}},
		"unknown":          {mon7, errors.New("open /srv/x: no"), NotStart{Trigger: TriggerSchedule, Text: reasonUnknown}},
		"unknown, later":   {mon7.Add(time.Hour), errors.New("open /srv/x: no"), NotStart{Trigger: TriggerCatchUp, Text: reasonUnknown}},
		"no approval":      {mon7, permission.ErrEnded, NotStart{}},
		"turned off since": {mon7, store.ErrNotRunnable, NotStart{}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, "catch_up_once", tc.start)
			in := r.addInstance("aaaaaaaaaaaaaaa1", "p", mon7.Add(-24*time.Hour))
			r.run.err = tc.err
			r.sch.tick()
			r.sch.runWG.Wait()
			n, ok := r.sch.NotStarted(in.ID)
			if ok != (tc.want.Text != "") || n.Trigger != tc.want.Trigger || n.Text != tc.want.Text {
				t.Errorf("%+v, %v; want %+v", n, ok, tc.want)
			}
			if ok && !n.Slot.Equal(mon7) {
				t.Errorf("slot %v", n.Slot)
			}
		})
	}
}
