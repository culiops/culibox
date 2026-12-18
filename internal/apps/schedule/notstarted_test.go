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
