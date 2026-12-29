package web

// The skills an app's picker offers (apps_skills.go), and the room enable and
// reconfirm give a picked list.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const appsSkillsPath = "/api/projects/proj/apps/fixture/skills"

// appsSkillsRig is the fixture app with a setting of type skills.
func appsSkillsRig(t *testing.T) *appsRig {
	t.Helper()
	return newAppsRigOf(t, appsFixtureWith(t, func(y string) string {
		return strings.Replace(y, "params:\n", "params:\n  watched:\n    type: skills\n    label: Skills to watch\n", 1)
	}))
}

func appsJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type appsSkillsReply struct {
	Skills  []AppSkill `json:"skills"`
	NotRead []string   `json:"not_read"`
}

func TestAppsSkillsAnswer(t *testing.T) {
	g := appsSkillsRig(t)
	asked := ""
	g.e.Skills = func(_ context.Context, project string) ([]AppSkill, []string, error) {
		asked = project
		return []AppSkill{
			{Name: "ship-it", Whose: "project", Runs: 7},
			{Name: "far", Whose: "linked", Place: "kit/far", Runs: 2},
			{Name: "kit:review", Whose: "plugin", Runs: 1},
			// What the picker could not save is not offered.
			{Name: "_hidden", Whose: "person", Runs: 9},
			{Name: "<b>x</b>", Whose: "person", Runs: 9},
			{Name: strings.Repeat("a", 101), Whose: "person", Runs: 9},
			{Name: "ship-it", Whose: "person", Runs: 1},
		}, []string{"2 files were not read: the time was up"}, nil
	}
	var got appsSkillsReply
	g.decode(g.call("GET", appsSkillsPath, ""), &got)
	if asked != "proj" {
		t.Fatalf("asked for %q", asked)
	}
	want := []AppSkill{
		{Name: "ship-it", Whose: "project", Runs: 7},
		{Name: "far", Whose: "linked", Place: "kit/far", Runs: 2},
		{Name: "kit:review", Whose: "plugin", Runs: 1},
	}
	if b, w := appsJSON(t, got.Skills), appsJSON(t, want); b != w {
		t.Errorf("skills %s, want %s", b, w)
	}
	if len(got.NotRead) != 1 || got.NotRead[0] != "2 files were not read: the time was up" {
		t.Errorf("not_read %q", got.NotRead)
	}

	g.e.Skills = func(context.Context, string) ([]AppSkill, []string, error) { return nil, nil, nil }
	w := g.call("GET", appsSkillsPath, "")
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"not_read":[],"skills":[]}` {
		t.Errorf("nothing found: %d %s", w.Code, w.Body)
	}
}

func TestAppsSkillsGuards(t *testing.T) {
	g := appsSkillsRig(t)
	var calls atomic.Int32
	g.e.Skills = func(context.Context, string) ([]AppSkill, []string, error) {
		calls.Add(1)
		return nil, nil, nil
	}
	for name, c := range map[string]struct {
		kind   credKind
		origin string
	}{
		"a bearer token":       {credBearer, "http://" + host},
		"another page":         {credCookie, "http://evil.example"},
		"no credential at all": {credNone, "http://" + host},
	} {
		if w := g.callAs("GET", appsSkillsPath, "", c.kind, c.origin); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	// A browser sends no Origin with a GET from another page's <img>, but it does say the site.
	r := storeReq("GET", appsSkillsPath, "", "", credCookie)
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if w := do(g.s.handleProjectApps, r); w.Code != http.StatusForbidden {
		t.Errorf("cross-site: %d", w.Code)
	}
	if w := g.call("POST", appsSkillsPath, ""); w.Code != http.StatusNotFound {
		t.Errorf("a POST: %d", w.Code)
	}
	for name, path := range map[string]string{
		"no such app":     "/api/projects/proj/apps/nothing/skills",
		"no such project": "/api/projects/gone/apps/fixture/skills",
	} {
		if w := g.call("GET", path, ""); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	plain := newAppsRig(t) // the fixture has no setting of type skills
	plain.e.Skills = g.e.Skills
	if w := plain.call("GET", appsSkillsPath, ""); w.Code != http.StatusNotFound {
		t.Errorf("an app that picks no skills: %d %s", w.Code, w.Body)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("a refused call read the runs %d times", n)
	}

	g.e.Skills = nil
	w := g.call("GET", appsSkillsPath, "")
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "the list of your skills is not available") {
		t.Errorf("not wired: %d %s", w.Code, w.Body)
	}
}

func TestAppsSkillsErrorSaysNothingOfTheDisk(t *testing.T) {
	g := appsSkillsRig(t)
	g.e.Skills = func(context.Context, string) ([]AppSkill, []string, error) {
		return []AppSkill{{Name: "secret-skill"}}, []string{"/home/user/x"}, errors.New("open /home/user/.claude/skills/secret-skill: denied")
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	w := g.call("GET", appsSkillsPath, "")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := strings.TrimSpace(w.Body.String()); got != `{"error":"Your past runs could not be read."}` {
		t.Errorf("to the browser: %s", got)
	}
	line := logged.String()
	if !strings.Contains(line, "apps: proj: ") {
		t.Errorf("nothing logged: %q", line)
	}
	for _, bad := range []string{"secret-skill", "/home", "denied"} {
		if strings.Contains(line, bad) {
			t.Errorf("the log holds %q: %q", bad, line)
		}
	}
}

// appsSkillsGate is a read that waits to be let go, and counts itself.
type appsSkillsGate struct {
	calls   atomic.Int32
	started chan string
	release chan struct{}
	ctxErr  chan error
}

func newAppsSkillsGate(g *appsRig, err error) *appsSkillsGate {
	gate := &appsSkillsGate{started: make(chan string, 8), release: make(chan struct{}), ctxErr: make(chan error, 8)}
	g.e.Skills = func(ctx context.Context, project string) ([]AppSkill, []string, error) {
		n := gate.calls.Add(1)
		gate.started <- project
		<-gate.release
		gate.ctxErr <- ctx.Err()
		return []AppSkill{{Name: "one", Whose: "project", Runs: int(n)}}, nil, err
	}
	return gate
}

func (gate *appsSkillsGate) waitStart(t *testing.T) string {
	t.Helper()
	select {
	case p := <-gate.started:
		return p
	case <-time.After(5 * time.Second):
		t.Fatal("the runs were not read")
		return ""
	}
}

func TestAppsSkillsOneReadAtATime(t *testing.T) {
	for name, fail := range map[string]error{"an answer": nil, "an error": errors.New("boom")} {
		t.Run(name, func(t *testing.T) {
			g := appsSkillsRig(t)
			gate := newAppsSkillsGate(g, fail)
			joined := make(chan struct{}, 8)
			appsSkillsJoinHook = func() { joined <- struct{}{} }
			defer func() { appsSkillsJoinHook = nil }()

			var wg sync.WaitGroup
			got := make([]*httptest.ResponseRecorder, 2)
			call := func(i int) {
				wg.Add(1)
				go func() { defer wg.Done(); got[i] = g.call("GET", appsSkillsPath, "") }()
			}
			call(0)
			gate.waitStart(t)
			call(1)
			select {
			case <-joined:
			case <-time.After(5 * time.Second):
				t.Error("the second call did not wait for the first one's read")
			}
			close(gate.release)
			wg.Wait()
			if n := gate.calls.Load(); n != 1 {
				t.Errorf("read %d times", n)
			}
			if got[0].Code != got[1].Code || got[0].Body.String() != got[1].Body.String() {
				t.Errorf("answers differ: %d %s / %d %s", got[0].Code, got[0].Body, got[1].Code, got[1].Body)
			}
			if want := map[bool]int{true: 200, false: 500}[fail == nil]; got[0].Code != want {
				t.Errorf("status %d, want %d", got[0].Code, want)
			}
			// It is not kept: the next call reads again.
			g.call("GET", appsSkillsPath, "")
			if n := gate.calls.Load(); n != 2 {
				t.Errorf("after it ended: read %d times", n)
			}
		})
	}
}

// One read at a time for the whole server: a call for another project waits for
// the read that is out to end, then reads its own and is answered with that one.
func TestAppsSkillsOneReadForTheWholeServer(t *testing.T) {
	g := appsSkillsRig(t)
	started, release := make(chan string, 4), make(chan struct{})
	g.e.Skills = func(_ context.Context, project string) ([]AppSkill, []string, error) {
		started <- project
		<-release
		return []AppSkill{{Name: "skill-of-" + project, Whose: "project", Runs: 1}}, nil, nil
	}
	waiting := make(chan struct{}, 8)
	appsSkillsJoinHook = func() { waiting <- struct{}{} }
	defer func() { appsSkillsJoinHook = nil }()

	projects := []string{"proj", "other"}
	got := make([]*httptest.ResponseRecorder, len(projects))
	var wg sync.WaitGroup
	call := func(i int) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i] = g.call("GET", "/api/projects/"+projects[i]+"/apps/fixture/skills", "")
		}()
	}
	call(0)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the runs were not read")
	}
	call(1)
	select {
	case <-waiting:
	case p := <-started:
		t.Errorf("%s was read while another read was out", p)
	case <-time.After(5 * time.Second):
		t.Error("the second call did not wait")
	}
	close(release)
	wg.Wait()
	for i, p := range projects {
		var reply appsSkillsReply
		g.decode(got[i], &reply)
		if len(reply.Skills) != 1 || reply.Skills[0].Name != "skill-of-"+p {
			t.Errorf("%s was answered %+v", p, reply.Skills)
		}
	}
}

// A call that leaves while it waits for another project's read starts none.
func TestAppsSkillsAWaiterThatLeavesReadsNothing(t *testing.T) {
	g := appsSkillsRig(t)
	gate := newAppsSkillsGate(g, nil)
	waiting := make(chan struct{}, 8)
	appsSkillsJoinHook = func() { waiting <- struct{}{} }
	defer func() { appsSkillsJoinHook = nil }()
	first := make(chan struct{})
	go func() { defer close(first); g.call("GET", appsSkillsPath, "") }()
	gate.waitStart(t)
	r := storeReq("GET", "/api/projects/other/apps/fixture/skills", "", "http://"+host, credCookie)
	ctx, cancel := context.WithCancel(r.Context())
	left := make(chan struct{})
	go func() {
		defer close(left)
		do(g.s.handleProjectApps, r.WithContext(ctx))
	}()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Error("the second call did not wait")
	}
	cancel()
	select {
	case <-left:
	case <-time.After(5 * time.Second):
		t.Fatal("the request that was cancelled still waits")
	}
	close(gate.release)
	<-first
	if n := gate.calls.Load(); n != 1 {
		t.Errorf("read %d times", n)
	}
}

// Any page can make a browser send this GET, and it costs a read: one that the
// browser says comes from elsewhere is refused.
func TestAppsSkillsFromAnotherPage(t *testing.T) {
	g := appsSkillsRig(t)
	var reads atomic.Int32
	g.e.Skills = func(context.Context, string) ([]AppSkill, []string, error) {
		reads.Add(1)
		return nil, nil, nil
	}
	for site, want := range map[string]int{"cross-site": 403, "same-site": 403, "same-origin": 200, "none": 200, "": 200} {
		r := storeReq("GET", appsSkillsPath, "", "http://"+host, credCookie)
		r.Header.Del("Sec-Fetch-Site")
		if site != "" {
			r.Header.Set("Sec-Fetch-Site", site)
		}
		before := reads.Load()
		w := do(g.s.handleProjectApps, r)
		if w.Code != want || reads.Load() != before+map[int]int32{200: 1}[want] {
			t.Errorf("Sec-Fetch-Site %q: %d %s, %d reads", site, w.Code, w.Body, reads.Load()-before)
		}
	}
}

func TestAppsSkillsACallerThatLeavesStopsNothing(t *testing.T) {
	g := appsSkillsRig(t)
	gate := newAppsSkillsGate(g, nil)
	r := storeReq("GET", appsSkillsPath, "", "http://"+host, credCookie)
	ctx, cancel := context.WithCancel(r.Context()) // it holds who is signed in
	left := make(chan struct{})
	go func() {
		defer close(left)
		do(g.s.handleProjectApps, r.WithContext(ctx))
	}()
	gate.waitStart(t)
	cancel()
	select {
	case <-left:
	case <-time.After(5 * time.Second):
		t.Fatal("the request that was cancelled still waits")
	}
	joined := make(chan struct{}, 1)
	appsSkillsJoinHook = func() { joined <- struct{}{} }
	defer func() { appsSkillsJoinHook = nil }()
	second := make(chan *httptest.ResponseRecorder, 1)
	go func() { second <- g.call("GET", appsSkillsPath, "") }()
	select {
	case <-joined:
	case <-time.After(5 * time.Second):
		t.Error("the second call did not wait for the read that is out")
	}
	close(gate.release)
	w := <-second
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"one"`) || gate.calls.Load() != 1 {
		t.Errorf("%d %s, read %d times", w.Code, w.Body, gate.calls.Load())
	}
	if err := <-gate.ctxErr; err != nil {
		t.Errorf("the read was cancelled with the caller: %v", err)
	}
}

func TestAppsSkillsAPanicIsAnError(t *testing.T) {
	g := appsSkillsRig(t)
	g.e.Skills = func(context.Context, string) ([]AppSkill, []string, error) { panic("/home/user/secret-skill") }
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	if w := g.call("GET", appsSkillsPath, ""); w.Code != http.StatusInternalServerError {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if strings.Contains(logged.String(), "secret-skill") {
		t.Errorf("the log holds what it panicked with: %q", logged.String())
	}
}

// 500 names of 100 characters are over the other presses' 16 KiB: enable and
// reconfirm read 64 KiB.
func TestAppsBodyHoldsTheMostSkills(t *testing.T) {
	names := make([]string, 500)
	for i := range names {
		names[i] = strings.Repeat("s", 97) + string([]byte{'0' + byte(i/100), '0' + byte(i/10%10), '0' + byte(i%10)})
	}
	params := `"params":{"watched":` + appsJSON(t, names) + `}`
	g := appsSkillsRig(t)
	v := g.preview("proj")
	press := `{"power_digest":"` + v.PowerDigest + `","needs_hash":"` + v.NeedsHash + `",` + params + `}`
	if w := g.call("POST", "/api/projects/proj/apps/fixture/enable", press); w.Code != 200 {
		t.Fatalf("enable: %d %.200s", w.Code, w.Body)
	}
	in, err := g.st.FindInstance("proj", "fixture")
	if err != nil || !strings.Contains(in.Params, names[499]) {
		t.Fatalf("stored: %v, %d bytes", err, len(in.Params))
	}
	// Reconfirm reads it too: the app waits for no confirm, which is what it then says.
	w := g.call("POST", "/api/projects/proj/apps/fixture/reconfirm", press)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "not_waiting") {
		t.Errorf("reconfirm: %d %.200s", w.Code, w.Body)
	}
	over := `{"params":{"note":"` + strings.Repeat("x", 64<<10) + `"}}`
	for _, op := range []string{"enable", "reconfirm"} {
		if w := g.call("POST", "/api/projects/proj/apps/fixture/"+op, over); w.Code != http.StatusBadRequest {
			t.Errorf("%s over 64 KiB: %d", op, w.Code)
		}
	}
	// The other presses keep theirs.
	big := `{"picks":{"demo":"` + strings.Repeat("x", 16<<10) + `"}}`
	if w := g.call("POST", "/api/projects/proj/apps/fixture/preview", big); w.Code != http.StatusBadRequest {
		t.Errorf("preview over 16 KiB: %d", w.Code)
	}
}

// An empty pick of an optional list is a choice: it drops the picks stored
// before, while a press that says nothing of the list keeps them.
func TestAppsSkillsNothingPickedDropsTheStoredPicks(t *testing.T) {
	g := newAppsRigOf(t, appsFixtureWith(t, func(y string) string {
		return strings.Replace(y, "params:\n", "params:\n  watched:\n    type: skills\n    label: Skills to watch\n    optional: true\n", 1)
	}))
	stored := func(params string) string {
		t.Helper()
		v := g.preview("proj")
		body := `{"power_digest":"` + v.PowerDigest + `","needs_hash":"` + v.NeedsHash + `"` + params + `}`
		if w := g.call("POST", "/api/projects/proj/apps/fixture/enable", body); w.Code != 200 {
			t.Fatalf("enable: %d %s", w.Code, w.Body)
		}
		in, err := g.st.FindInstance("proj", "fixture")
		if err != nil {
			t.Fatal(err)
		}
		if w := g.call("POST", "/api/projects/proj/apps/fixture/disable", `{}`); w.Code != 200 {
			t.Fatalf("turn off: %d %s", w.Code, w.Body)
		}
		return in.Params
	}
	for i, c := range []struct {
		params string
		kept   bool
	}{
		{`,"params":{"watched":["ship-it"]}`, true},
		{``, true},
		{`,"params":{"watched":[]}`, false},
		{``, false},
	} {
		if got := stored(c.params); strings.Contains(got, "ship-it") != c.kept || strings.Contains(got, "watched") != c.kept {
			t.Errorf("press %d: stored %s", i, got)
		}
	}
}
