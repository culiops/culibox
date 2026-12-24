package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"

	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/pastsessions"
	"github.com/culiops/culibox/internal/session"
)

// PastService is the list of past conversations and the way back into one
// (session.Manager). A place, an id and a project's name come from the request:
// the service looks each up in what it knows and makes no path of one before.
type PastService interface {
	PastSessions(ctx context.Context, q session.PastQuery) (session.PastPage, error)
	PastItem(place pastsessions.Place, id string) (session.PastDetail, error)
	ResumePast(place pastsessions.Place, id string, form *session.PastChoice, actor string) (session.Info, error)
}

const (
	pastLimit     = 30
	pastLimitMax  = 100
	pastOffsetMax = 100_000
	pastTextMax   = 200 // bytes of q, and of the names in a request
	pastBodyMax   = 64 << 10

	pastBrowserMsg = "past sessions need this page's signed-in browser session"
)

// pastGate is what all three endpoints ask first, before anything is read. The
// titles and first messages are the person's own words, and a list costs disk
// reads, so a GET is held to this page's browser session too: csrfGuard lets a GET
// of another site through with the cookie attached.
func (a *API) pastGate(w http.ResponseWriter, r *http.Request, method string) bool {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != method {
		w.Header().Set("Allow", method)
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return false
	}
	if method == http.MethodGet {
		if credKindOf(r) != credCookie || !sameOrigin(r) {
			writeErr(w, http.StatusForbidden, pastBrowserMsg)
			return false
		}
	} else if !browserOnly(w, r, pastBrowserMsg) {
		return false
	}
	if a.Past == nil {
		writeErr(w, http.StatusNotFound, "not available")
		return false
	}
	return true
}

// handlePastSessions serves GET /api/past-sessions?q=&project=&limit=&offset=: one
// page of the list, the last active first.
func (a *API) handlePastSessions(w http.ResponseWriter, r *http.Request) {
	if !a.pastGate(w, r, http.MethodGet) {
		return
	}
	v := r.URL.Query()
	q := session.PastQuery{Text: v.Get("q"), Project: v.Get("project")}
	var okLimit, okOffset bool
	q.Limit, okLimit = pastNumber(v, "limit", pastLimit, 1, pastLimitMax)
	q.Offset, okOffset = pastNumber(v, "offset", 0, 0, pastOffsetMax)
	if !okLimit || !okOffset || len(q.Text) > pastTextMax || len(q.Project) > pastTextMax {
		writeErr(w, http.StatusBadRequest, "a search is at most 200 bytes, limit 1 to 100 and offset 0 to 100000")
		return
	}
	page, err := a.Past.PastSessions(r.Context(), q)
	if r.Context().Err() != nil {
		return // the page asked something else meanwhile
	}
	if err != nil {
		log.Printf("past sessions: list: %v", err)
		writeErr(w, http.StatusServiceUnavailable, "the list could not be read; try again")
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// pastNumber is the query's number name, def when it is not there.
func pastNumber(v url.Values, name string, def, lo, hi int) (int, bool) {
	s := v.Get(name)
	if s == "" {
		return def, true
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= lo && n <= hi
}

// handlePastItem serves GET /api/past-sessions/item?place=&id=: one conversation,
// with its first message and what New session starts from.
func (a *API) handlePastItem(w http.ResponseWriter, r *http.Request) {
	if !a.pastGate(w, r, http.MethodGet) {
		return
	}
	place, id := r.URL.Query().Get("place"), r.URL.Query().Get("id")
	if !pastNamed(w, place, id) {
		return
	}
	d, err := a.Past.PastItem(pastsessions.Place(place), id)
	if err != nil {
		log.Printf("past sessions: item: %v", err)
		status, msg, code := classifySpawnErr(err)
		writeErrCode(w, status, msg, code)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// pastNamed answers 400 for a conversation that a request does not name.
func pastNamed(w http.ResponseWriter, place, id string) bool {
	if place == "" || id == "" || len(place) > pastTextMax || len(id) > pastTextMax {
		writeErr(w, http.StatusBadRequest, "place and id required")
		return false
	}
	return true
}

// pastResumeForm is what New session may choose for a past conversation. The
// folder, tier, copy and account are no fields of it, and an unknown field is
// refused: a page that thinks it chose one must not be told "started".
type pastResumeForm struct {
	Agent        string         `json:"agent"` // only of a conversation without a project of its own
	Name         string         `json:"name"`
	Options      map[string]any `json:"options"`
	Replyable    *bool          `json:"replyable"`
	HostDropsAck bool           `json:"host_drops_bindings"`
	HostOwnLogin []string       `json:"host_own_login"` // absent is none: the form showed none
}

// handlePastResume serves POST /api/past-sessions/resume {place, id, form?}: without
// form the conversation goes on as it was or not at all.
func (a *API) handlePastResume(w http.ResponseWriter, r *http.Request) {
	if !a.pastGate(w, r, http.MethodPost) {
		return
	}
	var req struct {
		Place string          `json:"place"`
		ID    string          `json:"id"`
		Form  *pastResumeForm `json:"form"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, pastBodyMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request")
		return
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) { // one value and nothing after it
		writeErr(w, http.StatusBadRequest, "bad request")
		return
	}
	if !pastNamed(w, req.Place, req.ID) {
		return
	}
	var form *session.PastChoice
	agent := "(past session)" // for the log
	if f := req.Form; f != nil {
		own, err := launcher.NormalizeHostOwnLogin(f.HostOwnLogin)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		form = &session.PastChoice{Project: f.Agent, Name: f.Name, Options: f.Options, Replyable: f.Replyable, HostDropsAck: f.HostDropsAck, HostOwnLogin: own}
		if f.Agent != "" {
			agent = f.Agent
		}
	}
	info, err := a.Past.ResumePast(pastsessions.Place(req.Place), req.ID, form, spawnActor(r))
	if err != nil {
		writeSpawnErr(w, r, a.Sessions, agent, a.Home, err)
		return
	}
	resp := struct {
		session.Info
		OptionsDropped []launcher.OptionDrop `json:"options_dropped,omitempty"`
	}{Info: info}
	if form != nil && a.OptionsDropped != nil {
		resp.OptionsDropped = a.OptionsDropped(launcher.SpawnSpec{Agent: info.Agent, Options: form.Options, Runtime: info.Runtime})
	}
	writeJSON(w, http.StatusCreated, resp)
}
