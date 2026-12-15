package web

import (
	"context"
	"net/http"

	"github.com/culiops/culibox/internal/library"
)

// LibraryHostService is "Add from this machine" as the web layer sees it,
// apart from LibraryService (slice 2, Part B). The wiring in cmd/culibox puts
// the *library.Service behind it once it has the bundle manager's host setup.
// The copy is added by POST /api/library/add like any check.
type LibraryHostService interface {
	// HostList is what this machine's setup holds that can be copied.
	HostList() (library.HostList, error)
	// CheckHost copies one skill or plugin into staging (or checks an MCP
	// server's url) and answers the same step 2 as a git check.
	CheckHost(ctx context.Context, kind library.Kind, name string) (library.CheckResult, error)
}

// libraryHostNameMax bounds the name a host check takes: a row's name is cut
// to 64 bytes, so a longer one is not a row.
const libraryHostNameMax = 64

// handleLibraryHost serves GET /api/library/host: the names this machine's
// setup holds, with what cannot be ticked and why. It shows the user's own
// files' names, so it is for the page's own browser session only: a cookie
// credential and the same origin, as for a staged file (a same-origin GET
// carries no Origin, so browserOnly's strict match does not fit a GET).
func (s *Server) handleLibraryHost(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		libraryNotAllowed(w, "GET")
		return
	}
	if credKindOf(r) != credCookie || !sameOrigin(r) {
		writeErr(w, http.StatusForbidden, libBrowserOnlyMsg)
		return
	}
	list, err := s.LibraryFromHost.HostList()
	if err != nil {
		writeLibraryErr(w, "host list", err, nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, list)
}

// handleLibraryHostCheck serves POST /api/library/host/check {"kind","name"}.
// The name is looked up again in a fresh listing; the client never sends a path.
func (s *Server) handleLibraryHostCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		libraryNotAllowed(w, "POST")
		return
	}
	if !browserOnly(w, r, libBrowserOnlyMsg) {
		return
	}
	var req struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	}
	if !decodeBodyMax(w, r, &req, libraryBodyMax) {
		return
	}
	kind := library.Kind(req.Kind)
	if (kind != library.KindSkill && kind != library.KindPlugin && kind != library.KindMCP) ||
		req.Name == "" || len(req.Name) > libraryHostNameMax {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	// An MCP check probes the server: the same bound as POST /api/library/check.
	ctx, cancel := context.WithTimeout(r.Context(), libraryCheckTimeout)
	defer cancel()
	res, err := s.LibraryFromHost.CheckHost(ctx, kind, req.Name)
	if err != nil {
		writeLibraryErr(w, "host check", err, nil)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
