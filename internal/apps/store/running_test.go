package store

import "testing"

// RunningRuns lists the runs in progress, of every instance, and nothing else
// (a skipped slot written while a run goes on is newer, and not running).
func TestRunningRuns(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	insertApproved(t, s, inst("i2", "p", "b"))
	insertApproved(t, s, inst("i3", "q", "a"))
	s.InsertRun(Run{ID: "r1", InstanceID: "i1", Trigger: "schedule", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
	s.InsertRun(Run{ID: "s1", InstanceID: "i1", Trigger: "schedule", State: StateSkipped, Class: ClassSkippedOverlap, AppVersion: "1", NeedsHash: "h1"})
	s.InsertRun(Run{ID: "d2", InstanceID: "i2", Trigger: "now", State: StateSucceeded, AppVersion: "1", NeedsHash: "h1"})
	s.InsertRun(Run{ID: "r3", InstanceID: "i3", Trigger: "now", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
	got, err := s.RunningRuns()
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, r := range got {
		ids[r.ID] = r.InstanceID
	}
	if len(got) != 2 || ids["r1"] != "i1" || ids["r3"] != "i3" {
		t.Fatalf("RunningRuns = %+v", got)
	}
}
