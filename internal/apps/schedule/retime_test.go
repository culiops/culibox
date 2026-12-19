package schedule

import (
	"errors"
	"testing"
	"time"
)

// R16 with E1's carry: changing an instance's time of day never gives a
// second run on a day whose slot was already answered, and never catches up
// at once a new time that is already past today. The scheduler forgets the
// start point it kept in memory, so the next look reads the store.
func TestRetimeNeverRunsTwiceADay(t *testing.T) {
	const id = "aaaaaaaaaaaaaaa1"
	setTime := func(r *rig, hhmm string) func() error {
		return func() error { return r.st.SetScheduleHHMM(id, hhmm) }
	}

	t.Run("later, after today's run", func(t *testing.T) {
		r := newRig(t, "catch_up_once", mon7.Add(-time.Hour))
		r.addInstance(id, "p", mon7.Add(-24*time.Hour))
		r.sch.tick()
		r.clock.set(mon7)
		r.sch.tick()
		if req := r.waitStarted(); !req.Slot.Equal(mon7) {
			t.Fatalf("run %+v; want the 07:00 slot", req)
		}
		r.sch.runWG.Wait()
		r.clock.set(mon7.Add(time.Hour))
		r.sch.tick()
		if err := r.sch.Retime(id, setTime(r, "09:00")); err != nil {
			t.Fatal(err)
		}
		r.clock.set(mon7.Add(2*time.Hour + time.Minute))
		r.sch.tick()
		r.noStart()
		r.newScheduler(Config{}).tick() // a restart reads the store
		r.noStart()
		// Next Monday it runs at the new time.
		r.clock.set(mon7.Add(week + 2*time.Hour))
		r.sch.tick()
		if req := r.waitStarted(); !req.Slot.Equal(mon7.Add(week + 2*time.Hour)) {
			t.Fatalf("next week's run %+v; want 09:00", req)
		}
	})

	t.Run("earlier than now, before today's run", func(t *testing.T) {
		r := newRig(t, "catch_up_once", mon7.Add(-30*time.Minute))
		r.addInstance(id, "p", mon7.Add(-24*time.Hour))
		r.sch.tick()
		if err := r.sch.Retime(id, setTime(r, "06:00")); err != nil {
			t.Fatal(err)
		}
		r.clock.set(mon7.Add(-29 * time.Minute))
		r.sch.tick()
		r.noStart()
		if rows := r.runs(id); len(rows) != 0 {
			t.Fatalf("rows %+v; want none (no catch-up of a time already past)", rows)
		}
		r.clock.set(mon7.Add(week - time.Hour))
		r.sch.tick()
		if req := r.waitStarted(); !req.Slot.Equal(mon7.Add(week - time.Hour)) {
			t.Fatalf("next week's run %+v; want 06:00", req)
		}
	})

	t.Run("later, before today's run", func(t *testing.T) {
		r := newRig(t, "catch_up_once", mon7.Add(-30*time.Minute))
		r.addInstance(id, "p", mon7.Add(-24*time.Hour))
		r.sch.tick()
		if err := r.sch.Retime(id, setTime(r, "09:00")); err != nil {
			t.Fatal(err)
		}
		// A second change the same morning still runs today.
		r.clock.set(mon7.Add(-20 * time.Minute))
		if err := r.sch.Retime(id, setTime(r, "10:00")); err != nil {
			t.Fatal(err)
		}
		r.clock.set(mon7)
		r.sch.tick()
		r.noStart()
		r.clock.set(mon7.Add(3 * time.Hour))
		r.sch.tick()
		if req := r.waitStarted(); !req.Slot.Equal(mon7.Add(3 * time.Hour)) {
			t.Fatalf("run %+v; want today's 10:00", req)
		}
	})

	t.Run("a failed save changes nothing", func(t *testing.T) {
		r := newRig(t, "catch_up_once", mon7.Add(-time.Hour))
		in := r.addInstance(id, "p", mon7.Add(-24*time.Hour))
		boom := errors.New("audit down")
		if err := r.sch.Retime(id, func() error { return boom }); !errors.Is(err, boom) {
			t.Fatalf("Retime = %v", err)
		}
		if last, _ := r.st.LastSlot(in.ID); !last.IsZero() {
			t.Fatalf("a refused change noted a quiet slot %v", last)
		}
	})
}
