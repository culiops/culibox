package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/culiops/culibox/internal/session"
)

func openRow(exited bool) session.Info {
	return session.Info{ID: "proj-2", Agent: "proj", Runtime: "box", AppOpen: true, Exited: exited}
}

// An app's Open session has no folder for a shell: "+ Shell" on its row, or
// on a row that names it as parent, is refused before any spawn, whether the
// shell would be linked (live) or not (ended).
func TestShellSpawnRefusedForAppOpen(t *testing.T) {
	for name, c := range map[string]struct {
		list   []session.Info
		target string
	}{
		"live open session (linked)":    {[]session.Info{openRow(false)}, "proj-2"},
		"ended open session (unlinked)": {[]session.Info{openRow(true)}, "proj-2"},
		"a row whose parent is one": {[]session.Info{openRow(false),
			{ID: "sh-1", Agent: "sh", Runtime: "box", Cwd: "/work", ParentID: "proj-2"}}, "sh-1"},
	} {
		svc := &mockSvc{list: c.list, spawnInfo: session.Info{ID: "s1"}}
		rec := httptest.NewRecorder()
		shellAPI(svc, "sh").handleSession(rec, shellReq(c.target, "http://"+host, "", credCookie))
		if rec.Code != http.StatusConflict {
			t.Fatalf("%s: got %d %s", name, rec.Code, rec.Body)
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["code"] != "app_open" || body["error"] != appOpenNoShellMsg {
			t.Fatalf("%s: body %v", name, body)
		}
		if svc.spawnedSpec.Agent != "" {
			t.Fatalf("%s: spawned %+v", name, svc.spawnedSpec)
		}
	}
	// An ordinary live session still gets its linked shell.
	svc := &mockSvc{list: []session.Info{liveParent()}, spawnInfo: session.Info{ID: "s1"}}
	rec := httptest.NewRecorder()
	shellAPI(svc, "sh").handleSession(rec, shellReq("p1", "http://"+host, "", credCookie))
	if rec.Code != http.StatusCreated || svc.spawnedSpec.ParentID != "p1" || svc.spawnedSpec.Cwd != "/work/proj" {
		t.Fatalf("ordinary shell: %d %+v", rec.Code, svc.spawnedSpec)
	}
}

// Restart of an Open session is a coded 409 with ErrNotRestartable's words.
func TestRestartAppOpenIsCoded(t *testing.T) {
	rec := httptest.NewRecorder()
	(&API{Sessions: &mockSvc{restartErr: session.ErrNotRestartable}}).handleSession(rec, postReq("/api/sessions/proj-2/restart", ""))
	if rec.Code != http.StatusConflict {
		t.Fatalf("code %d want 409", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "not_restartable" || body["error"] != session.ErrNotRestartable.Error() {
		t.Fatalf("body %v", body)
	}
}
