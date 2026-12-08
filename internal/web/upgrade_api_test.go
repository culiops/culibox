package web

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/selfupgrade"
)

type fakeUpgrade struct {
	mu      sync.Mutex
	job     *UpgradeJob
	starts  int
	wants   []string
	report  selfupgrade.Report
	boxed   int
	doctor  []DoctorLine
	nextErr error // Start returns it, once, without starting
}

func (f *fakeUpgrade) Report() selfupgrade.Report { return f.report }

func (f *fakeUpgrade) Start(want string) (UpgradeJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.nextErr != nil {
		err := f.nextErr
		f.nextErr = nil
		return UpgradeJob{}, err
	}
	if f.job != nil && (f.job.State == "running" || f.job.State == "restarting") {
		return UpgradeJob{}, ErrUpgradeRunning
	}
	f.starts++
	f.wants = append(f.wants, want)
	f.job = &UpgradeJob{ID: f.starts, State: "running", Target: want, StartedMs: 5}
	return *f.job, nil
}

func (f *fakeUpgrade) Status() (UpgradeJob, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.job == nil {
		return UpgradeJob{}, false
	}
	return *f.job, true
}

func (f *fakeUpgrade) DoctorFailures() []DoctorLine { return f.doctor }

func (f *fakeUpgrade) setState(st string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.job.State = st
}

func upgradeSrv(f *fakeUpgrade) *Server {
	return &Server{Upgrade: f, BoxedSessions: func() int { return f.boxed }}
}

func upgradePost(s *Server, body string, kind credKind) *httptest.ResponseRecorder {
	origin := "http://" + host
	return do(s.handleUpgrade, storeReq("POST", "/api/upgrade", body, origin, kind))
}

func upgErrCode(t *testing.T, w *httptest.ResponseRecorder) (string, string) {
	t.Helper()
	var e map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("not an error body: %s", w.Body)
	}
	return e["code"], e["error"]
}

func TestUpgradeAPIGetShape(t *testing.T) {
	f := &fakeUpgrade{report: selfupgrade.Report{Current: "v1.0.0", Latest: "v1.1.0", Newer: true, CanUpgrade: true}, boxed: 3}
	s := upgradeSrv(f)
	// Nothing has run: job is null, doctor_failures is [] (never null).
	for _, kind := range []credKind{credCookie, credBearer} {
		w := do(s.handleUpgrade, storeReq("GET", "/api/upgrade", "", "", kind))
		if w.Code != 200 {
			t.Fatalf("GET: %d %s", w.Code, w.Body)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		if len(raw) != 4 {
			t.Fatalf("keys = %v", raw)
		}
		if string(raw["job"]) != "null" || string(raw["doctor_failures"]) != "[]" || string(raw["boxed_sessions"]) != "3" {
			t.Fatalf("body = %s", w.Body)
		}
		var rep selfupgrade.Report
		if json.Unmarshal(raw["report"], &rep) != nil || rep != f.report {
			t.Fatalf("report = %s", raw["report"])
		}
	}
	// The last job, in any state, and the doctor lines.
	f.job = &UpgradeJob{ID: 2, State: "failed", Target: "v1.1.0", Error: "boom", NothingChanged: true}
	f.doctor = []DoctorLine{{Check: "claude", Detail: "missing"}}
	w := do(s.handleUpgrade, storeReq("GET", "/api/upgrade", "", "", credCookie))
	var got struct {
		Job    *UpgradeJob  `json:"job"`
		Doctor []DoctorLine `json:"doctor_failures"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Job == nil || got.Job.State != "failed" || !got.Job.NothingChanged ||
		len(got.Doctor) != 1 || got.Doctor[0].Check != "claude" {
		t.Fatalf("GET: %s (%v)", w.Body, err)
	}
	// No BoxedSessions hook: 0.
	s2 := &Server{Upgrade: f}
	w = do(s2.handleUpgrade, storeReq("GET", "/api/upgrade", "", "", credCookie))
	if !strings.Contains(w.Body.String(), `"boxed_sessions":0`) {
		t.Fatalf("body = %s", w.Body)
	}
	// Other methods.
	for _, m := range []string{"PUT", "PATCH", "DELETE"} {
		if w := do(s.handleUpgrade, storeReq(m, "/api/upgrade", "", "http://"+host, credCookie)); w.Code != 405 {
			t.Errorf("%s: %d", m, w.Code)
		}
	}
}

func TestUpgradeAPIPostBrowserOnly(t *testing.T) {
	f := &fakeUpgrade{}
	s := upgradeSrv(f)
	body := `{"tag":"v1.2.3"}`
	for name, w := range map[string]*httptest.ResponseRecorder{
		"bearer":         upgradePost(s, body, credBearer),
		"no credential":  upgradePost(s, body, credNone),
		"no origin":      do(s.handleUpgrade, storeReq("POST", "/api/upgrade", body, "", credCookie)),
		"foreign origin": do(s.handleUpgrade, storeReq("POST", "/api/upgrade", body, "https://evil.example", credCookie)),
	} {
		if w.Code != 403 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if f.starts != 0 {
		t.Fatal("a refused POST called Start")
	}
	w := upgradePost(s, `{"tag":"v1.2.3","extra":1}`, credCookie) // unknown fields are ignored
	var job UpgradeJob
	if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &job) != nil || job.ID != 1 || job.State != "running" || job.Target != "v1.2.3" {
		t.Fatalf("POST: %d %s", w.Code, w.Body)
	}
	if len(f.wants) != 1 || f.wants[0] != "v1.2.3" {
		t.Fatalf("wants = %v", f.wants)
	}
}

func TestUpgradeAPIBadTag(t *testing.T) {
	f := &fakeUpgrade{}
	s := upgradeSrv(f)
	big := `{"tag":"v1.2.3","pad":"` + strings.Repeat("x", 5000) + `"}`
	for name, body := range map[string]string{
		"empty body":   "",
		"not json":     "tag=v1.2.3",
		"no tag":       `{}`,
		"empty tag":    `{"tag":""}`,
		"no v":         `{"tag":"1.2.3"}`,
		"prerelease":   `{"tag":"v1.2.3-rc1"}`,
		"leading zero": `{"tag":"v01.2.3"}`,
		"path":         `{"tag":"v1.2.3/../x"}`,
		"newline":      `{"tag":"v1.2.3\n"}`,
		"wrong type":   `{"tag":5}`,
		"over the cap": big,
	} {
		w := upgradePost(s, body, credCookie)
		if code, _ := upgErrCode(t, w); w.Code != 400 || code != "bad_tag" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if f.starts != 0 {
		t.Fatal("a bad tag called Start")
	}
}

func TestUpgradeAPIConflicts(t *testing.T) {
	f := &fakeUpgrade{}
	bs := &fakeBoxSetup{}
	s := &Server{Upgrade: f, BoxSetup: bs}
	body := `{"tag":"v1.2.3"}`
	setup := func() *httptest.ResponseRecorder {
		return do(s.handleBoxSetup, storeReq("POST", "/api/box-image/setup", "", "http://"+host, credCookie))
	}

	// A second upgrade POST while one runs, and while it restarts.
	if w := upgradePost(s, body, credCookie); w.Code != 202 {
		t.Fatalf("first POST: %d %s", w.Code, w.Body)
	}
	for _, st := range []string{"running", "restarting"} {
		f.setState(st)
		w := upgradePost(s, body, credCookie)
		if code, msg := upgErrCode(t, w); w.Code != 409 || code != "upgrade_running" || msg == "" {
			t.Fatalf("second POST (%s): %d %s", st, w.Code, w.Body)
		}
		// Box setup is refused too, and not started.
		w = setup()
		if code, _ := upgErrCode(t, w); w.Code != 409 || code != "upgrade_running" {
			t.Fatalf("box setup while upgrade %s: %d %s", st, w.Code, w.Body)
		}
	}
	if f.starts != 1 || bs.starts != 0 {
		t.Fatalf("starts: upgrade %d, setup %d", f.starts, bs.starts)
	}

	// A finished upgrade (done, failed) lets box setup start; then an upgrade is refused.
	for _, st := range []string{"done", "failed"} {
		f.setState(st)
		bs.mu.Lock()
		bs.job = nil
		bs.mu.Unlock()
		if w := setup(); w.Code != 202 {
			t.Fatalf("box setup after upgrade %s: %d %s", st, w.Code, w.Body)
		}
		w := upgradePost(s, body, credCookie)
		if code, _ := upgErrCode(t, w); w.Code != 409 || code != "setup_running" {
			t.Fatalf("upgrade while box setup runs: %d %s", w.Code, w.Body)
		}
	}
	if f.starts != 1 {
		t.Fatalf("an upgrade started during box setup: starts = %d", f.starts)
	}
	// Box setup done: the upgrade may start again.
	bs.mu.Lock()
	bs.job.State = "done"
	bs.mu.Unlock()
	if w := upgradePost(s, body, credCookie); w.Code != 202 {
		t.Fatalf("upgrade after box setup: %d %s", w.Code, w.Body)
	}
}

// blockingBoxSetup holds Start mid-call until release is closed.
type blockingBoxSetup struct {
	fakeBoxSetup
	entered chan struct{}
	release chan struct{}
}

func (b *blockingBoxSetup) Start() (BoxSetupJob, error) {
	b.entered <- struct{}{}
	<-b.release
	return b.fakeBoxSetup.Start()
}

// blockingUpgrade holds Start mid-call until release is closed.
type blockingUpgrade struct {
	fakeUpgrade
	entered chan struct{}
	release chan struct{}
}

func (b *blockingUpgrade) Start(want string) (UpgradeJob, error) {
	b.entered <- struct{}{}
	<-b.release
	return b.fakeUpgrade.Start(want)
}

// settleWindow is how long a POST that should be waiting on the Server mutex is
// given to finish anyway. Without the mutex it finishes in microseconds; with it
// the POST cannot finish before the test releases the other Start.
const settleWindow = 100 * time.Millisecond

// A POST for one job kind that arrives while the other kind's Start is in flight
// must wait for it, then be refused: the in-flight Start has not set its state
// yet, so only the Server mutex tells the two apart.
func TestUpgradeAndBoxSetupMidStartExclusion(t *testing.T) {
	post := func(s *Server, upgrade bool) chan *httptest.ResponseRecorder {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			if upgrade {
				done <- upgradePost(s, `{"tag":"v1.2.3"}`, credCookie)
				return
			}
			done <- do(s.handleBoxSetup, storeReq("POST", "/api/box-image/setup", "", "http://"+host, credCookie))
		}()
		return done
	}
	check := func(t *testing.T, name string, mid, other chan *httptest.ResponseRecorder, release chan struct{}, wantCode string) {
		t.Helper()
		select {
		case w := <-other:
			t.Fatalf("%s: the second POST finished while the first Start was in flight: %d %s", name, w.Code, w.Body)
		case <-time.After(settleWindow):
		}
		close(release)
		if w := <-mid; w.Code != 202 {
			t.Fatalf("%s: the first POST: %d %s", name, w.Code, w.Body)
		}
		w := <-other
		if code, _ := upgErrCode(t, w); w.Code != 409 || code != wantCode {
			t.Fatalf("%s: the second POST: %d %s", name, w.Code, w.Body)
		}
	}

	t.Run("upgrade POST during a box setup Start", func(t *testing.T) {
		bs := &blockingBoxSetup{entered: make(chan struct{}, 1), release: make(chan struct{})}
		f := &fakeUpgrade{}
		s := &Server{Upgrade: f, BoxSetup: bs}
		mid := post(s, false)
		<-bs.entered
		check(t, "upgrade during setup", mid, post(s, true), bs.release, "setup_running")
		if f.starts != 0 {
			t.Fatalf("the upgrade started: %d", f.starts)
		}
	})
	t.Run("box setup POST during an upgrade Start", func(t *testing.T) {
		bu := &blockingUpgrade{entered: make(chan struct{}, 1), release: make(chan struct{})}
		bs := &fakeBoxSetup{}
		s := &Server{Upgrade: bu, BoxSetup: bs}
		mid := post(s, true)
		<-bu.entered
		check(t, "setup during upgrade", mid, post(s, false), bu.release, "upgrade_running")
		if bs.starts != 0 {
			t.Fatalf("box setup started: %d", bs.starts)
		}
	})
}

// Both start paths hold the one Server mutex around "is the other busy? then
// Start", so two POSTs raced from the two routes never run both jobs.
func TestUpgradeAndBoxSetupNeverBothStart(t *testing.T) {
	for i := 0; i < 200; i++ {
		f := &fakeUpgrade{}
		bs := &fakeBoxSetup{}
		s := &Server{Upgrade: f, BoxSetup: bs}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			upgradePost(s, `{"tag":"v1.2.3"}`, credCookie)
		}()
		go func() {
			defer wg.Done()
			do(s.handleBoxSetup, storeReq("POST", "/api/box-image/setup", "", "http://"+host, credCookie))
		}()
		wg.Wait()
		if f.starts+bs.starts != 1 {
			t.Fatalf("round %d: upgrade starts %d, box setup starts %d", i, f.starts, bs.starts)
		}
	}
}

func TestUpgradeAPIStartRefusals(t *testing.T) {
	f := &fakeUpgrade{}
	s := upgradeSrv(f)
	body := `{"tag":"v1.2.3"}`
	cases := []struct {
		err  error
		code string
		msg  string
	}{
		{ErrUpgradeBinaryReplaced, "binary_replaced", "CuliBox was replaced on disk since it started. Restart it first."},
		{NewNotUpgradable("Installed by hand."), "not_upgradable", "Installed by hand."},
		{ErrNotUpgradable, "not_upgradable", ErrNotUpgradable.Error()},
	}
	for _, c := range cases {
		f.nextErr = c.err
		w := upgradePost(s, body, credCookie)
		if code, msg := upgErrCode(t, w); w.Code != 409 || code != c.code || msg != c.msg {
			t.Errorf("%v: %d %s", c.err, w.Code, w.Body)
		}
	}
	f.nextErr = errUnexpected
	if w := upgradePost(s, body, credCookie); w.Code != 500 || strings.Contains(w.Body.String(), "secret") {
		t.Errorf("unexpected error: %d %s", w.Code, w.Body)
	}
}

var errUnexpected = &stringErr{"secret internal detail"}

type stringErr struct{ s string }

func (e *stringErr) Error() string { return e.s }

func TestUpgradeRouteAbsentWithoutHook(t *testing.T) {
	req := func(s *Server, tok, method string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/upgrade", nil)
		r.Host = "example.com"
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	without, tok := routedServer(t)
	for _, m := range []string{"GET", "POST"} {
		if w := req(without, tok, m); w.Code != 404 {
			t.Errorf("%s without the hook: %d, want 404", m, w.Code)
		}
	}
	with, tok := routedServer(t)
	with.Upgrade = &fakeUpgrade{}
	if w := req(with, "", "GET"); w.Code == 200 {
		t.Errorf("anonymous GET reached the handler: %d", w.Code)
	}
	if w := req(with, tok, "GET"); w.Code != 200 {
		t.Errorf("GET with the hook: %d %s", w.Code, w.Body)
	}
	if w := req(with, tok, "POST"); w.Code != 403 { // a bearer may not start it
		t.Errorf("bearer POST: %d %s", w.Code, w.Body)
	}
}
