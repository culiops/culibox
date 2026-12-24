package permission

import (
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // the zone of TestDatesInAnotherZone, on every computer
)

// awsPower and otherPower are the same shape of approval for two unlike
// providers: every rule must answer the same for both.
func awsPower() Power {
	return Power{
		Format: ReadFormat,
		Targets: []Target{
			{Provider: ProviderAWS, Connection: "main-read", Account: "123456789012", Identity: "arn:aws:iam::123456789012:role/agentbox-read",
				Region: "us-east-1", NarrowedBy: PerTask, Actions: []string{"ec2:DescribeInstances", "ce:GetCostAndUsage"}},
			{Provider: ProviderAWS, Connection: "side-read", Account: "111122223333", Identity: "AWSReservedSSO_ReadOnly",
				Region: "eu-west-1", NarrowedBy: NotNarrowed, Actions: []string{"rds:DescribeDBInstances"}},
		},
		Hosts:    []string{"ce.us-east-1.amazonaws.com", "*.example.com"},
		PaidAPIs: []PaidAPI{{Name: "Cost Explorer", USDPerRequest: 0.01, PerRunRequests: 20, PerMonthUSD: 5}},
	}
}

func otherPower() Power {
	return Power{
		Format: ReadFormat,
		Targets: []Target{
			{Provider: "example", Connection: "main-read", Account: "cluster-a", Identity: "team/reader",
				Region: "zone-1", NarrowedBy: PerTask, Actions: []string{"get pods", "list deployments"}},
			{Provider: "example", Connection: "side-read", Account: "cluster-b", Identity: "team/viewer",
				NarrowedBy: PremadeRole, Actions: []string{"get nodes"}},
		},
		Hosts:    []string{"api.cluster-a.example.net", "*.example.com"},
		PaidAPIs: []PaidAPI{{Name: "Metrics", USDPerRequest: 0.01, PerRunRequests: 20, PerMonthUSD: 5}},
	}
}

func clonePower(p Power) Power {
	p.Targets = slices.Clone(p.Targets)
	for i := range p.Targets {
		p.Targets[i].Actions = slices.Clone(p.Targets[i].Actions)
	}
	p.Hosts, p.PaidAPIs, p.Body = slices.Clone(p.Hosts), slices.Clone(p.PaidAPIs), slices.Clone(p.Body)
	return p
}

// forBoth runs f with an approval of each provider.
func forBoth(t *testing.T, f func(t *testing.T, approved Power)) {
	t.Helper()
	t.Run("aws", func(t *testing.T) { f(t, awsPower()) })
	t.Run("example", func(t *testing.T) { f(t, otherPower()) })
}

type powerChange struct {
	name   string
	change func(p *Power)
	why    string // a word the reason must hold; "" when it is covered
	digest bool   // the digest must differ
}

// targetChanges are changes to the first target.
var targetChanges = []powerChange{
	{"same", func(p *Power) {}, "", false},
	{"fewer actions", func(p *Power) { p.Targets[0].Actions = p.Targets[0].Actions[:1] }, "", true},
	{"action case", func(p *Power) { p.Targets[0].Actions[0] = strings.ToUpper(p.Targets[0].Actions[0]) }, "", false},
	{"action named twice", func(p *Power) { p.Targets[0].Actions = append(p.Targets[0].Actions, p.Targets[0].Actions[0]) }, "", false},
	{"other region", func(p *Power) { p.Targets[0].Region = "elsewhere" }, "", false},
	{"one more action", func(p *Power) { p.Targets[0].Actions = append(p.Targets[0].Actions, "extra:Thing") }, `"extra:Thing"`, true},
	{"no action named", func(p *Power) { p.Targets[0].Actions = nil }, "action", true},
	{"other provider", func(p *Power) { p.Targets[0].Provider = "another" }, "provider", true},
	{"other connection", func(p *Power) { p.Targets[0].Connection = "third" }, "connection", true},
	{"other account", func(p *Power) { p.Targets[0].Account = "444455556666" }, "account", true},
	{"other identity", func(p *Power) { p.Targets[0].Identity += "-2" }, "identity", true},
	{"account not known", func(p *Power) { p.Targets[0].Account = "" }, "account", true},
	{"identity not known", func(p *Power) { p.Targets[0].Identity = "" }, "identity", true},
	{"narrowed less", func(p *Power) { p.Targets[0].NarrowedBy = NotNarrowed }, "narrowed", true},
	{"narrowed by a made role", func(p *Power) { p.Targets[0].NarrowedBy = PremadeRole }, "narrowed", true},
	{"unknown narrowing", func(p *Power) { p.Targets[0].NarrowedBy = "" }, "narrowed", true},
}

var powerChanges = append(slices.Clone(targetChanges), []powerChange{
	{"one target gone", func(p *Power) { p.Targets = p.Targets[:1] }, "", true},
	{"no target", func(p *Power) { p.Targets = nil }, "", true},
	{"fewer hosts", func(p *Power) { p.Hosts = p.Hosts[:1] }, "", true},
	{"host under an approved wildcard", func(p *Power) { p.Hosts[1] = "a.example.com" }, "", true},
	{"no paid API", func(p *Power) { p.PaidAPIs = nil }, "", true},
	{"lower price", func(p *Power) { p.PaidAPIs[0].USDPerRequest = 0.005 }, "", true},
	{"fewer paid requests", func(p *Power) { p.PaidAPIs[0].PerRunRequests = 19 }, "", true},
	{"lower monthly limit", func(p *Power) { p.PaidAPIs[0].PerMonthUSD = 4 }, "", true},
	{"other format", func(p *Power) { p.Format = "culibox.read/2" }, "format", true},
	{"one more host", func(p *Power) { p.Hosts = append(p.Hosts, "new.example.org") }, `"new.example.org"`, true},
	{"base of an approved wildcard", func(p *Power) { p.Hosts[1] = "example.com" }, "example.com", true},
	{"name that ends like a wildcard", func(p *Power) { p.Hosts[1] = "badexample.com" }, "badexample.com", true},
	{"new paid API", func(p *Power) { p.PaidAPIs = append(p.PaidAPIs, PaidAPI{Name: "Other"}) }, `"Other"`, true},
	{"the same paid API twice", func(p *Power) { p.PaidAPIs = append(p.PaidAPIs, p.PaidAPIs[0]) }, "paid API", true},
	{"higher price", func(p *Power) { p.PaidAPIs[0].USDPerRequest = 0.02 }, "price", true},
	{"price that is no number", func(p *Power) { p.PaidAPIs[0].USDPerRequest = math.NaN() }, "price", true},
	{"more paid requests", func(p *Power) { p.PaidAPIs[0].PerRunRequests = 21 }, "requests", true},
	{"higher monthly limit", func(p *Power) { p.PaidAPIs[0].PerMonthUSD = 6 }, "month", true},
	{"a body", func(p *Power) { p.Body = json.RawMessage(`{"a":1}`) }, "details", true},
}...)

func checkCovered(t *testing.T, ok bool, why, want string) {
	t.Helper()
	if want == "" {
		if !ok || why != "" {
			t.Fatalf("not covered: %q", why)
		}
		return
	}
	if ok || !strings.Contains(why, want) {
		t.Fatalf("ok = %v, why = %q; want a refusal that names %q", ok, why, want)
	}
}

func TestCovers(t *testing.T) {
	forBoth(t, func(t *testing.T, approved Power) {
		for _, tc := range powerChanges {
			t.Run(tc.name, func(t *testing.T) {
				live := clonePower(approved)
				tc.change(&live)
				ok, why := Covers(approved, live)
				checkCovered(t, ok, why, tc.why)
			})
		}
		t.Run("order", func(t *testing.T) {
			live := clonePower(approved)
			slices.Reverse(live.Targets)
			slices.Reverse(live.Hosts)
			ok, why := Covers(approved, live)
			checkCovered(t, ok, why, "")
		})
		// A stricter narrowing is another way of signing, not less power.
		t.Run("narrowed more", func(t *testing.T) {
			wide := clonePower(approved)
			wide.Targets[0].NarrowedBy = NotNarrowed
			ok, why := Covers(wide, approved)
			checkCovered(t, ok, why, "narrowed")
		})
		t.Run("approved without a target", func(t *testing.T) {
			none := clonePower(approved)
			none.Targets = nil
			ok, why := Covers(none, approved)
			checkCovered(t, ok, why, "connection")
		})
		t.Run("nothing approved", func(t *testing.T) {
			if ok, _ := Covers(Power{}, approved); ok {
				t.Fatal("an empty approval covered a power")
			}
		})
		t.Run("no format on either side", func(t *testing.T) {
			p := clonePower(approved)
			p.Format = ""
			ok, why := Covers(p, p)
			checkCovered(t, ok, why, "format")
			ok, why = Covers(Power{}, Power{})
			checkCovered(t, ok, why, "format")
		})
		t.Run("host wider than the approved one", func(t *testing.T) {
			live := clonePower(approved)
			live.Hosts = []string{"*.com"}
			ok, why := Covers(approved, live)
			checkCovered(t, ok, why, "*.com")
		})
	})
}

func TestCoversBody(t *testing.T) {
	p := awsPower()
	p.Body = json.RawMessage(`{"a": 1}`)
	same := clonePower(p)
	same.Body = json.RawMessage(`{"a":1}`)
	if ok, why := Covers(p, same); !ok || p.Digest() != same.Digest() {
		t.Fatalf("spacing is not a difference: %q", why)
	}
	other := clonePower(p)
	other.Body = json.RawMessage(`{"a":2}`)
	if ok, _ := Covers(p, other); ok || p.Digest() == other.Digest() {
		t.Fatal("another body is another power")
	}
	bad := clonePower(p)
	bad.Body = json.RawMessage(`{"a":`)
	if ok, _ := Covers(bad, bad); ok {
		t.Fatal("a body that cannot be read covers nothing")
	}
	none, null := awsPower(), awsPower()
	null.Body = json.RawMessage(`null`)
	if ok, why := Covers(none, null); !ok || none.Digest() != null.Digest() {
		t.Fatalf("null is no body: %q", why)
	}
}

func TestCoversTarget(t *testing.T) {
	forBoth(t, func(t *testing.T, approved Power) {
		for _, tc := range targetChanges {
			t.Run(tc.name, func(t *testing.T) {
				live := clonePower(approved)
				tc.change(&live)
				ok, why := approved.CoversTarget(live.Targets[0])
				checkCovered(t, ok, why, tc.why)
			})
		}
		live := approved.Targets[0]
		t.Run("narrowed more", func(t *testing.T) {
			wide := clonePower(approved)
			wide.Targets[0].NarrowedBy = NotNarrowed
			ok, why := wide.CoversTarget(live)
			checkCovered(t, ok, why, "narrowed")
		})
		t.Run("no target approved", func(t *testing.T) {
			ok, why := Power{Format: ReadFormat}.CoversTarget(live)
			checkCovered(t, ok, why, "connection")
		})
		// Not known on the approved side alone, and on both sides: two unknown
		// values are not the same value.
		for _, tc := range []struct {
			name, why string
			unset     func(l *Target)
		}{
			{"provider", "provider", func(l *Target) { l.Provider = "" }},
			{"connection", "connection", func(l *Target) { l.Connection = "" }},
			{"account", "account", func(l *Target) { l.Account = "" }},
			{"identity", "identity", func(l *Target) { l.Identity = "" }},
			{"narrowing", "narrowed", func(l *Target) { l.NarrowedBy = "" }},
			{"known narrowing", "narrowed", func(l *Target) { l.NarrowedBy = "other" }},
			{"action", "action", func(l *Target) { l.Actions = nil }},
		} {
			t.Run("approved without "+tc.name, func(t *testing.T) {
				p := clonePower(approved)
				tc.unset(&p.Targets[0])
				ok, why := p.CoversTarget(live)
				checkCovered(t, ok, why, tc.why)
				ok, why = p.CoversTarget(p.Targets[0])
				checkCovered(t, ok, why, tc.why)
				ok, why = Covers(p, p)
				checkCovered(t, ok, why, tc.why)
			})
		}
	})
}

func TestDigest(t *testing.T) {
	forBoth(t, func(t *testing.T, p Power) {
		base := p.Digest()
		if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(base) {
			t.Fatalf("digest = %q", base)
		}
		live := clonePower(p)
		slices.Reverse(live.Targets)
		slices.Reverse(live.Hosts)
		for i := range live.Targets {
			slices.Reverse(live.Targets[i].Actions)
		}
		if live.Digest() != base {
			t.Fatal("the order changed the digest")
		}
		for _, tc := range powerChanges {
			live := clonePower(p)
			tc.change(&live)
			if (live.Digest() != base) != tc.digest {
				t.Errorf("%s: digest differs = %v, want %v", tc.name, !tc.digest, tc.digest)
			}
		}
		if throughJSON(t, p).Digest() != base {
			t.Fatal("the digest changed on the way through JSON")
		}
	})
}

// TestDigestOfEmptyLists: a list with nothing in it and no list are the same
// power. The needs give the first, the store reads back the second.
func TestDigestOfEmptyLists(t *testing.T) {
	forBoth(t, func(t *testing.T, p Power) {
		for _, tc := range []struct {
			name       string
			none, zero func(p *Power)
		}{
			{"targets", func(p *Power) { p.Targets = nil }, func(p *Power) { p.Targets = []Target{} }},
			{"actions", func(p *Power) { p.Targets[0].Actions = nil }, func(p *Power) { p.Targets[0].Actions = []string{} }},
			{"hosts", func(p *Power) { p.Hosts = nil }, func(p *Power) { p.Hosts = []string{} }},
			{"paid APIs", func(p *Power) { p.PaidAPIs = nil }, func(p *Power) { p.PaidAPIs = []PaidAPI{} }},
			{"body", func(p *Power) { p.Body = nil }, func(p *Power) { p.Body = json.RawMessage{} }},
		} {
			none, zero := clonePower(p), clonePower(p)
			tc.none(&none)
			tc.zero(&zero)
			if none.Digest() != zero.Digest() {
				t.Errorf("%s: nil and empty have two digests", tc.name)
			}
		}
		bare := clonePower(p)
		bare.Hosts, bare.PaidAPIs, bare.Body = []string{}, []PaidAPI{}, nil
		if back := throughJSON(t, bare); back.Digest() != bare.Digest() {
			t.Error("the digest of a power with targets only changed on the way through JSON")
		}
	})
}

// TestDigestKeepsBytesApart: a value that is not UTF-8 is still its own value.
func TestDigestKeepsBytesApart(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(p *Power, v string)
	}{
		{"format", func(p *Power, v string) { p.Format = v }},
		{"provider", func(p *Power, v string) { p.Targets[0].Provider = v }},
		{"connection", func(p *Power, v string) { p.Targets[0].Connection = v }},
		{"account", func(p *Power, v string) { p.Targets[0].Account = v }},
		{"identity", func(p *Power, v string) { p.Targets[0].Identity = v }},
		{"narrowing", func(p *Power, v string) { p.Targets[0].NarrowedBy = Narrowing(v) }},
		{"action", func(p *Power, v string) { p.Targets[0].Actions[0] = v }},
		{"host", func(p *Power, v string) { p.Hosts[0] = v }},
		{"paid API", func(p *Power, v string) { p.PaidAPIs[0].Name = v }},
		{"body", func(p *Power, v string) { p.Body = json.RawMessage(`"` + v + `"`) }},
	} {
		a, b := awsPower(), awsPower()
		tc.set(&a, "a\xff")
		tc.set(&b, "a\xfe")
		if a.Digest() == b.Digest() {
			t.Errorf("%s: two values share a digest", tc.name)
		}
		if ok, _ := Covers(a, b); ok {
			t.Errorf("%s: one value covers the other", tc.name)
		}
	}
}

// throughJSON is p as the store writes it and reads it back.
func throughJSON(t *testing.T, p Power) Power {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var back Power
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	return back
}

var now = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

func approvedRequest() Request {
	start := now.AddDate(0, 0, -1)
	return Request{Mode: Reusable, State: Approved, Term: Term90Days, StartsAt: start, EndsAt: Term90Days.End(start)}
}

func TestUsable(t *testing.T) {
	with := func(change func(r *Request)) Request {
		r := approvedRequest()
		change(&r)
		return r
	}
	ends := approvedRequest().EndsAt
	for _, tc := range []struct {
		name  string
		r     Request
		trial bool
		at    time.Time
		want  error
	}{
		{"approved", approvedRequest(), false, now, nil},
		{"at its start", with(func(r *Request) { r.StartsAt = now }), false, now, nil},
		{"a second before its end", approvedRequest(), false, ends.Add(-time.Second), nil},
		{"at its end", approvedRequest(), false, ends, ErrEnded},
		{"after its end", approvedRequest(), false, ends.AddDate(1, 0, 0), ErrEnded},
		{"starts later", with(func(r *Request) { r.StartsAt = now.Add(time.Second) }), false, now, ErrNotYet},
		{"until stopped", with(func(r *Request) { r.Term, r.EndsAt = TermUntilStopped, time.Time{} }), false, now.AddDate(50, 0, 0), nil},
		{"until stopped, not started", with(func(r *Request) { r.Term, r.EndsAt, r.StartsAt = TermUntilStopped, time.Time{}, now.Add(time.Hour) }), false, now, ErrNotYet},
		{"until stopped with an end", with(func(r *Request) { r.Term = TermUntilStopped }), false, ends, ErrEnded},
		{"90 days without an end", with(func(r *Request) { r.EndsAt = time.Time{} }), false, now, ErrNotApproved},
		{"no start", with(func(r *Request) { r.StartsAt = time.Time{} }), false, now, ErrNotApproved},
		{"until stopped, no start", with(func(r *Request) { r.Term, r.StartsAt, r.EndsAt = TermUntilStopped, time.Time{}, time.Time{} }), false, now, ErrNotApproved},
		{"longer than 90 days", with(func(r *Request) { r.EndsAt = r.EndsAt.Add(time.Second) }), false, now, ErrNotApproved},
		{"unknown term", with(func(r *Request) { r.Term = "forever" }), false, now, ErrNotApproved},
		{"no term", with(func(r *Request) { r.Term, r.EndsAt = "", time.Time{} }), false, now, ErrNotApproved},
		{"single use", with(func(r *Request) { r.Mode = SingleUse }), false, now, ErrNotApproved},
		{"single use, ended", with(func(r *Request) { r.Mode, r.State = SingleUse, Ended }), false, now, ErrNotApproved},
		{"no mode", with(func(r *Request) { r.Mode = "" }), false, now, ErrNotApproved},
		{"trial run of a trial", with(func(r *Request) { r.State, r.StartsAt, r.EndsAt = Trial, time.Time{}, time.Time{} }), true, now, nil},
		{"scheduled run of a trial", with(func(r *Request) { r.State = Trial }), false, now, ErrTrialOnly},
		{"trial with an unknown term", with(func(r *Request) { r.State, r.Term = Trial, "forever" }), true, now, ErrNotApproved},
		{"trial run of an approved one", approvedRequest(), true, now, ErrNotApproved},
		{"ended", with(func(r *Request) { r.State = Ended }), false, now, ErrEnded},
		{"ended, trial run", with(func(r *Request) { r.State = Ended }), true, now, ErrEnded},
		{"zero request", Request{}, false, now, ErrNotApproved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.r.Usable(tc.trial, tc.at); !errors.Is(err, tc.want) {
				t.Fatalf("Usable = %v, want %v", err, tc.want)
			}
		})
	}
	for _, s := range []State{Waiting, Used, Void, Stopped, Refused, "", "other"} {
		for _, trial := range []bool{false, true} {
			r := with(func(r *Request) { r.State = s })
			if err := r.Usable(trial, now); !errors.Is(err, ErrNotApproved) {
				t.Errorf("state %q, trial %v: %v", s, trial, err)
			}
		}
	}
}

func TestRenewDue(t *testing.T) {
	r := approvedRequest()
	due := r.EndsAt.AddDate(0, 0, -RenewDays)
	for _, tc := range []struct {
		name string
		r    Request
		at   time.Time
		want bool
	}{
		{"14 days before", r, due, true},
		{"14 days and a second before", r, due.Add(-time.Second), false},
		{"after the end", r, r.EndsAt.Add(time.Hour), true},
		{"no end", Request{Term: TermUntilStopped, StartsAt: r.StartsAt}, now.AddDate(9, 0, 0), false},
		{"starts later", Request{Term: TermUntilStopped, StartsAt: now.Add(time.Hour)}, now, true},
	} {
		if got := tc.r.RenewDue(tc.at); got != tc.want {
			t.Errorf("%s: RenewDue = %v", tc.name, got)
		}
	}
}

func TestTermEnd(t *testing.T) {
	if got := Term90Days.End(now); !got.Equal(now.AddDate(0, 0, 90)) {
		t.Fatalf("90 days end at %v", got)
	}
	if got := TermUntilStopped.End(now); !got.IsZero() {
		t.Fatalf("until stopped ends at %v", got)
	}
}

// TestDatesInAnotherZone: the store keeps seconds and reads them back in the
// computer's zone. A clock change inside the 90 days, or a computer that moved,
// must not change an answer.
func TestDatesInAnotherZone(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, start := range []time.Time{
		time.Date(2026, 2, 28, 9, 0, 0, 0, time.UTC), // the clocks go forward on 8 March
		time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC), // and back on 1 November
	} {
		want := start.AddDate(0, 0, ReadApprovalDays)
		if got := Term90Days.End(start.In(zone)); !got.Equal(want) {
			t.Errorf("start %v read back in %v ends at %v, want %v", start, zone, got.UTC(), want)
		}
		r := Request{Mode: Reusable, State: Approved, Term: Term90Days, StartsAt: start.In(zone), EndsAt: want.In(zone)}
		if err := r.Usable(false, start); err != nil {
			t.Errorf("start %v: Usable = %v", start, err)
		}
		r.EndsAt = r.EndsAt.Add(time.Second)
		if err := r.Usable(false, start); !errors.Is(err, ErrNotApproved) {
			t.Errorf("start %v, a second too long: Usable = %v", start, err)
		}
	}
	// The clocks go forward between the two dates here.
	end := time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC)
	due := end.AddDate(0, 0, -RenewDays)
	r := Request{Term: Term90Days, StartsAt: Term90Days.End(end).AddDate(0, 0, -2*ReadApprovalDays), EndsAt: end.In(zone)}
	if !r.RenewDue(due) || r.RenewDue(due.Add(-time.Second)) {
		t.Error("the renewal day moved with the zone")
	}
}

func TestNewID(t *testing.T) {
	a, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(a) || a == b {
		t.Fatalf("ids %q and %q", a, b)
	}
}

// TestAnotherProvider: the rules read a provider's words and never judge them.
// The tables above run for this provider too; here is what only two providers
// side by side can show.
func TestAnotherProvider(t *testing.T) {
	p := otherPower()
	if got := p.Targets[0]; got.Provider != "example" || got.Account != "cluster-a" || got.Identity != "team/reader" ||
		!slices.Equal(got.Actions, []string{"get pods", "list deployments"}) {
		t.Fatalf("fixture = %+v", got)
	}
	r := approvedRequest()
	r.Power = p
	if err := r.Usable(false, now); err != nil {
		t.Fatal(err)
	}
	// One connection name under two providers is two targets.
	aws := clonePower(p)
	aws.Targets[0].Provider = ProviderAWS
	if ok, why := p.CoversTarget(aws.Targets[0]); ok || !strings.Contains(why, "provider") {
		t.Fatalf("ok = %v, why = %q", ok, why)
	}
	if p.Digest() == aws.Digest() {
		t.Fatal("another provider has the same digest")
	}
	both := clonePower(p)
	both.Targets = append(both.Targets, aws.Targets[0])
	for _, l := range []Target{p.Targets[0], aws.Targets[0]} {
		if ok, why := both.CoversTarget(l); !ok {
			t.Fatalf("%s: %s", l.Provider, why)
		}
	}
	if ok, _ := Covers(p, both); ok {
		t.Fatal("the second provider was never approved")
	}
}

func TestCoreImportsOnlyTheStandardLibrary(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		seen++
		src, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range src.Imports {
			path, err := strconv.Unquote(im.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			// Only a path outside the standard library starts with a host name.
			if first, _, _ := strings.Cut(path, "/"); strings.Contains(first, ".") {
				t.Errorf("%s imports %s", f, path)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no source file was read")
	}
}
