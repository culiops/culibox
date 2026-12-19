package needs

import (
	"strings"
	"testing"
)

// An sso_direct connection known to be wider than read-only (it carries a
// full-access acknowledgement) is only for this app's unattended steps if the
// instance accepts it on its own, after a warning.
const ackWarning = "the app's steps would get the full permission set of sso-all, not limited to the declared actions, and run without anyone watching"

func wideSSO(digest string) AWSConn {
	c := connS
	c.FullAccessAck = digest
	return c
}

func TestSSOFullAccessNeedsTheInstancesOwnAck(t *testing.T) {
	m := fixture(t)
	none, err := ResolveAcked(m, okProject(wideSSO("d1")), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := source(t, none, "demo")
	if !s.AckRequired || s.Acked {
		t.Fatalf("no ack: source %+v; want ack required, not acked", s)
	}
	if !strings.Contains(none.Summary, ackWarning) {
		t.Fatalf("summary lacks the warning: %s", none.Summary)
	}
	acked, _ := ResolveAcked(m, okProject(wideSSO("d1")), nil, map[string]string{"sso-all": "d1"})
	if s := source(t, acked, "demo"); !s.AckRequired || !s.Acked {
		t.Fatalf("acked: source %+v", s)
	}
	if !strings.Contains(acked.Summary, ackWarning) {
		t.Fatalf("the warning stays with an ack: %s", acked.Summary)
	}
	if acked.NeedsHash == none.NeedsHash {
		t.Fatal("the ack must be in the hash: a summary confirmed without it cannot stand for one with it")
	}
	// An ack of another connection, or of the connection's earlier
	// acknowledgement, covers nothing here.
	for name, acks := range map[string]map[string]string{
		"other connection": {"main-read": "d1"},
		"older digest":     {"sso-all": "d0"},
	} {
		r, _ := ResolveAcked(m, okProject(wideSSO("d1")), nil, acks)
		if s := source(t, r, "demo"); s.Acked {
			t.Errorf("%s: source %+v is acked", name, s)
		}
		if r.NeedsHash != none.NeedsHash {
			t.Errorf("%s: an ack that covers nothing changed the hash", name)
		}
	}
	// A new acknowledgement on the connection is another permission set.
	moved, _ := ResolveAcked(m, okProject(wideSSO("d2")), nil, map[string]string{"sso-all": "d1"})
	if s := source(t, moved, "demo"); s.Acked || !s.AckRequired {
		t.Fatalf("after the connection was acknowledged again: %+v", s)
	}
	if moved.NeedsHash == none.NeedsHash || moved.NeedsHash == acked.NeedsHash {
		t.Fatal("the connection's acknowledgement must be in the hash")
	}
	// ResolveConfirmedAcked honours the ack the same way.
	rc, _ := ResolveConfirmedAcked(m, okProject(wideSSO("d1")), nil, []string{"demo"}, map[string]string{"sso-all": "d1"})
	if s := source(t, rc, "demo"); !s.Acked || rc.NeedsHash != acked.NeedsHash {
		t.Fatalf("confirmed: %+v hash %s want %s", s, rc.NeedsHash, acked.NeedsHash)
	}
}

// Without a full-access acknowledgement the connection is read-only or refused
// at the gate either way: nothing to accept, no warning, and an ack is ignored.
func TestNoAckAskedWhereNoneIsNeeded(t *testing.T) {
	m := fixture(t)
	for name, c := range map[string]AWSConn{
		"sso read-only": connS,
		"assume_role":   func() AWSConn { c := connA; c.FullAccessAck = "d1"; return c }(),
	} {
		plain, _ := Resolve(m, okProject(c), nil)
		r, _ := ResolveAcked(m, okProject(c), nil, map[string]string{c.Name: "d1"})
		if s := source(t, r, "demo"); s.AckRequired || s.Acked {
			t.Errorf("%s: source %+v", name, s)
		}
		if strings.Contains(r.Summary, "without anyone watching") {
			t.Errorf("%s: warned: %s", name, r.Summary)
		}
		if r.NeedsHash != plain.NeedsHash {
			t.Errorf("%s: an ack nobody needs changed the hash", name)
		}
	}
}
