package egress

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// sockRoot is a folder short enough for a unix socket path.
func sockRoot(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "eg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// connectUnix sends one CONNECT over the unix socket at path and returns the status.
func connectUnix(t *testing.T, path, target, user, pass string) int {
	t.Helper()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(10 * time.Second))
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if user != "" {
		req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass)) + "\r\n"
	}
	if _, err := c.Write([]byte(req + "\r\n")); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode
}

// socketHarness serves box-1's and box-2's own sockets on a proxy that was told
// no network at all, which is what Linux has now.
func socketHarness(t *testing.T) (h *harness, sock func(box string) string) {
	t.Helper()
	h = newHarness(t, nil, func(o *Options) {
		o.BoxAddr = func(context.Context, string) (netip.Addr, error) {
			t.Error("docker was asked for a box's address")
			return netip.Addr{}, errors.New("no")
		}
	})
	h.p.SetNetwork(netip.Prefix{}, netip.Addr{}, true)
	dir := sockRoot(t)
	for _, box := range []string{"box-1", "box-2", stepBoxName} {
		l, err := net.Listen("unix", filepath.Join(dir, box))
		if err != nil {
			t.Fatal(err)
		}
		go h.p.serveBox(l, box)
	}
	return h, func(box string) string { return filepath.Join(dir, box) }
}

func TestBoxSocketServesItsOwnBox(t *testing.T) {
	h, sock := socketHarness(t)
	if code := connectUnix(t, sock("box-1"), "extra.example.org:443", "s1", h.tok("s1", nonceA)); code != 200 {
		t.Fatalf("the box's own session: %d, want 200", code)
	}
	user, pass, done := h.p.ProbeCredential("box-1")
	defer done()
	if code := connectUnix(t, sock("box-1"), defaultProbeHost+":443", user, pass); code != 200 {
		t.Fatalf("the box's own probe: %d, want 200", code)
	}
	if code := connectUnix(t, sock("box-1"), "not-allowed.example.net:443", "s1", h.tok("s1", nonceA)); code != 403 {
		t.Fatalf("a host that is not allowed: %d, want 403", code)
	}
}

func TestBoxSocketRefusesAnotherBoxsCredential(t *testing.T) {
	h, sock := socketHarness(t)
	probeUser, probePass, done := h.p.ProbeCredential("box-1")
	defer done()
	stepID := "step-" + strings.TrimPrefix(stepBoxName, "ab-step-")
	stepPass, err := h.p.AddStep(StepGrant{ID: stepID, Box: stepBoxName, Hosts: []string{"extra.example.org"}, TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	for name, cred := range map[string][3]string{
		"session": {"extra.example.org:443", "s1", h.tok("s1", nonceA)},
		"probe":   {defaultProbeHost + ":443", probeUser, probePass},
		"step":    {"extra.example.org:443", stepID, stepPass},
	} {
		if code := connectUnix(t, sock("box-2"), cred[0], cred[1], cred[2]); code != 407 {
			t.Errorf("%s credential of another box from box-2: %d, want 407", name, code)
		}
	}
	if d := h.dials(); len(d) != 0 {
		t.Fatalf("dialled %v for a credential presented by another box", d)
	}
	for _, r := range h.rows.all() {
		if r.Outcome != OutcomeBadAuth || r.Box != "" {
			t.Errorf("row = %+v, want bad_auth and no box", r)
		}
	}
	if code := connectUnix(t, sock(stepBoxName), "extra.example.org:443", stepID, stepPass); code != 200 {
		t.Fatalf("the step from its own box: %d, want 200", code)
	}
}

// A proxy that was told nothing about a network must not take "I do not know
// where this comes from" for "allowed".
func TestNoIdentityIsRefused(t *testing.T) {
	p := New(Options{Secret: testSecret, Audit: &memRec{}, Lookup: func(string) (SessionView, bool) {
		return SessionView{Nonce: nonceA, Box: "box-1", Boxed: true, Live: true, AWS: bound()}, true
	}, Dial: func(context.Context, netip.AddrPort) (net.Conn, error) {
		t.Error("dialled for a request with no identity")
		return nil, errors.New("no")
	}, Resolve: func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{publicAddr}, nil }})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(l)
	t.Cleanup(func() { p.Close() })
	h := &harness{p: p, addr: l.Addr().String()}
	if code, _ := h.connect(t, "extra.example.org:443", "s1", p.Token("s1", nonceA)); code != 407 {
		t.Fatalf("status %d, want 407", code)
	}
}
