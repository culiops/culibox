package web

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/credtemplates"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/toolstore"
)

// LibraryToolService is the tool side of the Library: the check of a download
// while it runs, and the install, the removal and the log of a tool. A
// *library.Service with a tool store is one.
type LibraryToolService interface {
	CheckState(id string) (library.CheckResult, error)
	CancelCheck(id string) error
	RunningCheck() (library.RunningCheck, bool)
	InstallTool(name, actor string) error
	CancelTool(name string) error
	UninstallTool(name, actor string) error
	// RemoveTool removes an added tool. before runs once the tool is claimed and its
	// install has stopped; its error comes back and nothing is removed.
	RemoveTool(name, actor string, before func() error) error
	ToolLog(name string) ([]string, error)
	// AddToolMCP adds an MCP server that runs a program of an added tool.
	AddToolMCP(tool string, p library.ToolMCPPick, actor string) (library.Entry, error)
	ToolStates() map[string]library.ToolState
}

// libToolNoLogMsg is for a tool nobody installed yet. Draft words.
const libToolNoLogMsg = "There is no log of this tool yet."

// LibraryToolAudit adapts a credential-audit recorder to the tool store's
// audit: kind "library", the name as "tool/<name>" (a check has no entry yet, so
// "tool"), and the version's folder, the processor and the code of a failure as
// the detail. An address or a fingerprint is never in it.
func LibraryToolAudit(rec CredRecorder) toolstore.AuditFunc {
	return func(e toolstore.AuditEvent) error {
		name := string(library.KindTool)
		if e.Entry != "" {
			name += "/" + e.Entry
		}
		detail := slices.DeleteFunc([]string{e.Vid, string(e.Arch), e.Code}, func(s string) bool { return s == "" })
		return rec.RecordCred(broker.CredEvent{Action: e.Action, Kind: libraryKind, Name: name, Actor: e.Actor,
			Detail: strings.Join(detail, " · ")})
	}
}

// libraryToolsInto adds what the tool store knows to the reply of GET
// /api/library: how each tool stands, and the check of a download that runs or
// waits to be added, so a page that was loaded again finds it.
func (s *Server) libraryToolsInto(out map[string]any, rows []libraryEntryView) {
	if s.LibraryTools == nil {
		return
	}
	states := s.LibraryTools.ToolStates()
	for _, r := range rows {
		if st, ok := states[r.Name]; ok && r.Tool != nil {
			r.Tool.State, r.Tool.FailedCode, r.Tool.FailedText, r.Tool.Installed = st.State, st.FailedCode, st.FailedText, st.Installed
			r.Tool.NotShared = st.NotShared
		}
	}
	if c, ok := s.LibraryTools.RunningCheck(); ok {
		out["checking"] = c
	}
}

// handleLibraryTool serves check/{id} and entries/tool/{name}/install, uninstall,
// cancel, log and mcp. It reports false for any other path, and for every path without
// a tool store.
func (s *Server) handleLibraryTool(w http.ResponseWriter, r *http.Request, seg []string) bool {
	if s.LibraryTools == nil {
		return false
	}
	if len(seg) == 2 && seg[0] == "check" && seg[1] != "" {
		s.handleLibraryCheckState(w, r, seg[1])
		return true
	}
	if len(seg) != 4 || seg[0] != "entries" || seg[1] != string(library.KindTool) || !libraryEntryRef(seg[1], seg[2]) {
		return false
	}
	var act func(name string) error
	switch seg[3] {
	case "install":
		act = func(n string) error { return s.LibraryTools.InstallTool(n, storeActor) }
	case "uninstall":
		act = func(n string) error { return s.LibraryTools.UninstallTool(n, storeActor) }
	case "cancel":
		act = s.LibraryTools.CancelTool
	case "log":
		s.handleLibraryToolLog(w, r, seg[2])
		return true
	case "mcp":
		s.handleLibraryToolMCP(w, r, seg[2])
		return true
	default:
		return false
	}
	if r.Method != http.MethodPost {
		libraryNotAllowed(w, "POST")
		return true
	}
	if !browserOnly(w, r, libBrowserOnlyMsg) {
		return true
	}
	if err := act(seg[2]); err != nil {
		writeLibraryErr(w, seg[3]+" tool", err, nil)
		return true
	}
	// An install goes on after this answer; the list says how it stands.
	w.WriteHeader(http.StatusNoContent)
	return true
}

// handleLibraryToolMCP makes an MCP server of a program of the tool. The body names
// the tool again, as a check that the page and the address mean the same one.
func (s *Server) handleLibraryToolMCP(w http.ResponseWriter, r *http.Request, tool string) {
	if r.Method != http.MethodPost {
		libraryNotAllowed(w, "POST")
		return
	}
	if !browserOnly(w, r, libBrowserOnlyMsg) {
		return
	}
	var req struct {
		Tool     string   `json:"tool"`
		Name     string   `json:"name"`
		Command  string   `json:"command"`
		Args     []string `json:"args"`
		Provider string   `json:"provider"`
	}
	if !decodeBodyMax(w, r, &req, libraryBodyMax) {
		return
	}
	if req.Tool != tool {
		writeErr(w, http.StatusBadRequest, "the body names another tool")
		return
	}
	p := library.ToolMCPPick{Name: strings.TrimSpace(req.Name), Command: req.Command, Args: req.Args, Provider: req.Provider}
	if p.Provider != "" {
		if p.ProviderLabel = tokenProviderLabel(p.Provider); p.ProviderLabel == "" {
			writeLibraryErr(w, "tool mcp", &library.Refusal{Code: "bad_provider", Text: library.ToolMCPProviderText}, nil)
			return
		}
	}
	e, err := s.LibraryTools.AddToolMCP(tool, p, storeActor)
	if err != nil {
		writeLibraryErr(w, "tool mcp", err, nil)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"added": libraryAdded([]library.Entry{e})})
}

// tokenProviderLabel is the name of a provider that Credentials has a token form
// for, "" for any other. "other" is a form for whatever the user names there, not a
// provider.
func tokenProviderLabel(provider string) string {
	for _, t := range credtemplates.All() {
		if t.Provider == provider && provider != "other" {
			if t.Group == "github" {
				return "GitHub" // the form's own label names the kind of token
			}
			return t.Label
		}
	}
	return ""
}

// handleLibraryCheckState: GET is how the check of a download stands, DELETE
// stops or forgets it. A refused download is still a 200: the check is what was
// asked for.
func (s *Server) handleLibraryCheckState(w http.ResponseWriter, r *http.Request, id string) {
	switch r.Method {
	case http.MethodGet:
		if !libraryPageGet(w, r) {
			return
		}
		res, err := s.LibraryTools.CheckState(id)
		if err != nil {
			writeLibraryErr(w, "check state", err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, res)
	case http.MethodDelete:
		if !browserOnly(w, r, libBrowserOnlyMsg) {
			return
		}
		if err := s.LibraryTools.CancelCheck(id); err != nil {
			writeLibraryErr(w, "cancel check", err, nil)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		libraryNotAllowed(w, "GET, DELETE")
	}
}

func (s *Server) handleLibraryToolLog(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodGet {
		libraryNotAllowed(w, "GET")
		return
	}
	if !libraryPageGet(w, r) {
		return
	}
	lines, err := s.LibraryTools.ToolLog(name)
	if errors.Is(err, library.ErrNotFound) {
		writeErrCode(w, http.StatusNotFound, libToolNoLogMsg, "not_found")
		return
	}
	if err != nil {
		writeLibraryErr(w, "tool log", err, nil)
		return
	}
	text := strings.Join(lines, "\n")
	if text != "" {
		text += "\n"
	}
	writeLibraryText(w, []byte(text))
}

// libraryPageGet allows a GET only to the page's own browser session: a browser
// sends no Origin on it, so browserOnly does not fit (handleLibraryStagedFile).
func libraryPageGet(w http.ResponseWriter, r *http.Request) bool {
	if credKindOf(r) != credCookie || !sameOrigin(r) {
		writeErr(w, http.StatusForbidden, libBrowserOnlyMsg)
		return false
	}
	return true
}
