package store

import (
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/permission"
)

// newsRun adds a run of in that ended at.
func newsRun(t *testing.T, s *Store, in Instance, id, trigger, state string, at time.Time) {
	t.Helper()
	r := Run{ID: id, InstanceID: in.ID, Trigger: trigger, State: state, Reason: "words of the app",
		AppVersion: "1.0.0", CreatedAt: at.Add(-5 * time.Minute), StartedAt: at.Add(-5 * time.Minute), EndedAt: at}
	if state == StateSkipped {
		r.StartedAt = time.Time{}
	}
	if err := s.InsertRun(r); err != nil {
		t.Fatalf("InsertRun(%s): %v", id, err)
	}
}

func listNews(t *testing.T, s *Store, now time.Time) []string {
	t.Helper()
	list, err := s.ListNews(now.Add(-24*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range list {
		if n.InstanceID == "" || n.Project == "" || n.App == "" || n.At.IsZero() {
			t.Errorf("a field is missing: %+v", n)
		}
		out = append(out, strings.TrimSpace(n.RunID+" "+n.State+n.RequestID))
	}
	return out
}

func wantNews(t *testing.T, when string, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("%s: got %q, want %q", when, got, want)
	}
}

func TestListNewsRuns(t *testing.T) {
	s, _ := openTemp(t)
	clockAt(s, reqT0)
	in := inst("i1", "proj", "cost")
	insertApproved(t, s, in)
	off := inst("i2", "proj", "other")
	insertApproved(t, s, off)
	now := reqT0.Add(48 * time.Hour)

	newsRun(t, s, in, "r-old", "schedule", StateFailed, now.Add(-25*time.Hour))
	newsRun(t, s, in, "r-fail", "schedule", StateFailed, now.Add(-3*time.Hour))
	newsRun(t, s, in, "r-trial", TriggerTrial, StateFailed, now.Add(-2*time.Hour))
	newsRun(t, s, in, "r-skip", "schedule", StateSkipped, now.Add(-2*time.Hour))
	newsRun(t, s, in, "r-ok", "now", StateSucceeded, now.Add(-time.Hour))
	newsRun(t, s, off, "r-off", "schedule", StateFailed, now.Add(-time.Hour))
	// Cut off by a stop of a week: it ended when CuliBox started again.
	if err := s.InsertRun(Run{ID: "r-cut", InstanceID: in.ID, Trigger: "schedule", State: StateFailed, Class: ClassCrash,
		AppVersion: "1.0.0", CreatedAt: now.Add(-7 * 24 * time.Hour), EndedAt: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertRun(Run{ID: "r-now", InstanceID: in.ID, Trigger: "schedule", State: StateRunning, NeedsHash: in.NeedsHash,
		AppVersion: "1.0.0", CreatedAt: now, StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetEnabled(off.ID, false); err != nil {
		t.Fatal(err)
	}

	wantNews(t, "one app on", listNews(t, s, now), "r-fail failed", "r-ok succeeded", "r-cut failed")
	if got, err := s.AppsOn("proj"); err != nil || len(got) != 1 || got[0] != "cost" {
		t.Errorf("AppsOn = %v, %v", got, err)
	}
	if got, err := s.AppsOn("nope"); err != nil || len(got) != 0 {
		t.Errorf("AppsOn of a project without apps = %v, %v", got, err)
	}
}

func TestListNewsApprovals(t *testing.T) {
	s, _ := openTemp(t)
	clock := clockAt(s, reqT0)
	in := inst("i1", "proj", "cost")
	insertApproved(t, s, in)
	r := wantState(t, s, "req-i1", permission.Approved)
	if r.EndsAt.IsZero() {
		t.Fatal("the approval has no end")
	}

	wantNews(t, "before its end", listNews(t, s, r.EndsAt.Add(-time.Minute)))
	*clock = r.EndsAt.Add(time.Minute)
	wantNews(t, "past its end, its record not moved yet", listNews(t, s, *clock), "req-i1")
	if ok, err := s.MoveRequest("req-i1", permission.Approved, permission.Ended, *clock); !ok || err != nil {
		t.Fatalf("MoveRequest = %v %v", ok, err)
	}
	wantNews(t, "ended", listNews(t, s, *clock), "req-i1")
	wantNews(t, "two days later", listNews(t, s, r.EndsAt.Add(48*time.Hour)))

	// Renewed: the record that ended is not the app's newest one any more.
	next := approvedReq("req-next", in, "trial-i1", *clock)
	if err := s.ReplaceRequest(in.ID, "req-i1", permission.Ended, next); err != nil {
		t.Fatal(err)
	}
	wantNews(t, "renewed", listNews(t, s, clock.Add(time.Minute)))

	// The person stopped it: nothing to tell.
	if ok, err := s.MoveRequest("req-next", permission.Approved, permission.Stopped, *clock); !ok || err != nil {
		t.Fatalf("MoveRequest = %v %v", ok, err)
	}
	wantNews(t, "stopped by the person", listNews(t, s, next.EndsAt.Add(time.Minute)))
}

// The question is asked every few seconds: no run and no approval is read
// without an index, whatever the statistics of the file say.
func TestListNewsUsesIndexes(t *testing.T) {
	s, _ := openTemp(t)
	rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+newsQuery, 0, 0, 1, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	text := strings.Join(plan, "\n")
	for _, bad := range []string{"SCAN r", "SCAN p", "SCAN n"} {
		if strings.Contains(text, bad) {
			t.Errorf("the plan reads a whole table (%s):\n%s", bad, text)
		}
	}
	if !strings.Contains(text, "runs_by_instance (instance_id=? AND created_at>?)") {
		t.Errorf("the runs are not read by their index:\n%s", text)
	}
}
