package apps

import (
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/catalog"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/permission"
)

// Turning an app off is remembered also when no approval record is live then:
// what was approved and what ran before says nothing about the app after it.

func needsYouCatalog(t *testing.T) *catalog.Catalog {
	return fixtureCatalog(t, func(y string) string { return "notify: needs_you\n" + y })
}

// silent is the news that the app has not looked, nil for none.
func (r *rig) silent(t *testing.T) *store.News {
	t.Helper()
	list, err := r.st.ListNews(r.clock().Add(-24*time.Hour), r.clock())
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range list {
		if n.Silent && !n.Again {
			return &n
		}
	}
	return nil
}

func (r *rig) after(d time.Duration) { r.at(r.clock().Add(d)) }

// looked turns the app on, approves it and lets one run succeed.
func (r *rig) looked(t *testing.T) store.Instance {
	t.Helper()
	in := r.turnOn(t, permission.Term90Days)
	r.approve(t, in)
	r.after(time.Hour)
	if err := r.st.InsertRun(store.Run{ID: newHex(t), InstanceID: in.ID, Trigger: "schedule", State: store.StateSucceeded,
		AppVersion: in.Version, CreatedAt: r.clock(), StartedAt: r.clock(), EndedAt: r.clock()}); err != nil {
		t.Fatal(err)
	}
	return r.get(t, in.ID)
}

func TestSilentNotAfterTurnedOffWhileWaiting(t *testing.T) {
	r := newRig(t, needsYouCatalog(t))
	in := r.looked(t)
	r.signsAs("arn:aws:iam::123456789012:role/other")
	r.after(48 * time.Hour)
	r.tick(t)
	if got := r.get(t, in.ID); got.Paused != PausedNeedReconfirm {
		t.Fatalf("not paused for a confirm: %q", got.Paused)
	}
	if r.silent(t) == nil {
		t.Fatal("a wait of two days is not silent, so this test says nothing")
	}
	r.stop(t)
	r.after(72 * time.Hour)
	r.turnOn(t, permission.Term90Days)
	if q := r.latest(t, in.ID); q.State != permission.Trial {
		t.Fatalf("on again: %s, want in trial", q.State)
	}
	for range 3 {
		if n := r.silent(t); n != nil {
			t.Fatalf("on again and in trial: %+v", n)
		}
		r.after(24 * time.Hour)
	}
}

func TestSilentNotAfterTurnedOffAfterTheEnd(t *testing.T) {
	r := newRig(t, needsYouCatalog(t))
	in := r.looked(t)
	r.after(91 * 24 * time.Hour)
	r.tick(t)
	if q := r.latest(t, in.ID); q.State != permission.Ended {
		t.Fatalf("the approval did not end: %s", q.State)
	}
	r.stop(t)
	r.after(72 * time.Hour)
	r.signsAs("arn:aws:iam::123456789012:role/other") // so it is in trial again
	again := r.turnOn(t, permission.Term90Days)
	r.after(24 * time.Hour)
	r.approve(t, again)
	approved := r.clock()
	r.after(time.Hour)
	if n := r.silent(t); n != nil {
		t.Fatalf("an hour after the new approval: %+v", n)
	}
	r.after(24 * time.Hour)
	if n := r.silent(t); n == nil || !n.LastLook.Equal(approved) {
		t.Fatalf("a day after it: %+v, want the look counted from %v", n, approved)
	}
}

// Turned on again for the same, the app goes on approved: the 24 hours start
// then.
func TestSilentNotWhenTurnedOnAgainApproved(t *testing.T) {
	r := newRig(t, needsYouCatalog(t))
	in := r.looked(t)
	r.after(91 * 24 * time.Hour)
	r.tick(t)
	r.stop(t)
	r.after(72 * time.Hour)
	r.turnOn(t, permission.Term90Days)
	if q := r.latest(t, in.ID); q.State != permission.Approved {
		t.Fatalf("on again: %s, want approved", q.State)
	}
	r.after(time.Hour)
	if n := r.silent(t); n != nil {
		t.Fatalf("an hour after turning on: %+v", n)
	}
	r.after(24 * time.Hour)
	if r.silent(t) == nil {
		t.Fatal("a day after it: not told")
	}
}
