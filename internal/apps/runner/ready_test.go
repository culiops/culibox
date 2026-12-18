package runner

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
)

// Ready (on macOS: the box VM started) is asked only for a run that would
// start: not for an unknown instance, an app the catalog lacks or has at
// another version, an instance turned off or paused, or a project that is
// gone. It comes before the claim, and its error refuses the run with no row.
func TestRunReadiesOnlyARunThatWouldStart(t *testing.T) {
	r := newRunRig(t)
	var readied []string
	var rowsAtReady int
	var readyErr error
	r.runner.cfg.Ready = func(_ context.Context, in store.Instance) error {
		rows, _ := r.st.ListRuns(in.ID, 0)
		rowsAtReady = len(rows)
		readied = append(readied, in.ID)
		return readyErr
	}
	ctx := context.Background()
	run := func() (store.Run, error) { return r.runner.Run(ctx, Request{InstanceID: testInst, Trigger: "now"}) }
	none := func(what string) {
		t.Helper()
		if len(readied) != 0 {
			t.Fatalf("%s: readied %v", what, readied)
		}
	}

	if _, err := r.runner.Run(ctx, Request{InstanceID: "0000000000000000", Trigger: "now"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	none("unknown instance")
	r.st.SetConfirmed(testInst, store.Confirmed{Version: "0.9.0", ConfirmedNeeds: "{}", NeedsHash: "h", Picks: `{"demo":"main"}`, SourcesOn: `["demo"]`})
	if _, err := run(); !errors.Is(err, ErrVersion) {
		t.Fatalf("version: %v", err)
	}
	none("other version")
	r.st.SetConfirmed(testInst, store.Confirmed{Version: r.app.Version, ConfirmedNeeds: "{}", NeedsHash: "h", Picks: `{"demo":"main"}`, SourcesOn: `["demo"]`})
	r.confirm()
	r.st.SetEnabled(testInst, false)
	if _, err := run(); !errors.Is(err, store.ErrNotRunnable) {
		t.Fatalf("off: %v", err)
	}
	none("turned off")
	r.st.SetEnabled(testInst, true)
	r.st.SetPaused(testInst, apps.PausedBudgetCeiling, "this month's paid-API limit is reached")
	if _, err := run(); !errors.Is(err, store.ErrNotRunnable) {
		t.Fatalf("paused: %v", err)
	}
	none("paused")
	r.st.ClearPaused(testInst, apps.PausedBudgetCeiling)

	// Ready refuses: no claim, the error comes back.
	readyErr = errors.New("the box VM is restarting")
	if row, err := run(); !errors.Is(err, readyErr) || row.ID != "" {
		t.Fatalf("Ready refused: %+v, %v", row, err)
	}
	if rows, _ := r.st.ListRuns(testInst, 0); len(rows) != 0 || len(r.calls) != 0 {
		t.Fatalf("after Ready refused: rows %v calls %v", rows, r.calls)
	}
	readied, readyErr = nil, nil

	// A run that starts: readied once, before its claim.
	r.runNow()
	if !slices.Equal(readied, []string{testInst}) || rowsAtReady != 0 {
		t.Fatalf("readied %v with %d row(s) at the time; want once, before the claim", readied, rowsAtReady)
	}
	readied = nil

	// The project is gone: the run is claimed and refused need_unmet by its
	// steps, as before; the box layer is not readied for it.
	project := r.runner.cfg.Project
	r.runner.cfg.Project = func(string) (needs.Project, error) { return needs.Project{}, apps.ErrNoProject }
	if _, err := run(); err != nil {
		t.Fatalf("project gone: %v", err)
	}
	none("project gone")
	r.runner.cfg.Project = project
}
