package web

import (
	"os"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/needs"
)

// F3 fix round 2 (item 1): the preview names each full-access source's
// current acknowledgement (ack_fp, the digest the Credentials view already
// shows); preview, enable and reconfirm send acked as {connection: ack_fp},
// and a tick counts only for the current acknowledgement.
func TestAppsAckFingerprint(t *testing.T) {
	g := newAppsRig(t)
	set := func(digest string) {
		g.pmu.Lock()
		g.projs["proj"] = needs.Project{AWSConnections: []needs.AWSConn{{Name: "sso", Kind: needs.KindSSODirect,
			AccountID: "111122223333", Region: "us-east-1", FullAccessAck: digest}},
			Account: "work", AccountHasToken: true, EffectiveEgress: needs.Egress{Open: true}}
		g.pmu.Unlock()
	}
	set("dg1")
	var plain appPreview
	g.decode(g.call("POST", "/api/projects/proj/apps/fixture/preview", `{}`), &plain)
	if s := plain.Sources[0]; !s.AckRequired || s.AckFP != "dg1" || s.Acked {
		t.Fatalf("preview source %+v", s)
	}
	var shown appPreview
	g.decode(g.call("POST", "/api/projects/proj/apps/fixture/preview", `{"acked":{"sso":"dg1"}}`), &shown)
	if !shown.Sources[0].Acked {
		t.Fatalf("the current fingerprint's tick: %+v", shown.Sources[0])
	}
	// The old array form is not the contract any more.
	if w := g.call("POST", "/api/projects/proj/apps/fixture/preview", `{"acked":["sso"]}`); w.Code != 400 {
		t.Fatalf("array ticks: %d", w.Code)
	}
	// Credentials acknowledges again while the dialog is open.
	set("dg2")
	w := g.call("POST", "/api/projects/proj/apps/fixture/enable", `{"power_digest":"`+shown.PowerDigest+`","needs_hash":"`+shown.NeedsHash+`","acked":{"sso":"dg1"}}`)
	if code, _ := errCode(t, w); w.Code != 409 || code != "needs_changed" {
		t.Fatalf("confirm of the dg1 preview: %d %s", w.Code, w.Body)
	}
	var again appPreview
	g.decode(g.call("POST", "/api/projects/proj/apps/fixture/preview", `{"acked":{"sso":"dg1"}}`), &again)
	if s := again.Sources[0]; s.Acked || s.AckFP != "dg2" {
		t.Fatalf("the dg1 tick on dg2: %+v", s)
	}
	// A hand-made enable with the old fingerprint: confirmed unticked.
	if w := g.call("POST", "/api/projects/proj/apps/fixture/enable", `{"power_digest":"`+again.PowerDigest+`","needs_hash":"`+again.NeedsHash+`","acked":{"sso":"dg1"}}`); w.Code != 200 {
		t.Fatalf("enable: %d %s", w.Code, w.Body)
	}
	in, _ := g.st.FindInstance("proj", "fixture")
	if strings.Contains(in.Acks, "sso") {
		t.Fatalf("an old tick was stored: %s", in.Acks)
	}
}

// m6 (slice F review): the preview carries the server's own full-access
// warning for each source that needs the acknowledgement, so the dialog shows
// the same words beside the box and never rebuilds them. A source that does not
// need it carries none.
func TestAppsPreviewCarriesTheFullAccessWarning(t *testing.T) {
	g := newAppsRig(t)
	g.pmu.Lock()
	g.projs["proj"] = needs.Project{AWSConnections: []needs.AWSConn{{Name: "sso", Kind: needs.KindSSODirect,
		AccountID: "111122223333", Region: "us-east-1", FullAccessAck: "dg1"}},
		Account: "work", AccountHasToken: true, EffectiveEgress: needs.Egress{Open: true}}
	g.pmu.Unlock()
	var p appPreview
	g.decode(g.call("POST", "/api/projects/proj/apps/fixture/preview", `{}`), &p)
	s := p.Sources[0]
	if !s.AckRequired || s.AckWarning != needs.FullAccessWarning("sso") {
		t.Fatalf("ack_warning %q for %+v", s.AckWarning, s)
	}
	if !strings.Contains(p.Summary, s.AckWarning) {
		t.Fatalf("the summary does not hold the same words:\n%s\nvs\n%s", p.Summary, s.AckWarning)
	}
	g.pmu.Lock()
	g.projs["proj"] = needs.Project{AWSConnections: []needs.AWSConn{{Name: "sso", Kind: needs.KindSSODirect,
		AccountID: "111122223333", Region: "us-east-1"}},
		Account: "work", AccountHasToken: true, EffectiveEgress: needs.Egress{Open: true}}
	g.pmu.Unlock()
	var q appPreview
	g.decode(g.call("POST", "/api/projects/proj/apps/fixture/preview", `{}`), &q)
	if s := q.Sources[0]; s.AckRequired || s.AckWarning != "" {
		t.Fatalf("no ack needed, no warning: %+v", s)
	}
}

// m6: the dialog's own template for the warning (a reply that lacks ack_warning)
// is the server's string, word for word, so no second wording can drift in.
func TestAppsEnableJSWarningTemplateIsTheServers(t *testing.T) {
	src, err := os.ReadFile("static/appsenable.js")
	if err != nil {
		t.Fatal(err)
	}
	pre, post, ok := strings.Cut(needs.FullAccessWarning("\x00"), "\x00")
	if !ok {
		t.Fatal("the server's warning has no connection slot")
	}
	want := `"` + pre + `" + conn + "` + post + `"`
	if !strings.Contains(string(src), want) {
		t.Fatalf("appsenable.js does not build the server's warning: want %s", want)
	}
}
