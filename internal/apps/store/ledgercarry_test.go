package store

import (
	"errors"
	"testing"
)

// A deleted app's month spending stays counted (F5 fix round 1): the paid-API ceiling is the person's monthly money limit, and
// deleting an app and turning it on again must not reset it. The current month's ledger rows are kept under the app's own
// project/app key, the older months go, and MonthUSD adds the kept rows to the instance's own.

const carryMonth = "2026-12"

func mustMonth(t *testing.T, s *Store, id, month string, want float64) {
	t.Helper()
	got, err := s.MonthUSD(id, month)
	if err != nil {
		t.Fatal(err)
	}
	if !near(got, want) {
		t.Errorf("MonthUSD(%s, %s) = %v, want %v", id, month, got, want)
	}
}

func ledgerRows(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM ledger`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDeleteKeepsTheMonthsSpending(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "p", "a"))
	s.AddLedger("i1", carryMonth, "ce", 3, 0.03)
	s.AddLedger("i1", "2026-11", "ce", 100, 1.00)
	if err := s.DeleteInstance("i1", carryMonth); err != nil {
		t.Fatal(err)
	}
	s.InsertInstance(inst("i2", "p", "a")) // turned on again: a new id
	mustMonth(t, s, "i2", carryMonth, 0.03)
	mustMonth(t, s, "i2", "2026-11", 0) // an older month is not this month's spend and is gone
	if n := ledgerRows(t, s); n != 1 {
		t.Errorf("ledger rows = %d, want only the month's one", n)
	}
	// The kept money is not the new instance's own history: its first paid run is still a first run, bounded by the ceiling.
	if has, _ := s.HasLedger("i2", "ce"); has {
		t.Error("the kept rows read as the new instance's own ledger (HasLedger)")
	}
	s.AddLedger("i2", carryMonth, "ce", 1, 0.01)
	mustMonth(t, s, "i2", carryMonth, 0.04)
}

func TestDeleteTwiceInAMonthAddsUp(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "p", "a"))
	s.AddLedger("i1", carryMonth, "ce", 3, 0.03)
	s.DeleteInstance("i1", carryMonth)
	s.InsertInstance(inst("i2", "p", "a"))
	s.AddLedger("i2", carryMonth, "ce", 2, 0.02)
	s.AddLedger("i2", carryMonth, "other", 1, 0.07)
	mustMonth(t, s, "i2", carryMonth, 0.12)
	if err := s.DeleteInstance("i2", carryMonth); err != nil {
		t.Fatal(err) // a second cycle must not collide on the primary key
	}
	s.InsertInstance(inst("i3", "p", "a"))
	mustMonth(t, s, "i3", carryMonth, 0.12)
	s.DeleteInstance("i3", carryMonth)
	s.InsertInstance(inst("i4", "p", "a"))
	mustMonth(t, s, "i4", carryMonth, 0.12) // a cycle with no new spend adds nothing and loses nothing
	var req int
	s.db.QueryRow(`SELECT requests FROM ledger WHERE source = 'ce'`).Scan(&req)
	if req != 5 {
		t.Errorf("requests of ce = %d, want 3+2", req)
	}
}

func TestDeleteKeepsOtherAppsAndProjectsApart(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "p", "a"))
	s.InsertInstance(inst("j1", "p", "b"))
	s.InsertInstance(inst("k1", "q", "a"))
	s.AddLedger("i1", carryMonth, "ce", 3, 0.03)
	s.AddLedger("j1", carryMonth, "ce", 1, 0.50)
	s.DeleteInstance("i1", carryMonth)
	mustMonth(t, s, "j1", carryMonth, 0.50) // another app of the project
	mustMonth(t, s, "k1", carryMonth, 0)    // the same app in another project
	s.InsertInstance(inst("k2", "p2", "a"))
	mustMonth(t, s, "k2", carryMonth, 0)
	// Deleting the other app does not touch i1's kept money, nor take it.
	s.DeleteInstance("j1", carryMonth)
	s.InsertInstance(inst("i2", "p", "a"))
	s.InsertInstance(inst("j2", "p", "b"))
	mustMonth(t, s, "i2", carryMonth, 0.03)
	mustMonth(t, s, "j2", carryMonth, 0.50)
}

func TestDeleteCarriesATrialRowAsATrialRow(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "p", "a"))
	s.AddTrialLedger("i1", carryMonth, "ce", 2, 0.02)
	s.AddLedger("i1", carryMonth, "ce", 3, 0.03)
	s.DeleteInstance("i1", carryMonth)
	s.InsertInstance(inst("i2", "p", "a"))
	mustMonth(t, s, "i2", carryMonth, 0.05)
	var trial, plain int
	s.db.QueryRow(`SELECT COUNT(*) FROM ledger WHERE trial = 1`).Scan(&trial)
	s.db.QueryRow(`SELECT COUNT(*) FROM ledger WHERE trial = 0`).Scan(&plain)
	if trial != 1 || plain != 1 {
		t.Errorf("trial rows %d, plain rows %d: the flag must be carried", trial, plain)
	}
	if has, _ := s.HasLedger("i2", "ce"); has {
		t.Error("a carried row counts as a paid run of the new instance")
	}
	// Only a trial in the deleted app: still out of backfill, still counted as money.
	s.InsertInstance(inst("t1", "p", "tr"))
	s.AddTrialLedger("t1", carryMonth, "ce", 2, 0.02)
	s.DeleteInstance("t1", carryMonth)
	s.InsertInstance(inst("t2", "p", "tr"))
	mustMonth(t, s, "t2", carryMonth, 0.02)
	if has, _ := s.HasLedger("t2", "ce"); has {
		t.Error("a carried trial row used up the backfill")
	}
}

func TestDeleteDropsOlderMonthsOfTheKeptRowsToo(t *testing.T) {
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "p", "a"))
	s.AddLedger("i1", "2026-11", "ce", 3, 0.30)
	s.DeleteInstance("i1", "2026-11") // deleted in November: November is kept
	s.InsertInstance(inst("i2", "p", "a"))
	mustMonth(t, s, "i2", "2026-11", 0.30)
	s.AddLedger("i2", carryMonth, "ce", 1, 0.01)
	s.DeleteInstance("i2", carryMonth) // deleted in December: November's kept rows go, December's stay
	s.InsertInstance(inst("i3", "p", "a"))
	mustMonth(t, s, "i3", "2026-11", 0)
	mustMonth(t, s, "i3", carryMonth, 0.01)
	if n := ledgerRows(t, s); n != 1 {
		t.Errorf("ledger rows = %d, want 1", n)
	}
}

func TestDeleteWithNoMonthKeepsNothing(t *testing.T) {
	// A take-back of an instance just made (an enable that lost a race with a project delete) has nothing to keep.
	s, _ := openTemp(t)
	s.InsertInstance(inst("i1", "p", "a"))
	s.AddLedger("i1", carryMonth, "ce", 3, 0.03)
	if err := s.DeleteInstance("i1", ""); err != nil {
		t.Fatal(err)
	}
	if n := ledgerRows(t, s); n != 0 {
		t.Errorf("ledger rows = %d, want 0", n)
	}
}

func TestDeleteRefusedKeepsTheLedgerWhole(t *testing.T) {
	s, _ := openTemp(t)
	insertApproved(t, s, inst("i1", "p", "a"))
	s.AddLedger("i1", carryMonth, "ce", 3, 0.03)
	s.InsertRun(Run{ID: "live", InstanceID: "i1", Trigger: "now", State: StateRunning, AppVersion: "1", NeedsHash: "h1"})
	if err := s.DeleteInstance("i1", carryMonth); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v", err)
	}
	mustMonth(t, s, "i1", carryMonth, 0.03)
	if n := ledgerRows(t, s); n != 1 {
		t.Errorf("ledger rows = %d after a refused delete", n)
	}
	if err := s.DeleteInstance("nope", carryMonth); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id: %v", err)
	}
}
