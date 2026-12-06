package egress

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/config"
)

func TestSessionOfProfile(t *testing.T) {
	for _, c := range []struct {
		id, profile string
		want        bool
	}{
		{"a-1-3", "a-1", true},
		{"a-1-3", "a", false},
		{"proj2-1", "proj2", true},
		{"proj2-1", "proj", false},
		{"a-0", "a", false},
		{"a-x", "a", false},
		{"a-", "a", false},
		{"a", "a", false},
		{"", "a", false},
		{"a-12", "a", true},
		{"a-12", "", false},
		{"ab-1", "a", false},
	} {
		if got := SessionOfProfile(c.id, c.profile); got != c.want {
			t.Errorf("SessionOfProfile(%q, %q) = %v, want %v", c.id, c.profile, got, c.want)
		}
	}
}

func keepAudit(t *testing.T) *Audit {
	t.Helper()
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a
}

func rec(t *testing.T, a *Audit, at time.Time, session, host string, port int, o Outcome) {
	t.Helper()
	if err := a.Record(Row{Time: at, SessionID: session, Host: host, Port: port, Outcome: o}); err != nil {
		t.Fatal(err)
	}
}

func TestAllowedHostsForFiltersAndGroups(t *testing.T) {
	a := keepAudit(t)
	now := time.Now().Truncate(time.Second)
	since := now.Add(-30 * 24 * time.Hour)
	// Profile "work-1" owns session work-1-2 only; work-1 and work-12 belong to "work".
	rec(t, a, now.Add(-1*time.Hour), "work-1", "a.example.com", 443, OutcomeAllowed)
	rec(t, a, now.Add(-2*time.Hour), "work-1", "a.example.com", 443, OutcomeAllowedPrivate)
	rec(t, a, now.Add(-3*time.Hour), "work-12", "a.example.com", 443, OutcomeAllowed)
	rec(t, a, now.Add(-4*time.Hour), "work-12", "b.example.com", 443, OutcomeAllowed)
	rec(t, a, now.Add(-5*time.Hour), "work-1-2", "wrongprofile.example.com", 443, OutcomeAllowed)
	rec(t, a, now.Add(-6*time.Hour), "other-1", "other.example.com", 443, OutcomeAllowed)
	rec(t, a, now.Add(-7*time.Hour), "work-1", "denied.example.com", 443, OutcomeDenied)
	rec(t, a, now.Add(-8*time.Hour), "work-1", "port.example.com", 8443, OutcomeAllowed)
	rec(t, a, now.Add(-31*24*time.Hour), "work-1", "old.example.com", 443, OutcomeAllowed)

	uses, history, err := a.AllowedHostsFor("work", since)
	if err != nil {
		t.Fatal(err)
	}
	if !history {
		t.Error("history = false, want true")
	}
	got := map[string]HostUse{}
	for _, u := range uses {
		got[u.Host] = u
	}
	want := map[string]HostUse{
		"a.example.com": {Host: "a.example.com", Count: 3, Last: now.Add(-1 * time.Hour)},
		"b.example.com": {Host: "b.example.com", Count: 1, Last: now.Add(-4 * time.Hour)},
	}
	if len(uses) != len(want) {
		t.Fatalf("uses = %+v, want exactly %d hosts", uses, len(want))
	}
	for h, w := range want {
		g := got[h]
		if g.Count != w.Count || !g.Last.Equal(w.Last) {
			t.Errorf("host %s = %+v, want %+v", h, g, w)
		}
	}

	// Profile "work-1" is a different project from "work": only work-1-2 is its.
	uses, history, err = a.AllowedHostsFor("work-1", since)
	if err != nil {
		t.Fatal(err)
	}
	if !history || len(uses) != 1 || uses[0].Host != "wrongprofile.example.com" {
		t.Errorf("work-1: uses %+v history %v, want only wrongprofile.example.com", uses, history)
	}

	// Only refusals: history but no uses.
	rec(t, a, now.Add(-time.Hour), "deny-1", "x.example.com", 443, OutcomeDenied)
	uses, history, err = a.AllowedHostsFor("deny", since)
	if err != nil || !history || len(uses) != 0 {
		t.Errorf("deny: uses %+v history %v err %v, want none, true", uses, history, err)
	}
	// No rows at all.
	uses, history, err = a.AllowedHostsFor("nobody", since)
	if err != nil || history || len(uses) != 0 {
		t.Errorf("nobody: uses %+v history %v err %v, want none, false", uses, history, err)
	}
	// Rows only before the window: no history either.
	uses, history, err = a.AllowedHostsFor("work", now.Add(time.Hour))
	if err != nil || history || len(uses) != 0 {
		t.Errorf("empty window: uses %+v history %v err %v", uses, history, err)
	}
}

// A profile name is data: % and _ never widen the match.
func TestAllowedHostsForNameIsLiteral(t *testing.T) {
	a := keepAudit(t)
	now := time.Now()
	rec(t, a, now, "ab-1", "x.example.com", 443, OutcomeAllowed)
	rec(t, a, now, "a_b-1", "y.example.com", 443, OutcomeAllowed)
	for _, name := range []string{"a%", "a_", "%", "_b", "a.", "a_b"} {
		uses, history, err := a.AllowedHostsFor(name, now.Add(-time.Hour))
		if name == "a_b" {
			if err != nil || !history || len(uses) != 1 || uses[0].Host != "y.example.com" {
				t.Errorf("a_b: %+v %v %v", uses, history, err)
			}
			continue
		}
		if err != nil || history || len(uses) != 0 {
			t.Errorf("%q matched: %+v %v %v", name, uses, history, err)
		}
	}
}

func TestKeepCandidates(t *testing.T) {
	now := time.Now()
	use := func(h string, n int) HostUse { return HostUse{Host: h, Count: n, Last: now} }
	uses := []HostUse{
		use("localhost.ts.net", 90),
		use("api.anthropic.com", 80),
		use("sts.amazonaws.com", 70),
		use("productionresultssa3.blob.core.windows.net", 60),
		use("x.example.com", 50),
		use("c.example.org", 5),
		use("a.example.org", 5),
		use("b.example.org", 9),
		use("d.example.org", 1),
	}
	bs := config.Bindings{
		AWS:         &config.AWSBinding{EgressAllow: []string{"*.amazonaws.com"}},
		GitHub:      &config.GitHubBinding{},
		EgressAllow: []string{"*.example.com"},
	}
	keep, truncated := KeepCandidates(uses, bs, 2)
	var hosts []string
	for _, u := range keep {
		hosts = append(hosts, u.Host)
	}
	if want := []string{"b.example.org", "a.example.org"}; !reflect.DeepEqual(hosts, want) {
		t.Errorf("keep = %v, want %v", hosts, want)
	}
	if !truncated {
		t.Error("truncated = false, want true")
	}

	keep, truncated = KeepCandidates(uses, bs, 10)
	hosts = nil
	for _, u := range keep {
		hosts = append(hosts, u.Host)
	}
	if want := []string{"b.example.org", "a.example.org", "c.example.org", "d.example.org"}; !reflect.DeepEqual(hosts, want) {
		t.Errorf("room 10: keep = %v, want %v (count desc, ties by host)", hosts, want)
	}
	if truncated {
		t.Error("room 10: truncated = true, want false")
	}

	// Without the bindings these hosts are candidates (sts.amazonaws.com is in the built-in list, so it never is).
	keep, _ = KeepCandidates(uses, config.Bindings{}, 10)
	hosts = nil
	for _, u := range keep {
		hosts = append(hosts, u.Host)
	}
	for _, h := range []string{"productionresultssa3.blob.core.windows.net", "x.example.com"} {
		found := false
		for _, g := range hosts {
			found = found || g == h
		}
		if !found {
			t.Errorf("unbound: %s missing from %v", h, hosts)
		}
	}
	for _, h := range hosts {
		if h == "localhost.ts.net" || h == "api.anthropic.com" {
			t.Errorf("unbound: %s must never be offered", h)
		}
	}
}

func TestKeepCandidatesNoRoom(t *testing.T) {
	uses := []HostUse{{Host: "a.example.org", Count: 1, Last: time.Now()}}
	for _, room := range []int{0, -3} {
		keep, truncated := KeepCandidates(uses, config.Bindings{}, room)
		if len(keep) != 0 || !truncated {
			t.Errorf("room %d: keep %v truncated %v, want none, true", room, keep, truncated)
		}
	}
	// No room and nothing eligible is not a truncation.
	keep, truncated := KeepCandidates([]HostUse{{Host: "localhost.ts.net", Count: 1}}, config.Bindings{}, 0)
	if len(keep) != 0 || truncated {
		t.Errorf("nothing eligible: keep %v truncated %v", keep, truncated)
	}
}
