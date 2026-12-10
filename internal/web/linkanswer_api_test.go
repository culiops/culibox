package web

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/broker"
)

// linkAnswerRig is a Server whose link-answer window runs on a fake clock and
// whose timer is captured instead of armed.
type linkAnswerRig struct {
	s     *Server
	rec   *fakeCredRec
	now   time.Time
	timer func()
	delay time.Duration
}

func newLinkAnswerRig(t *testing.T) *linkAnswerRig {
	t.Helper()
	g := &linkAnswerRig{rec: &fakeCredRec{}, now: time.Date(2026, 12, 9, 10, 5, 0, 0, time.UTC)}
	g.s = &Server{CredAudit: g.rec}
	g.s.linkAnswers.now = func() time.Time { return g.now }
	g.s.linkAnswers.after = func(d time.Duration, f func()) { g.delay, g.timer = d, f }
	return g
}

func (g *linkAnswerRig) post(body string) int {
	return do(g.s.handleLinkAnswer, storeReq("POST", "/api/link-answer", body, "http://"+host, credCookie)).Code
}

func (g *linkAnswerRig) answer(h, a string) int {
	return g.post(`{"host":"` + h + `","answer":"` + a + `"}`)
}

func (g *linkAnswerRig) rows(action string) []broker.CredEvent {
	g.rec.mu.Lock()
	defer g.rec.mu.Unlock()
	var out []broker.CredEvent
	for _, e := range g.rec.events {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

func TestLinkAnswerRowShape(t *testing.T) {
	g := newLinkAnswerRig(t)
	if c := g.answer("docs.example.com", "open-warned"); c != 204 {
		t.Fatalf("status %d", c)
	}
	rows := g.rows("link_answer")
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", g.rec.events)
	}
	want := broker.CredEvent{Action: "link_answer", Kind: "link", Name: "docs.example.com", Actor: storeActor, Detail: "open-warned"}
	if rows[0] != want {
		t.Fatalf("row = %+v, want %+v", rows[0], want)
	}
}

func TestLinkAnswerHostParse(t *testing.T) {
	good := []string{"example.com", "a.b.c.example.org", "localhost", "xn--gthub-zsa.com", "1.2.3.4", "a-b.example"}
	bad := []string{
		"", "Example.com", "example.com/x", "example.com/x?token=abc", "example.com?q=1", "example.com#f", "user@example.com",
		"example.com:8080", "[::1]", "exa mple.com", "example.com\n", "example.com\t", " example.com", "https://example.com",
		strings.Repeat("a", 254), "é.example.com",
	}
	for _, h := range good {
		g := newLinkAnswerRig(t)
		if c := g.answer(h, "open"); c != 204 {
			t.Errorf("%q: %d", h, c)
		}
		if len(g.rows("link_answer")) != 1 {
			t.Errorf("%q: no row", h)
		}
	}
	for _, h := range bad {
		g := newLinkAnswerRig(t)
		body, _ := json.Marshal(h)
		if c := g.post(`{"host":` + string(body) + `,"answer":"open"}`); c != 400 {
			t.Errorf("%q: %d, want 400", h, c)
		}
		if len(g.rec.events) != 0 {
			t.Errorf("%q: a row was written: %+v", h, g.rec.events)
		}
	}
	// 253 bytes is the bound.
	g := newLinkAnswerRig(t)
	long := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61)
	if len(long) != 253 {
		t.Fatalf("test host is %d bytes", len(long))
	}
	if c := g.answer(long, "cancel"); c != 204 {
		t.Errorf("253 bytes: %d", c)
	}
}

func TestLinkAnswerBodyStrict(t *testing.T) {
	g := newLinkAnswerRig(t)
	for _, b := range []string{
		``, `nope`, `{"host":"a.com"}`, `{"answer":"open"}`, `{"host":"a.com","answer":"trust"}`, `{"host":"a.com","answer":""}`,
		`{"host":"a.com","answer":"open","extra":1}`, `{"host":"a.com","answer":"open"} {}`, `{"host":1,"answer":"open"}`,
		`{"host":"a.com","answer":"open","pad":"` + strings.Repeat("x", 1100) + `"}`,
		`{"host":"` + strings.Repeat("a", 2<<10) + `","answer":"open"}`,
	} {
		if c := g.post(b); c != 400 {
			t.Errorf("body %.40q: %d, want 400", b, c)
		}
	}
	if len(g.rec.events) != 0 {
		t.Fatalf("rows from bad bodies: %+v", g.rec.events)
	}
}

func TestLinkAnswerBrowserOnly(t *testing.T) {
	g := newLinkAnswerRig(t)
	for _, tc := range []struct {
		origin string
		kind   credKind
	}{{"http://" + host, credBearer}, {"https://evil.example", credCookie}, {"", credCookie}} {
		w := do(g.s.handleLinkAnswer, storeReq("POST", "/api/link-answer", `{"host":"a.com","answer":"open"}`, tc.origin, tc.kind))
		if w.Code != 403 {
			t.Errorf("%+v: %d", tc, w.Code)
		}
	}
	if w := do(g.s.handleLinkAnswer, storeReq("GET", "/api/link-answer", "", "http://"+host, credCookie)); w.Code == 204 || w.Code == 200 {
		t.Errorf("GET: %d", w.Code)
	}
	if len(g.rec.events) != 0 {
		t.Fatalf("rows from refused calls: %+v", g.rec.events)
	}
}

func TestLinkAnswerDedupeWindow(t *testing.T) {
	g := newLinkAnswerRig(t)
	g.answer("a.com", "open")
	g.answer("a.com", "open")
	g.answer("a.com", "cancel") // another answer: its own window
	g.answer("b.com", "open")   // another host: its own window
	if n := len(g.rows("link_answer")); n != 3 {
		t.Fatalf("rows = %d, want 3: %+v", n, g.rec.events)
	}
	g.now = g.now.Add(9*time.Minute + 59*time.Second)
	g.answer("a.com", "open")
	if n := len(g.rows("link_answer")); n != 3 {
		t.Fatalf("inside 10 min: rows = %d", n)
	}
	g.now = g.now.Add(2 * time.Second)
	g.answer("a.com", "open")
	if n := len(g.rows("link_answer")); n != 4 {
		t.Fatalf("after 10 min: rows = %d", n)
	}
}

func TestLinkAnswerDedupeMapStaysBounded(t *testing.T) {
	g := newLinkAnswerRig(t)
	for i := 0; i < 100; i++ {
		g.answer(fmt.Sprintf("h%d.example.com", i), "open")
		g.now = g.now.Add(11 * time.Minute)
	}
	g.s.linkAnswers.mu.Lock()
	n := len(g.s.linkAnswers.seen)
	g.s.linkAnswers.mu.Unlock()
	if n > 2 {
		t.Fatalf("seen holds %d entries after they all aged out", n)
	}
}

func TestLinkAnswerHourlyCapAndOneCutRow(t *testing.T) {
	g := newLinkAnswerRig(t)
	for i := 0; i < 10000; i++ {
		if c := g.answer(fmt.Sprintf("h%d.example.com", i), "open"); c != 204 {
			t.Fatalf("answer %d: %d (a dropped row is not an error)", i, c)
		}
		if i%100 == 0 {
			g.now = g.now.Add(time.Second) // stays inside the hour
		}
	}
	if n := len(g.rows("link_answer")); n != 120 {
		t.Fatalf("rows = %d, want 120", n)
	}
	// The cut row waits for the hour's end.
	if n := len(g.rows("link_answer_cut")); n != 0 {
		t.Fatalf("cut rows before the hour ends = %d", n)
	}
	if g.timer == nil {
		t.Fatal("no timer armed for the cut row")
	}
	if g.delay <= 0 || g.delay > 55*time.Minute {
		t.Errorf("timer delay %v is not the time to the hour's end", g.delay)
	}
	g.now = time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)
	g.timer()
	cut := g.rows("link_answer_cut")
	if len(cut) != 1 {
		t.Fatalf("cut rows = %+v", cut)
	}
	if cut[0].Kind != "link" || cut[0].Actor != "culibox" || cut[0].Detail != "9880 answers not recorded" {
		t.Fatalf("cut row = %+v", cut[0])
	}
	g.timer() // a second firing writes nothing
	if len(g.rows("link_answer_cut")) != 1 {
		t.Fatal("cut row written twice")
	}
	// A new hour starts a fresh budget.
	g.answer("fresh.example.com", "open")
	if n := len(g.rows("link_answer")); n != 121 {
		t.Fatalf("rows after the hour = %d, want 121", n)
	}
}

func TestLinkAnswerCutRowOnNextCallWhenTimerLate(t *testing.T) {
	g := newLinkAnswerRig(t)
	for i := 0; i < 125; i++ {
		g.answer(fmt.Sprintf("h%d.example.com", i), "open")
	}
	g.now = g.now.Add(2 * time.Hour)
	g.answer("later.example.com", "open") // the timer never ran: this call flushes
	cut := g.rows("link_answer_cut")
	if len(cut) != 1 || cut[0].Detail != "5 answers not recorded" {
		t.Fatalf("cut = %+v", cut)
	}
	if n := len(g.rows("link_answer")); n != 121 {
		t.Fatalf("rows = %d", n)
	}
	if g.timer != nil { // the stale timer does nothing now
		g.timer()
	}
	if len(g.rows("link_answer_cut")) != 1 {
		t.Fatal("stale timer wrote a second cut row")
	}
}

func TestLinkAnswerRepeatsDoNotCountTowardCap(t *testing.T) {
	g := newLinkAnswerRig(t)
	for i := 0; i < 5000; i++ {
		g.answer("same.example.com", "open")
	}
	if n := len(g.rows("link_answer")); n != 1 {
		t.Fatalf("rows = %d", n)
	}
	if g.timer != nil {
		t.Fatal("a repeat is not a cap hit: no timer")
	}
}

func TestLinkAnswerRecordFailureIsNotTheCallers(t *testing.T) {
	g := newLinkAnswerRig(t)
	g.rec.err = fmt.Errorf("audit.db: disk I/O error")
	if c := g.answer("a.com", "open"); c != 204 {
		t.Fatalf("status %d", c)
	}
	g.s.CredAudit = nil
	if c := g.answer("b.com", "open"); c != 204 {
		t.Fatalf("no recorder: %d", c)
	}
}

func TestLinkAnswerCutRowSingular(t *testing.T) {
	for n, want := range map[int]string{1: "1 answer not recorded", 2: "2 answers not recorded"} {
		w := &linkAnswerWindow{dropped: n}
		if got := w.cutRow().Detail; got != want {
			t.Errorf("%d: %q, want %q", n, got, want)
		}
	}
}
