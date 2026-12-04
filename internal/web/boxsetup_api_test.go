package web

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type fakeBoxSetup struct {
	mu     sync.Mutex
	job    *BoxSetupJob
	starts int
}

func (f *fakeBoxSetup) Start() (BoxSetupJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.job != nil && f.job.State == "running" {
		return BoxSetupJob{}, ErrSetupRunning
	}
	f.starts++
	f.job = &BoxSetupJob{ID: f.starts, State: "running", StartedMs: 5, Lines: []string{}}
	return *f.job, nil
}

func (f *fakeBoxSetup) Status() (BoxSetupJob, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.job == nil {
		return BoxSetupJob{}, false
	}
	return *f.job, true
}

func TestBoxSetupAPI(t *testing.T) {
	f := &fakeBoxSetup{}
	s := &Server{BoxSetup: f}
	post := func(origin string, kind credKind) *httptest.ResponseRecorder {
		return do(s.handleBoxSetup, storeReq("POST", "/api/box-image/setup", "", origin, kind))
	}
	get := func() *httptest.ResponseRecorder {
		return do(s.handleBoxSetup, storeReq("GET", "/api/box-image/setup", "", "", credBearer))
	}
	// Nothing has run: 404 with the fixed text.
	if w := get(); w.Code != 404 || !strings.Contains(w.Body.String(), "no setup has run") {
		t.Fatalf("GET before any job: %d %s", w.Code, w.Body)
	}
	// POST needs the signed-in browser: no cookie, a bearer, no Origin, a foreign Origin.
	for name, w := range map[string]*httptest.ResponseRecorder{
		"bearer":         post("http://"+host, credBearer),
		"no credential":  post("http://"+host, credNone),
		"no origin":      post("", credCookie),
		"foreign origin": post("https://evil.example", credCookie),
	} {
		if w.Code != 403 || !strings.Contains(w.Body.String(), "setting up the box image needs this page's signed-in browser session") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if f.starts != 0 {
		t.Fatal("a refused POST started a job")
	}
	// A real POST starts the job: 202 and the job.
	w := post("http://"+host, credCookie)
	if w.Code != 202 {
		t.Fatalf("POST: %d %s", w.Code, w.Body)
	}
	var job BoxSetupJob
	if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil || job.ID != 1 || job.State != "running" {
		t.Fatalf("POST body = %s (%v)", w.Body, err)
	}
	// A second POST while it runs: 409 setup_running.
	w = post("http://"+host, credCookie)
	var e map[string]string
	if w.Code != 409 || json.Unmarshal(w.Body.Bytes(), &e) != nil || e["code"] != "setup_running" || e["error"] == "" {
		t.Fatalf("second POST: %d %s", w.Code, w.Body)
	}
	if f.starts != 1 {
		t.Fatalf("starts = %d, want 1", f.starts)
	}
	// GET while running: the job, for a cookie and a bearer alike.
	for _, kind := range []credKind{credCookie, credBearer} {
		w = do(s.handleBoxSetup, storeReq("GET", "/api/box-image/setup", "", "", kind))
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &job) != nil || job.State != "running" || job.ID != 1 {
			t.Fatalf("GET running: %d %s", w.Code, w.Body)
		}
	}
	// Other methods.
	for _, m := range []string{"PUT", "PATCH", "DELETE"} {
		if w := do(s.handleBoxSetup, storeReq(m, "/api/box-image/setup", "", "http://"+host, credCookie)); w.Code != 405 {
			t.Errorf("%s: %d", m, w.Code)
		}
	}
	if f.starts != 1 {
		t.Fatalf("starts = %d after other methods", f.starts)
	}
}

// The job's lines stay a JSON array of plain strings, and a clean job has no
// error or command key.
func TestBoxSetupJobJSONShape(t *testing.T) {
	line := "<img src=x onerror=alert(1)>"
	b, _ := json.Marshal(BoxSetupJob{ID: 1, State: "running", Lines: []string{line}})
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	lines, _ := m["lines"].([]any)
	if len(lines) != 1 || lines[0] != line {
		t.Fatalf("lines = %v", m["lines"])
	}
	if _, ok := m["error"]; ok {
		t.Fatalf("error key on a clean job: %s", b)
	}
	if _, ok := m["command"]; ok {
		t.Fatalf("command key on a clean job: %s", b)
	}
}

// Routes exist only with the field, through the real handler: auth first.
func TestBoxSetupRoutes(t *testing.T) {
	req := func(s *Server, tok, method string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/box-image/setup", nil)
		r.Host = "example.com"
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	with, tok := routedServer(t)
	with.BoxSetup = &fakeBoxSetup{}
	if w := req(with, "", "GET"); w.Code == 200 || w.Code == 404 || w.Code == 202 {
		t.Errorf("anonymous GET reached the handler: %d", w.Code)
	}
	if w := req(with, "", "POST"); w.Code == 202 {
		t.Errorf("anonymous POST started a job: %d", w.Code)
	}
	if w := req(with, tok, "GET"); w.Code != 404 || !strings.Contains(w.Body.String(), "no setup has run") {
		t.Errorf("GET with the field: %d %s", w.Code, w.Body)
	}
	// A bearer POST is refused even with a valid token.
	if w := req(with, tok, "POST"); w.Code != 403 {
		t.Errorf("bearer POST: %d %s", w.Code, w.Body)
	}
	without, tok := routedServer(t)
	for _, m := range []string{"GET", "POST"} {
		if w := req(without, tok, m); w.Code != 404 {
			t.Errorf("%s without the field: %d, want 404", m, w.Code)
		}
	}
}

type replacedBoxSetup struct{ fakeBoxSetup }

func (r *replacedBoxSetup) Start() (BoxSetupJob, error) { return BoxSetupJob{}, ErrBinaryReplaced }

// A replaced binary is a 409 binary_replaced with the fixed message, and no job.
func TestBoxSetupAPIBinaryReplaced(t *testing.T) {
	f := &replacedBoxSetup{}
	s := &Server{BoxSetup: f}
	w := do(s.handleBoxSetup, storeReq("POST", "/api/box-image/setup", "", "http://"+host, credCookie))
	var e map[string]string
	if w.Code != 409 || json.Unmarshal(w.Body.Bytes(), &e) != nil || e["code"] != "binary_replaced" ||
		e["error"] != "CuliBox was replaced on disk since it started. Restart it first, then set up the box." {
		t.Fatalf("POST: %d %s", w.Code, w.Body)
	}
}
