package apps

import (
	"errors"
	"testing"
)

// R16 (spec §10.8): the person may change only the time of day of an app's
// schedule, when the manifest's cron has a single minute and hour. The change
// is audited first (fail closed) and stores the new "HH:MM".
func TestSetScheduleTime(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	if in.ScheduleHHMM != "07:00" {
		t.Fatalf("enabled at %q", in.ScheduleHHMM)
	}
	for _, bad := range []string{"", "7:00", "24:00", "07:60", "07-00", "0700", " 07:00", "07:00 ", "+7:00", "-1:00", "07:0x"} {
		if _, err := r.svc.SetScheduleTime("proj", "fixture", bad, "web"); !errors.Is(err, ErrBadTime) {
			t.Errorf("%q: %v; want ErrBadTime", bad, err)
		}
	}
	if _, err := r.svc.SetScheduleTime("proj", "nope", "08:30", "web"); !errors.Is(err, ErrNoInstance) {
		t.Errorf("unknown app: %v", err)
	}
	base := len(r.au.events)
	r.au.failOn = ActionSchedule
	if _, err := r.svc.SetScheduleTime("proj", "fixture", "08:30", "web"); err == nil {
		t.Fatal("changed with the audit down")
	}
	if got := r.get(t, in.ID); got.ScheduleHHMM != "07:00" {
		t.Fatalf("time %q after a refused change", got.ScheduleHHMM)
	}
	r.au.failOn = ""
	got, err := r.svc.SetScheduleTime("proj", "fixture", "08:30", "web")
	if err != nil {
		t.Fatal(err)
	}
	if got.ScheduleHHMM != "08:30" || r.get(t, in.ID).ScheduleHHMM != "08:30" {
		t.Fatalf("time %q", got.ScheduleHHMM)
	}
	if len(r.au.events) != base+1 {
		t.Fatalf("audit rows %v", r.au.actions()[base:])
	}
	e := r.au.events[base]
	if e.Action != "app_schedule" || e.Kind != "app" || e.Name != "proj/fixture" || e.Actor != "web" || e.Detail != "07:00 to 08:30" {
		t.Fatalf("audit row %+v", e)
	}
	// The same time again changes nothing and writes nothing.
	if _, err := r.svc.SetScheduleTime("proj", "fixture", "08:30", "web"); err != nil || len(r.au.events) != base+1 {
		t.Fatalf("same time: %v, rows %v", err, r.au.actions()[base:])
	}
	// The approval stays: the time is in no needs hash.
	if got := r.get(t, in.ID); got.NeedsHash != in.NeedsHash {
		t.Fatal("the needs hash changed with the time")
	}
}

// A cron whose minute or hour is not a single number has no time to change.
func TestSetScheduleTimeFixedCron(t *testing.T) {
	cat := fixtureCatalog(t, func(y string) string {
		return replaceOnce(t, y, `default: "0 7 * * 1"`, `default: "0 7,19 * * 1"`)
	})
	r := newRig(t, cat)
	r.enable(t, "proj")
	if _, err := r.svc.SetScheduleTime("proj", "fixture", "08:30", "web"); !errors.Is(err, ErrTimeFixed) {
		t.Fatalf("fixed cron: %v; want ErrTimeFixed", err)
	}
}
