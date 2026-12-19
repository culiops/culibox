package egress

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	stepID   = "step-0123456789abcdef"
	stepID2  = "step-fedcba9876543210"
	stepBox  = "ab-step-0123456789abcdef"
	stepBox2 = "ab-step-fedcba9876543210"
)

// stepHarness is boundHarness (source check on, every test connection from
// 127.0.0.1) with the step box at that address.
func stepHarness(t *testing.T) (*harness, *boxIPs, *fakeClock) {
	t.Helper()
	h, ips, clk := boundHarness(t)
	ips.set(stepBox, "127.0.0.1")
	return h, ips, clk
}

func addStep(t *testing.T, p *Proxy, id, box string, hosts ...string) string {
	t.Helper()
	pass, err := p.AddStep(StepGrant{ID: id, Box: box, Hosts: hosts, TTL: 10 * time.Minute})
	if err != nil {
		t.Fatalf("AddStep(%s): %v", id, err)
	}
	return pass
}

// A code step that declares ce.us-east-1.amazonaws.com reaches that host and
// nothing else: none of DefaultAllow (not api.anthropic.com, not the other
// *.amazonaws.com names), no other port, never open mode.
func TestStepPrincipalExactHostsOnly(t *testing.T) {
	h, _, _ := stepHarness(t)
	pass := addStep(t, h.p, stepID, stepBox, "ce.us-east-1.amazonaws.com")

	code, c := h.connect(t, "ce.us-east-1.amazonaws.com:443", stepID, pass)
	if code != 200 {
		t.Fatalf("declared host: status %d", code)
	}
	echoRoundTrip(t, c, "ok")
	c.Close()
	for _, host := range append([]string{"s3.amazonaws.com", "ce.us-west-2.amazonaws.com", "exfil.example.net"}, DefaultAllow()[0], "github.com") {
		if code, _ := h.connect(t, host+":443", stepID, pass); code != 403 {
			t.Fatalf("%s: status %d, want 403", host, code)
		}
	}
	if code, _ := h.connect(t, "ce.us-east-1.amazonaws.com:8443", stepID, pass); code != 405 {
		t.Fatalf("declared host on another port: status %d, want 405", code)
	}
	if got := len(h.dials()); got != 1 {
		t.Fatalf("dials = %d, want only the declared host's", got)
	}
	// Refusals are audited under the step's id and box, so the run can show them.
	waitFor(t, "the s3 refusal row", func() bool {
		return slices.ContainsFunc(h.rows.all(), func(r Row) bool {
			return r.Host == "s3.amazonaws.com" && r.Outcome == OutcomeDenied && r.SessionID == stepID && r.Box == stepBox
		})
	})
	// The step's password is never in a row.
	for _, r := range h.rows.all() {
		if strings.Contains(r.SessionID+r.Box+r.Host, pass) {
			t.Fatalf("step password in audit row %+v", r)
		}
	}
}

// A step grant is refused unless it is fully specified: a step id, a box, at
// least one valid host pattern and a lifetime. A grant never changes after
// AddStep, whatever the caller does to its slice.
func TestStepGrantRefusals(t *testing.T) {
	h, _, _ := stepHarness(t)
	ok := StepGrant{ID: stepID, Box: stepBox, Hosts: []string{"ce.us-east-1.amazonaws.com"}, TTL: time.Minute}
	for name, mod := range map[string]func(*StepGrant){
		"no hosts":      func(g *StepGrant) { g.Hosts = nil },
		"star":          func(g *StepGrant) { g.Hosts = []string{"*"} },
		"star.tld":      func(g *StepGrant) { g.Hosts = []string{"*.com"} },
		"ip literal":    func(g *StepGrant) { g.Hosts = []string{"93.184.215.14"} },
		"not normal":    func(g *StepGrant) { g.Hosts = []string{"CE.us-east-1.amazonaws.com"} },
		"no box":        func(g *StepGrant) { g.Box = "" },
		"session box":   func(g *StepGrant) { g.Box = "ab-box-1" },
		"another step":  func(g *StepGrant) { g.Box = stepBox2 },
		"not a box":     func(g *StepGrant) { g.Box = "ab-step-0123" },
		"bare hex box":  func(g *StepGrant) { g.Box = "0123456789abcdef" },
		"no ttl":        func(g *StepGrant) { g.TTL = 0 },
		"session id":    func(g *StepGrant) { g.ID = "claude-1" },
		"short id":      func(g *StepGrant) { g.ID = "step-0123" },
		"upper hex id":  func(g *StepGrant) { g.ID = "step-0123456789ABCDEF" },
		"no step label": func(g *StepGrant) { g.ID = "0123456789abcdef" },
	} {
		g := ok
		g.Hosts = slices.Clone(ok.Hosts)
		mod(&g)
		if pass, err := h.p.AddStep(g); err == nil || pass != "" {
			t.Errorf("%s: AddStep = %q, %v; want an error", name, pass, err)
		}
	}
	hosts := []string{"ce.us-east-1.amazonaws.com"}
	g := ok
	g.Hosts = hosts
	pass, err := h.p.AddStep(g)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.p.AddStep(g); err == nil {
		t.Fatal("a second grant under a live step id was accepted")
	}
	hosts[0] = "exfil.example.net"
	if code, _ := h.connect(t, "exfil.example.net:443", stepID, pass); code != 403 {
		t.Fatalf("the caller's slice widened the grant: status %d", code)
	}
	if id := NewStepID(); !regexp.MustCompile(`^step-[0-9a-f]{16}$`).MatchString(id) || id == NewStepID() {
		t.Fatalf("NewStepID = %q", id)
	}
}

// An agent step's principal reaches the agent API hosts (the caller passes
// needs.AgentHosts, pinned to this list by needs' TestAgentHostsIsTheClaudeAPIOnly; H1:
// api.anthropic.com) and nothing else: no cloud API, no registry, no GitHub.
func TestAgentPrincipalAPIOnly(t *testing.T) {
	h, _, _ := stepHarness(t)
	pass := addStep(t, h.p, stepID, stepBox, "api.anthropic.com")
	code, c := h.connect(t, "api.anthropic.com:443", stepID, pass)
	if code != 200 {
		t.Fatalf("agent API: status %d", code)
	}
	c.Close()
	for _, host := range append([]string{"ce.us-east-1.amazonaws.com", "statsig.anthropic.com", "sentry.io"}, DefaultAllow()[1:]...) {
		host = strings.TrimPrefix(host, "*.")
		if code, _ := h.connect(t, host+":443", stepID, pass); code != 403 {
			t.Fatalf("%s: status %d, want 403", host, code)
		}
	}
}

// RemoveStep ends the principal: its open tunnel is closed, a later CONNECT
// with its credential is refused like a stale token (no dial), and its id can
// be granted again only as a new principal with a new password. A principal
// never removed stops working at its TTL.
func TestStepPrincipalExpires(t *testing.T) {
	h, ips, clk := stepHarness(t)
	ips.set(stepBox2, "127.0.0.1")
	pass := addStep(t, h.p, stepID, stepBox, "ce.us-east-1.amazonaws.com")
	code, c := h.connect(t, "ce.us-east-1.amazonaws.com:443", stepID, pass)
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	if err := h.p.RemoveStep(context.Background(), stepID); err != nil {
		t.Fatalf("RemoveStep: %v", err)
	}
	assertClosedByServer(t, c)
	dials := len(h.dials())
	if code, _ := h.connect(t, "ce.us-east-1.amazonaws.com:443", stepID, pass); code != 407 {
		t.Fatalf("after RemoveStep: status %d, want 407", code)
	}
	if len(h.dials()) != dials {
		t.Fatal("dialled for a removed step")
	}
	// Removing twice, or an id never granted, is a no-op.
	if err := h.p.RemoveStep(context.Background(), stepID); err != nil {
		t.Fatal(err)
	}
	pass2 := addStep(t, h.p, stepID, stepBox, "ce.us-east-1.amazonaws.com")
	if pass2 == pass {
		t.Fatal("a regrant reused the old password")
	}
	if code, _ := h.connect(t, "ce.us-east-1.amazonaws.com:443", stepID, pass); code != 407 {
		t.Fatalf("old password after a regrant: status %d", code)
	}

	// The TTL backstop: never removed, refused once it has passed.
	passTTL, err := h.p.AddStep(StepGrant{ID: stepID2, Box: stepBox2, Hosts: []string{"ce.us-east-1.amazonaws.com"}, TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	clk.advance(59 * time.Second)
	code, c = h.connect(t, "ce.us-east-1.amazonaws.com:443", stepID2, passTTL)
	if code != 200 {
		t.Fatalf("before the TTL: status %d", code)
	}
	c.Close()
	clk.advance(2 * time.Second)
	if code, _ := h.connect(t, "ce.us-east-1.amazonaws.com:443", stepID2, passTTL); code != 407 {
		t.Fatalf("after the TTL: status %d, want 407", code)
	}
}

// A CONNECT that authenticated before RemoveStep and is still dialling gets no
// tunnel (the step's counterpart of TestForgetDuringDialGetsNoTunnel).
func TestRemoveStepDuringDialGetsNoTunnel(t *testing.T) {
	h, _, _ := stepHarness(t)
	pass := addStep(t, h.p, stepID, stepBox, "ce.us-east-1.amazonaws.com")
	entered, release := make(chan struct{}), make(chan struct{})
	h.mu.Lock()
	h.dialErr = func(netip.AddrPort) error {
		close(entered)
		<-release
		return nil
	}
	h.mu.Unlock()
	done := make(chan int)
	go func() {
		resp, _ := h.connectAuth(t, "ce.us-east-1.amazonaws.com:443", basic(stepID, pass), "")
		done <- resp.StatusCode
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("the step's CONNECT never reached the dial")
	}
	if err := h.p.RemoveStep(context.Background(), stepID); err != nil {
		t.Fatal(err)
	}
	close(release)
	if code := <-done; code != 407 {
		t.Fatalf("status %d, want 407", code)
	}
	waitFor(t, "the revoked row", func() bool {
		return slices.ContainsFunc(h.rows.all(), func(r Row) bool { return r.Outcome == OutcomeBadAuth && r.SessionID == stepID })
	})
	for _, r := range h.rows.all() {
		if r.Outcome == OutcomeAllowed {
			t.Fatalf("a removed step got a tunnel: %+v", r)
		}
	}
}

// A step credential is good only from its own box's address (the same check
// sessions get), and is answered exactly like a bad credential otherwise. It is
// no session token, and a session token is no step password.
func TestStepPrincipalBoundToBoxAddr(t *testing.T) {
	h, ips, _ := stepHarness(t)
	ips.set(stepBox, "127.0.0.3") // the test's connections come from 127.0.0.1
	pass := addStep(t, h.p, stepID, stepBox, "ce.us-east-1.amazonaws.com")
	if code, _ := h.connect(t, "ce.us-east-1.amazonaws.com:443", stepID, pass); code != 407 {
		t.Fatalf("step credential from another address: status %d, want 407", code)
	}
	if len(h.dials()) != 0 {
		t.Fatal("dialled for a step credential from another address")
	}
	if r := h.onlyRow(t); r.Outcome != OutcomeBadAuth || r.SessionID != "" || r.Box != "" {
		t.Fatalf("row = %+v (must look like a bad credential)", r)
	}
	// From its own address: served. The cached address is looked up again for a
	// new grant, as a probe's is.
	ips.set(stepBox, "127.0.0.1")
	h.p.RemoveStep(context.Background(), stepID)
	pass = addStep(t, h.p, stepID, stepBox, "ce.us-east-1.amazonaws.com")
	code, c := h.connect(t, "ce.us-east-1.amazonaws.com:443", stepID, pass)
	if code != 200 {
		t.Fatalf("from its own box: status %d", code)
	}
	c.Close()
	// Not a session: a session token under the step's id, or the step password
	// under a session's id, is refused.
	if code, _ := h.connect(t, "ce.us-east-1.amazonaws.com:443", stepID, h.tok(stepID, nonceA)); code != 407 {
		t.Fatalf("session token for a step id: status %d", code)
	}
	if code, _ := h.connect(t, "ce.us-east-1.amazonaws.com:443", "s1", pass); code != 407 {
		t.Fatalf("step password for a session: status %d", code)
	}
}

// macOS: the box address comes from the relay's PROXY line, and a step
// principal is bound to it exactly like a session.
func TestDarwinStepPrincipalBoundToBoxAddr(t *testing.T) {
	h, ips, _ := boundHarness(t)
	ips.set(stepBox, "172.29.72.5")
	addr := darwinService(t, h.p)
	pass := addStep(t, h.p, stepID, stepBox, "ce.us-east-1.amazonaws.com")
	do := func(src string) int {
		c := relayConn(t, addr, testRelayKey)
		fmt.Fprintf(c, "PROXY TCP4 %s 172.29.72.1 40000 9072\r\n", src)
		fmt.Fprintf(c, "CONNECT ce.us-east-1.amazonaws.com:443 HTTP/1.1\r\nHost: ce.us-east-1.amazonaws.com:443\r\nProxy-Authorization: %s\r\n\r\n",
			basic(stepID, pass))
		resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: "CONNECT"})
		if err != nil {
			t.Fatalf("src %s: %v", src, err)
		}
		return resp.StatusCode
	}
	if code := do("172.29.72.6"); code != 407 {
		t.Fatalf("step credential from another box: status %d, want 407", code)
	}
	if len(h.dials()) != 0 {
		t.Fatal("dialled for a step credential from another box")
	}
	if code := do("172.29.72.5"); code != 200 {
		t.Fatalf("step credential from its own box: status %d, want 200", code)
	}
}

// D16: after RemoveStep returns, every tunnel the step opened is in
// egress_audit, and TunnelCounts gives the allowed tunnels per host for that
// principal only (refusals and other principals' rows do not count).
func TestTunnelCountPerHost(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ips := &boxIPs{ips: map[string]netip.Addr{}}
	ips.set(stepBox, "127.0.0.1")
	ips.set("box-1", "127.0.0.1")
	h := newHarness(t, nil, func(o *Options) { o.Audit = a; o.BoxAddr = ips.resolve })
	h.p.SetNetwork(netip.MustParsePrefix("127.0.0.0/8"), netip.MustParseAddr("127.0.0.2"), true)
	pass := addStep(t, h.p, stepID, stepBox, "ce.us-east-1.amazonaws.com", "pricing.us-east-1.amazonaws.com")

	var open []net.Conn
	for _, host := range []string{"ce.us-east-1.amazonaws.com", "ce.us-east-1.amazonaws.com", "pricing.us-east-1.amazonaws.com"} {
		code, c := h.connect(t, host+":443", stepID, pass)
		if code != 200 {
			t.Fatalf("%s: status %d", host, code)
		}
		echoRoundTrip(t, c, "x")
		open = append(open, c)
	}
	open[0].Close() // one ends on its own, two are still open at RemoveStep
	h.connect(t, "s3.amazonaws.com:443", stepID, pass)
	code, c := h.connect(t, "ce.us-east-1.amazonaws.com:443", "s1", h.tok("s1", nonceA)) // another principal
	if code != 200 {
		t.Fatalf("session: status %d", code)
	}
	c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.p.RemoveStep(ctx, stepID); err != nil {
		t.Fatalf("RemoveStep: %v", err)
	}
	// No wait here: RemoveStep returns once the step's tunnels are audited.
	got, err := a.TunnelCounts(stepID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"ce.us-east-1.amazonaws.com": 2, "pricing.us-east-1.amazonaws.com": 1}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("TunnelCounts = %v, want %v", got, want)
	}
	if none, err := a.TunnelCounts(stepID2); err != nil || len(none) != 0 {
		t.Fatalf("TunnelCounts(unknown) = %v, %v", none, err)
	}
}

// RemoveStep's wait is bounded: a tunnel whose handler cannot finish (its
// audit write blocks) does not hold it past ctx, and it says so.
func TestRemoveStepWaitIsBounded(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	rec := &blockingRec{block: block}
	ips := &boxIPs{ips: map[string]netip.Addr{}}
	ips.set(stepBox, "127.0.0.1")
	h := newHarness(t, nil, func(o *Options) { o.Audit = rec; o.BoxAddr = ips.resolve })
	pass := addStep(t, h.p, stepID, stepBox, "ce.us-east-1.amazonaws.com")
	code, _ := h.connect(t, "ce.us-east-1.amazonaws.com:443", stepID, pass)
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := h.p.RemoveStep(ctx, stepID); err == nil {
		t.Fatal("RemoveStep returned nil while a tunnel was still being audited")
	}
}

// blockingRec blocks every allowed-tunnel row until block is closed.
type blockingRec struct{ block chan struct{} }

func (b *blockingRec) Record(r Row) error {
	if r.Outcome == OutcomeAllowed {
		<-b.block
	}
	return nil
}

// StepEnv points a step box's tools at the proxy with the step's own
// credential, plus the measured env (H1 depends on
// CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1), like SpawnEnv for a session.
func TestStepEnvCarriesTheStepCredential(t *testing.T) {
	f, lr := newFakeDocker(), &listenRec{}
	s := linuxService(f, lr)
	defer s.Close(context.Background())
	env, err := s.StepEnv(context.Background(), stepID, "secretpass")
	if err != nil {
		t.Fatal(err)
	}
	m := envMap(t, env)
	u, err := url.Parse(m["HTTPS_PROXY"])
	if err != nil {
		t.Fatal(err)
	}
	if pw, _ := u.User.Password(); u.Scheme != "http" || u.Host != "172.21.0.1:9072" || u.User.Username() != stepID || pw != "secretpass" {
		t.Fatalf("HTTPS_PROXY = %q", m["HTTPS_PROXY"])
	}
	if m["https_proxy"] != m["HTTPS_PROXY"] || m["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] != "1" || m["CHECKPOINT_DISABLE"] != "1" {
		t.Fatalf("env = %v", env)
	}
	if _, ok := m["HTTP_PROXY"]; ok {
		t.Fatal("StepEnv sets HTTP_PROXY")
	}
	if _, err := s.StepEnv(context.Background(), "claude-1", "x"); err == nil {
		t.Fatal("StepEnv accepted a non-step id")
	}
}

// A principal retired by its TTL (here: swept by another AddStep) stays
// registered, flagged removed, until its tunnels are audited: RemoveStep still
// waits for them, and its id cannot be granted again meanwhile.
func TestRemoveStepWaitsForATTLRetiredStep(t *testing.T) {
	block := make(chan struct{})
	rec := &blockingRec{block: block}
	ips := &boxIPs{ips: map[string]netip.Addr{}}
	ips.set(stepBox, "127.0.0.1")
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	h := newHarness(t, nil, func(o *Options) { o.Audit = rec; o.BoxAddr = ips.resolve; o.Now = clk.now })
	var once sync.Once
	unblock := func() { once.Do(func() { close(block) }) }
	t.Cleanup(unblock) // runs before the harness's Close, which waits for the blocked handler
	pass, err := h.p.AddStep(StepGrant{ID: stepID, Box: stepBox, Hosts: []string{"ce.us-east-1.amazonaws.com"}, TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	code, c := h.connect(t, "ce.us-east-1.amazonaws.com:443", stepID, pass)
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	clk.advance(2 * time.Minute)
	addStep(t, h.p, stepID2, stepBox2, "ce.us-east-1.amazonaws.com") // sweeps the expired step
	assertClosedByServer(t, c)
	if _, err := h.p.AddStep(StepGrant{ID: stepID, Box: stepBox, Hosts: []string{"ce.us-east-1.amazonaws.com"}, TTL: time.Minute}); err == nil {
		t.Fatal("the id of a retired step whose tunnel is not audited yet was granted again")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := h.p.RemoveStep(ctx, stepID); err == nil {
		t.Fatal("RemoveStep returned nil while the TTL-retired step's tunnel was still being audited")
	}
	unblock()
	if err := h.p.RemoveStep(context.Background(), stepID); err != nil {
		t.Fatalf("RemoveStep after the audit: %v", err)
	}
	if _, err := h.p.AddStep(StepGrant{ID: stepID, Box: stepBox, Hosts: []string{"ce.us-east-1.amazonaws.com"}, TTL: time.Minute}); err != nil {
		t.Fatalf("regrant after the retired step is gone: %v", err)
	}
}

// The TTL closes the tunnels a never-removed principal still holds, not only
// its later CONNECTs.
func TestStepTTLClosesOpenTunnels(t *testing.T) {
	ips := &boxIPs{ips: map[string]netip.Addr{}}
	ips.set(stepBox, "127.0.0.1")
	h := newHarness(t, nil, func(o *Options) { o.BoxAddr = ips.resolve })
	pass, err := h.p.AddStep(StepGrant{ID: stepID, Box: stepBox, Hosts: []string{"ce.us-east-1.amazonaws.com"}, TTL: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	code, c := h.connect(t, "ce.us-east-1.amazonaws.com:443", stepID, pass)
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	echoRoundTrip(t, c, "before")
	assertClosedByServer(t, c) // within 2 s; the TTL is 300 ms
	waitFor(t, "the tunnel's row", func() bool {
		return slices.ContainsFunc(h.rows.all(), func(r Row) bool { return r.Outcome == OutcomeAllowed && r.SessionID == stepID })
	})
	if err := h.p.RemoveStep(context.Background(), stepID); err != nil {
		t.Fatal(err)
	}
}
