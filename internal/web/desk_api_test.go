package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/desk"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/wsroots"
)

// deskRoots records Roots.Add; a second add of a path answers ErrCovered, as
// the real service does for a folder a root already reaches.
type deskRoots struct {
	fakeRoots
	mu    sync.Mutex
	adds  []string
	seen  map[string]bool
	addEr error
}

func (r *deskRoots) Add(abs, actor string) (wsroots.Root, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.adds = append(r.adds, abs)
	if r.addEr != nil {
		return wsroots.Root{}, r.addEr
	}
	if r.seen == nil {
		r.seen = map[string]bool{}
	}
	if r.seen[abs] {
		return wsroots.Root{}, wsroots.ErrCovered
	}
	r.seen[abs] = true
	return wsroots.Root{Path: abs}, nil
}

// deskVM is a DeskVM that logs its calls into one shared order list.
type deskVM struct {
	mu       sync.Mutex
	needs    bool
	needsErr error
	boxes    []string
	boxesErr error
	shareErr error
	calls    []string
}

func (v *deskVM) log(s string) { v.mu.Lock(); v.calls = append(v.calls, s); v.mu.Unlock() }
func (v *deskVM) NeedsShare(string) (bool, error) {
	return v.needs, v.needsErr
}
func (v *deskVM) LiveFolders(context.Context) ([]string, error) {
	v.log("boxes")
	return v.boxes, v.boxesErr
}
func (v *deskVM) ShareAndApply(p, actor string) (VMApply, error) {
	v.log("share " + p)
	if v.shareErr != nil {
		return VMApply{}, v.shareErr
	}
	return VMApply{ID: 7, State: "running"}, nil
}

type deskFix struct {
	home, data string
	d          *desk.Desk
	srv        *Server
	roots      *deskRoots
	rec        *fakeCredRec
	pm         *ProfileManager
	applied    *[]config.AgentConfig
}

// newDeskFix is a real Desk in a temp home, a profile manager with the Desk
// profile (named "desk") locked to Desk's live path, and the recorders.
func newDeskFix(t *testing.T) *deskFix {
	t.Helper()
	h, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(h, "home")
	data := filepath.Join(h, "data")
	for _, d := range []string{home, data} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	dk := desk.New(desk.Options{Home: home, DataDir: data, DefaultInstance: true})
	dk.SetProfileName("desk")
	var applied []config.AgentConfig
	seeds := []config.AgentConfig{{Name: "claude", Bin: "claude"}, {Name: "ops", Bin: "claude"}, desk.Profile("desk", "claude", dk.Path())}
	pm := NewProfileManager(seeds, nil, "", nil, newFakeStore(), func(a []config.AgentConfig) { applied = a })
	pm.SetBuiltin([]string{"desk"})
	pm.SetLocked("desk", func(p config.AgentConfig) config.AgentConfig { return desk.Lock(p, dk.Path()) })
	pm.SetBeforeSave("desk", dk.RecordProfileName)
	f := &deskFix{home: home, data: data, d: dk, roots: &deskRoots{}, rec: &fakeCredRec{}, pm: pm, applied: &applied}
	f.srv = &Server{Desk: dk, Roots: f.roots, CredAudit: f.rec, Profiles: pm}
	return f
}

func (f *deskFix) path() string { return filepath.Join(f.home, "culibox") }

func (f *deskFix) post(h func(http.ResponseWriter, *http.Request), method, url, body string) *httptest.ResponseRecorder {
	return do(h, storeReq(method, url, body, "http://"+host, credCookie))
}

func (f *deskFix) create(body string) *httptest.ResponseRecorder {
	return f.post(f.srv.handleDeskCreate, "POST", "/api/desk/create", body)
}

func decodeMap(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("body %q: %v", w.Body, err)
	}
	return m
}

func TestDeskGetFields(t *testing.T) {
	f := newDeskFix(t)
	w := do(f.srv.handleDesk, storeReq("GET", "/api/desk", "", "", credBearer))
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	m := decodeMap(t, w)
	want := map[string]any{"path": f.path(), "state": "absent", "reason": "", "profile": "desk",
		"one_click_profile": "desk", "guides_version": "", "needs_vm_restart": false}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %#v, want %#v (%v)", k, m[k], v, m)
		}
	}
}

func TestDeskGetWithoutClaudeProfileSaysWhy(t *testing.T) {
	f := newDeskFix(t)
	f.d.SetProfileName("")
	m := decodeMap(t, do(f.srv.handleDesk, storeReq("GET", "/api/desk", "", "", credCookie)))
	if m["profile"] != "" || m["reason"] != "Desk needs Claude Code configured (culibox init)." {
		t.Fatalf("%v", m)
	}
}

func TestDeskWritesAreBrowserSessionOnly(t *testing.T) {
	f := newDeskFix(t)
	type call struct {
		h              func(http.ResponseWriter, *http.Request)
		method, url, b string
	}
	for _, c := range []call{
		{f.srv.handleDeskCreate, "POST", "/api/desk/create", ""},
		{f.srv.handleDeskRepair, "POST", "/api/desk/repair", ""},
		{f.srv.handleDeskOneClick, "PUT", "/api/desk/one-click", `{"profile":"ops"}`},
	} {
		if w := do(c.h, storeReq(c.method, c.url, c.b, "http://"+host, credBearer)); w.Code != 403 {
			t.Errorf("%s with a bearer: %d", c.url, w.Code)
		}
		if w := do(c.h, storeReq(c.method, c.url, c.b, "https://evil.example", credCookie)); w.Code != 403 {
			t.Errorf("%s cross-origin: %d", c.url, w.Code)
		}
		if w := do(c.h, storeReq(c.method, c.url, c.b, "", credCookie)); w.Code != 403 {
			t.Errorf("%s with no Origin: %d", c.url, w.Code)
		}
	}
	if st := f.d.State(); st.Kind != desk.Absent || len(f.rec.actions()) != 0 || len(f.roots.adds) != 0 {
		t.Fatalf("a refused write changed something: %+v %v %v", st, f.rec.actions(), f.roots.adds)
	}
	if _, err := os.Stat(filepath.Join(f.data, desk.FileName)); !os.IsNotExist(err) {
		t.Fatal("desk.json written by a refused request")
	}
}

func TestDeskCreateSuccess(t *testing.T) {
	f := newDeskFix(t)
	w := f.create("")
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	m := decodeMap(t, w)
	if m["state"] != "ours" || m["path"] != f.path() {
		t.Fatalf("%v", m)
	}
	if len(f.roots.adds) != 1 || f.roots.adds[0] != f.path() {
		t.Fatalf("Roots.Add calls = %v", f.roots.adds)
	}
	if a := f.rec.actions(); len(a) != 1 || a[0] != "desk.create" {
		t.Fatalf("audit = %v", a)
	}
	if e := f.rec.events[0]; e.Kind != "desk" || e.Actor != storeActor || e.Name != f.path() {
		t.Fatalf("event = %+v", e)
	}
	// desk.json recorded the profile name at create.
	if rec, _, _ := desk.Load(f.data); rec.ProfileName != "desk" || rec.Path != f.path() {
		t.Fatalf("desk.json = %+v", rec)
	}
	// A second click changes nothing and is not audited again.
	if w := f.create(`{}`); w.Code != 200 {
		t.Fatalf("second create %d %s", w.Code, w.Body)
	}
	if a := f.rec.actions(); len(a) != 1 {
		t.Fatalf("audit after a no-op = %v", a)
	}
}

func TestDeskCreateForeignFolder(t *testing.T) {
	f := newDeskFix(t)
	if err := os.MkdirAll(f.path(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.path(), "mine.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := f.create("")
	m := decodeMap(t, w)
	want := f.path() + " already exists and was not made by CuliBox. CuliBox never takes over a folder. Move it away, or choose another folder for Desk."
	if w.Code != 409 || m["code"] != "desk_foreign" || m["error"] != want {
		t.Fatalf("%d %v", w.Code, m)
	}
	if len(f.rec.actions()) != 0 || len(f.roots.adds) != 0 {
		t.Fatalf("a refused create audited or registered: %v %v", f.rec.actions(), f.roots.adds)
	}
	// An explicit path that is foreign answers the same way.
	other := filepath.Join(f.home, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "y"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	w = f.create(`{"path":"` + other + `"}`)
	if w.Code != 409 || decodeMap(t, w)["code"] != "desk_foreign" {
		t.Fatalf("explicit foreign: %d %s", w.Code, w.Body)
	}
}

func TestDeskCreateBodyIsStrict(t *testing.T) {
	f := newDeskFix(t)
	for _, b := range []string{`{"path":"x","extra":1}`, `nope`, `{} {}`} {
		if w := f.create(b); w.Code != 400 {
			t.Errorf("body %q: %d", b, w.Code)
		}
	}
	if f.d.State().Kind != desk.Absent {
		t.Fatal("a bad body made Desk")
	}
}

func TestDeskCreateBusyVMRefusesBeforeCreating(t *testing.T) {
	f := newDeskFix(t)
	// The sessions are named by their folders (home as ~), not by docker's box names.
	vm := &deskVM{needs: true, boxes: []string{"/Users/u/proj-a", "/Volumes/x/proj-b"}}
	f.srv.DeskVM = vm
	f.srv.Home = "/Users/u"
	w := f.create("")
	m := decodeMap(t, w)
	if w.Code != 409 || m["code"] != "desk_vm_busy" || m["error"] != "End these boxed sessions first: ~/proj-a, /Volumes/x/proj-b (the VM restart would end them)." {
		t.Fatalf("%d %v", w.Code, m)
	}
	if st := f.d.State(); st.Kind != desk.Absent {
		t.Fatalf("Desk made despite the refusal: %+v", st)
	}
	if len(f.roots.adds) != 0 || len(f.rec.actions()) != 0 {
		t.Fatalf("refusal registered or audited: %v %v", f.roots.adds, f.rec.actions())
	}
	for _, c := range vm.calls {
		if strings.HasPrefix(c, "share") {
			t.Fatal("shared despite the refusal")
		}
	}
}

func TestDeskCreateLiveBoxesErrorIsBusy(t *testing.T) {
	f := newDeskFix(t)
	f.srv.DeskVM = &deskVM{needs: true, boxesErr: errors.New("colima: boom /Users/x")}
	w := f.create("")
	m := decodeMap(t, w)
	if w.Code != 409 || m["code"] != "desk_vm_busy" || strings.Contains(w.Body.String(), "boom") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if f.d.State().Kind != desk.Absent {
		t.Fatal("Desk made though boxes could not be ruled out")
	}
}

func TestDeskCreateSharesAfterCreateWhenNoBoxes(t *testing.T) {
	f := newDeskFix(t)
	vm := &deskVM{needs: true}
	f.srv.DeskVM = vm
	w := f.create("")
	m := decodeMap(t, w)
	if w.Code != 200 || m["state"] != "ours" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if job, _ := m["vm_apply"].(map[string]any); job == nil || job["state"] != "running" {
		t.Fatalf("vm_apply missing: %v", m)
	}
	if got := strings.Join(vm.calls, "|"); got != "boxes|share "+f.path() {
		t.Fatalf("VM calls = %s", got)
	}
	if len(f.roots.adds) != 1 {
		t.Fatalf("roots = %v", f.roots.adds)
	}
}

func TestDeskCreateNoShareNeededSkipsTheVM(t *testing.T) {
	f := newDeskFix(t)
	vm := &deskVM{needs: false, boxes: []string{"/Users/u/proj-a"}}
	f.srv.DeskVM = vm
	if w := f.create(""); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(vm.calls) != 0 {
		t.Fatalf("a covered Desk restarted the VM path: %v", vm.calls)
	}
}

func TestDeskCreateShareFailureKeepsDeskAndRetries(t *testing.T) {
	f := newDeskFix(t)
	vm := &deskVM{needs: true, shareErr: errors.New("colima: boom /Users/x")}
	f.srv.DeskVM = vm
	w := f.create("")
	if w.Code != 500 || !strings.Contains(w.Body.String(), "Desk was made at "+f.path()) || strings.Contains(w.Body.String(), "boom") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if st := f.d.State(); st.Kind != desk.Ours {
		t.Fatalf("Desk not kept: %+v", st)
	}
	m := decodeMap(t, do(f.srv.handleDesk, storeReq("GET", "/api/desk", "", "", credCookie)))
	if m["needs_vm_restart"] != true {
		t.Fatalf("needs_vm_restart = %v", m["needs_vm_restart"])
	}
	// The next click retries the share.
	vm.shareErr = nil
	if w := f.create(""); w.Code != 200 {
		t.Fatalf("retry %d %s", w.Code, w.Body)
	}
	n := 0
	for _, c := range vm.calls {
		if strings.HasPrefix(c, "share") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("share calls = %d", n)
	}
}

func TestDeskGetNeedsVMRestartOnlyWithAVMThatNeedsIt(t *testing.T) {
	f := newDeskFix(t)
	get := func() any {
		return decodeMap(t, do(f.srv.handleDesk, storeReq("GET", "/api/desk", "", "", credCookie)))["needs_vm_restart"]
	}
	if get() != false {
		t.Fatal("true without a VM")
	}
	vm := &deskVM{needs: true}
	f.srv.DeskVM = vm
	if get() != true {
		t.Fatal("false though the VM needs the share")
	}
	vm.needs = false
	if get() != false {
		t.Fatal("true though covered")
	}
}

func TestDeskCreateRootsFailureKeepsDesk(t *testing.T) {
	f := newDeskFix(t)
	f.roots.addEr = errors.New("list damaged")
	w := f.create("")
	if w.Code != 500 || !strings.Contains(w.Body.String(), "Desk was made at") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if f.d.State().Kind != desk.Ours {
		t.Fatal("Desk not kept")
	}
}

func TestDeskRepair(t *testing.T) {
	f := newDeskFix(t)
	if w := f.create(""); w.Code != 200 {
		t.Fatal(w.Body)
	}
	f.rec.events = nil
	if err := os.Remove(filepath.Join(f.path(), desk.MarkerName)); err != nil {
		t.Fatal(err)
	}
	w := f.create("")
	m := decodeMap(t, w)
	if w.Code != 409 || m["code"] != "desk_invalid" || !strings.Contains(m["error"].(string), "press Repair") {
		t.Fatalf("create on an invalid Desk: %d %v", w.Code, m)
	}
	w = f.post(f.srv.handleDeskRepair, "POST", "/api/desk/repair", "")
	if w.Code != 200 || decodeMap(t, w)["state"] != "ours" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if a := f.rec.actions(); len(a) != 1 || a[0] != "desk.repair" {
		t.Fatalf("audit = %v", a)
	}
	// A Desk that needs no repair: 200, no audit row.
	if w := f.post(f.srv.handleDeskRepair, "POST", "/api/desk/repair", ""); w.Code != 200 || len(f.rec.actions()) != 1 {
		t.Fatalf("%d %v", w.Code, f.rec.actions())
	}
}

// deskWithoutMarker is a made Desk whose marker was removed, so Repair has work to do.
func deskWithoutMarker(t *testing.T, sessions []session.Info) *deskFix {
	t.Helper()
	f := newDeskFix(t)
	if w := f.create(""); w.Code != 200 {
		t.Fatal(w.Body)
	}
	f.rec.events = nil
	if err := os.Remove(filepath.Join(f.path(), desk.MarkerName)); err != nil {
		t.Fatal(err)
	}
	f.srv.API = &API{Sessions: &mockSvc{list: sessions}}
	return f
}

func TestDeskRepairRefusesWhileABoxedDeskSessionRuns(t *testing.T) {
	for name, cwd := range map[string]func(*deskFix) string{
		"desk folder": func(f *deskFix) string { return f.path() },
		"subfolder":   func(f *deskFix) string { return filepath.Join(f.path(), "notes", "a") },
	} {
		t.Run(name, func(t *testing.T) {
			f := deskWithoutMarker(t, nil)
			f.srv.API = &API{Sessions: &mockSvc{list: []session.Info{
				{ID: "h", Runtime: "host", Cwd: f.path()},
				{ID: "b", Runtime: "box", Cwd: cwd(f)},
			}}}
			w := f.post(f.srv.handleDeskRepair, "POST", "/api/desk/repair", "")
			m := decodeMap(t, w)
			if w.Code != 409 || m["code"] != "desk_busy" ||
				m["error"] != "End the Desk sessions first: Repair replaces Desk's marker, and a running Desk box would then hold it writable." {
				t.Fatalf("%d %v", w.Code, m)
			}
			if _, err := os.Lstat(filepath.Join(f.path(), desk.MarkerName)); err == nil {
				t.Fatal("Repair ran: the marker was written")
			}
			if a := f.rec.actions(); len(a) != 0 {
				t.Fatalf("a refused repair audited: %v", a)
			}
		})
	}
}

func TestDeskRepairRefusesWhileABoxedSessionHoldsDesk(t *testing.T) {
	// A boxed in-place session in a folder that contains Desk gets Desk's marker
	// bind too: by its cwd, or by its resolved cwd alone.
	for name, mk := range map[string]func(*deskFix) session.Info{
		"cwd": func(f *deskFix) session.Info { return session.Info{ID: "a", Runtime: "box", Cwd: f.home} },
		"cwd resolved": func(f *deskFix) session.Info {
			return session.Info{ID: "a", Runtime: "box", Cwd: "/nowhere/link", CwdResolved: f.home}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := deskWithoutMarker(t, nil)
			f.srv.API = &API{Sessions: &mockSvc{list: []session.Info{mk(f)}}}
			w := f.post(f.srv.handleDeskRepair, "POST", "/api/desk/repair", "")
			m := decodeMap(t, w)
			if w.Code != 409 || m["code"] != "desk_busy" ||
				m["error"] != "End the Desk sessions first: Repair replaces Desk's marker, and a running Desk box would then hold it writable." {
				t.Fatalf("%d %v", w.Code, m)
			}
			if _, err := os.Lstat(filepath.Join(f.path(), desk.MarkerName)); err == nil {
				t.Fatal("Repair ran: the marker was written")
			}
			if a := f.rec.actions(); len(a) != 0 {
				t.Fatalf("a refused repair audited: %v", a)
			}
		})
	}
}

func TestDeskRepairRunsWithOnlyEndedOrHostDeskSessions(t *testing.T) {
	f := deskWithoutMarker(t, nil)
	sibling := filepath.Join(f.home, "sibling")
	if err := os.Mkdir(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	f.srv.API = &API{Sessions: &mockSvc{list: []session.Info{
		{ID: "s", Runtime: "box", Cwd: sibling, CwdResolved: sibling}, // live and boxed, but not Desk and not above it
		{ID: "h", Runtime: "host", Cwd: f.path()},
		{ID: "ha", Runtime: "host", Cwd: f.home},
		{ID: "ea", Runtime: "box", Cwd: f.home, Exited: true},
		{ID: "e", Runtime: "box", Cwd: f.path(), Exited: true},
		{ID: "o", Runtime: "box", Cwd: filepath.Join(f.home, "culibox-other")}, // a sibling, not under Desk
		{ID: "p", Runtime: "box", Cwd: f.path() + "x"},
	}}}
	w := f.post(f.srv.handleDeskRepair, "POST", "/api/desk/repair", "")
	if w.Code != 200 || decodeMap(t, w)["state"] != "ours" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if _, err := os.Lstat(filepath.Join(f.path(), desk.MarkerName)); err != nil {
		t.Fatalf("Repair did not write the marker: %v", err)
	}
}

func TestDeskRepairRefusesAFolderNeverRecorded(t *testing.T) {
	f := newDeskFix(t)
	if err := os.MkdirAll(f.path(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.path(), "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	w := f.post(f.srv.handleDeskRepair, "POST", "/api/desk/repair", "")
	if w.Code != 409 || decodeMap(t, w)["code"] != "desk_foreign" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if a := f.rec.actions(); len(a) != 0 {
		t.Fatalf("a refused repair audited: %v", a)
	}
	// Nothing there at all: refused, and not audited either.
	g := newDeskFix(t)
	w = g.post(g.srv.handleDeskRepair, "POST", "/api/desk/repair", "")
	if w.Code != 409 || len(g.rec.actions()) != 0 {
		t.Fatalf("absent: %d %s %v", w.Code, w.Body, g.rec.actions())
	}
}

func TestDeskCreateExplicitPathIsCheckedBeforeTheVMAndTheAudit(t *testing.T) {
	f := newDeskFix(t)
	vm := &deskVM{needs: true, boxes: []string{"/Users/u/proj-a"}}
	f.srv.DeskVM = vm
	other := filepath.Join(f.home, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "y"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	w := f.create(`{"path":"` + other + `"}`)
	if w.Code != 409 || decodeMap(t, w)["code"] != "desk_foreign" {
		t.Fatalf("foreign explicit path with a busy VM: %d %s", w.Code, w.Body)
	}
	w = f.create(`{"path":"relative/desk"}`)
	if w.Code != 409 || decodeMap(t, w)["code"] != "desk_invalid" {
		t.Fatalf("relative explicit path: %d %s", w.Code, w.Body)
	}
	if len(vm.calls) != 0 || len(f.rec.actions()) != 0 || len(f.roots.adds) != 0 {
		t.Fatalf("a refused path reached the VM, audit or roots: %v %v %v", vm.calls, f.rec.actions(), f.roots.adds)
	}
}

func TestDeskOneClick(t *testing.T) {
	f := newDeskFix(t)
	put := func(b string) *httptest.ResponseRecorder {
		return f.post(f.srv.handleDeskOneClick, "PUT", "/api/desk/one-click", b)
	}
	w := put(`{"profile":"nope"}`)
	if w.Code != 400 || decodeMap(t, w)["error"] != "Profile nope does not exist" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(f.rec.actions()) != 0 {
		t.Fatalf("a refused change audited: %v", f.rec.actions())
	}
	w = put(`{"profile":"ops"}`)
	if w.Code != 200 || decodeMap(t, w)["one_click_profile"] != "ops" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if a := f.rec.actions(); len(a) != 1 || a[0] != "desk.one_click" || f.rec.events[0].Detail != "ops" {
		t.Fatalf("audit = %+v", f.rec.events)
	}
	if m := decodeMap(t, do(f.srv.handleDesk, storeReq("GET", "/api/desk", "", "", credCookie))); m["one_click_profile"] != "ops" {
		t.Fatalf("GET = %v", m)
	}
	// It is in desk.json before the folder exists, and a new Desk reads it.
	if f.d.State().Kind != desk.Absent {
		t.Fatal("the setting made Desk")
	}
	d2 := desk.New(desk.Options{Home: f.home, DataDir: f.data, DefaultInstance: true})
	if d2.OneClick() != "ops" {
		t.Fatalf("a new Desk reads %q", d2.OneClick())
	}
	// Choosing Desk's own profile stores "" (empty is Desk, whatever it is called).
	if w := put(`{"profile":"desk"}`); w.Code != 200 || f.d.OneClick() != "" {
		t.Fatalf("%d stored %q", w.Code, f.d.OneClick())
	}
	if m := decodeMap(t, do(f.srv.handleDesk, storeReq("GET", "/api/desk", "", "", credCookie))); m["one_click_profile"] != "desk" {
		t.Fatalf("GET = %v", m)
	}
}

func TestDeskConcurrentCreates(t *testing.T) {
	f := newDeskFix(t)
	run := func(n int) {
		var wg sync.WaitGroup
		codes := make([]int, n)
		for i := range codes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				codes[i] = f.create("").Code
			}()
		}
		wg.Wait()
		for i, c := range codes {
			if c != 200 {
				t.Errorf("create %d = %d", i, c)
			}
		}
	}
	run(6)
	if f.d.State().Kind != desk.Ours {
		t.Fatal("not ours")
	}
	// Roots.Add is idempotent: every call names Desk's folder, the second and
	// later ones were "already covered", and none of them failed a create.
	if len(f.roots.adds) != 6 {
		t.Fatalf("Roots.Add calls = %v", f.roots.adds)
	}
	for _, p := range f.roots.adds {
		if p != f.path() {
			t.Fatalf("Roots.Add got %q", p)
		}
	}
	if len(f.roots.seen) != 1 {
		t.Fatalf("roots seen = %v", f.roots.seen)
	}
	// Racing creates may each audit before the first has made Desk; every row is a create.
	first := f.rec.actions()
	if len(first) < 1 || len(first) > 6 {
		t.Fatalf("audit rows = %v", first)
	}
	for _, a := range first {
		if a != "desk.create" {
			t.Fatalf("audit = %v", first)
		}
	}
	// Desk is Ours now: further creates change nothing and write no row.
	run(6)
	if got := f.rec.actions(); len(got) != len(first) {
		t.Fatalf("creates of an Ours Desk audited again: %v -> %v", first, got)
	}
}

// After a create at a path other than the default, the launcher sees the new
// folder as the Desk profile's default_cwd (the profile list is applied again
// once the desk lock is released).
func TestDeskCreateReappliesProfilesWithTheNewPath(t *testing.T) {
	f := newDeskFix(t)
	deskCwd := func() string {
		for _, p := range *f.applied {
			if p.Name == "desk" {
				return p.DefaultCwd
			}
		}
		return ""
	}
	if deskCwd() != f.path() {
		t.Fatalf("start cwd = %q", deskCwd())
	}
	other := filepath.Join(f.home, "elsewhere", "desk")
	// First make Desk at the other path: the explicit path is recorded.
	if w := f.create(`{"path":"` + other + `"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if deskCwd() != other {
		t.Fatalf("launcher sees %q, want %q", deskCwd(), other)
	}
	if len(f.roots.adds) != 1 || f.roots.adds[0] != other {
		t.Fatalf("roots = %v", f.roots.adds)
	}
}

func TestDeskRepairReappliesProfiles(t *testing.T) {
	f := newDeskFix(t)
	if w := f.create(""); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if err := os.Remove(filepath.Join(f.path(), desk.MarkerName)); err != nil {
		t.Fatal(err)
	}
	*f.applied = nil
	if w := f.post(f.srv.handleDeskRepair, "POST", "/api/desk/repair", ""); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(*f.applied) == 0 {
		t.Fatal("profiles not applied again after a repair")
	}
}

func TestDeskRoutesAndMeta(t *testing.T) {
	s, tok := routedServer(t)
	get := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Host = "example.com"
		r.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if w := get("/api/desk"); w.Code != 404 {
		t.Fatalf("no Desk, route must not exist: %d", w.Code)
	}
	m := decodeMap(t, get("/api/meta"))
	if m["desk_profile"] != "" || m["one_click_profile"] != "" {
		t.Fatalf("meta without Desk = %v", m)
	}
	f := newDeskFix(t)
	s.Desk = f.d
	if w := get("/api/desk"); w.Code != 200 {
		t.Fatalf("with Desk: %d %s", w.Code, w.Body)
	}
	m = decodeMap(t, get("/api/meta"))
	if m["desk_profile"] != "desk" || m["one_click_profile"] != "desk" {
		t.Fatalf("meta = %v", m)
	}
}

// Desk Ours at A, then an explicit absent folder B: refused by the first check,
// before the VM is asked and before any audit row, busy VM or idle.
func TestDeskCreateElsewhereWhileOursIsRefusedBeforeTheVMAndTheAudit(t *testing.T) {
	f := newDeskFix(t)
	if w := f.create(""); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	rows := len(f.rec.actions())
	adds := len(f.roots.adds)
	b := filepath.Join(f.home, "second")
	for name, vm := range map[string]*deskVM{
		"busy": {needs: true, boxes: []string{"/Users/u/proj-a"}},
		"idle": {needs: true},
	} {
		f.srv.DeskVM = vm
		w := f.create(`{"path":"` + b + `"}`)
		m := decodeMap(t, w)
		want := "Desk already exists at " + f.path() + ". CuliBox keeps one Desk, so it will not make another at " + b + ". Move " + f.path() + " away first if you want Desk elsewhere."
		if w.Code != 409 || m["code"] != "desk_invalid" || m["error"] != want {
			t.Fatalf("%s: %d %v", name, w.Code, m)
		}
		if len(vm.calls) != 0 {
			t.Fatalf("%s: the VM was asked: %v", name, vm.calls)
		}
		if got := len(f.rec.actions()); got != rows || len(f.roots.adds) != adds {
			t.Fatalf("%s: audit rows %d (was %d), root adds %d (was %d)", name, got, rows, len(f.roots.adds), adds)
		}
		if _, err := os.Stat(b); !os.IsNotExist(err) {
			t.Fatalf("%s: second folder made (%v)", name, err)
		}
	}
}

// deskShareReason keeps the audit refusals to their fixed sentences (the cause
// carries a data-dir path), says the service's own words for the known refusals
// and sends anything else to the log.
func TestDeskShareReason(t *testing.T) {
	cause := errors.New("audit store: disk I/O error at /data/audit.db")
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"not recorded", fmt.Errorf("%w: %v", ErrNotRecorded, cause), ErrNotRecorded.Error()},
		{"apply not recorded", fmt.Errorf("%w: %v", ErrApplyNotRecorded, cause), ErrApplyNotRecorded.Error()},
		{"apply running", ErrApplyRunning, ErrApplyRunning.Error() + "."},
		{"unknown", cause, "the full error is in the CuliBox log."},
	} {
		got := deskShareReason(c.err)
		if got != c.want || strings.Contains(got, "/data") {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
