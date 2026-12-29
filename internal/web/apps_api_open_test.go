package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/culiops/culibox/internal/apps/runner"
	"github.com/culiops/culibox/internal/apps/store"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/launcher"
)

// Task F6: POST …/runs/{run}/steps/{step}/open opens an agent step's
// conversation as an interactive session. The session layer is behind
// AppsEngine.OpenSession; these tests use a fake of it and check what the
// endpoint decides: who may ask, which step may be opened, the safe copy of
// the kept conversation, and the words of every refusal.

const openSID = "6f1c2d3e-4a5b-4c6d-8e7f-0123456789ab"

type openFake struct {
	mu   sync.Mutex
	reqs []AppOpenRequest
	err  error
	// seen is what the conversation folder held when the session was asked for.
	seen []string
}

func (f *openFake) open(_ context.Context, req AppOpenRequest) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	_ = filepath.WalkDir(req.ConvDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(req.ConvDir, p)
			f.seen = append(f.seen, rel)
		}
		return nil
	})
	if f.err != nil {
		return nil, f.err
	}
	return map[string]any{"id": "claude-1", "name": "think"}, nil
}

// openRig is a rig whose last agent step ("think") of a trial run has a
// session id and a kept conversation.
type openRig struct {
	*appsRig
	in   store.Instance
	run  store.Run
	fake *openFake
	conv string // the kept conv/ of the step
}

func newOpenRig(t *testing.T) *openRig {
	t.Helper()
	return newOpenRigOn(t, newAppsRig(t))
}

// newOpenRigOn is newOpenRig over g, whose fixture app a test may have edited.
func newOpenRigOn(t *testing.T, g *appsRig) *openRig {
	t.Helper()
	in := g.enable("proj")
	run := g.trialRun(in, store.StateSucceeded, "ok", nil)
	o := &openRig{appsRig: g, in: in, run: run, fake: &openFake{}}
	o.keepConversation()
	g.e.OpenSession = o.fake.open
	return o
}

// keepConversation gives "think" of o.run a session id and a kept conversation.
func (o *openRig) keepConversation() {
	o.t.Helper()
	o.setSession("think", openSID)
	o.conv = filepath.Join(o.data, "apps", o.in.ID, "runs", o.run.ID, "think", "conv")
	o.plant("-work/"+openSID+".jsonl", `{"type":"user","message":"hi"}`)
}

func (o *openRig) setSession(step, id string) {
	o.t.Helper()
	rows, err := o.st.ListSteps(o.run.ID)
	if err != nil {
		o.t.Fatal(err)
	}
	for _, r := range rows {
		if r.Step == step {
			r.AgentSessionID = id
			if err := o.st.UpdateStep(r); err != nil {
				o.t.Fatal(err)
			}
		}
	}
}

func (o *openRig) plant(rel, body string) string {
	o.t.Helper()
	p := filepath.Join(o.conv, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		o.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		o.t.Fatal(err)
	}
	return p
}

func (o *openRig) path(step string) string {
	return "/api/projects/proj/apps/fixture/runs/" + o.run.ID + "/steps/" + step + "/open"
}

// leftovers lists what is in the step root besides step folders.
func (o *openRig) leftovers() []string {
	ents, _ := os.ReadDir(filepath.Join(o.data, "boxstate", ".appsteps"))
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func TestAppsOpenSessionOpensTheKeptConversationFromACopy(t *testing.T) {
	o := newOpenRig(t)
	w := o.call("POST", o.path("think"), "")
	if w.Code != 201 || !strings.Contains(w.Body.String(), `"claude-1"`) {
		t.Fatalf("open: %d %s", w.Code, w.Body)
	}
	if len(o.fake.reqs) != 1 {
		t.Fatalf("session asked for %d times", len(o.fake.reqs))
	}
	r := o.fake.reqs[0]
	if r.Project != "proj" || r.App != "fixture" || r.Run != o.run.ID || r.Step != "think" ||
		r.SessionID != openSID || r.Instance != o.in.ID {
		t.Fatalf("request %+v", r)
	}
	// The session gets Claude Code's folder shape at the step's own working
	// folder, so the project slug of the conversation matches.
	if r.Cwd != "/work" {
		t.Fatalf("cwd %q", r.Cwd)
	}
	// A copy under the step root, never the kept folder and never a
	// conversations folder of the project.
	if r.ConvDir == o.conv || !strings.HasPrefix(r.ConvDir, filepath.Join(o.data, "boxstate", ".appsteps", "open-")) {
		t.Fatalf("conv dir %q", r.ConvDir)
	}
	if len(o.fake.seen) != 1 || o.fake.seen[0] != filepath.Join("-work", openSID+".jsonl") {
		t.Fatalf("the copy held %v", o.fake.seen)
	}
	if r.Release == nil {
		t.Fatal("the session layer is given no way to end the copy")
	}
	if err := r.Release(); err != nil {
		t.Fatal(err)
	}
	if got := o.leftovers(); len(got) != 0 {
		t.Fatalf("copy kept after Release: %v", got)
	}
	// The kept conversation itself is untouched.
	if b, err := os.ReadFile(filepath.Join(o.conv, "-work", openSID+".jsonl")); err != nil || !strings.Contains(string(b), "hi") {
		t.Fatalf("kept conv: %q %v", b, err)
	}
	// One row, naming run and step.
	acts := o.auditActions()
	if got := acts[len(acts)-1]; got != "app_open_session" {
		t.Fatalf("audit %v", acts)
	}
	ev := o.rec.events[len(o.rec.events)-1]
	if ev.Kind != "app" || ev.Name != "proj/fixture" || !strings.Contains(ev.Detail, o.run.ID) || !strings.Contains(ev.Detail, "think") {
		t.Fatalf("row %+v", ev)
	}
}

func TestAppsOpenSessionIsBrowserOnly(t *testing.T) {
	o := newOpenRig(t)
	before := len(o.rec.events)
	w := o.callAs("POST", o.path("think"), "", credBearer, "http://"+host)
	if w.Code != 403 {
		t.Fatalf("bearer: %d %s", w.Code, w.Body)
	}
	if _, msg := errCode(t, w); msg != appsBrowserOnlyMsg {
		t.Fatalf("message %q", msg)
	}
	got := o.rec.events[before:]
	if len(got) != 1 || got[0].Action != "app_refused" || got[0].Actor != "bearer" || !strings.Contains(got[0].Detail, "open") {
		t.Fatalf("rows %+v", got)
	}
	o.now = o.now.Add(2 * appsRefuseEvery)
	for _, origin := range []string{"https://evil.example", ""} {
		if w := o.callAs("POST", o.path("think"), "", credCookie, origin); w.Code != 403 {
			t.Fatalf("cookie from %q: %d", origin, w.Code)
		}
	}
	if len(o.fake.reqs) != 0 || len(o.leftovers()) != 0 {
		t.Fatalf("a refused request reached the session layer or copied: %v %v", o.fake.reqs, o.leftovers())
	}
	// A GET is no way in.
	if w := o.call("GET", o.path("think"), ""); w.Code != 404 {
		t.Fatalf("GET: %d", w.Code)
	}
}

func TestAppsOpenSessionRoutes(t *testing.T) {
	o := newOpenRig(t)
	for _, bad := range []string{
		"/api/projects/proj/apps/fixture/steps/think/open",                           // no run
		"/api/projects/proj/apps/fixture/open",                                       // not a run route
		"/api/projects/proj/apps/fixture/runs/nothex/steps/think/open",               // run not 16 hex
		"/api/projects/proj/apps/fixture/runs/" + o.run.ID + "/steps/../open",        // not a step name
		"/api/projects/proj/apps/fixture/runs/" + o.run.ID + "/steps/Think/open",     // not a step name
		"/api/projects/proj/apps/fixture/runs/" + o.run.ID + "/steps/think/opens",    // another word
		"/api/projects/proj/apps/fixture/runs/" + o.run.ID + "/stepz/think/open",     // another word
		"/api/projects/proj/apps/fixture/runs/" + o.run.ID + "/steps/think/open/x",   // longer
		"/api/projects/proj/apps/fixture/runs/" + o.run.ID + "/steps//open",          // empty step
		"/api/projects/proj/apps/fixture/runs/" + o.run.ID + "/steps/think/open%2Fx", // encoded
	} {
		if w := o.call("POST", bad, ""); w.Code != 404 {
			t.Errorf("%s: %d %s", bad, w.Code, w.Body)
		}
	}
	if len(o.fake.reqs) != 0 {
		t.Fatalf("a bad route reached the session layer")
	}
}

// Every refusal answers with words a person reads and a code the page acts
// on, opens nothing and leaves no copy behind.
func TestAppsOpenSessionRefusals(t *testing.T) {
	type tc struct {
		name   string
		setup  func(o *openRig) string // returns the path
		status int
		code   string
		words  string
	}
	std := func(o *openRig) string { return o.path("think") }
	cases := []tc{
		{"run of another app instance", func(o *openRig) string {
			other := o.enable("other")
			orun := o.trialRun(other, store.StateSucceeded, "ok", nil)
			return "/api/projects/proj/apps/fixture/runs/" + orun.ID + "/steps/think/open"
		}, 404, "no_run", "no such run of this app"},
		{"unknown run", func(o *openRig) string {
			return "/api/projects/proj/apps/fixture/runs/00000000000000ff/steps/think/open"
		}, 404, "no_run", "no such run of this app"},
		{"step not in the run", func(o *openRig) string { return o.path("ghost") },
			404, "no_step", "this run has no step"},
		{"code step", func(o *openRig) string {
			o.setSession("collect", openSID)
			return o.path("collect")
		}, 409, "not_agent", "only an agent step has a conversation"},
		{"empty session id", func(o *openRig) string { o.setSession("think", ""); return std(o) },
			409, "no_session", "did not start a conversation"},
		{"step still running", func(o *openRig) string {
			rows, _ := o.st.ListSteps(o.run.ID)
			for _, r := range rows {
				if r.Step == "think" {
					r.State, r.Class = store.StateRunning, ""
					if err := o.st.UpdateStep(r); err != nil {
						o.t.Fatal(err)
					}
				}
			}
			return std(o)
		}, 409, "step_running", "still running"},
		{"skipped step", func(o *openRig) string {
			rows, _ := o.st.ListSteps(o.run.ID)
			for _, r := range rows {
				if r.Step == "think" {
					r.State, r.Class = store.StateSkipped, ""
					if err := o.st.UpdateStep(r); err != nil {
						o.t.Fatal(err)
					}
				}
			}
			return std(o)
		}, 409, "no_session", "did not run"},
		{"conversation not kept", func(o *openRig) string {
			if err := os.RemoveAll(o.conv); err != nil {
				o.t.Fatal(err)
			}
			return std(o)
		}, 404, "no_conversation", "was not kept"},
		{"conversation holds a link", func(o *openRig) string {
			secret := filepath.Join(o.t.TempDir(), "credentials")
			if err := os.WriteFile(secret, []byte("aws_secret_access_key = x"), 0o600); err != nil {
				o.t.Fatal(err)
			}
			if err := os.Symlink(secret, filepath.Join(o.conv, "-work", "x.jsonl")); err != nil {
				o.t.Fatal(err)
			}
			return std(o)
		}, 422, "conv_unsafe", "not a plain file"},
		{"conversation holds a pipe", func(o *openRig) string {
			if err := syscall.Mkfifo(filepath.Join(o.conv, "-work", "pipe"), 0o600); err != nil {
				o.t.Fatal(err)
			}
			return std(o)
		}, 422, "conv_unsafe", "not a plain file"},
		{"conversation too big", func(o *openRig) string {
			// A sparse file one byte over the per-file cap: the kept folder
			// never holds one (the runner refuses it), so a planted one is
			// refused here too. The entry and total caps are the runner's
			// tests (TestCopyKeptConv...); the endpoint shares that code path.
			_, perFile, _ := runner.ConvCaps()
			p := o.plant("-work/big.jsonl", "")
			if err := os.Truncate(p, perFile+1); err != nil {
				o.t.Fatal(err)
			}
			return std(o)
		}, 422, "conv_too_big", "too large to open"},
		{"project deleted", func(o *openRig) string {
			o.pmu.Lock()
			delete(o.projs, "proj")
			o.pmu.Unlock()
			return std(o)
		}, 404, "project_missing", "that project does not exist"},
		{"no session layer", func(o *openRig) string { o.e.OpenSession = nil; return std(o) },
			503, "open_unavailable", "not available"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := newOpenRig(t)
			p := c.setup(o)
			w := o.call("POST", p, "")
			if w.Code != c.status {
				t.Fatalf("status %d, want %d: %s", w.Code, c.status, w.Body)
			}
			code, msg := errCode(t, w)
			if code != c.code || !strings.Contains(msg, c.words) {
				t.Fatalf("code %q msg %q, want %q containing %q", code, msg, c.code, c.words)
			}
			for _, bad := range []string{"profile", "/home", o.data, o.in.ID} {
				if strings.Contains(msg, bad) {
					t.Fatalf("message %q carries %q", msg, bad)
				}
			}
			if len(o.fake.reqs) != 0 {
				t.Fatal("a refused request reached the session layer")
			}
			if got := o.leftovers(); len(got) != 0 {
				t.Fatalf("copy left behind: %v", got)
			}
			for _, a := range o.auditActions() {
				if a == "app_open_session" {
					t.Fatalf("a refused open wrote an opened row: %v", o.auditActions())
				}
			}
		})
	}
}

// A conversation over the caps the runner keeps one under is told in numbers.
func TestAppsOpenSessionSaysTheCap(t *testing.T) {
	o := newOpenRig(t)
	p := o.plant("-work/big.jsonl", "")
	if err := os.Truncate(p, 16<<20+1); err != nil {
		t.Fatal(err)
	}
	w := o.call("POST", o.path("think"), "")
	_, msg := errCode(t, w)
	if !strings.Contains(msg, "500") || !strings.Contains(msg, "16 MiB") || !strings.Contains(msg, "32 MiB") {
		t.Fatalf("message %q", msg)
	}
}

// The session layer's own refusal reaches the person in its words (a
// person-readable one), the copy is taken back, and the failed start is a row.
func TestAppsOpenSessionStartFailure(t *testing.T) {
	log.SetOutput(io.Discard) // the log line carries the fake's path
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	o := newOpenRig(t)
	o.fake.err = &AppOpenRefused{Reason: "the box layer is not running", Code: "box_unavailable"}
	w := o.call("POST", o.path("think"), "")
	if w.Code != 409 {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	if code, msg := errCode(t, w); code != "box_unavailable" || msg != "the box layer is not running" {
		t.Fatalf("code %q msg %q", code, msg)
	}
	if got := o.leftovers(); len(got) != 0 {
		t.Fatalf("copy left behind: %v", got)
	}
	// Any other error is one fixed line: its text can name a path.
	o2 := newOpenRig(t)
	o2.fake.err = errors.New("docker: mount " + o2.data + " denied")
	w = o2.call("POST", o2.path("think"), "")
	if w.Code != 500 || strings.Contains(w.Body.String(), o2.data) || !strings.Contains(w.Body.String(), "CuliBox log") {
		t.Fatalf("other error: %d %s", w.Code, w.Body)
	}
	if got := o2.leftovers(); len(got) != 0 {
		t.Fatalf("copy left behind: %v", got)
	}
}

// A refused audit write refuses the open before any copy or session.
func TestAppsOpenSessionFailsClosedOnAuditWrite(t *testing.T) {
	o := newOpenRig(t)
	o.rec.err = errors.New("disk full")
	w := o.call("POST", o.path("think"), "")
	if w.Code != 500 {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	if len(o.fake.reqs) != 0 || len(o.leftovers()) != 0 {
		t.Fatalf("opened without a row: %v %v", o.fake.reqs, o.leftovers())
	}
}

func TestAppsOpenSessionWithoutEngine(t *testing.T) {
	s := &Server{Apps: &AppsEngine{}}
	w := do(s.handleProjectApps, storeReq("POST",
		"/api/projects/proj/apps/fixture/runs/0123456789abcdef/steps/think/open", "", "http://"+host, credCookie))
	if w.Code != 503 {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	if code, _ := errCode(t, w); code != "apps_unavailable" {
		t.Fatalf("code %q", code)
	}
}

// The last attempt of a step is the one opened (its conversation is the one
// the run kept at the top of the step folder).
func TestAppsOpenSessionUsesTheLastAttempt(t *testing.T) {
	o := newOpenRig(t)
	const second = "7a2d3e4f-5b6c-4d7e-9f80-123456789abc"
	if err := o.st.InsertStep(store.Step{RunID: o.run.ID, Step: "think", Attempt: 2, State: store.StateSucceeded,
		Class: "ok", AgentSessionID: second, StartedAt: o.now, EndedAt: o.now}); err != nil {
		t.Fatal(err)
	}
	if w := o.call("POST", o.path("think"), ""); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := o.fake.reqs[0].SessionID; got != second {
		t.Fatalf("session %q, want the last attempt's %q", got, second)
	}
}

// A session id that is not shaped like one is never passed on.
func TestAppsOpenSessionRefusesAMalformedSessionID(t *testing.T) {
	o := newOpenRig(t)
	o.setSession("think", "--dangerously-skip-permissions")
	w := o.call("POST", o.path("think"), "")
	if w.Code != 409 {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	if code, _ := errCode(t, w); code != "no_session" {
		t.Fatalf("code %q", code)
	}
	if len(o.fake.reqs) != 0 {
		t.Fatal("reached the session layer")
	}
}

// The run detail tells the page which step rows may offer Open session: only
// the last attempt of a finished agent step that has a conversation id, and
// only when the session layer is there to open it.
func TestAppsRunDetailOffersOpenSession(t *testing.T) {
	o := newOpenRig(t)
	const second = "7a2d3e4f-5b6c-4d7e-9f80-123456789abc"
	if err := o.st.InsertStep(store.Step{RunID: o.run.ID, Step: "think", Attempt: 2, State: store.StateSucceeded,
		Class: "ok", AgentSessionID: second, StartedAt: o.now, EndedAt: o.now}); err != nil {
		t.Fatal(err)
	}
	o.setSession("collect", openSID) // a code step never opens, whatever it carries
	detail := func() map[string][]bool {
		var d struct {
			Steps []struct {
				Step    string `json:"step"`
				Attempt int    `json:"attempt"`
				CanOpen *bool  `json:"can_open"`
			} `json:"steps"`
		}
		o.decode(o.call("GET", "/api/projects/proj/apps/fixture/runs/"+o.run.ID, ""), &d)
		out := map[string][]bool{}
		for _, s := range d.Steps {
			if s.CanOpen == nil {
				t.Fatalf("step %s has no can_open", s.Step)
			}
			out[s.Step] = append(out[s.Step], *s.CanOpen)
		}
		return out
	}
	got := detail()
	if want := []bool{false, true}; len(got["think"]) != 2 || got["think"][0] != want[0] || got["think"][1] != want[1] {
		t.Fatalf("think %v, want only the last attempt", got["think"])
	}
	for _, s := range []string{"collect", "check", "report"} {
		if got[s][0] {
			t.Errorf("%s offers Open session", s)
		}
	}
	// Skipped, running and id-less steps do not.
	rows, _ := o.st.ListSteps(o.run.ID)
	for _, r := range rows {
		if r.Step == "think" && r.Attempt == 2 {
			r.State = store.StateRunning
			if err := o.st.UpdateStep(r); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := detail(); got["think"][1] {
		t.Error("a running step offers Open session")
	}
	for _, r := range rows {
		if r.Step == "think" && r.Attempt == 2 {
			r.State, r.AgentSessionID = store.StateSkipped, ""
			if err := o.st.UpdateStep(r); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := detail(); got["think"][1] {
		t.Error("a skipped step offers Open session")
	}
	// No session layer: no button.
	o.e.OpenSession = nil
	for _, r := range rows {
		if r.Step == "think" && r.Attempt == 2 {
			r.State, r.AgentSessionID = store.StateSucceeded, second
			if err := o.st.UpdateStep(r); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := detail(); got["think"][1] {
		t.Error("Open session is offered with no session layer")
	}
}

// Final review B m3: the button is not offered for a project whose agent
// account has no saved sign-in (the click would only be refused in words). The
// check is the presence check the cards use (project.AccountHasToken), so
// nothing is decrypted to draw a row.
func TestAppsRunDetailDoesNotOfferOpenWithoutASavedToken(t *testing.T) {
	o := newOpenRig(t)
	offered := func() bool {
		var d struct {
			Steps []struct {
				Step    string `json:"step"`
				CanOpen bool   `json:"can_open"`
			} `json:"steps"`
		}
		o.decode(o.call("GET", "/api/projects/proj/apps/fixture/runs/"+o.run.ID, ""), &d)
		for _, s := range d.Steps {
			if s.Step == "think" {
				return s.CanOpen
			}
		}
		t.Fatal("no think step")
		return false
	}
	if !offered() {
		t.Fatal("a project with a saved token does not offer Open session")
	}
	o.pmu.Lock()
	p := o.projs["proj"]
	p.AccountHasToken = false
	o.projs["proj"] = p
	o.pmu.Unlock()
	if offered() {
		t.Error("Open session is offered with no saved token")
	}
}

// F6 review m5: the button is offered only for a step whose conversation was kept (conv/ is a folder at the top of the step's folder). The
// check is a no-follow stat, not a copy: a link in its place is not a folder.
func TestAppsRunDetailDoesNotOfferOpenWithoutAKeptConversation(t *testing.T) {
	o := newOpenRig(t)
	offered := func() bool {
		var d struct {
			Steps []struct {
				Step    string `json:"step"`
				CanOpen bool   `json:"can_open"`
			} `json:"steps"`
		}
		o.decode(o.call("GET", "/api/projects/proj/apps/fixture/runs/"+o.run.ID, ""), &d)
		for _, s := range d.Steps {
			if s.Step == "think" {
				return s.CanOpen
			}
		}
		t.Fatal("no think step")
		return false
	}
	if !offered() {
		t.Fatal("a kept conversation does not offer Open session")
	}
	// Over a size limit: the runner kept nothing at conv/.
	if err := os.RemoveAll(o.conv); err != nil {
		t.Fatal(err)
	}
	if offered() {
		t.Error("Open session is offered for a conversation that was not kept")
	}
	// A link where the folder should be is not a kept conversation either.
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, o.conv); err != nil {
		t.Fatal(err)
	}
	if offered() {
		t.Error("Open session is offered over a link")
	}
	// A plain file is not a folder.
	if err := os.Remove(o.conv); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(o.conv, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if offered() {
		t.Error("Open session is offered over a plain file")
	}
}

// Slice 1g, T5: the seam is told the step's model (the manifest's, "" when the
// manifest does not name one) and is handed the copy itself, which holds the
// open folder's one root.
func TestAppsOpenSessionPassesTheStepModelAndCopy(t *testing.T) {
	o := newOpenRig(t)
	if w := o.call("POST", o.path("think"), ""); w.Code != 201 {
		t.Fatalf("open: %d %s", w.Code, w.Body)
	}
	r := o.fake.reqs[0]
	if r.Model != "sonnet" {
		t.Errorf("model %q, want the manifest's sonnet", r.Model)
	}
	if r.Copy == nil || r.Copy.Dir != r.ConvDir || r.Copy.ID == "" || !strings.HasSuffix(filepath.Dir(r.ConvDir), "open-"+r.Copy.ID) {
		t.Errorf("copy %+v for conv dir %q", r.Copy, r.ConvDir)
	}
}

// OpenSpawnRefusal words a spawn error as writeSpawnErr does: the classified
// refusals keep their words and code, an unclassified one gets the scrubbed
// reason; a plain error is no refusal. The words never carry a token.
func TestOpenSpawnRefusalWords(t *testing.T) {
	if got := OpenSpawnRefusal(nil); got != nil {
		t.Fatalf("nil error: %+v", got)
	}
	ref := OpenSpawnRefusal(fmt.Errorf("start: %w", launcher.ErrAccountNoToken))
	if ref == nil || ref.Code != "account_no_token" || ref.Reason != launcher.ErrAccountNoToken.Error() {
		t.Fatalf("no token: %+v", ref)
	}
	ref = OpenSpawnRefusal(fmt.Errorf("abduco: could not create the session; token=sk-ant-abcdef0123456789abcdef"))
	if ref == nil || ref.Code != spawnFailedCode || !strings.HasPrefix(ref.Reason, spawnFailedPrefix) {
		t.Fatalf("unclassified: %+v", ref)
	}
	if strings.Contains(ref.Reason, "sk-ant-abcdef0123456789abcdef") {
		t.Errorf("the token is in the words: %q", ref.Reason)
	}
	ref = OpenSpawnRefusal(fmt.Errorf("x: %w", box.ErrBoxUnavailable))
	if ref == nil || ref.Code != "box_unavailable" {
		t.Fatalf("containment: %+v", ref)
	}
}

// The seam is told the tools of the step's own manifest.
func TestAppsOpenSessionPassesTheStepsTools(t *testing.T) {
	narrowed := func(y string) string {
		out := strings.Replace(y, "model: sonnet", "model: sonnet\n    tools: none", 1)
		if out == y {
			t.Fatal("the fixture's agent step was not edited")
		}
		return out
	}
	// opened is the tools asked for when "think" of a run of version ("" the
	// instance's own) is opened.
	opened := func(edit func(string) string, version string) string {
		t.Helper()
		o := newOpenRigOn(t, newAppsRigOf(t, appsFixtureWith(t, edit)))
		if version != "" {
			old := o.in
			old.Version = version
			o.run = o.trialRun(old, store.StateSucceeded, "ok", nil)
			o.keepConversation()
		}
		if w := o.call("POST", o.path("think"), ""); w.Code != 201 {
			t.Fatalf("open: %d %s", w.Code, w.Body)
		}
		return o.fake.reqs[0].Tools
	}
	if got := opened(narrowed, ""); got != "none" {
		t.Errorf("a step with no tools is opened with %q", got)
	}
	if got := opened(nil, ""); got != "" {
		t.Errorf("a step with all tools is opened with %q", got)
	}
	// A run of a version whose manifest is gone: the step's tools cannot be
	// read, so an app that narrows any agent step gets none, and an app that
	// never did keeps what such a step had.
	if got := opened(narrowed, "0.9.0"); got != "none" {
		t.Errorf("an old run of an app that narrows its agent is opened with %q", got)
	}
	if got := opened(nil, "0.9.0"); got != "" {
		t.Errorf("an old run of an app that narrows nothing is opened with %q", got)
	}
}
