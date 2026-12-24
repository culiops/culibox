package web

import (
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps"
	"github.com/culiops/culibox/internal/apps/needs"
	"github.com/culiops/culibox/internal/apps/store"
)

// Controller ruling (F3): the card offers a confirm exactly when Reconfirm
// accepts the instance (apps.ReconfirmWaits): paused need_reconfirm, or
// drifted. A gone connection with others left says so with its own fix
// (choose_connection); any other drift gets one "drifted" problem whose fix is
// reconfirm. And the API's reconfirm takes a drifted instance.

func confirmFixes(c appCard) []string {
	var out []string
	for _, p := range c.Problems {
		if p.Fix == "reconfirm" || p.Fix == needs.FixChooseConnection {
			out = append(out, p.Kind+":"+p.Fix)
		}
	}
	return out
}

func (g *appsRig) setConns(project string, conns ...needs.AWSConn) {
	g.pmu.Lock()
	p := g.projs[project]
	p.AWSConnections = conns
	g.projs[project] = p
	g.pmu.Unlock()
}

func TestAppsCardOffersAConfirmExactlyWhenReconfirmTakesIt(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	if got := confirmFixes(g.card("proj")); len(got) != 0 {
		t.Fatalf("nothing changed: %v", got)
	}
	// Another account behind the same connection name: drifted.
	g.setConns("proj", needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"})
	c := g.card("proj")
	if got := confirmFixes(c); len(got) != 1 || got[0] != "drifted:reconfirm" {
		t.Fatalf("drifted: %v", got)
	}
	for _, p := range c.Problems {
		if p.Kind == "drifted" && p.Text != appsDriftedText {
			t.Fatalf("drifted words %q", p.Text)
		}
	}
	// The connection is gone, two others are there: its own fix, no second one.
	g.setConns("proj", needs.AWSConn{Name: "dev", Kind: needs.KindAssumeRole, AccountID: "111122223333", Region: "us-east-1"},
		needs.AWSConn{Name: "stage", Kind: needs.KindAssumeRole, AccountID: "444455556666", Region: "us-east-1"})
	if got := confirmFixes(g.card("proj")); len(got) != 1 || got[0] != "connection:choose_connection" {
		t.Fatalf("gone connection: %v", got)
	}
	// Paused for a confirm: the pause's own fix only.
	if err := g.st.SetPaused(in.ID, apps.PausedNeedReconfirm, apps.ReasonProjectChanged); err != nil {
		t.Fatal(err)
	}
	g.setConns("proj", needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"})
	if got := confirmFixes(g.card("proj")); len(got) != 1 || got[0] != apps.PausedNeedReconfirm+":reconfirm" {
		t.Fatalf("paused: %v", got)
	}
	// An unread sso_direct account: the config is the fix, not a confirm.
	g2 := newAppsRig(t)
	g2.enable("proj")
	g2.setConns("proj", needs.AWSConn{Name: "prod", Kind: needs.KindSSODirect, AccountUnknown: true, Region: "us-east-1"})
	if got := confirmFixes(g2.card("proj")); len(got) != 0 {
		t.Fatalf("unread account: %v", got)
	}
}

func TestAppsReconfirmTakesADriftedInstance(t *testing.T) {
	g := newAppsRig(t)
	g.enable("proj")
	pv := g.preview("proj")
	w := g.call("POST", "/api/projects/proj/apps/fixture/reconfirm", `{"power_digest":"`+pv.PowerDigest+`","needs_hash":"`+pv.NeedsHash+`"}`)
	if code, _ := errCode(t, w); w.Code != 409 || code != "not_waiting" {
		t.Fatalf("nothing to confirm: %d %s", w.Code, w.Body)
	}
	g.setConns("proj", needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"})
	pv = g.preview("proj")
	w = g.call("POST", "/api/projects/proj/apps/fixture/reconfirm", `{"power_digest":"`+pv.PowerDigest+`","needs_hash":"`+pv.NeedsHash+`"}`)
	var v struct{ App appCard }
	g.decode(w, &v)
	if got := confirmFixes(v.App); len(got) != 0 {
		t.Fatalf("confirmed, still offered: %v", got)
	}
	if in, _ := g.st.FindInstance("proj", "fixture"); in.NeedsHash != pv.NeedsHash {
		t.Fatalf("stored %q, want %q", in.NeedsHash, pv.NeedsHash)
	}
}

// F3 fix round 1 (I1): an approved instance that drifted says to review and
// confirm (its state line, and the confirm's own problem with the same words,
// which the card model folds into the state line); after the confirm it is
// back to trial and says so.
func TestAppsCardDriftedApprovedSaysConfirmThenTrial(t *testing.T) {
	g := newAppsRig(t)
	in := g.enable("proj")
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	if w := g.call("POST", "/api/projects/proj/apps/fixture/approve", `{"run":"`+run.ID+`","power_digest":"`+g.card("proj").Approval.PowerDigest+`","needs_hash":"`+in.NeedsHash+`"}`); w.Code != 200 {
		t.Fatalf("approve: %d %s", w.Code, w.Body)
	}
	g.setConns("proj", needs.AWSConn{Name: "prod", Kind: needs.KindAssumeRole, AccountID: "210987654321", Region: "us-east-1"})
	c := g.card("proj")
	if c.StateText != apps.ReasonChangedSinceApproval || !strings.Contains(c.StateText, "review and confirm") {
		t.Fatalf("drifted state %q", c.StateText)
	}
	var drifted []AppsProblem
	for _, p := range c.Problems {
		if p.Kind == "drifted" {
			drifted = append(drifted, p)
		}
	}
	if len(drifted) != 1 || drifted[0].Fix != "reconfirm" || drifted[0].Text != c.StateText {
		t.Fatalf("drifted problems %+v (state %q)", drifted, c.StateText)
	}
	pv := g.preview("proj")
	if w := g.call("POST", "/api/projects/proj/apps/fixture/reconfirm", `{"power_digest":"`+pv.PowerDigest+`","needs_hash":"`+pv.NeedsHash+`"}`); w.Code != 200 {
		t.Fatalf("reconfirm: %d %s", w.Code, w.Body)
	}
	c = g.card("proj")
	if c.StateText != apps.ReasonWaitingApproval || c.Approved || len(confirmFixes(c)) != 0 {
		t.Fatalf("after the confirm: %+v", c)
	}
}
