package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/apps/store"
)

// seenFeedback is the snapshot file as an app reads it.
type seenFeedback struct {
	Version int `json:"version"`
	Answers []struct {
		FindingID string `json:"finding_id"`
		Group     string `json:"group"`
		Answer    string `json:"answer"`
		At        string `json:"at"`
		RunID     string `json:"run_id"`
	} `json:"answers"`
}

// seeFeedback wraps every code step's player so it records the bytes of the
// in/_feedback/feedback.json it was handed (nil when it had none).
func (r *runRig) seeFeedback() (saw map[string][][]byte) {
	saw = map[string][][]byte{}
	var mu sync.Mutex
	for id, p := range r.play {
		r.play[id] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
			b, _ := os.ReadFile(filepath.Join(f.Dir(), "in", "_feedback", "feedback.json"))
			mu.Lock()
			saw[id] = append(saw[id], b)
			mu.Unlock()
			return p(f, s)
		}
	}
	return saw
}

func (r *runRig) answer(finding, group, answer string, at time.Time) {
	r.t.Helper()
	if err := r.st.SetFeedback(store.Feedback{InstanceID: testInst, RunID: "00000000000000aa", FindingID: finding,
		Group: group, Answer: answer, Actor: "someone", At: at}); err != nil {
		r.t.Fatal(err)
	}
}

func TestCodeStepsSeeOneFeedbackSnapshot(t *testing.T) {
	r := newRunRig(t)
	r.answer("f-old", "r1", "expected", time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC))
	r.answer("f-new", "r2", "not-useful", time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC))
	saw := r.seeFeedback()
	collect := r.play["collect"]
	r.play["collect"] = func(f *stepbox.Folder, s stepbox.Step) (stepbox.Result, error) {
		// A click while the run is going reaches the next run, not this one.
		r.answer("f-during", "r1", "expected", time.Date(2026, 12, 17, 9, 1, 0, 0, time.UTC))
		return collect(f, s)
	}
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	first := saw["collect"][0]
	if len(first) == 0 {
		t.Fatal("collect saw no in/_feedback/feedback.json")
	}
	for _, id := range []string{"check", "report"} {
		if len(saw[id]) != 1 || string(saw[id][0]) != string(first) {
			t.Fatalf("%s saw %q, want the same bytes as collect: %q", id, saw[id], first)
		}
	}
	var doc seenFeedback
	if err := json.Unmarshal(first, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Version != 1 || len(doc.Answers) != 2 {
		t.Fatalf("snapshot %s, want version 1 and 2 answers", first)
	}
	a := doc.Answers[0]
	if a.FindingID != "f-new" || a.Group != "r2" || a.Answer != "not-useful" || a.At != "2026-12-10T09:30:00Z" || a.RunID != "00000000000000aa" {
		t.Fatalf("first answer %+v, want the newest (f-new) with its fields", a)
	}
	if doc.Answers[1].FindingID != "f-old" {
		t.Fatalf("second answer %+v, want f-old (newest first)", doc.Answers[1])
	}
	if strings.Contains(string(first), "someone") || strings.Contains(string(first), "actor") {
		t.Fatalf("the snapshot names the person: %s", first)
	}
	if strings.Contains(string(first), "f-during") {
		t.Fatalf("a click made during the run is in its snapshot: %s", first)
	}
	// The snapshot is kept in the run's folder.
	if kept, ok := r.kept(row.ID, "", "_feedback.json"); !ok || kept != string(first) {
		t.Fatalf("runs/<run>/_feedback.json = %q (%v), want the snapshot", kept, ok)
	}
	// ...and the next run has the click.
	saw2 := r.seeFeedback()
	r.runNow()
	if !strings.Contains(string(saw2["collect"][0]), "f-during") {
		t.Fatalf("the next run's snapshot %s has no f-during", saw2["collect"][0])
	}
}

func TestEmptyFeedbackIsAnEmptyList(t *testing.T) {
	r := newRunRig(t)
	saw := r.seeFeedback()
	r.runNow()
	if got := string(saw["collect"][0]); got != `{"version":1,"answers":[]}` {
		t.Fatalf("empty snapshot = %q", got)
	}
}

func TestAgentAndMigrateStepsGetNoFeedback(t *testing.T) {
	r := newRunRig(t)
	r.answer("f1", "r1", "expected", r.now)
	if err := r.st.SetStateVersion(testInst, "0.9.0"); err != nil {
		t.Fatal(err)
	}
	saw := r.seeFeedback()
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	if r.callsOf("migrate") != 1 || r.callsOf("think") != 1 {
		t.Fatalf("calls %v, want migrate and think to have run", r.calls)
	}
	for _, id := range []string{"migrate", "think"} {
		if len(saw[id]) != 1 || saw[id][0] != nil {
			t.Errorf("%s saw feedback %q, want none", id, saw[id])
		}
		if strings.Contains(r.sawIn[id][0], "_feedback") {
			t.Errorf("%s has in/ %q, want no _feedback", id, r.sawIn[id][0])
		}
	}
	for _, id := range []string{"collect", "check", "report"} {
		if len(saw[id]) != 1 || len(saw[id][0]) == 0 {
			t.Errorf("%s saw no feedback", id)
		}
	}
}

func TestFeedbackSnapshotCappedAt5000(t *testing.T) {
	r := newRunRig(t)
	fb := &fakeFeedback{RunStore: r.st}
	for i := range 5001 {
		fb.list = append(fb.list, store.Feedback{InstanceID: testInst, RunID: "00000000000000aa",
			FindingID: fmt.Sprintf("f-%05d", i), Group: "g", Answer: "expected", At: r.now.Add(-time.Duration(i) * time.Minute)})
	}
	r.runner.cfg.Store = fb
	saw := r.seeFeedback()
	wantRun(t, r.runNow(), store.StateSucceeded, ClassOK)
	var doc seenFeedback
	if err := json.Unmarshal(saw["collect"][0], &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Answers) != 5000 || doc.Answers[0].FindingID != "f-00000" || doc.Answers[4999].FindingID != "f-04999" {
		t.Fatalf("snapshot has %d answers, want the 5000 newest", len(doc.Answers))
	}
	if len(fb.limits) != 1 || fb.limits[0] != 5000 {
		t.Fatalf("FeedbackFor limits %v, want one read of 5000", fb.limits)
	}
}

func TestCodeStepEnvHasRunID(t *testing.T) {
	r := newRunRig(t)
	if err := r.st.SetStateVersion(testInst, "0.9.0"); err != nil {
		t.Fatal(err)
	}
	row := r.runNow()
	wantRun(t, row, store.StateSucceeded, ClassOK)
	for _, id := range []string{"migrate", "collect", "check", "report"} {
		if got := r.envs[id][0]["APP_RUN_ID"]; got != row.ID {
			t.Errorf("%s APP_RUN_ID = %q, want %q", id, got, row.ID)
		}
	}
	if got, ok := r.envs["think"][0]["APP_RUN_ID"]; ok {
		t.Errorf("the agent step has APP_RUN_ID=%q, want none", got)
	}
}

// Fail closed: an answer lost to a read error would un-quiet a finding the
// person dismissed, so the run ends before any step.
func TestFeedbackReadFailureFailsTheRunVisibly(t *testing.T) {
	r := newRunRig(t)
	r.runner.cfg.Store = &fakeFeedback{RunStore: r.st, err: errors.New("disk I/O error")}
	row := r.runNow()
	wantRun(t, row, store.StateFailed, ClassCrash)
	if !strings.Contains(row.Reason, "feedback could not be read") {
		t.Fatalf("reason %q, want it to say the feedback could not be read", row.Reason)
	}
	if len(r.calls) != 0 {
		t.Fatalf("steps ran: %v", r.calls)
	}
	for id, rows := range r.steps(row.ID) {
		if rows[0].State != store.StateNotRun {
			t.Errorf("step %s is %s, want not_run", id, rows[0].State)
		}
	}
}
