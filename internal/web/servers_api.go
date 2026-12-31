package web

import (
	"errors"
	"log"
	"net/http"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/datacompat"
	"github.com/culiops/culibox/internal/servers"
)

// The person's other CuliBox machines, shown in the sidebar. Only the list is
// kept here: the page asks each machine itself (serverStatusPath there).

const (
	serversPath           = "/api/servers"
	serverKind            = "server"
	serversBrowserOnlyMsg = "the list of servers needs this page's signed-in browser session"
	serversRefusedMsg     = "That is not a server link. Copy it on the other machine: Settings, Servers, Copy link."
	serversCapMsg         = "Too many servers. Remove one first."
	serversCorruptMsg     = "The list of servers is damaged, so it cannot be changed. Fix or delete servers.json in CuliBox's data folder."
	serversNewerMsg       = "servers.json was written by a newer CuliBox. Update CuliBox to change the list."
	serversFailedMsg      = "Could not change the list of servers. The full error is in the CuliBox log."
)

// ServersAudit is the audit hook of servers.NewService: one row per server added,
// renamed or removed, with its address and never its key or the new name.
func ServersAudit(rec CredRecorder) func(action, url string) error {
	return func(action, url string) error {
		return rec.RecordCred(broker.CredEvent{Action: action, Kind: serverKind, Name: url, Actor: storeActor})
	}
}

// writeServers answers with the whole list, keys included: the page needs them
// to ask the other machines.
func (s *Server) writeServers(w http.ResponseWriter) {
	list, err := s.Servers.List()
	if err != nil {
		log.Printf("servers: list: %v", err) // the page only learns that it is unusable
		list = []servers.Server{}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"servers": list, "corrupt": err != nil, "newer": errors.Is(err, datacompat.ErrNewer)})
}

// writeServersErr answers with a fixed text: a raw error can name the data
// folder, so it goes to the log only.
func writeServersErr(w http.ResponseWriter, err error) {
	log.Printf("servers: %v", err)
	switch {
	case errors.Is(err, servers.ErrRefused):
		writeErrCode(w, http.StatusBadRequest, serversRefusedMsg, "refused")
	case errors.Is(err, servers.ErrDuplicate):
		writeErrCode(w, http.StatusConflict, "That server is already in the list.", "duplicate")
	case errors.Is(err, servers.ErrCap):
		writeErrCode(w, http.StatusConflict, serversCapMsg, "cap")
	case errors.Is(err, servers.ErrNotFound):
		writeErrCode(w, http.StatusNotFound, "That server is not in the list.", "not_found")
	case errors.Is(err, datacompat.ErrNewer):
		// Never "delete it": the file holds a newer CuliBox's data.
		writeErrCode(w, http.StatusConflict, serversNewerMsg, "list_corrupt")
	case errors.Is(err, servers.ErrCorrupt):
		writeErrCode(w, http.StatusConflict, serversCorruptMsg, "list_corrupt")
	default:
		writeErrCode(w, http.StatusInternalServerError, serversFailedMsg, "failed")
	}
}

// handleServers serves /api/servers: GET the list, POST adds one, PATCH gives one
// the person's own name for it, DELETE removes one. All of it is the signed-in browser's: the list holds keys, and an agent
// must not put an address in the person's sidebar.
func (s *Server) handleServers(w http.ResponseWriter, r *http.Request) {
	// A same-origin GET carries no Origin, which browserOnly asks for.
	if r.Method == http.MethodGet {
		if credKindOf(r) != credCookie {
			writeErr(w, http.StatusForbidden, serversBrowserOnlyMsg)
			return
		}
		s.writeServers(w)
		return
	}
	if !browserOnly(w, r, serversBrowserOnlyMsg) {
		return
	}
	var err error
	switch r.Method {
	case http.MethodPost:
		var req struct {
			URL   string `json:"url"`
			Key   string `json:"key"`
			Name  string `json:"name"`
			Color string `json:"color"`
		}
		if !decodeVMBody(w, r, &req) {
			return
		}
		// A key this machine made: the link is its own, under another address.
		if s.StatusKeys != nil {
			if _, own := s.StatusKeys.Verify(req.Key); own {
				writeErrCode(w, http.StatusConflict, "That is this machine.", "self")
				return
			}
		}
		_, err = s.Servers.Add(req.URL, req.Key, req.Name, req.Color)
	case http.MethodPatch:
		var req struct {
			ID    string `json:"id"`
			Label string `json:"label"`
		}
		if !decodeVMBody(w, r, &req) {
			return
		}
		err = s.Servers.Rename(req.ID, req.Label)
	case http.MethodDelete:
		var req struct {
			ID string `json:"id"`
		}
		if !decodeVMBody(w, r, &req) {
			return
		}
		err = s.Servers.Remove(req.ID)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err != nil {
		writeServersErr(w, err)
		return
	}
	s.writeServers(w)
}
