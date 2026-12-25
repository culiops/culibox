package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/session"
)

// boxSvc is a mockSvc that knows which sessions run in which box.
type boxSvc struct {
	*mockSvc
	inBox []BoxSession
	asked string
}

func (s *boxSvc) SessionsInBox(b string) []BoxSession { s.asked = b; return s.inBox }

type nextBody struct {
	Error string `json:"error"`
	Code  string `json:"code"`
	Next  *struct {
		Kind     string       `json:"kind"`
		Command  string       `json:"command"`
		Sessions []BoxSession `json:"sessions"`
	} `json:"next"`
}

func spawnErrBody(t *testing.T, svc SessionService, err error) (int, nextBody) {
	t.Helper()
	rec := httptest.NewRecorder()
	writeSpawnErr(rec, cookieReq(), svc, "claude", "", err)
	var b nextBody
	if e := json.Unmarshal(rec.Body.Bytes(), &b); e != nil {
		t.Fatalf("body %q: %v", rec.Body, e)
	}
	return rec.Code, b
}

// Every kind a refusal is tagged with reaches the JSON as next.kind.
func TestSpawnErrNextKinds(t *testing.T) {
	base := fmt.Errorf("%w: boxes are not ready", box.ErrBoxUnavailable)
	for _, tc := range []struct {
		name string
		err  error
		kind string
		cmd  string
	}{
		{"retry", box.WithNext(base, box.NextRetry), "retry", ""},
		{"setup_image", box.WithNext(base, box.NextSetupImage), "setup_image", ""},
		{"vm_folders", box.WithNext(base, box.NextVMFolders), "vm_folders", ""},
		{"restart_serve", box.WithNext(base, box.NextRestartServe), "restart_serve", ""},
		{"docker_engine_doc", box.DaemonRefusal(box.ErrDockerDesktop), "docker_engine_doc", ""},
		{"seccomp_doc", fmt.Errorf("x: %w", box.ErrSeccompOff), "seccomp_doc", ""},
		{"copy", box.WithNextCommand(base, "culibox box setup -recreate"), "copy", "culibox box setup -recreate"},
		{"tag survives a wrap", fmt.Errorf("spawn: %w", box.WithNext(base, box.NextRetry)), "retry", ""},
	} {
		svc := &boxSvc{mockSvc: &mockSvc{}}
		code, b := spawnErrBody(t, svc, tc.err)
		if code != http.StatusBadRequest || b.Next == nil || b.Next.Kind != tc.kind || b.Next.Command != tc.cmd {
			t.Errorf("%s: %d next=%+v, want 400 kind %q command %q", tc.name, code, b.Next, tc.kind, tc.cmd)
		}
		if b.Code != "box_unavailable" {
			t.Errorf("%s: code %q, want box_unavailable unchanged", tc.name, b.Code)
		}
		if b.Next != nil && len(b.Next.Sessions) != 0 {
			t.Errorf("%s: a kind other than end_sessions lists sessions: %+v", tc.name, b.Next.Sessions)
		}
	}
	// An untagged containment refusal has no next.
	_, b := spawnErrBody(t, &boxSvc{mockSvc: &mockSvc{}}, base)
	if b.Next != nil {
		t.Errorf("untagged refusal carries next: %+v", b.Next)
	}
}

// end_sessions lists the live sessions of the box that refused, as the service
// reports them: the page offers to end exactly these.
func TestSpawnErrEndSessionsListsTheBox(t *testing.T) {
	svc := &boxSvc{mockSvc: &mockSvc{}, inBox: []BoxSession{{ID: "claude-1", Name: "api"}, {ID: "claude-2", Name: ""}}}
	err := fmt.Errorf("spawn: %w", &box.LiveSessionsError{Box: "culibox-box-7", N: 2, Msg: "box culibox-box-7 still runs 2 sessions; end them, then spawn again"})
	code, b := spawnErrBody(t, svc, err)
	if svc.asked != "culibox-box-7" {
		t.Errorf("asked for box %q, want the refusing box", svc.asked)
	}
	if code != http.StatusBadRequest || b.Next == nil || b.Next.Kind != "end_sessions" {
		t.Fatalf("%d next=%+v, want end_sessions", code, b.Next)
	}
	if len(b.Next.Sessions) != 2 || b.Next.Sessions[0] != (BoxSession{"claude-1", "api"}) || b.Next.Sessions[1].ID != "claude-2" {
		t.Errorf("sessions = %+v", b.Next.Sessions)
	}
	if !strings.Contains(b.Error, "still runs 2 sessions") {
		t.Errorf("sentence lost: %q", b.Error)
	}
}

// A tagged refusal that is not a box_unavailable (the context-mount refusal classifies as
// unboxable_workspace) keeps its own code and still carries next.
func TestSpawnErrNextOnAnyCode(t *testing.T) {
	cause := fmt.Errorf("%w: context_paths /x: a folder changed; refusing", box.ErrUnboxableWorkspace)
	code, b := spawnErrBody(t, &boxSvc{mockSvc: &mockSvc{}}, fmt.Errorf("spawn: %w", box.WithNext(cause, box.NextRetry)))
	if code != http.StatusBadRequest || b.Code != "unboxable_workspace" || b.Next == nil || b.Next.Kind != "retry" {
		t.Errorf("%d code=%q next=%+v", code, b.Code, b.Next)
	}
}

// Sessions that ended between the refusal and the answer leave no one to end:
// the kind sent is retry, so the page offers Try again, never an empty End.
func TestSpawnErrEndSessionsEmptyIsRetry(t *testing.T) {
	svc := &boxSvc{mockSvc: &mockSvc{}}
	err := &box.LiveSessionsError{Box: "culibox-box-7", N: 1, Msg: "box culibox-box-7 still runs 1 session; end it, then spawn again"}
	_, b := spawnErrBody(t, svc, err)
	if b.Next == nil || b.Next.Kind != "retry" || len(b.Next.Sessions) != 0 {
		t.Errorf("next = %+v, want retry with no sessions", b.Next)
	}
}

func TestSessionsInBox(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	list := []session.Info{
		{ID: "c-3", Name: "third", Box: "b1", Created: t0.Add(3 * time.Second)},
		{ID: "c-1", Name: "first", Box: "b1", Created: t0.Add(1 * time.Second)},
		{ID: "c-9", Name: "other", Box: "b2", Created: t0},
		{ID: "c-2", Name: "ended", Box: "b1", Created: t0.Add(2 * time.Second), Exited: true},
		{ID: "h-1", Name: "host", Created: t0},
	}
	got := sessionsInBox(list, "b1")
	if len(got) != 2 || got[0].ID != "c-1" || got[1].ID != "c-3" || got[0].Name != "first" {
		t.Errorf("got %+v, want c-1 then c-3 only", got)
	}
	if got := sessionsInBox(list, ""); len(got) != 0 {
		t.Errorf("an empty box name matched %+v", got)
	}
	var many []session.Info
	for i := 0; i < 30; i++ {
		many = append(many, session.Info{ID: fmt.Sprintf("c-%02d", i), Box: "b", Created: t0.Add(time.Duration(i) * time.Second)})
	}
	if got := sessionsInBox(many, "b"); len(got) != 20 || got[0].ID != "c-00" {
		t.Errorf("len %d first %q, want 20 from the oldest", len(got), got[0].ID)
	}
}

// A start that fails for a reason with no next-step tag shows its reason, scrubbed, on one line, bounded.
func TestSpawnErrGenericShowsScrubbedReason(t *testing.T) {
	long := strings.Repeat("é", 400)
	raw := "launch: key AKIAIOSFODNN7EXAMPLE with Authorization header Bearer abc.def and password=hunter2\nsecond line\t" + long
	code, b := spawnErrBody(t, &boxSvc{mockSvc: &mockSvc{}}, errors.New(raw))
	if code != http.StatusBadRequest || b.Code != "spawn_failed" || b.Next == nil || b.Next.Kind != "report" {
		t.Fatalf("%d code=%q next=%+v", code, b.Code, b.Next)
	}
	const prefix = "could not start the session: "
	if !strings.HasPrefix(b.Error, prefix) {
		t.Fatalf("error %q lacks the prefix", b.Error)
	}
	reason := strings.TrimPrefix(b.Error, prefix)
	for _, leak := range []string{"AKIAIOSFODNN7EXAMPLE", "abc.def", "hunter2", "\n", "\t"} {
		if strings.Contains(b.Error, leak) {
			t.Errorf("error still holds %q: %q", leak, b.Error)
		}
	}
	if !strings.Contains(reason, "second line") {
		t.Errorf("the lines were not folded into one: %q", reason)
	}
	if n := utf8.RuneCountInString(reason); n > 300 {
		t.Errorf("reason is %d runes, want at most 300", n)
	}
	if !utf8.ValidString(b.Error) {
		t.Errorf("the cut split a rune")
	}
}

func TestSpawnErrGenericShortReasonIsKept(t *testing.T) {
	_, b := spawnErrBody(t, &mockSvc{}, errors.New("open /x: boom"))
	if b.Error != "could not start the session: open /x: boom" {
		t.Errorf("error = %q", b.Error)
	}
}

// A key on the line after the only AWS hint survives Scrub on its own (it works per line), so the reason is
// folded to one line first: the hint then covers the key.
func TestSpawnErrGenericFoldsBeforeScrub(t *testing.T) {
	const key = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
	_, b := spawnErrBody(t, &mockSvc{}, errors.New("aws call failed\nbad key "+key))
	if strings.Contains(b.Error, key) {
		t.Errorf("the key on the next line survived: %q", b.Error)
	}
	if !strings.Contains(b.Error, "bad key") {
		t.Errorf("the rest of the reason is gone: %q", b.Error)
	}
}

// A next-step tag beats report: an error the box layer tagged but nothing classifies keeps its reason and
// its code, and its own next step, not report.
func TestSpawnErrTagBeatsReport(t *testing.T) {
	code, b := spawnErrBody(t, &mockSvc{}, box.WithNext(errors.New("box did not answer"), box.NextRetry))
	if code != http.StatusBadRequest || b.Code != "spawn_failed" || b.Next == nil || b.Next.Kind != "retry" {
		t.Errorf("%d code=%q next=%+v, want spawn_failed with retry", code, b.Code, b.Next)
	}
	if b.Error != "could not start the session: box did not answer" {
		t.Errorf("error = %q", b.Error)
	}
}
