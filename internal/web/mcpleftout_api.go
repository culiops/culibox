package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/session"
)

// mcpLeftOutRoute splits <profile>/mcp-left-out. A profile name has no "/", so
// it cannot be mistaken for one.
func mcpLeftOutRoute(p string) (profile string, ok bool) {
	profile, found := strings.CutSuffix(p, "/mcp-left-out")
	return profile, found && profile != "" && !strings.Contains(profile, "/")
}

// mcpLeftOutView is one remote MCP server a box would leave out. It is built
// field by field from the drop: never the drop itself (its reason text is for
// the session line) and never a url, which can carry a token in its path or
// query.
type mcpLeftOutView struct {
	Name      string `json:"name"`
	Host      string `json:"host"`
	Port      int    `json:"port,omitempty"`
	Code      string `json:"code"`
	Allowable bool   `json:"allowable"`
}

// handleMCPLeftOut is GET /api/profiles/{name}/mcp-left-out?account=<account>:
// the remote MCP servers a box session of the saved project would leave out
// because the box cannot reach them (#409), as {name, host, port, code,
// allowable}. [] when nothing would be left out, and for a project that is
// unbound, or has no previewer wired. It answers what a Box start of the project
// would leave out; the saved runtime is not read, because New session picks the
// tier per run and the caller asks only when the Box card is picked. The account
// defaults to the project's own. An error never echoes its text: it can hold host paths or
// MCP config content. Same auth and CSRF guard as every profile route.
func (s *Server) handleMCPLeftOut(w http.ResponseWriter, r *http.Request, profile string) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	p, ok := s.Profiles.Get(profile)
	if !ok {
		writeErr(w, http.StatusNotFound, "no such profile")
		return
	}
	out := []mcpLeftOutView{}
	if s.MCPPreview == nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	name := r.URL.Query().Get("account")
	if name == "" {
		name = p.Account
	}
	acct, err := s.Profiles.resolveAccount(name)
	if errors.Is(err, account.ErrUnknown) {
		writeErr(w, http.StatusBadRequest, "unknown account")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not resolve the account")
		return
	}
	drops, err := session.PreviewMCPLeftOut(s.MCPPreview, p.Bin, acct, s.Profiles.DraftBindings(p))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the MCP configuration")
		return
	}
	for _, d := range drops {
		if d.Kind != "mcp" || d.Code == "" {
			continue
		}
		out = append(out, mcpLeftOutView{Name: d.Name, Host: d.Host, Port: d.Port, Code: d.Code, Allowable: d.Allowable})
	}
	writeJSON(w, http.StatusOK, out)
}
