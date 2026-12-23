package web

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

const pageTip = "0123456789abcdef0123456789abcdef01234567"

func TestCameHomeOneBranchRoutes(t *testing.T) {
	origin := "http://" + host
	body := `{"branch":"fix/x","tip":"` + pageTip + `"}`
	for _, rt := range []struct {
		path, ok string
		code     int
	}{
		{"/api/profiles/cl/discard-branch", `{"deleted":true}`, 200},
		{"/api/profiles/cl/bring-back", `{"started":true}`, 202},
	} {
		f := &fakeCameHome{}
		s := cameHomeSrv(f)
		calls := func() int { return len(f.discarded) + len(f.back) }

		w := do(s.handleProfile, storeReq("GET", rt.path, "", origin, credCookie))
		if w.Code != 405 || w.Header().Get("Allow") != "POST" {
			t.Fatalf("GET %s: %d", rt.path, w.Code)
		}
		for name, req := range map[string]struct {
			origin string
			cred   credKind
		}{"no origin": {"", credCookie}, "cross origin": {"https://evil.example", credCookie}, "bearer": {origin, credBearer}} {
			if w := do(s.handleProfile, storeReq("POST", rt.path, body, req.origin, req.cred)); w.Code != 403 {
				t.Fatalf("%s %s: %d %s", name, rt.path, w.Code, w.Body)
			}
		}
		for _, bad := range []string{
			"", "{", `[]`, body + body, `{"branch":"x","tip":"` + pageTip + `","force":true}`,
			`{"branch":"x"}`, `{"branch":"x","tip":"abc"}`, `{"branch":"x","tip":"` + strings.ToUpper(pageTip) + `"}`,
			`{"branch":"-x","tip":"` + pageTip + `"}`, `{"branch":"a..b","tip":"` + pageTip + `"}`,
			`{"branch":"x","tip":"` + pageTip + `","pad":"` + strings.Repeat("a", 8<<10) + `"}`,
		} {
			if w := do(s.handleProfile, storeReq("POST", rt.path, bad, origin, credCookie)); w.Code != 400 {
				t.Fatalf("%s %.60q: %d %s", rt.path, bad, w.Code, w.Body)
			}
		}
		if calls() != 0 {
			t.Fatalf("%s: a refused request reached the service", rt.path)
		}
		w = do(s.handleProfile, storeReq("POST", rt.path, body, origin, credCookie))
		if w.Code != rt.code || strings.TrimSpace(w.Body.String()) != rt.ok {
			t.Fatalf("%s: %d %s", rt.path, w.Code, w.Body)
		}
		if calls() != 1 || f.oneActor != "web" || append(f.discarded, f.back...)[0] != (CameHomeDelete{Branch: "fix/x", Tip: pageTip}) {
			t.Fatalf("%s: service saw %v %v %q", rt.path, f.discarded, f.back, f.oneActor)
		}

		for _, c := range []struct {
			err        error
			code       int
			word, text string
		}{
			{&CameHomeRefused{Code: "flagged", Msg: "no, flagged"}, 409, "flagged", "no, flagged"},
			{&CameHomeRefused{Code: "moved", Msg: "moved"}, 409, "moved", "moved"},
			{&CameHomeRefused{Code: "checked-out", Msg: "out"}, 409, "checked-out", "out"},
			{&CameHomeRefused{Code: "not-plain", Msg: "plain"}, 409, "not-plain", "plain"},
			{&CameHomeRefused{Code: "busy", Msg: "wait"}, 409, "busy", "wait"},
			{&CameHomeStale{Branch: "fix/x", Override: CameHomeBringBack}, 409, "stale", "list of deleted branches"},
			{&CameHomeUnavailable{Reason: "check the repo"}, 503, "", "check the repo"},
			{ErrCameHomeAudit, 500, "", "nothing was deleted"},
			{errors.New("secret /home/u"), 500, "", "could not"},
		} {
			f.oneErr = c.err
			w := do(s.handleProfile, storeReq("POST", rt.path, body, origin, credCookie))
			got := w.Body.String()
			if w.Code != c.code || !strings.Contains(got, c.text) || strings.Contains(got, "secret") ||
				(c.word != "" && !strings.Contains(got, `"code":"`+c.word+`"`)) {
				t.Fatalf("%s %v: %d %s", rt.path, c.err, w.Code, got)
			}
		}
	}
}

func TestCameHomeViewDeletedNeverNull(t *testing.T) {
	s := cameHomeSrv(&fakeCameHome{view: CameHomeView{Repo: "/r", Base: "main"}})
	w := do(s.handleProfile, storeReq("GET", "/api/profiles/cl/branches", "", "", credCookie))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"deleted":[]`) || strings.Contains(w.Body.String(), "deleted_error") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestCameHomeCountsRoute(t *testing.T) {
	origin := "http://" + host
	f := &fakeCameHome{}
	s := cameHomeSrv(f)
	get := func(method, origin string, cred credKind) *httptest.ResponseRecorder {
		return do(s.handleCameHomeCounts, storeReq(method, "/api/came-home", "", origin, cred))
	}
	if w := get("POST", origin, credCookie); w.Code != 405 || w.Header().Get("Allow") != "GET" {
		t.Fatalf("POST: %d", w.Code)
	}
	for _, w := range []*httptest.ResponseRecorder{get("GET", "https://evil.example", credCookie), get("GET", origin, credBearer)} {
		if w.Code != 403 {
			t.Fatalf("refused: %d %s", w.Code, w.Body)
		}
	}
	if f.counted != 0 {
		t.Fatal("a refused request counted")
	}
	if w := get("GET", "", credCookie); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"repos":[]}` {
		t.Fatalf("empty: %d %s", w.Code, w.Body)
	}
	f.counts = []CameHomeRepoCount{{Repo: "/r", Profiles: []string{"a", "b"}, Base: "main", Waiting: 47, Newest: 1766450000}}
	want := `{"repos":[{"repo":"/r","profiles":["a","b"],"base":"main","waiting":47,"cut":false,"newest":1766450000,"error":""}]}`
	if w := get("GET", origin, credCookie); w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	f.err = errors.New("secret")
	if w := get("GET", origin, credCookie); w.Code != 500 || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("error: %d %s", w.Code, w.Body)
	}
	s = cameHomeSrv(nil)
	if w := get("GET", origin, credCookie); w.Code != 404 {
		t.Fatalf("nil service: %d", w.Code)
	}
}
