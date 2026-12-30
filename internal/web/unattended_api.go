package web

// The page's side of apps that run without a sign-in (internal/unattended): one
// AWS connection's state and its file, and the four presses. All of it is for
// this page's signed-in browser only: the file names what the account trusts,
// and a press gives or takes the apps' own access.

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/culiops/culibox/internal/unattended"
)

const (
	unattendedListPath       = "/api/unattended"
	unattendedPath           = "/api/unattended/"
	unattendedBodyMax        = 80 << 10 // the file's output, pasted
	unattendedBrowserOnlyMsg = "running apps without a sign-in needs this page's signed-in browser session"
)

// UnattendedService is *unattended.Setup.
type UnattendedService interface {
	View(connection string) (unattended.View, error)
	Start(connection, actor string) (unattended.View, error)
	Check(ctx context.Context, connection, pasted string) (unattended.Report, error)
	TurnOn(ctx context.Context, connection, shownDigest string, acceptUnpinned []string, actor string) error
	TurnOff(connection, actor string) error
	Setups() ([]unattended.SetupItem, error)
	TurnOffSetup(id, actor string) error
}

// handleUnattendedList serves GET /api/unattended: the setups that no connection
// shows, because they are damaged or their connection is gone.
func (s *Server) handleUnattendedList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if credKindOf(r) != credCookie || !sameOrigin(r) {
		writeErr(w, http.StatusForbidden, unattendedBrowserOnlyMsg)
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	s.writeUnattendedSetups(w)
}

// writeUnattendedSetups answers with the list. One that cannot be read, or
// not all of it, is an answer too: "error" then says what to correct.
func (s *Server) writeUnattendedSetups(w http.ResponseWriter) {
	list, err := s.Unattended.Setups()
	if list == nil {
		list = []unattended.SetupItem{}
	}
	body := map[string]any{"setups": list}
	if err != nil {
		body["error"] = sentences(err)
	}
	writeJSON(w, http.StatusOK, body)
}

// handleUnattended serves GET /api/unattended/{connection} and POST
// .../{connection}/start, /check, /on and /off, and POST
// /api/unattended/setups/{id}/off, which answers with the list. A connection
// named "setups" keeps its own paths: they have one part less.
func (s *Server) handleUnattended(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet {
		// A same-origin GET carries no Origin, which browserOnly asks for.
		if credKindOf(r) != credCookie || !sameOrigin(r) {
			writeErr(w, http.StatusForbidden, unattendedBrowserOnlyMsg)
			return
		}
	} else if !browserOnly(w, r, unattendedBrowserOnlyMsg) {
		return
	}
	name, act, _ := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), unattendedPath), "/")
	conn, err := url.PathUnescape(name)
	if err != nil || conn == "" {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	u := s.Unattended
	if id, ok := strings.CutSuffix(act, "/off"); ok && conn == "setups" && r.Method == http.MethodPost {
		if err := u.TurnOffSetup(id, storeActor); err != nil {
			writeUnattendedErr(w, id, act, err, nil)
			return
		}
		s.writeUnattendedSetups(w)
		return
	}
	var body struct {
		Output         string   `json:"output"`
		Digest         string   `json:"digest"`
		AcceptUnpinned []string `json:"accept_unpinned"`
	}
	if r.Method == http.MethodPost && r.ContentLength != 0 && !decodeBodyMax(w, r, &body, unattendedBodyMax) {
		return
	}
	switch r.Method + " " + act {
	case "GET ":
	case "POST start":
		_, err = u.Start(conn, storeActor)
	case "POST check":
		rep, err := u.Check(r.Context(), conn, body.Output)
		if err != nil {
			writeUnattendedErr(w, conn, act, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, rep)
		return
	case "POST on":
		err = u.TurnOn(r.Context(), conn, body.Digest, body.AcceptUnpinned, storeActor)
	case "POST off":
		if err = u.TurnOff(conn, storeActor); err != nil {
			// Most of it may have happened all the same; the page shows what is left.
			if v, viewErr := u.View(conn); viewErr == nil {
				writeUnattendedErr(w, conn, act, err, map[string]any{"view": v})
				return
			}
		}
	default:
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	var v unattended.View
	if err == nil {
		v, err = u.View(conn)
		if act == "off" && errors.Is(err, unattended.ErrNoConnection) {
			// It was removed or renamed; its setup is off all the same.
			v, err = unattended.View{Connection: conn, Phase: unattended.PhaseOff, Apps: []unattended.AppView{}}, nil
		}
	}
	if err != nil {
		writeUnattendedErr(w, conn, act, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// writeUnattendedErr answers a press that did not do what it says. The texts are
// written for the page and hold no key; more is added to the answer.
func writeUnattendedErr(w http.ResponseWriter, conn, act string, err error, more map[string]any) {
	status, code := http.StatusInternalServerError, "failed"
	var not *unattended.NotReadyError
	switch {
	case errors.Is(err, unattended.ErrSettingOff):
		status, code = http.StatusNotFound, "setting_off"
	case errors.Is(err, unattended.ErrNoConnection):
		status, code = http.StatusNotFound, "no_connection"
	case errors.Is(err, unattended.ErrNoSetup):
		status, code = http.StatusNotFound, "no_setup"
	case errors.As(err, &not):
		status, code = http.StatusConflict, "not_ready"
		more = map[string]any{"report": not.Report} // the new list, to look at again
	case errors.Is(err, unattended.ErrWindowOpen):
		status, code = http.StatusConflict, "window_open"
	case errors.Is(err, unattended.ErrWrongKind), errors.Is(err, unattended.ErrNotSetUp), errors.Is(err, unattended.ErrNoApps),
		errors.Is(err, unattended.ErrMoved), errors.Is(err, unattended.ErrStopping),
		errors.Is(err, unattended.ErrLost), errors.Is(err, unattended.ErrNoBoxes):
		status, code = http.StatusConflict, "refused"
	default:
		log.Printf("running without a sign-in: %q on %q: %v", act, conn, err)
	}
	body := map[string]any{"error": sentences(err), "code": code}
	for k, v := range more {
		body[k] = v
	}
	writeJSON(w, status, body)
}

// sentences puts an error into words for the page. Several things can fail in one
// press: each is a sentence of its own.
func sentences(err error) string {
	var text []string
	for l := range strings.Lines(err.Error()) {
		if l = strings.TrimRight(l, ".\n"); l != "" {
			text = append(text, strings.ToUpper(l[:1])+l[1:]+".")
		}
	}
	return strings.Join(text, " ")
}
