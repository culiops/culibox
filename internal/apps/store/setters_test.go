package store

import (
	"errors"
	"sync"
	"testing"
)

// Each setter writes only its own columns: a runner pausing an instance and a
// person changing it from the UI cannot overwrite each other the way a
// read-modify-write through UpdateInstance can.
func TestSettersChangeOnlyTheirOwnColumns(t *testing.T) {
	s, _ := openTemp(t)
	base := inst("i1", "proj", "app")
	base.CeilingOverride = "{}"
	base.Params, base.Picks, base.SourcesOn = `{"a":1}`, `{"demo":"conn"}`, `["demo"]`
	base.Acks = `{"sso":"d1"}`
	if err := s.InsertInstance(base); err != nil {
		t.Fatal(err)
	}

	if err := s.SetEnabled("i1", false); err != nil {
		t.Fatal(err)
	}
	want := base
	want.Enabled = false
	if got, _ := s.GetInstance("i1"); got != want {
		t.Fatalf("SetEnabled:\n got %+v\nwant %+v", got, want)
	}

	if err := s.SetPaused("i1", "need_reconfirm", "asks for more"); err != nil {
		t.Fatal(err)
	}
	want.Paused, want.PauseReason = "need_reconfirm", "asks for more"
	if got, _ := s.GetInstance("i1"); got != want {
		t.Fatalf("SetPaused:\n got %+v\nwant %+v", got, want)
	}

	if err := s.SetCeilingOverride("i1", "2026-12", 1); err != nil {
		t.Fatal(err)
	}
	want.CeilingOverride = `{"2026-12":1}`
	if got, _ := s.GetInstance("i1"); got != want {
		t.Fatalf("SetCeilingOverride:\n got %+v\nwant %+v", got, want)
	}

	// SetConfirmed rewrites what the person confirmed and nothing else: not the
	// enabled flag, the schedule time, the ceiling override or the creation time.
	c := Confirmed{Version: "1.1.0", ConfirmedNeeds: `{"v":2}`, NeedsHash: "h2", Params: `{"a":2}`,
		Picks: `{"demo":"other"}`, SourcesOn: `["demo","more"]`, Acks: `{"sso":"d2"}`}
	if err := s.SetConfirmed("i1", c); err != nil {
		t.Fatal(err)
	}
	want.Version, want.ConfirmedNeeds, want.NeedsHash = "1.1.0", `{"v":2}`, "h2"
	want.Params, want.Picks, want.SourcesOn = `{"a":2}`, `{"demo":"other"}`, `["demo","more"]`
	want.Acks = `{"sso":"d2"}`
	if got, _ := s.GetInstance("i1"); got != want {
		t.Fatalf("SetConfirmed:\n got %+v\nwant %+v", got, want)
	}
}

func TestSetConfirmedClearsOnlyTheNamedPause(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "proj", "app")
	in.Paused, in.PauseReason = "need_reconfirm", "asks for more"
	s.InsertInstance(in)
	c := Confirmed{Version: "1.1.0", ConfirmedNeeds: "{}", NeedsHash: "h2", ClearPaused: "budget_ceiling"}
	if err := s.SetConfirmed("i1", c); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetInstance("i1"); got.Paused != "need_reconfirm" || got.PauseReason != "asks for more" {
		t.Fatalf("another pause was cleared: %+v", got)
	}
	c.ClearPaused = "need_reconfirm"
	if err := s.SetConfirmed("i1", c); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetInstance("i1"); got.Paused != "" || got.PauseReason != "" {
		t.Fatalf("the named pause stayed: %+v", got)
	}
}

func TestClearPausedIsConditional(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "proj", "app")
	in.Paused, in.PauseReason = "budget_ceiling", "limit"
	s.InsertInstance(in)
	if done, err := s.ClearPaused("i1", "migration_failed"); err != nil || done {
		t.Fatalf("other pause: done=%v err=%v", done, err)
	}
	if got, _ := s.GetInstance("i1"); got.Paused != "budget_ceiling" {
		t.Fatalf("pause changed: %+v", got)
	}
	if done, err := s.ClearPaused("i1", "budget_ceiling"); err != nil || !done {
		t.Fatalf("same pause: done=%v err=%v", done, err)
	}
	if got, _ := s.GetInstance("i1"); got.Paused != "" || got.PauseReason != "" {
		t.Fatalf("pause stayed: %+v", got)
	}
}

func TestSetCeilingOverrideMergesMonths(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "proj", "app"))
	for _, c := range []struct {
		month string
		usd   float64
	}{{"2026-11", 2}, {"2026-12", 1.5}, {"2026-11", 4}} {
		if err := s.SetCeilingOverride("i1", c.month, c.usd); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := s.GetInstance("i1"); got.CeilingOverride != `{"2026-11":4,"2026-12":1.5}` {
		t.Fatalf("override = %s", got.CeilingOverride)
	}
	for _, bad := range []string{"", "2026-13", "12-2026", "2026-1", "2026-12-01"} {
		if err := s.SetCeilingOverride("i1", bad, 1); err == nil {
			t.Errorf("month %q accepted", bad)
		}
	}
	for _, usd := range []float64{0, -1} {
		if err := s.SetCeilingOverride("i1", "2026-12", usd); err == nil {
			t.Errorf("usd %v accepted", usd)
		}
	}
}

func TestSettersUnknownInstance(t *testing.T) {
	s, _ := openTemp(t)
	for name, err := range map[string]error{
		"SetEnabled":         s.SetEnabled("nope", true),
		"SetPaused":          s.SetPaused("nope", "need_reconfirm", ""),
		"SetConfirmed":       s.SetConfirmed("nope", Confirmed{Version: "1.0.0"}),
		"SetCeilingOverride": s.SetCeilingOverride("nope", "2026-12", 1),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s err = %v, want ErrNotFound", name, err)
		}
	}
	if done, err := s.ClearPaused("nope", "need_reconfirm"); err != nil || done {
		t.Errorf("ClearPaused unknown: done=%v err=%v", done, err)
	}
}

// Two writers on different columns both land, whatever the interleaving.
func TestSettersDoNotOverwriteEachOther(t *testing.T) {
	s, _ := openTemp(t)
	for i := 0; i < 20; i++ {
		id := string(rune('a'+i)) + "x"
		s.InsertInstance(inst(id, "proj", id))
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _ = s.SetPaused(id, "budget_ceiling", "limit") }()
		go func() { defer wg.Done(); _ = s.SetEnabled(id, false) }()
		wg.Wait()
		got, _ := s.GetInstance(id)
		if got.Enabled || got.Paused != "budget_ceiling" {
			t.Fatalf("%s lost a write: %+v", id, got)
		}
	}
}

// SetConfirmed can turn the instance on in the same write, so a re-enable is
// one statement: either the new confirm and the switch land together or neither.
func TestSetConfirmedCanEnableInTheSameWrite(t *testing.T) {
	s, _ := openTemp(t)
	in := inst("i1", "proj", "app")
	in.Enabled = false
	s.InsertInstance(in)
	c := Confirmed{Version: "1.1.0", ConfirmedNeeds: "{}", NeedsHash: "h2"}
	if err := s.SetConfirmed("i1", c); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetInstance("i1"); got.Enabled {
		t.Fatal("a nil Enabled changed the switch")
	}
	on := true
	c.Enabled = &on
	if err := s.SetConfirmed("i1", c); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetInstance("i1"); !got.Enabled || got.NeedsHash != "h2" {
		t.Fatalf("after: %+v", got)
	}
}

// SetStateVersion records the app version the state file was last migrated to
// (D12) and changes nothing else.
func TestSetStateVersionChangesOnlyItsColumn(t *testing.T) {
	s, _ := openTemp(t)
	base := inst("i1", "proj", "app")
	base.Paused, base.PauseReason = "need_reconfirm", "asks for more"
	base.CeilingOverride, base.Params, base.Picks, base.SourcesOn = "{}", `{"a":1}`, `{"demo":"conn"}`, `["demo"]`
	base.Acks = `{"sso":"d1"}`
	if err := s.InsertInstance(base); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStateVersion("i1", "1.2.0"); err != nil {
		t.Fatal(err)
	}
	want := base
	want.StateVersion = "1.2.0"
	if got, _ := s.GetInstance("i1"); got != want {
		t.Fatalf("SetStateVersion:\n got %+v\nwant %+v", got, want)
	}
	if err := s.SetStateVersion("nope", "1.2.0"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v, want ErrNotFound", err)
	}
}

// SetPausedIfClear pauses only an instance that is not paused: a runner's
// pause (budget_ceiling, migration_failed) never replaces need_reconfirm, so
// clearing the runner's pause later cannot skip a confirm.
func TestSetPausedIfClearKeepsAnEarlierPause(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "proj", "a"))
	done, err := s.SetPausedIfClear("i1", "budget_ceiling", "limit reached")
	if err != nil || !done {
		t.Fatalf("first pause: %v, %v", done, err)
	}
	if got, _ := s.GetInstance("i1"); got.Paused != "budget_ceiling" || got.PauseReason != "limit reached" {
		t.Fatalf("got %+v", got)
	}
	s.SetPaused("i1", "need_reconfirm", "asks for more")
	done, err = s.SetPausedIfClear("i1", "migration_failed", "the migration failed")
	if err != nil || done {
		t.Fatalf("second pause: %v, %v", done, err)
	}
	if got, _ := s.GetInstance("i1"); got.Paused != "need_reconfirm" || got.PauseReason != "asks for more" {
		t.Fatalf("an earlier pause was replaced: %+v", got)
	}
	if done, err := s.SetPausedIfClear("nope", "budget_ceiling", "x"); err != nil || done {
		t.Fatalf("unknown id: %v, %v", done, err)
	}
}
