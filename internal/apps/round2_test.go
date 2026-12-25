package apps

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
)

// F3 fix round 2: what the audit says about the approval, and the approval's
// fate on paths that read the stored choices or turn an app on again.

// setColumn writes one column of an instance row straight into apps.db (a
// corrupt or stale value the engine itself never writes).
func (r *rig) setColumn(t *testing.T, id, col, val string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(r.data, "apps", "apps.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE instances SET `+col+` = ? WHERE id = ?`, val, id); err != nil {
		t.Fatal(err)
	}
}

// Item 2 (RR12): an approval of an older confirm is not "kept": it covered
// nothing. The audit says nothing of it, and it does not linger.
func TestReconfirmStaleApprovalIsNotKept(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
	r.setColumn(t, in.ID, "approved_hash", strings.Repeat("a", 64))
	if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, store.ReasonPaidCapsUnreadable); err != nil {
		t.Fatal(err)
	}
	r.reconfirmShown(t, nil, nil)
	got := r.get(t, in.ID)
	if got.ApprovedHash != "" {
		t.Fatalf("a stale approval lingers: %q", got.ApprovedHash)
	}
	if d := r.au.events[0].Detail; strings.Contains(d, "approval") || strings.Contains(d, "back to trial") {
		t.Fatalf("detail %q", d)
	}
}

// Item 2 (RR11): stored choices that cannot be read are not "project
// changed": the audit names what happened, and the approval is not carried.
func TestReconfirmUnreadableChoicesSaySo(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
	if err := r.st.SetPaused(in.ID, PausedNeedReconfirm, store.ReasonPaidCapsUnreadable); err != nil {
		t.Fatal(err)
	}
	r.setColumn(t, in.ID, "picks", "{not json")
	r.reconfirmShown(t, nil, nil)
	got := r.get(t, in.ID)
	if got.ApprovedHash != "" {
		t.Fatalf("approval carried over unreadable choices: %q", got.ApprovedHash)
	}
	d := r.au.events[0].Detail
	if strings.Contains(d, "project changed") || !strings.HasPrefix(d, "back to trial: its stored choices could not be read · v1.0.0 confirmed again · ") {
		t.Fatalf("detail %q", d)
	}
}

// Item 3 (RR12): turning an app on again under another hash clears the
// approval, so a return to the old hash later cannot bring it back. Under the
// same hash it is kept.
func TestReEnableClearsAnApprovalOfAnotherHash(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	run := r.approve(t, in)
	in = r.get(t, in.ID)
	// Off and on again, nothing changed: kept.
	if err := r.svc.Disable("proj", "fixture", "web"); err != nil {
		t.Fatal(err)
	}
	same := r.enable(t, "proj")
	if same.ApprovedHash != in.NeedsHash || same.ApprovedTrialRun != run.ID {
		t.Fatalf("same hash: approval %q", same.ApprovedHash)
	}
	// Off, another account, on again: cleared.
	if err := r.svc.Disable("proj", "fixture", "web"); err != nil {
		t.Fatal(err)
	}
	r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"})
	other := r.enable(t, "proj")
	if other.ApprovedHash != "" || other.ApprovedTrialRun != "" {
		t.Fatalf("another hash: approval %q", other.ApprovedHash)
	}
	// Back to the approved account and hash: still in trial.
	if err := r.svc.Disable("proj", "fixture", "web"); err != nil {
		t.Fatal(err)
	}
	r.setConns(needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "123456789012", Region: "us-east-1"})
	back := r.enable(t, "proj")
	if back.NeedsHash != in.NeedsHash || back.ApprovedHash != "" {
		t.Fatalf("back to the old hash: needs %q approval %q", back.NeedsHash, back.ApprovedHash)
	}
	if ok, why := r.gate()(back); ok || why != ReasonWaitingApproval {
		t.Fatalf("gate %v %q", ok, why)
	}
}

// Item 4: an upgrade over stored picks that cannot be read does not carry the
// approval (what was confirmed cannot be shown to be what runs).
func TestUpgradeOverUnreadablePicksClearsApproval(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	in := r.enable(t, "proj")
	r.approve(t, in)
	r.setColumn(t, in.ID, "picks", "{not json")
	r.au.events = nil
	r.svc.SetCatalog(moved(t))
	if err := r.svc.OnCatalogLoad(); err != nil {
		t.Fatal(err)
	}
	got := r.get(t, in.ID)
	if got.Version != "1.0.1" {
		t.Fatalf("not upgraded: %+v", got)
	}
	if got.ApprovedHash != "" {
		t.Fatalf("approval carried over unreadable picks: %q", got.ApprovedHash)
	}
	if a := r.au.appActions(); len(a) != 1 || a[0] != ActionUpgrade || !strings.Contains(r.au.events[0].Detail, "stored choices could not be read") {
		t.Fatalf("audit %+v", r.au.events)
	}
	// Readable picks: the E5 rule still carries it (TestNoGrowthKeepsApproval).
}
