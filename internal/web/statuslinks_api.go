package web

import (
	"log"
	"net"
	"net/http"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/auth"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/servers"
)

// The links that show this machine in the sidebar of another CuliBox. Each is
// one status key (see StatusKeys); the page builds the link from the key and
// this machine's address.

const (
	statusLinksPath       = "/api/status-links"
	statusLinkKind        = "server_link"
	statusLinkMax         = 20
	statusLinkBrowserOnly = "links to this machine need this page's signed-in browser session"
	statusLinksOffMsg     = "status-tokens.json cannot be read, so links to this machine are off. Fix or delete it in CuliBox's data folder, then restart CuliBox."
	statusLinkFailedMsg   = "Could not change the links. The full error is in the CuliBox log."
)

// statusLinkAddress is the address to put in a link when the one the page was
// opened at cannot go in it: loopback, or a name over http. It is the address the
// connection came in on, else the first allowed host another machine can open and
// would take, https for a name (a front door holds the certificate) and http for
// an IP. "" = none.
func (s *Server) statusLinkAddress(r *http.Request) string {
	if u := s.connAddress(r); u != "" {
		return u
	}
	// A name the page itself has over http, and any other name of that port, has no
	// https. A page on https puts its own address in the link and does not ask here.
	at, port, _ := net.SplitHostPort(r.Host)
	if at == "localhost" || net.ParseIP(at).IsLoopback() {
		port = ""
	}
	for _, h := range s.AllowedHosts {
		name, p := h, ""
		if n, q, err := net.SplitHostPort(h); err == nil {
			name, p = n, q
		}
		scheme := "https://"
		if ip := net.ParseIP(strings.Trim(name, "[]")); ip != nil {
			if ip.IsLoopback() {
				continue
			}
			scheme = "http://"
		} else if strings.EqualFold(name, "localhost") || strings.EqualFold(h, r.Host) || port != "" && p == port {
			continue
		}
		if u, err := servers.CleanURL(scheme + h); err == nil {
			return u
		}
	}
	return ""
}

// connAddress is http at the IP this connection came in on, when that is a
// private address (not loopback) and a Host this instance answers to.
func (s *Server) connAddress(r *http.Request) string {
	local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if !ok || local.IP.IsLoopback() {
		return ""
	}
	u, err := servers.CleanURL("http://" + local.String())
	if err != nil || !slices.ContainsFunc(s.AllowedHosts, func(h string) bool { return strings.EqualFold("http://"+h, u) }) {
		return ""
	}
	return u
}

func (s *Server) recordStatusLink(action, id string) error {
	return s.StatusAudit.RecordCred(broker.CredEvent{Action: action, Kind: statusLinkKind, Name: id, Actor: storeActor})
}

func handleStatusLinksOff(w http.ResponseWriter, _ *http.Request) {
	writeErrCode(w, http.StatusConflict, statusLinksOffMsg, "links_unreadable")
}

// handleStatusLinks lists the links (GET) or makes one (POST). The key is in the
// reply of that one POST and nowhere else.
func (s *Server) handleStatusLinks(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// A same-origin GET carries no Origin, which browserOnly asks for.
		if credKindOf(r) != credCookie {
			writeErr(w, http.StatusForbidden, statusLinkBrowserOnly)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"links": s.StatusKeys.List(), "address": s.statusLinkAddress(r)})
	case http.MethodPost:
		if !browserOnly(w, r, statusLinkBrowserOnly) {
			return
		}
		s.statusLinksMu.Lock()
		defer s.statusLinksMu.Unlock()
		if len(s.StatusKeys.List()) >= statusLinkMax {
			writeErrCode(w, http.StatusConflict, "Too many links. Remove one first.", "cap")
			return
		}
		key, info, err := s.StatusKeys.CreateBefore("link", func(i auth.TokenInfo) error {
			return s.recordStatusLink("added", i.ID)
		})
		if err != nil {
			log.Printf("server links: make: %v", err)
			writeErrCode(w, http.StatusInternalServerError, statusLinkFailedMsg, "failed")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"key": key, "info": info})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleStatusLink removes one link (DELETE /api/status-links/{id}). The other
// machine is refused from its next request on, and a login code is dead at once.
func (s *Server) handleStatusLink(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !browserOnly(w, r, statusLinkBrowserOnly) {
		return
	}
	id := strings.TrimPrefix(r.URL.Path, statusLinksPath+"/")
	// The link may have leaked: the sign-in it carries goes first, whatever follows. Another tab may have removed the link already.
	s.loginCode.drop()
	s.statusLinksMu.Lock()
	defer s.statusLinksMu.Unlock()
	if !slices.ContainsFunc(s.StatusKeys.List(), func(i auth.TokenInfo) bool { return i.ID == id }) {
		writeErrCode(w, http.StatusNotFound, "That link is already gone.", "not_found")
		return
	}
	err := s.recordStatusLink("removed", id)
	if err == nil {
		err = s.StatusKeys.Revoke(id)
	}
	if err != nil {
		log.Printf("server links: remove: %v", err)
		writeErrCode(w, http.StatusInternalServerError, statusLinkFailedMsg, "failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
