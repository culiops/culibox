package web

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/servers"
)

type serversRig struct {
	s   *Server
	dir string
	rec *fakeCredRec
}

func newServersRig(t *testing.T) *serversRig {
	t.Helper()
	dir, rec := t.TempDir(), &fakeCredRec{}
	return &serversRig{s: &Server{Servers: servers.NewService(dir, ServersAudit(rec), nil)}, dir: dir, rec: rec}
}

func (g *serversRig) call(method, body string) *httptest.ResponseRecorder {
	return do(g.s.handleServers, storeReq(method, serversPath, body, "http://"+host, credCookie))
}

func statusKeyLike(c string) string { return "cbs_" + strings.Repeat(c, 28) }

func addBody(url, key string) string {
	b, _ := json.Marshal(map[string]string{"url": url, "key": key, "name": "prd-3", "color": "#b45309"})
	return string(b)
}

type serversReply struct {
	Servers []servers.Server `json:"servers"`
	Corrupt bool             `json:"corrupt"`
	Newer   bool             `json:"newer"`
}

func decodeServers(t *testing.T, w *httptest.ResponseRecorder) serversReply {
	t.Helper()
	var v serversReply
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	if v.Servers == nil {
		t.Fatal(`"servers" is null`)
	}
	return v
}

func TestServersAPI(t *testing.T) {
	g := newServersRig(t)
	if v := decodeServers(t, g.call("GET", "")); len(v.Servers) != 0 || v.Corrupt || v.Newer {
		t.Fatalf("at first: %+v", v)
	}
	key := statusKeyLike("a")
	v := decodeServers(t, g.call("POST", addBody("https://PRD.example.com/", key)))
	if len(v.Servers) != 1 || v.Servers[0].URL != "https://prd.example.com" || v.Servers[0].Key != key || v.Servers[0].Name != "prd-3" {
		t.Fatalf("after add: %+v", v)
	}
	w := g.call("GET", "")
	if v = decodeServers(t, w); len(v.Servers) != 1 || v.Servers[0].Key != key {
		t.Fatalf("the page needs the key to ask: %+v", v)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("the list holds keys and may be cached")
	}

	id := v.Servers[0].ID
	code := func(name string, w *httptest.ResponseRecorder, status int, want string) {
		t.Helper()
		if c, msg := errCode(t, w); w.Code != status || c != want {
			t.Errorf("%s: %d %q, want %d %q", name, w.Code, c, status, want)
		} else if strings.Contains(msg, "cbs_") || strings.Contains(msg, g.dir) {
			t.Errorf("%s: the message holds a key or a path: %q", name, msg)
		}
	}
	code("an address", g.call("POST", addBody("http://example.com", key)), 400, "refused")
	code("a key", g.call("POST", addBody("https://b.example.com", "nope")), 400, "refused")
	code("twice", g.call("POST", addBody("https://prd.example.com", key)), 409, "duplicate")
	code("unknown id", g.call("DELETE", `{"id":"nope"}`), 404, "not_found")
	g.rec.err = errors.New("disk full: /srv/audit.db")
	code("no audit", g.call("DELETE", `{"id":"`+id+`"}`), 500, "failed")
	g.rec.err = nil
	if w := g.call("POST", `{"url":"https://c.example.com","keys":1}`); w.Code != 400 {
		t.Errorf("an unknown field: %d", w.Code)
	}
	for _, c := range []struct{ body, want string }{
		{`{"id":"` + id + `","label":" prd-3\n"}`, "prd-3"},
		{`{"id":"` + id + `","label":""}`, ""},
	} {
		if v = decodeServers(t, g.call("PATCH", c.body)); len(v.Servers) != 1 || v.Servers[0].Label != c.want || v.Servers[0].Name != "prd-3" {
			t.Errorf("after %s: %d rows, label %q", c.body, len(v.Servers), v.Servers[0].Label)
		}
		if e := g.rec.events[len(g.rec.events)-1]; e != (broker.CredEvent{Action: "renamed", Kind: "server", Name: "https://prd.example.com", Actor: storeActor}) {
			t.Errorf("audit row %+v", e)
		}
	}
	code("rename an unknown id", g.call("PATCH", `{"id":"nope","label":"x"}`), 404, "not_found")
	if w := g.call("PUT", ""); w.Code != 405 {
		t.Errorf("PUT: %d", w.Code)
	}
	for i := range 9 {
		decodeServers(t, g.call("POST", addBody("https://h"+string(rune('a'+i))+".example.com", statusKeyLike(string(rune('b'+i))))))
	}
	code("the 11th", g.call("POST", addBody("https://z.example.com", statusKeyLike("z"))), 409, "cap")
	if v = decodeServers(t, g.call("DELETE", `{"id":"`+id+`"}`)); len(v.Servers) != 9 {
		t.Fatalf("after the removal: %d", len(v.Servers))
	}
	if e := g.rec.events[0]; e != (broker.CredEvent{Action: "added", Kind: "server", Name: "https://prd.example.com", Actor: storeActor}) {
		t.Errorf("audit row %+v", e)
	}
	if e := g.rec.events[len(g.rec.events)-1]; e != (broker.CredEvent{Action: "removed", Kind: "server", Name: "https://prd.example.com", Actor: storeActor}) {
		t.Errorf("audit row %+v", e)
	}

	for body, newer := range map[string]bool{"{": false, `{"version":9}`: true} {
		if err := os.WriteFile(filepath.Join(g.dir, servers.FileName), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if v := decodeServers(t, g.call("GET", "")); !v.Corrupt || v.Newer != newer || len(v.Servers) != 0 {
			t.Errorf("file %q: %+v", body, v)
		}
		code("add to file "+body, g.call("POST", addBody("https://y.example.com", key)), 409, "list_corrupt")
	}
}

// A link of this very machine, whatever address it carries, is not another server.
func TestServersAPISelf(t *testing.T) {
	g := newServersRig(t)
	keys := newStatusRig(t)
	g.s.StatusKeys = keys.s.StatusKeys
	w := g.call("POST", addBody("https://pc.example.com", keys.key(t)))
	if c, msg := errCode(t, w); w.Code != 409 || c != "self" || msg != "That is this machine." {
		t.Fatalf("%d %q %q", w.Code, c, msg)
	}
	decodeServers(t, g.call("POST", addBody("https://prd.example.com", statusKeyLike("a"))))
}

func TestServersAPIBrowserOnly(t *testing.T) {
	g := newServersRig(t)
	body := addBody("https://prd.example.com", statusKeyLike("a"))
	for _, m := range []string{"GET", "POST", "PATCH", "DELETE", "PUT"} {
		if w := do(g.s.handleServers, storeReq(m, serversPath, body, "http://"+host, credBearer)); w.Code != 403 {
			t.Errorf("%s with a bearer: %d", m, w.Code)
		}
	}
	for _, origin := range []string{"", "https://a.example.com"} {
		for _, m := range []string{"POST", "PATCH", "DELETE"} {
			if w := do(g.s.handleServers, storeReq(m, serversPath, body, origin, credCookie)); w.Code != 403 {
				t.Errorf("%s from origin %q: %d", m, origin, w.Code)
			}
		}
	}
	if l, err := g.s.Servers.List(); err != nil || len(l) != 0 {
		t.Fatalf("saved %+v, %v", l, err)
	}
}
