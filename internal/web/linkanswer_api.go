package web

import (
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/broker"
)

// The link-answer audit (#427): what the page sends after the user answers the
// "Open this link?" dialog. The row names the host only, never the URL. It is
// best-effort: a row that cannot be written is logged and the page is still
// told 204, and a page that floods the endpoint is bounded, so a stuck or
// hostile page cannot grow audit.db.
const (
	linkAnswerBrowserOnlyMsg = "recording a link answer needs this page's signed-in browser session"
	linkAnswerBodyMax        = 1 << 10
	linkAnswerHostMax        = 253
	linkAnswerAction         = "link_answer"
	linkAnswerCutAction      = "link_answer_cut"
	linkAnswerKind           = "link"
	// linkAnswerCutActor: the cut row is CuliBox's own, not a person's.
	linkAnswerCutActor = "culibox"
	// linkAnswerRepeat is how long one (host, answer) pair is recorded once.
	linkAnswerRepeat = 10 * time.Minute
	// linkAnswerHourCap is the most rows one clock hour takes.
	linkAnswerHourCap = 120
)

// linkAnswers are the answers the dialog can give. A clean link that opened
// without a dialog (a trusted host) is not an answer and is never sent.
var linkAnswers = map[string]bool{"open": true, "open-warned": true, "cancel": true}

// validLinkAnswerHost is a bare, lower-case host name as the page's trust
// code keys it (lgHostKey, punycode form): letters, digits, "-", "_" and
// dots between non-empty labels, at most 253 bytes. Anything with a path,
// query, fragment, user info, port, bracket or space is refused, so a URL
// that carries a token never reaches a row.
func validLinkAnswerHost(h string) bool {
	if h == "" || len(h) > linkAnswerHostMax {
		return false
	}
	prev := byte('.')
	for i := 0; i < len(h); i++ {
		c := h[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		case c == '.':
			if prev == '.' {
				return false
			}
		default:
			return false
		}
		prev = c
	}
	return prev != '.'
}

// linkAnswerWindow decides which answers become rows: one per (host, answer)
// per 10 minutes, and at most 120 per clock hour. The first answer past the
// cap in an hour arms one timer for the hour's end; it writes one
// link_answer_cut row with the dropped count (or the next call in a later
// hour does, if the timer has not run). The zero value is ready to use; now
// and after are test seams.
type linkAnswerWindow struct {
	mu      sync.Mutex
	now     func() time.Time
	after   func(d time.Duration, f func())
	seen    map[string]time.Time
	hour    time.Time
	rows    int
	dropped int
}

func (w *linkAnswerWindow) cutRow() broker.CredEvent {
	n := w.dropped
	w.dropped = 0
	noun := "answers"
	if n == 1 {
		noun = "answer"
	}
	return broker.CredEvent{Action: linkAnswerCutAction, Kind: linkAnswerKind, Actor: linkAnswerCutActor, Detail: strconv.Itoa(n) + " " + noun + " not recorded"}
}

// take returns the rows to write for one answer: nothing, the answer's row,
// and a cut row for an hour that has ended. write is what the timer calls.
func (w *linkAnswerWindow) take(host, answer, actor string, write func(broker.CredEvent)) []broker.CredEvent {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now
	if w.now != nil {
		now = w.now
	}
	t := now()
	var out []broker.CredEvent
	if h := t.UTC().Truncate(time.Hour); h.After(w.hour) {
		if w.dropped > 0 {
			out = append(out, w.cutRow())
		}
		w.hour, w.rows = h, 0
	}
	for k, at := range w.seen {
		if t.Sub(at) >= linkAnswerRepeat {
			delete(w.seen, k)
		}
	}
	key := host + " " + answer
	if _, ok := w.seen[key]; ok {
		return out
	}
	if w.rows >= linkAnswerHourCap {
		w.dropped++
		if w.dropped == 1 {
			w.arm(w.hour, w.hour.Add(time.Hour).Sub(t), write)
		}
		return out
	}
	w.rows++
	if w.seen == nil {
		w.seen = map[string]time.Time{}
	}
	w.seen[key] = t
	return append(out, broker.CredEvent{Action: linkAnswerAction, Kind: linkAnswerKind, Name: host, Actor: actor, Detail: answer})
}

// arm schedules the cut row for the hour that started at hour. w.mu is held.
func (w *linkAnswerWindow) arm(hour time.Time, d time.Duration, write func(broker.CredEvent)) {
	if d < 0 {
		d = 0
	}
	f := func() {
		w.mu.Lock()
		var e *broker.CredEvent
		if w.dropped > 0 && w.hour.Equal(hour) {
			c := w.cutRow()
			e = &c
		}
		w.mu.Unlock()
		if e != nil {
			write(*e)
		}
	}
	if w.after != nil {
		w.after(d, f)
		return
	}
	time.AfterFunc(d, f)
}

// recordLinkAnswerRow writes one row, best-effort: a failure is logged.
func (s *Server) recordLinkAnswerRow(e broker.CredEvent) {
	if s.CredAudit == nil {
		return
	}
	if err := s.CredAudit.RecordCred(e); err != nil {
		log.Printf("link answer: audit row %s: %v", e.Action, err)
	}
}

// handleLinkAnswer serves POST /api/link-answer {host, answer}. Browser-only,
// like the trust list it sits beside: an agent holding a token must not write
// the user's answers. A valid body is always 204, even when the row is dropped.
func (s *Server) handleLinkAnswer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !browserOnly(w, r, linkAnswerBrowserOnlyMsg) {
		return
	}
	var req struct {
		Host   string `json:"host"`
		Answer string `json:"answer"`
	}
	if !decodeBodyMax(w, r, &req, linkAnswerBodyMax) {
		return
	}
	if !validLinkAnswerHost(req.Host) || !linkAnswers[req.Answer] {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	for _, e := range s.linkAnswers.take(req.Host, req.Answer, spawnActor(r), s.recordLinkAnswerRow) {
		s.recordLinkAnswerRow(e)
	}
	w.WriteHeader(http.StatusNoContent)
}
