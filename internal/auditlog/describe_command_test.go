package auditlog

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/broker"
)

// A token given to a command outside any session names the project, and so does a
// refused one: the row has no session to say who asked.
func TestDescribeCommandToken(t *testing.T) {
	s := newSeeder(t)
	at := func(n int64) time.Time { return time.Unix(1_800_000_000+n, 0) }
	for i, r := range []broker.Row{
		{Profile: "example-marketing", Provider: broker.ProviderStatic, Subject: "openai", Outcome: broker.OutcomeFetched, Tier: broker.TierCommand},
		{Profile: "example-marketing", Provider: broker.ProviderStatic, Subject: "openai", Outcome: broker.OutcomeDeniedScope, Tier: broker.TierCommand},
		{Profile: "example-marketing", Provider: broker.ProviderStatic, Subject: "openai", Outcome: broker.OutcomeStoreLocked, Tier: broker.TierCommand},
		{Profile: "example-marketing", Provider: broker.ProviderStatic, Subject: "openai", Outcome: broker.OutcomeFetched, Tier: broker.TierHost, SessionID: "s1"},
		{Profile: "ghp_" + "0123456789abcdefghijABCDEFGHIJ012345", Provider: broker.ProviderStatic, Subject: "openai", Outcome: broker.OutcomeFetched, Tier: broker.TierCommand},
		{Profile: "ghp_" + "0123456789abcdefghijABCDEFGHIJ012345", Provider: broker.ProviderStatic, Subject: "openai", Outcome: broker.OutcomeDeniedScope, Tier: broker.TierCommand},
	} {
		r.Time = at(int64(i))
		if err := s.b.Record(r); err != nil {
			t.Fatal(err)
		}
	}
	r := s.open()
	p, err := r.Query(Query{From: at(0).Unix(), To: at(10).Unix(), Limit: 10})
	if err != nil || len(p.Events) != 6 {
		t.Fatalf("%+v %v", p, err)
	}
	given, denied, locked, session, masked, maskedDenied := p.Events[5], p.Events[4], p.Events[3], p.Events[2], p.Events[1], p.Events[0]
	if given.What != "openai given to a command in example-marketing" || given.Kind != KindCredential || given.Outcome != "fetched" ||
		given.Provider != "static" || given.Session != "" {
		t.Errorf("given: %+v", given)
	}
	if want := []Part{ip("openai"), tp(" given to a command in "), ip("example-marketing")}; !reflect.DeepEqual(given.Parts, want) {
		t.Errorf("parts %+v, want %+v", given.Parts, want)
	}
	for _, ev := range []Event{denied, locked} {
		if ev.What != "token openai asked for by a command in example-marketing" || ev.Session != "" {
			t.Errorf("%s: %+v", ev.Outcome, ev)
		}
		if want := []Part{tp("token "), ip("openai"), tp(" asked for by a command in "), ip("example-marketing")}; !reflect.DeepEqual(ev.Parts, want) {
			t.Errorf("%s: parts %+v, want %+v", ev.Outcome, ev.Parts, want)
		}
	}
	if session.What != "token openai" {
		t.Errorf("a session's: %q, want the token's own words", session.What)
	}
	// A project's name is free text: one shaped like a key is masked, as anywhere.
	for _, ev := range []Event{masked, maskedDenied} {
		if strings.Contains(ev.What, "ghp_"+"0123456789abcdefghijABCDEFGHIJ012345") {
			t.Errorf("%s: not masked: %q", ev.Outcome, ev.What)
		}
	}
	sum, err := r.Summary(at(0).Unix(), at(10).Unix())
	if err != nil || sum.Issued != 3 || sum.Refused != 2 || len(sum.Sessions) != 1 || sum.Sessions[0] != "s1" {
		t.Errorf("summary %+v %v: a command counts as issued and is no session", sum, err)
	}
}
