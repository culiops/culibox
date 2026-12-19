package apps

import (
	"errors"
	"testing"
)

// F3 fix round 2 (item 1): a tick names the acknowledgement it was given for
// (ack_fp, the connection's full-access digest the preview showed). It counts
// only while that is the connection's current acknowledgement: a later one is
// never taken on an older tick, whatever the client sends.

func TestTickCountsOnlyForTheDigestItNames(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	r.setConns(ssoConn("dg1"))
	plain, err := r.svc.PreviewAcked("proj", "fixture", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s := plain.Sources[0]; !s.AckRequired || s.FullAccessAck != "dg1" || s.Acked {
		t.Fatalf("the preview names the acknowledgement: %+v", s)
	}
	ticked, err := r.svc.PreviewAcked("proj", "fixture", nil, map[string]string{"prod": "dg1"})
	if err != nil {
		t.Fatal(err)
	}
	if !ticked.Sources[0].Acked || ticked.Acks["prod"] != "dg1" || ticked.NeedsHash == plain.NeedsHash {
		t.Fatalf("the current digest's tick counts: %+v", ticked.Sources[0])
	}
	// A hand-made request with an old (or made-up, or empty) fingerprint: not counted.
	for _, fp := range []string{"dg0", "", "prod"} {
		old, err := r.svc.PreviewAcked("proj", "fixture", nil, map[string]string{"prod": fp})
		if err != nil {
			t.Fatal(err)
		}
		if old.Sources[0].Acked || old.NeedsHash != plain.NeedsHash {
			t.Fatalf("fp %q counted: %+v", fp, old.Sources[0])
		}
	}
	// Enabled with an old fingerprint: confirmed unticked, nothing stored.
	in, err := r.svc.EnableAcked("proj", "fixture", nil, map[string]string{"prod": "dg0"}, nil, plain.NeedsHash, "web")
	if err != nil {
		t.Fatal(err)
	}
	if in.Acks != "{}" {
		t.Fatalf("stored acks %s", in.Acks)
	}
}

// The person ticks against dg1; Credentials acknowledges again (dg2) while the
// dialog is open. The confirm of the dg1 preview is refused (the hash names
// the acknowledgement); the preview asked again with the same tick does not
// count it; a confirm of that stores no acceptance. Ticking for dg2 counts.
func TestDigestSwapMidDialog(t *testing.T) {
	r := newRig(t, fixtureCatalog(t, nil))
	r.setConns(ssoConn("dg1"))
	tick := map[string]string{"prod": "dg1"}
	shown, err := r.svc.PreviewAcked("proj", "fixture", nil, tick)
	if err != nil {
		t.Fatal(err)
	}
	r.setConns(ssoConn("dg2"))
	if _, err := r.svc.EnableAcked("proj", "fixture", nil, tick, nil, shown.NeedsHash, "web"); !errors.Is(err, ErrNeedsChanged) {
		t.Fatalf("confirm of the dg1 preview: %v", err)
	}
	again, err := r.svc.PreviewAcked("proj", "fixture", nil, tick)
	if err != nil {
		t.Fatal(err)
	}
	if s := again.Sources[0]; s.Acked || s.FullAccessAck != "dg2" {
		t.Fatalf("the old tick counted on dg2: %+v", s)
	}
	in, err := r.svc.EnableAcked("proj", "fixture", nil, tick, nil, again.NeedsHash, "web")
	if err != nil {
		t.Fatal(err)
	}
	if in.Acks != "{}" {
		t.Fatalf("an acceptance of dg2 was stored on a dg1 tick: %s", in.Acks)
	}
	now, err := r.svc.PreviewAcked("proj", "fixture", nil, map[string]string{"prod": "dg2"})
	if err != nil || !now.Sources[0].Acked {
		t.Fatalf("the dg2 tick: %+v %v", now, err)
	}
}
