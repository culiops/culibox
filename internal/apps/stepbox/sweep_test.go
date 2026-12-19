package stepbox_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/apps/stepbox"
)

// TestSweepRemovesOldByLabel: leftovers of THIS CuliBox instance only (the
// label filter), stopped ones past a short grace, running ones older than
// twice the longest step limit; young ones, other names and unreadable rows
// stay.
func TestSweepRemovesOldByLabel(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	at := func(ago time.Duration) string { return now.Add(-ago).Format("2006-01-02 15:04:05 -0700 MST") }
	rows := []string{
		"ab-step-00000000000000a1\texited\t" + at(5*time.Minute),            // old stopped: removed
		"ab-step-00000000000000a2\tcreated\t" + at(10*time.Minute),          // never started: removed
		"ab-step-00000000000000a3\texited\t" + at(30*time.Second),           // young stopped: kept
		"ab-step-00000000000000a4\trunning\t" + at(2*time.Hour+time.Minute), // running orphan: removed
		"ab-step-00000000000000a5\trunning\t" + at(90*time.Minute),          // running, within 2x60 min: kept
		"ab-step-xyz\texited\t" + at(time.Hour),                             // not our name: kept
		"ab-box-0123456789ab\texited\t" + at(time.Hour),                     // a session box: kept
		"ab-step-00000000000000a6\tremoving\t" + at(time.Hour),              // already going: kept
		"ab-step-00000000000000a7\texited\tnot a time",                      // unreadable: kept
		"ab-step-00000000000000a8\texited",                                  // short row: kept
	}
	f := &fakeDocker{ps: strings.Join(rows, "\n") + "\n",
		rm: func(name string) error {
			if name == "ab-step-00000000000000a2" {
				return errors.New("daemon said no")
			}
			return nil
		}}
	r, _ := newRunner(t, f, func(o *stepbox.Options) {
		o.Instance = "PROD"
		o.Now = func() time.Time { return now }
	})
	n, err := r.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ps := f.byCmd("ps")
	if len(ps) != 1 {
		t.Fatalf("want one ps, got %d", len(ps))
	}
	args := ps[0].args
	if !slices.Contains(pairValues(args, "--filter"), "label="+stepbox.LabelStep) ||
		!slices.Contains(pairValues(args, "--filter"), "label="+stepbox.LabelOwner+"=PROD") {
		t.Fatalf("ps must filter by the step label and this instance: %q", args)
	}
	var removed []string
	for _, c := range f.byCmd("rm") {
		removed = append(removed, c.args[len(c.args)-1])
	}
	slices.Sort(removed)
	want := []string{"ab-step-00000000000000a1", "ab-step-00000000000000a2", "ab-step-00000000000000a4"}
	if !slices.Equal(removed, want) {
		t.Fatalf("tried %q, want %q", removed, want)
	}
	if n != 2 { // a2's rm failed: only removals that worked count
		t.Fatalf("n = %d, want 2", n)
	}
	// One deadline bounds the whole sweep: every rm runs under the ps's.
	if ps[0].deadline.IsZero() {
		t.Fatal("the sweep has no deadline")
	}
	for _, c := range f.byCmd("rm") {
		if !c.deadline.Equal(ps[0].deadline) {
			t.Fatalf("rm deadline %v, want the sweep's %v", c.deadline, ps[0].deadline)
		}
	}
	if stepbox.MaxStepTime != 60*time.Minute {
		t.Fatalf("MaxStepTime = %v, want the 60 min step limit (A2)", stepbox.MaxStepTime)
	}
}

// TestDarwinDockerArgs: the global docker flags (darwin's colima context)
// prefix every call the runner makes: run, rm and ps.
func TestDarwinDockerArgs(t *testing.T) {
	prefix := []string{"--context", "colima-agent-box"}
	now := time.Now()
	f := &fakeDocker{
		ps: "ab-step-00000000000000b1\texited\t" + now.Add(-time.Hour).Format("2006-01-02 15:04:05 -0700 MST") + "\n",
		run: func(ctx context.Context, _ io.Writer) error {
			<-ctx.Done() // times out, so an rm -f follows
			return exitErr{-1}
		},
	}
	r, _ := newRunner(t, f, func(o *stepbox.Options) { o.DockerArgs = prefix })
	fo, err := r.Prepare(stepbox.Spec{RunID: runID, StepID: "collect", AppInstance: appInst, App: appFiles()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Run(context.Background(), fo, stepbox.Step{Network: testNet, Argv: []string{"/usr/bin/python3", "app/scripts/collect.py"}, Timeout: 10 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range f.all() {
		if !slices.Equal(c.args[:len(prefix)], prefix) {
			t.Errorf("call without the prefix: %q", c.args)
		}
		seen[sub(c.args)] = true
	}
	for _, cmd := range []string{"run", "rm", "ps"} {
		if !seen[cmd] {
			t.Errorf("no %s call seen; calls %v", cmd, f.all())
		}
	}
}
