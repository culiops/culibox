package web

import (
	"net/http"
	"regexp"

	"github.com/culiops/culibox/internal/session"
)

// serverStatusPath is what another CuliBox's page asks: how many agents here
// work, wait for a person or have finished. It is the one route with CORS
// headers. The key is the gate, not the origin, so any page may ask, and no
// credentials (cookies) are ever allowed.
const serverStatusPath = "/api/server-status"

// serverCounts is all another machine learns about the sessions here.
type serverCounts struct{ Working, Waiting, Finished int }

// countAgents counts the live agent sessions by what the session list already
// says of each. A shell, a session under another one and an ended one are not
// counted, nor is an agent that had no turn yet. static/serversmodel.js has the
// same rule for this page's own row; testdata/server-counts.json pins both.
func countAgents(list []session.Info) serverCounts {
	var c serverCounts
	for _, in := range list {
		if in.Exited || in.ShellPrompt || in.ParentID != "" {
			continue
		}
		switch in.Attention {
		case "block":
			c.Waiting++
		case "done":
			c.Finished++
		case "background":
			c.Working++
		case "":
			if in.Activity == "working" {
				c.Working++
			}
		}
	}
	return c
}

var hexColorRe = regexp.MustCompile(`\A#[0-9a-fA-F]{6}\z`)

// serverStatus is the whole answer. Nothing else belongs in it: no session name,
// path, project, version or account.
type serverStatus struct {
	V        int    `json:"v"`
	Name     string `json:"name"`
	Color    string `json:"color"`
	Working  int    `json:"working"`
	Waiting  int    `json:"waiting"`
	Finished int    `json:"finished"`
}

// handleServerStatus serves /api/server-status, outside authGuard. It takes a
// status key as the bearer and nothing else: a cookie or an access token is 401.
// It does not mark the sessions as seen, since nobody is looking at this page.
func (s *Server) handleServerStatus(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	// Also on the refusals, or the asking page cannot tell "link removed" from
	// "no answer".
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodOptions:
		h.Set("Access-Control-Allow-Methods", "GET")
		h.Set("Access-Control-Allow-Headers", "Authorization")
		h.Set("Access-Control-Max-Age", "600")
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodGet:
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	key, ok := bearerToken(r)
	if ok {
		_, ok = s.StatusKeys.Verify(key)
	}
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	out := serverStatus{V: 1, Name: s.EnvLabel}
	if out.Name == "" {
		out.Name = s.HostName
	}
	if hexColorRe.MatchString(s.EnvColor) {
		out.Color = s.EnvColor
	}
	c := countAgents(s.API.Sessions.List())
	out.Working, out.Waiting, out.Finished = c.Working, c.Waiting, c.Finished
	writeJSON(w, http.StatusOK, out)
}
