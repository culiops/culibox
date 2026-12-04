package egress

import (
	"fmt"
	"net/netip"
	"sync"
	"testing"
	"time"
)

func TestHostAllowable(t *testing.T) {
	for h, want := range map[string]bool{
		"api.example.com":       true,
		"a.b.example.org":       true,
		"xn--bcher-kva.example": true,
		"93.184.216.34":         false,
		"127.1":                 false,
		"0x7f.0x1":              false,
		"::1":                   false,
		"2001:db8::1":           false,
		"::ffff:10.0.0.1":       false,
		"[::1]":                 false,
		"localhost":             false,
		"intranet":              false,
		"*.x.com":               false,
		"*":                     false,
		"foo.ts.net":            false,
		"ts.net":                false,
		"printer.local":         false,
		"a.localhost":           false,
		"a.internal":            false,
		"nas.home.arpa":         false,
		"box.lan":               false,
		"Example.com":           false, // not in normal form: the proxy stores lower case
		"example.com.":          false,
		"bücher.example":        false,
		"":                      false,
		"a?b.example.com":       false,
		"*@evil.example.com":    false,
		"notlocal.example":      true,
		"my.lanes.example":      true,
	} {
		if got := HostAllowable(h); got != want {
			t.Errorf("HostAllowable(%q) = %v, want %v", h, got, want)
		}
	}
}

func deniedNames(st Stats) []string {
	var out []string
	for _, d := range st.DeniedHosts {
		out = append(out, fmt.Sprintf("%s=%d", d.Host, d.Count))
	}
	return out
}

func TestDeniedHostIsNamedOnceWithItsCount(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var mu sync.Mutex
	h := newHarness(t, nil, func(o *Options) {
		o.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	})
	tok := h.tok("s1", nonceA)
	h.connect(t, "Example.ORG:443", "s1", tok)
	mu.Lock()
	now = now.Add(5 * time.Second)
	mu.Unlock()
	h.connect(t, "example.org:443", "s1", tok)
	st, ok := h.p.Stats("s1")
	if !ok || len(st.DeniedHosts) != 1 {
		t.Fatalf("stats = %+v, %v", st, ok)
	}
	d := st.DeniedHosts[0]
	if d.Host != "example.org" || d.Count != 2 || !d.Allowable || !d.Last.Equal(now) || st.Denied != 2 {
		t.Fatalf("denied host = %+v (denied %d)", d, st.Denied)
	}
	if s2, _ := h.p.Stats("s2"); len(s2.DeniedHosts) != 0 {
		t.Fatalf("another session's stats carry the host: %+v", s2)
	}
}

func TestDeniedHostsKeepTheNewestTenNewestFirst(t *testing.T) {
	h := newHarness(t, nil)
	tok := h.tok("s1", nonceA)
	for i := 1; i <= 11; i++ {
		h.connect(t, fmt.Sprintf("h%d.example.com:443", i), "s1", tok)
	}
	st, _ := h.p.Stats("s1")
	want := []string{"h11.example.com=1", "h10.example.com=1", "h9.example.com=1", "h8.example.com=1", "h7.example.com=1",
		"h6.example.com=1", "h5.example.com=1", "h4.example.com=1", "h3.example.com=1", "h2.example.com=1"}
	if got := deniedNames(st); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("hosts = %v", got)
	}
	if st.Denied != 11 {
		t.Fatalf("denied = %d: the counter still counts every refusal", st.Denied)
	}
	// A refused host moves to the front when it is refused again.
	h.connect(t, "h5.example.com:443", "s1", tok)
	st, _ = h.p.Stats("s1")
	if st.DeniedHosts[0].Host != "h5.example.com" || st.DeniedHosts[0].Count != 2 || len(st.DeniedHosts) != 10 {
		t.Fatalf("hosts = %v", deniedNames(st))
	}
}

func TestDeniedHostsOnlyForNotAllowlistedRefusals(t *testing.T) {
	h := newHarness(t, func(host string) []netip.Addr {
		if host == "private.amazonaws.com" {
			return []netip.Addr{netip.MustParseAddr("10.0.0.1")}
		}
		return []netip.Addr{publicAddr}
	})
	tok := h.tok("s1", nonceA)
	h.connect(t, "private.amazonaws.com:443", "s1", tok) // private_addr: allowlisted, so not offered
	h.connect(t, "example.com:8443", "s1", tok)          // bad_method (port)
	h.connect(t, "api.anthropic.com:443", "s1", "garbage")
	st, _ := h.p.Stats("s1")
	if len(st.DeniedHosts) != 0 || st.Denied != 1 {
		t.Fatalf("stats = %+v", st)
	}
	// An IP literal is named, but never offered for allowing.
	h.connect(t, "93.184.216.34:443", "s1", tok)
	h.connect(t, "foo.ts.net:443", "s1", tok)
	st, _ = h.p.Stats("s1")
	if len(st.DeniedHosts) != 2 {
		t.Fatalf("hosts = %v", deniedNames(st))
	}
	for _, d := range st.DeniedHosts {
		if d.Allowable {
			t.Errorf("%q must not be allowable", d.Host)
		}
	}
}

func TestDeniedHostsAreClearedByForget(t *testing.T) {
	h := newHarness(t, nil)
	h.connect(t, "example.com:443", "s1", h.tok("s1", nonceA))
	if st, _ := h.p.Stats("s1"); len(st.DeniedHosts) != 1 {
		t.Fatalf("stats = %+v", st)
	}
	h.p.Forget("s1")
	if _, ok := h.p.Stats("s1"); ok {
		t.Fatal("stats survive Forget")
	}
}

func TestDeniedHostsSurviveTheAuditThrottle(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	h := newHarness(t, nil, func(o *Options) { o.Now = func() time.Time { return now } })
	tok := h.tok("s1", nonceA)
	h.connect(t, "first.example.com:443", "s1", tok)
	h.connect(t, "second.example.com:443", "s1", tok) // same instant: its audit row is folded into Suppressed
	if rows := h.rows.all(); len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	st, _ := h.p.Stats("s1")
	if got := deniedNames(st); fmt.Sprint(got) != "[second.example.com=1 first.example.com=1]" {
		t.Fatalf("hosts = %v", got)
	}
}

func TestStatsCopyDoesNotAliasTheProxysList(t *testing.T) {
	h := newHarness(t, nil)
	h.connect(t, "example.com:443", "s1", h.tok("s1", nonceA))
	st, _ := h.p.Stats("s1")
	st.DeniedHosts[0].Host = "mutated"
	again, _ := h.p.Stats("s1")
	if again.DeniedHosts[0].Host != "example.com" {
		t.Fatal("Stats returns the proxy's own slice")
	}
}
