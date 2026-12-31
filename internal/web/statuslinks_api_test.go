package web

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/auth"
	"github.com/culiops/culibox/internal/broker"
)

const linksPath = "/api/status-links"

type linksView struct {
	Links   []auth.TokenInfo `json:"links"`
	Address string           `json:"address"`
}

// browser sends a request as this page's signed-in browser does.
func (g *statusRig) browser(t *testing.T, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	ck := issueCookie(t, g.s)
	return g.ask(method, path, "", func(r *http.Request) {
		r.AddCookie(ck)
		if method != "GET" { // a same-origin GET carries no Origin
			r.Header.Set("Origin", "http://"+host)
		}
	})
}

func (g *statusRig) links(t *testing.T) linksView {
	t.Helper()
	w := g.browser(t, "GET", linksPath)
	var v linksView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	return v
}

func TestStatusLinks(t *testing.T) {
	g := newStatusRig(t)
	if v := g.links(t); v.Links == nil || len(v.Links) != 0 {
		t.Fatalf("at first: %+v", v)
	}
	w := g.browser(t, "POST", linksPath)
	var made struct {
		Key  string         `json:"key"`
		Info auth.TokenInfo `json:"info"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &made); err != nil || w.Code != 200 {
		t.Fatalf("make: %d %v", w.Code, err)
	}
	if !strings.HasPrefix(made.Key, "cbs_") || made.Info.ID == "" {
		t.Fatalf("make: prefix or id missing, info %+v", made.Info)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("the reply with the key has Cache-Control %q", got)
	}
	if g.ask("GET", statusPath, made.Key).Code != 200 {
		t.Fatal("the new key does not open the status")
	}
	v := g.links(t)
	if len(v.Links) != 1 || v.Links[0].ID != made.Info.ID || v.Links[0].LastUsedAt == 0 {
		t.Fatalf("list: %+v", v.Links)
	}
	if strings.Contains(g.browser(t, "GET", linksPath).Body.String(), made.Key) {
		t.Fatal("the list holds the key")
	}
	if w := g.browser(t, "DELETE", linksPath+"/nope"); w.Code != 404 {
		t.Errorf("unknown id: %d", w.Code)
	}
	if w := g.browser(t, "DELETE", linksPath+"/"+made.Info.ID); w.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if w := g.ask("GET", statusPath, made.Key); w.Code != 401 {
		t.Fatalf("a removed key: %d, want 401", w.Code)
	}
	if v := g.links(t); len(v.Links) != 0 {
		t.Fatalf("after the removal: %+v", v.Links)
	}
	want := []broker.CredEvent{
		{Action: "added", Kind: "server_link", Name: made.Info.ID, Actor: storeActor},
		{Action: "removed", Kind: "server_link", Name: made.Info.ID, Actor: storeActor},
	}
	if len(g.rec.events) != 2 || g.rec.events[0] != want[0] || g.rec.events[1] != want[1] {
		t.Errorf("audit = %+v, want %+v", g.rec.events, want)
	}
	if b, _ := json.Marshal(g.rec.events); strings.Contains(string(b), made.Key) {
		t.Error("an audit row holds the key")
	}
	if w := g.browser(t, "PUT", linksPath); w.Code != 405 {
		t.Errorf("PUT: %d", w.Code)
	}
}

func TestStatusLinksBrowserOnly(t *testing.T) {
	g := newStatusRig(t)
	ck := issueCookie(t, g.s)
	_, info, err := g.s.StatusKeys.Create("link")
	if err != nil {
		t.Fatal(err)
	}
	device, _, _ := g.s.Tokens.Create("cli")
	cross := func(r *http.Request) { r.AddCookie(ck); r.Header.Set("Origin", "https://a.example.com") }
	noOrigin := func(r *http.Request) { r.AddCookie(ck) }
	for _, c := range []struct{ method, path string }{{"POST", linksPath}, {"DELETE", linksPath + "/" + info.ID}} {
		if w := g.ask(c.method, c.path, device); w.Code != 403 {
			t.Errorf("%s with a bearer: %d", c.method, w.Code)
		}
		if w := g.ask(c.method, c.path, "", cross); w.Code != 403 {
			t.Errorf("%s from another origin: %d", c.method, w.Code)
		}
		if w := g.ask(c.method, c.path, "", noOrigin); w.Code != 403 {
			t.Errorf("%s without an Origin: %d", c.method, w.Code)
		}
	}
	// A bearer does not list them either: it is the page's own surface.
	if w := g.ask("GET", linksPath, device); w.Code != 403 {
		t.Errorf("GET with a bearer: %d", w.Code)
	}
	if n := len(g.s.StatusKeys.List()); n != 1 || len(g.rec.events) != 0 {
		t.Fatalf("%d keys and %d audit rows after refusals", n, len(g.rec.events))
	}
}

func TestStatusLinksCap(t *testing.T) {
	g := newStatusRig(t)
	for range 20 {
		if w := g.browser(t, "POST", linksPath); w.Code != 200 {
			t.Fatalf("make: %d %s", w.Code, w.Body)
		}
	}
	w := g.browser(t, "POST", linksPath)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "Too many links. Remove one first.") {
		t.Fatalf("the 21st: %d %s", w.Code, w.Body)
	}
	if len(g.s.StatusKeys.List()) != 20 || len(g.rec.events) != 20 {
		t.Fatalf("%d keys, %d audit rows", len(g.s.StatusKeys.List()), len(g.rec.events))
	}
}

func TestStatusLinksAuditFirst(t *testing.T) {
	g := newStatusRig(t)
	g.key(t)
	id := g.s.StatusKeys.List()[0].ID
	before, err := os.ReadFile(g.path)
	if err != nil {
		t.Fatal(err)
	}
	g.rec.err = os.ErrPermission
	if w := g.browser(t, "POST", linksPath); w.Code != 500 || strings.Contains(w.Body.String(), "cbs_") {
		t.Fatalf("make without an audit: %d %s", w.Code, w.Body)
	}
	if w := g.browser(t, "DELETE", linksPath+"/"+id); w.Code != 500 {
		t.Fatalf("remove without an audit: %d", w.Code)
	}
	if after, _ := os.ReadFile(g.path); string(after) != string(before) {
		t.Fatal("the key file changed although the audit failed")
	}
	if l := g.s.StatusKeys.List(); len(l) != 1 || l[0].ID != id {
		t.Fatalf("keys: %+v", l)
	}
}

func TestStatusLinksAddress(t *testing.T) {
	g := newStatusRig(t)
	for _, c := range []struct {
		want  string
		hosts []string
	}{
		{"", nil},
		{"", []string{"127.0.0.1:8899"}},
		{"", []string{"127.0.0.1:8899", "localhost:8899", "[::1]:8899", "LocalHost"}},
		{"", []string{"0.0.0.0:8899", "[::]:8899"}}, // every interface is not an address to open
		{"https://pc.example.com", []string{"127.0.0.1:8899", "pc.example.com"}},
		{"https://pc.example.com:9443", []string{"127.0.0.1:8899", "pc.example.com:9443"}},
		{"http://100.64.0.7:9000", []string{"100.64.0.7:9000", "127.0.0.1:9000"}},
		{"http://100.64.0.7", []string{"100.64.0.7"}},
		{"", []string{"8.8.8.8:9000"}}, // http over the internet: the other machine refuses it
		{"https://pc.example.com", []string{"8.8.8.8:9000", "pc.example.com"}},
		{"http://[fd7a::1]:9000", []string{"[fd7a::1]:9000"}},
	} {
		// The rig's own host must stay allowed; ask the function itself.
		g.s.AllowedHosts = c.hosts
		if got := g.s.statusLinkAddress(httptest.NewRequest("GET", linksPath, nil)); got != c.want {
			t.Errorf("%v: %q, want %q", c.hosts, got, c.want)
		}
	}
	g.s.AllowedHosts = []string{host, "pc.example.com"}
	if got := g.links(t).Address; got != "https://pc.example.com" { // host is a public IP
		t.Errorf("the reply has address %q", got)
	}
}

// A page opened by name over http has no address the other machine takes, but the
// connection it came in on may.
func TestStatusLinksAddressOfTheConnection(t *testing.T) {
	g := newStatusRig(t)
	const front = "pc.example.com"
	for _, c := range []struct {
		name, host, local, want string
		allowed                 []string
	}{
		{"the tailnet address it listens on", "pc:9000", "100.64.0.7:9000", "http://100.64.0.7:9000", []string{"100.64.0.7:9000", front, "pc:9000"}},
		{"IPv6", "pc:9000", "[fd7a::1]:9000", "http://[fd7a::1]:9000", []string{"[fd7a::1]:9000", "pc:9000"}},
		{"port 80: a browser leaves it out", "pc", "192.168.1.5:80", "http://192.168.1.5", []string{"192.168.1.5", "pc"}},
		{"an address it does not answer to", "pc:9000", "192.168.1.5:9000", "https://" + front, []string{"pc:9000", front}},
		{"loopback", "localhost:8899", "127.0.0.1:8899", "https://" + front, []string{"127.0.0.1:8899", front}},
		{"a public address", "pc:9000", "8.8.8.8:9000", "https://" + front, []string{"8.8.8.8:9000", front, "pc:9000"}},
		{"only the name the page has, and that is http", "pc:9000", "192.168.1.5:9000", "", []string{"PC:9000"}},
		{"another name of that http port", "pc:9000", "192.168.1.5:9000", "https://" + front, []string{"pc:9000", "pc.lan:9000", front}},
		{"another name of that port, the page opened at a public address", "8.8.8.8:9000", "10.0.0.5:9000", "", []string{"8.8.8.8:9000", "pc.lan:9000"}},
		{"loopback IPv6 keeps a name with its port", "[::1]:9000", "[::1]:9000", "https://pc.lan:9000", []string{"[::1]:9000", "pc.lan:9000"}},
		{"port 80: a front door on 443 is still one", "pc", "192.168.1.5:80", "https://" + front, []string{"pc", front}},
		{"loopback keeps a name with its port", "127.0.0.1:9000", "127.0.0.1:9000", "https://pc.lan:9000", []string{"127.0.0.1:9000", "pc.lan:9000"}},
	} {
		addr, err := net.ResolveTCPAddr("tcp", c.local)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", linksPath, nil)
		r.Host = c.host
		g.s.AllowedHosts = c.allowed
		if got := g.s.statusLinkAddress(r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, net.Addr(addr)))); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// The keys file could not be read at start: the page is told which file and what
// to do, and the machine answers no other CuliBox.
func TestStatusLinksOff(t *testing.T) {
	g := newStatusRig(t)
	g.s.StatusKeys = nil
	g.s.StatusLinksOff = true
	for _, m := range []string{"GET", "POST"} {
		w := g.browser(t, m, linksPath)
		if c, msg := errCode(t, w); w.Code != 409 || c != "links_unreadable" || !strings.Contains(msg, "status-tokens.json") {
			t.Errorf("%s: %d %q %q", m, w.Code, c, msg)
		}
	}
	if w := g.browser(t, "DELETE", linksPath+"/abc"); w.Code != 409 {
		t.Errorf("DELETE: %d", w.Code)
	}
}
