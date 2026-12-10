package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/vmshares"
)

type fakeVMFolders struct {
	addErr   error
	addRes   VMAddResult
	applyErr error
	job      *VMApply
	gotDry   bool
	adds     int
	actors   []string // the actor of each change and apply, in order
	checkSt  string
	checkRO  bool
	checkErr error
	checked  []string
}

func (f *fakeVMFolders) View() (VMFoldersView, error) {
	return VMFoldersView{State: "applied", Rows: []VMFolderRow{}, RunningBoxed: []string{}}, nil
}
func (f *fakeVMFolders) Add(p, m string, dry bool, actor string) (VMFoldersView, VMAddResult, error) {
	f.adds++
	f.actors = append(f.actors, actor)
	f.gotDry = dry
	v, _ := f.View()
	return v, f.addRes, f.addErr
}
func (f *fakeVMFolders) SetMode(p, m, actor string) (VMFoldersView, error) {
	f.actors = append(f.actors, actor)
	return f.View()
}
func (f *fakeVMFolders) Remove(p, actor string) (VMFoldersView, error) {
	f.actors = append(f.actors, actor)
	return f.View()
}
func (f *fakeVMFolders) Apply(actor string) (VMApply, error) {
	f.actors = append(f.actors, actor)
	return VMApply{ID: 1, State: "running"}, f.applyErr
}
func (f *fakeVMFolders) Check(p string) (string, bool, error) {
	f.checked = append(f.checked, p)
	return f.checkSt, f.checkRO, f.checkErr
}
func (f *fakeVMFolders) ApplyStatus() (VMApply, bool) {
	if f.job == nil {
		return VMApply{}, false
	}
	return *f.job, true
}

func vmReq(method, path, body, origin string, kind credKind) *http.Request {
	return storeReq(method, path, body, origin, kind)
}

func vmSrv() (*Server, *fakeVMFolders) {
	f := &fakeVMFolders{}
	return &Server{VMFolders: f}, f
}

func TestVMFoldersRoutesOnlyWithService(t *testing.T) {
	get := func(s *Server, tok string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/api/vm-folders", nil)
		r.Host = "example.com"
		r.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	with, tok := routedServer(t)
	with.VMFolders = &fakeVMFolders{}
	if w := get(with, tok); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"applied"`) {
		t.Fatalf("with a service: %d %s", w.Code, w.Body)
	}
	without, tok := routedServer(t)
	if w := get(without, tok); w.Code != 404 {
		t.Fatalf("without a service the route must not exist: %d %s", w.Code, w.Body)
	}
}

func TestVMFoldersBearerWriteRefused(t *testing.T) {
	s, f := vmSrv()
	for _, c := range []struct{ m, p, b string }{
		{"POST", "/api/vm-folders", `{"path":"~/x","mode":"rw","dry_run":false}`},
		{"PATCH", "/api/vm-folders", `{"path":"~/x","mode":"ro"}`},
		{"DELETE", "/api/vm-folders?path=~/x", ""},
	} {
		w := do(s.handleVMFolders, vmReq(c.m, c.p, c.b, "", credBearer))
		if w.Code != 403 {
			t.Errorf("%s with a bearer: %d %s", c.m, w.Code, w.Body)
		}
	}
	if w := do(s.handleVMFoldersApply, vmReq("POST", "/api/vm-folders/apply", "", "", credBearer)); w.Code != 403 {
		t.Errorf("apply with a bearer: %d", w.Code)
	}
	if f.adds != 0 {
		t.Error("a refused write reached the service")
	}
	if w := do(s.handleVMFolders, vmReq("GET", "/api/vm-folders", "", "", credBearer)); w.Code != 200 {
		t.Errorf("a bearer may read: %d", w.Code)
	}
}

func TestVMFoldersCrossOriginRefused(t *testing.T) {
	s, f := vmSrv()
	w := do(s.handleVMFolders, vmReq("POST", "/api/vm-folders", `{"path":"~/x","mode":"rw"}`, "https://evil.example", credCookie))
	if w.Code != 403 || f.adds != 0 {
		t.Fatalf("cross-origin: %d %s", w.Code, w.Body)
	}
	w = do(s.handleVMFolders, vmReq("POST", "/api/vm-folders", `{"path":"~/x","mode":"rw"}`, "http://"+host, credCookie))
	if w.Code != 200 || f.adds != 1 {
		t.Fatalf("same-origin cookie: %d %s", w.Code, w.Body)
	}
}

func TestVMFoldersBodyStrict(t *testing.T) {
	s, _ := vmSrv()
	for _, b := range []string{`{"path":"~/x","mode":"rw","extra":1}`, `{"path":"~/x"} {}`, `nope`,
		`{"path":"` + strings.Repeat("a", 17<<10) + `"}`} {
		w := do(s.handleVMFolders, vmReq("POST", "/api/vm-folders", b, "http://"+host, credCookie))
		if w.Code != 400 {
			t.Errorf("body %.30q: %d", b, w.Code)
		}
	}
}

func TestVMFoldersAddRefusedShape(t *testing.T) {
	s, f := vmSrv()
	f.addErr = vmshares.Check("/home/u/.ssh", vmshares.Env{Home: "/home/u", DataRoot: "/home/u/.local/share/agent-box"})
	if f.addErr == nil {
		t.Skip("Check did not refuse .ssh")
	}
	w := do(s.handleVMFolders, vmReq("POST", "/api/vm-folders", `{"path":"~/.ssh","mode":"rw"}`, "http://"+host, credCookie))
	var b map[string]string
	json.Unmarshal(w.Body.Bytes(), &b)
	if w.Code != 400 || b["code"] != "refused" || b["field"] != "path" || !strings.Contains(b["error"], "holds keys and sockets") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestVMFoldersAddConflictShape(t *testing.T) {
	s, f := vmSrv()
	f.addErr = fmt.Errorf("wrapped: %w", &vmshares.Conflict{Child: "/h/a/b", Parent: "/h/a", Home: "/h"})
	w := do(s.handleVMFolders, vmReq("POST", "/api/vm-folders", `{"path":"~/a/b","mode":"rw"}`, "http://"+host, credCookie))
	var b map[string]string
	json.Unmarshal(w.Body.Bytes(), &b)
	if w.Code != 400 || b["code"] != "rw_in_ro" || b["field"] != "path" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestVMFoldersErrorCodes(t *testing.T) {
	s, f := vmSrv()
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{{ErrApplyRunning, 409, "apply_running"}, {ErrListCorrupt, 423, "list_corrupt"}, {ErrSharesChanged, 409, "shares_changed"}} {
		f.addErr = c.err
		w := do(s.handleVMFolders, vmReq("POST", "/api/vm-folders", `{"path":"~/a","mode":"rw"}`, "http://"+host, credCookie))
		if w.Code != c.status || !strings.Contains(w.Body.String(), `"code":"`+c.code+`"`) {
			t.Errorf("%v: %d %s", c.err, w.Code, w.Body)
		}
	}
	f.applyErr = ErrApplyRunning
	w := do(s.handleVMFoldersApply, vmReq("POST", "/api/vm-folders/apply", "", "http://"+host, credCookie))
	if w.Code != 409 {
		t.Errorf("apply running: %d", w.Code)
	}
	f.applyErr = ErrVMNotSetUp
	w = do(s.handleVMFoldersApply, vmReq("POST", "/api/vm-folders/apply", "", "http://"+host, credCookie))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "vm_not_set_up") {
		t.Errorf("not set up: %d %s", w.Code, w.Body)
	}
	f.applyErr = nil
	w = do(s.handleVMFoldersApply, vmReq("POST", "/api/vm-folders/apply", "", "http://"+host, credCookie))
	if w.Code != 202 {
		t.Errorf("apply: %d", w.Code)
	}
	if w := do(s.handleVMFoldersApply, vmReq("GET", "/api/vm-folders/apply", "", "", credBearer)); w.Code != 404 {
		t.Errorf("no job: %d", w.Code)
	}
	f.job = &VMApply{ID: 2, State: "done"}
	if w := do(s.handleVMFoldersApply, vmReq("GET", "/api/vm-folders/apply", "", "", credBearer)); w.Code != 200 {
		t.Errorf("job: %d", w.Code)
	}
}

func TestVMFoldersDryRunCovered(t *testing.T) {
	s, f := vmSrv()
	f.addRes = VMAddResult{CoveredBy: "/h/a", Absorbed: []string{}}
	w := do(s.handleVMFolders, vmReq("POST", "/api/vm-folders", `{"path":"~/a/b","mode":"rw","dry_run":true}`, "http://"+host, credCookie))
	var b struct {
		Result VMAddResult `json:"result"`
		View   VMFoldersView
	}
	json.Unmarshal(w.Body.Bytes(), &b)
	if w.Code != 200 || !f.gotDry || b.Result.CoveredBy != "/h/a" || b.View.State != "applied" {
		t.Fatalf("%d %s dry=%v", w.Code, w.Body, f.gotDry)
	}
}

func metaOf(t *testing.T, s *Server, tok string) map[string]any {
	t.Helper()
	r := httptest.NewRequest("GET", "/api/meta", nil)
	r.Host = "example.com"
	r.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return m
}

func TestMetaVMFoldersFlag(t *testing.T) {
	s, tok := routedServer(t)
	m := metaOf(t, s, tok)
	if m["vm_folders"] != false || m["vm_apply"] != nil {
		t.Fatalf("nil service: %v %v", m["vm_folders"], m["vm_apply"])
	}
	f := &fakeVMFolders{}
	s.VMFolders = f
	if m := metaOf(t, s, tok); m["vm_folders"] != true || m["vm_apply"] != nil {
		t.Fatalf("no job: %v %v", m["vm_folders"], m["vm_apply"])
	}
	f.job = &VMApply{ID: 3, State: "done"}
	if m := metaOf(t, s, tok); m["vm_apply"] != nil {
		t.Fatalf("done job must be null: %v", m["vm_apply"])
	}
	for _, st := range []string{"running", "failed"} {
		f.job = &VMApply{ID: 3, State: st}
		if m := metaOf(t, s, tok); m["vm_apply"] == nil {
			t.Fatalf("%s job must show", st)
		}
	}
}

func TestSpawnErrNotSharedShape(t *testing.T) {
	rec := httptest.NewRecorder()
	err := fmt.Errorf("spawn: %w", &box.NotSharedError{Dir: "/Users/u/code/x", Pending: true, Home: "/Users/u"})
	writeSpawnErr(rec, cookieReq(), nil, "claude", "", err)
	var b map[string]any
	json.Unmarshal(rec.Body.Bytes(), &b)
	if rec.Code != 400 || b["code"] != "not_shared" || b["path"] != "~/code/x" || b["pending"] != true || b["read_only"] != false {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if !errors.Is(err, box.ErrUnboxableWorkspace) {
		t.Fatal("precondition")
	}
}

func TestSpawnErrVMRestarting(t *testing.T) {
	rec := httptest.NewRecorder()
	writeSpawnErr(rec, cookieReq(), nil, "claude", "", fmt.Errorf("x: %w", box.ErrVMRestarting))
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), `"code":"vm_restarting"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// C2: the spawn refusal says whether the folder needs write access, so the
// page's "Share this folder…" picks the mode the hint names.
func TestSpawnErrNotSharedNeedWrite(t *testing.T) {
	for _, need := range []bool{false, true} {
		rec := httptest.NewRecorder()
		writeSpawnErr(rec, cookieReq(), nil, "claude", "", &box.NotSharedError{Dir: "/Users/u/orig", NeedWrite: need, Home: "/Users/u"})
		var b map[string]any
		json.Unmarshal(rec.Body.Bytes(), &b)
		if b["need_write"] != need {
			t.Fatalf("need %v: body %s", need, rec.Body)
		}
	}
}

// #235 item 5: an error the page cannot act on is sent as fixed copy; its text
// (OS paths, colima output) goes to the log only.
func TestVMFoldersUnknownErrorIsFixedCopy(t *testing.T) {
	s, f := vmSrv()
	raw := errors.New("open /home/me/.local/share/culibox/vm-shares.json: permission denied")
	f.addErr = raw
	var logged strings.Builder
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	w := do(s.handleVMFolders, vmReq("POST", "/api/vm-folders", `{"path":"~/a","mode":"rw"}`, "http://"+host, credCookie))
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "permission denied") || strings.Contains(w.Body.String(), "/home/me") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), vmFoldersFailed) {
		t.Errorf("body %s lacks the fixed copy", w.Body)
	}
	if !strings.Contains(logged.String(), "permission denied") {
		t.Errorf("the raw error is not in the log: %q", logged.String())
	}
	// Errors that are our own words stay as they are.
	for _, c := range []struct {
		err  error
		code int
		text string
	}{{vmshares.ErrNotListed, 400, "that folder is not in the shared list"}, {ErrVMBadMode, 400, "rw or ro"}} {
		f.addErr = c.err
		w = do(s.handleVMFolders, vmReq("POST", "/api/vm-folders", `{"path":"~/a","mode":"rw"}`, "http://"+host, credCookie))
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.text) {
			t.Errorf("%v: %d %s", c.err, w.Code, w.Body)
		}
	}
	f.applyErr = raw
	w = do(s.handleVMFoldersApply, vmReq("POST", "/api/vm-folders/apply", "", "http://"+host, credCookie))
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "/home/me") {
		t.Errorf("apply: %d %s", w.Code, w.Body)
	}
}

// #427: the handler names the browser as the actor of every change and of Apply.
func TestVMFoldersHandlersPassTheActor(t *testing.T) {
	s, f := vmSrv()
	do(s.handleVMFolders, vmReq("POST", "/api/vm-folders", `{"path":"~/a","mode":"rw"}`, "http://"+host, credCookie))
	do(s.handleVMFolders, vmReq("PATCH", "/api/vm-folders", `{"path":"~/a","mode":"ro"}`, "http://"+host, credCookie))
	do(s.handleVMFolders, vmReq("DELETE", "/api/vm-folders?path=~/a", "", "http://"+host, credCookie))
	do(s.handleVMFoldersApply, vmReq("POST", "/api/vm-folders/apply", "", "http://"+host, credCookie))
	if want := []string{"web", "web", "web", "web"}; !slices.Equal(f.actors, want) {
		t.Fatalf("actors = %v, want %v", f.actors, want)
	}
}

// #427: a change whose audit row could not be written answers 500 with the
// sentence; the cause stays out of the page (the service logs it once).
func TestVMFoldersNotRecordedIsAFixedSentence(t *testing.T) {
	s, f := vmSrv()
	f.addErr = fmt.Errorf("%w: audit store: disk I/O error at /data/audit.db", ErrNotRecorded)
	w := do(s.handleVMFolders, vmReq("POST", "/api/vm-folders", `{"path":"~/a","mode":"rw"}`, "http://"+host, credCookie))
	var b map[string]string
	json.Unmarshal(w.Body.Bytes(), &b)
	if w.Code != 500 || b["code"] != "not_recorded" || b["error"] != "Could not record the change, so the list is unchanged." {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	f.applyErr = fmt.Errorf("%w: audit store: disk I/O error at /data/audit.db", ErrApplyNotRecorded)
	w = do(s.handleVMFoldersApply, vmReq("POST", "/api/vm-folders/apply", "", "http://"+host, credCookie))
	b = nil
	json.Unmarshal(w.Body.Bytes(), &b)
	if w.Code != 500 || b["code"] != "not_recorded" || b["error"] != "Could not record the change, so the VM was not restarted." {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
}

func TestVMFolderCheckStates(t *testing.T) {
	s, f := vmSrv()
	for _, c := range []struct {
		state string
		ro    bool
		want  string
	}{
		{"shared", false, `{"folder":"/Users/a/notes","read_only":false,"state":"shared"}`},
		{"shared", true, `{"folder":"/Users/a/notes","read_only":true,"state":"shared"}`},
		{"pending", false, `{"folder":"/Users/a/notes","read_only":false,"state":"pending"}`},
		{"not_shared", false, `{"folder":"/Users/a/notes","read_only":false,"state":"not_shared"}`},
	} {
		f.checkSt, f.checkRO = c.state, c.ro
		w := do(s.handleVMFolderCheck, vmReq("GET", "/api/vm-folders/check?path=/Users/a/notes", "", "", credCookie))
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != c.want {
			t.Errorf("%s/%v: %d %s", c.state, c.ro, w.Code, w.Body)
		}
	}
	if len(f.checked) != 4 || f.checked[0] != "/Users/a/notes" {
		t.Errorf("service saw %v", f.checked)
	}
	// a bearer may read, as it may read the folder view
	if w := do(s.handleVMFolderCheck, vmReq("GET", "/api/vm-folders/check?path=/Users/a/notes", "", "", credBearer)); w.Code != 200 {
		t.Errorf("bearer read: %d", w.Code)
	}
}

// A readable path can be a file: the reply names the folder to share (the path itself when it is a folder or does not exist yet,
// else its parent), so "Share this folder..." never fills the add card with a file path the card refuses (#428).
func TestVMFolderCheckNamesTheFolderToShare(t *testing.T) {
	s, f := vmSrv()
	f.checkSt = "not_shared"
	dir := t.TempDir()
	file := filepath.Join(dir, "notes.md")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "not-yet")
	for _, c := range []struct{ path, folder string }{
		{dir, dir}, {file, dir}, {missing, missing},
	} {
		w := do(s.handleVMFolderCheck, vmReq("GET", "/api/vm-folders/check?path="+url.QueryEscape(c.path), "", "", credCookie))
		var got struct {
			Folder string `json:"folder"`
			State  string `json:"state"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Folder != c.folder || got.State != "not_shared" {
			t.Errorf("%s: %d %s, want folder %s", c.path, w.Code, w.Body, c.folder)
		}
	}
}

func TestVMFolderCheckRefusesWhatIsNotAnAbsolutePath(t *testing.T) {
	s, f := vmSrv()
	for _, q := range []string{"", "?path=", "?path=notes", "?path=~/notes", "?path=../x"} {
		w := do(s.handleVMFolderCheck, vmReq("GET", "/api/vm-folders/check"+q, "", "", credCookie))
		if w.Code != 400 {
			t.Errorf("%q: %d %s", q, w.Code, w.Body)
		}
	}
	if len(f.checked) != 0 {
		t.Errorf("a refused path reached the service: %v", f.checked)
	}
	if w := do(s.handleVMFolderCheck, vmReq("POST", "/api/vm-folders/check?path=/a", "", "http://"+host, credCookie)); w.Code != 405 {
		t.Errorf("POST: %d", w.Code)
	}
}

func TestVMFolderCheckServiceFailureIsFixedText(t *testing.T) {
	s, f := vmSrv()
	f.checkErr = errors.New("colima: open /Users/a/.colima/default/colima.yaml: boom")
	w := do(s.handleVMFolderCheck, vmReq("GET", "/api/vm-folders/check?path=/Users/a/notes", "", "", credCookie))
	if w.Code != 500 || strings.Contains(w.Body.String(), "colima") || strings.Contains(w.Body.String(), "/Users/a/.colima") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestVMFolderCheckRouteOnlyWithService(t *testing.T) {
	get := func(s *Server, tok string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/api/vm-folders/check?path=/a/b", nil)
		r.Host = "example.com"
		r.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	with, tok := routedServer(t)
	with.VMFolders = &fakeVMFolders{checkSt: "not_shared"}
	if w := get(with, tok); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"not_shared"`) {
		t.Fatalf("with a service: %d %s", w.Code, w.Body)
	}
	without, tok := routedServer(t)
	if w := get(without, tok); w.Code != 404 {
		t.Fatalf("Linux: no VM folders, no check route: %d %s", w.Code, w.Body)
	}
	direct := &Server{}
	if w := do(direct.handleVMFolderCheck, vmReq("GET", "/api/vm-folders/check?path=/a", "", "", credCookie)); w.Code != 404 {
		t.Fatalf("handler without a service: %d", w.Code)
	}
}

func TestVMFolderRowUsesJSON(t *testing.T) {
	b, _ := json.Marshal(VMFolderRow{Path: "/a", Uses: []VMFolderUse{{Profile: "p", As: "readable"}}})
	if !strings.Contains(string(b), `"uses":[{"profile":"p","as":"readable"}]`) {
		t.Fatalf("%s", b)
	}
}
