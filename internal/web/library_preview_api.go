package web

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/session"
)

// profileLibraryRoute splits <profile>/library. A profile name has no "/", so
// it cannot be mistaken for one.
func profileLibraryRoute(p string) (profile string, ok bool) {
	profile, found := strings.CutSuffix(p, "/library")
	return profile, found && profile != "" && !strings.Contains(profile, "/")
}

// libraryLeftOutView is one Library entry a session would leave out. It is
// built field by field from the drop: never the drop itself (its reason text is
// for the session line) and never a url.
type libraryLeftOutView struct {
	Name      string `json:"name"`
	Entry     string `json:"entry"`
	Kind      string `json:"kind"`
	Code      string `json:"code"`
	Host      string `json:"host,omitempty"`
	Port      int    `json:"port,omitempty"`
	Allowable bool   `json:"allowable,omitempty"`
	Provider  string `json:"provider,omitempty"`
	// Reason is sent only for the codes a line cannot word by themselves:
	// bundle.CodeTokenKind (a shipped entry's fixed text, the CLI route),
	// bundle.CodeFolderUnsafe (what is wrong with the folder),
	// bundle.CodeToolShadow (which program another one hides),
	// bundle.CodeToolUnknown (why nothing is known of the tool), and
	// bundle.CodeToolGone and bundle.CodeServerTool (which tool the server runs
	// from), and, of a Host session, bundle.CodeActsAlone (what in the skill does
	// it) and bundle.CodeTurnedOff (where that is said). Every other code is
	// worded by the page.
	Reason string `json:"reason,omitempty"`
	// Plugin is true for a server a plugin brings that was left out when the
	// session was composed (kind stays "mcp", entry is the plugin): it is that
	// plugin's, not a stand-alone pick.
	Plugin bool `json:"plugin,omitempty"`
}

// libraryMCPView is a server that loads: its name and the Library entry it
// comes from. No token name: that view never carries one. Plugin is true for a
// server a plugin brings, whose entry is then the plugin's name: it is that
// plugin's, not a stand-alone entry the project picked.
type libraryMCPView struct {
	Name   string `json:"name"`
	Entry  string `json:"entry"`
	Plugin bool   `json:"plugin,omitempty"`
}

// libraryRemoteView is a loaded entry that CuliBox reaches for the box with a
// token: its name and the host, never the address or the token's name.
type libraryRemoteView struct {
	Name string `json:"name"`
	Host string `json:"host"`
}

// previewFolderView is a folder of programs that loads: its entry and the names
// of its programs as they are on disk, never its path.
type previewFolderView struct {
	Name     string   `json:"name"`
	Programs []string `json:"programs"`
}

// previewToolView is a tool of the tool store that loads: its entry and the names
// of its programs, never where it is on this machine.
type previewToolView struct {
	Name     string   `json:"name"`
	Programs []string `json:"programs"`
}

// libraryPreviewView is the reply of GET /api/profiles/{name}/library. Remote
// is sent only when an entry that needs a token loads, so a reply without one
// reads as it always did.
type libraryPreviewView struct {
	MCP    []libraryMCPView `json:"mcp"`
	Skills []string         `json:"skills"`
	// SkillCalls is what to type for each skill, by its name; a Host session's
	// answer only.
	SkillCalls map[string]string `json:"skill_calls,omitempty"`
	// Plugins are the plugins that load, sent only when one does.
	Plugins []string `json:"plugins,omitempty"`
	// Folders are the folders of programs that load, sent only when one does.
	Folders []previewFolderView `json:"folders,omitempty"`
	// Tools are the tools that load, sent only when one does.
	Tools   []previewToolView    `json:"tools,omitempty"`
	LeftOut []libraryLeftOutView `json:"left_out"`
	Remote  []libraryRemoteView  `json:"remote,omitempty"`
	// NotCarried is sent only for an account named in the Library's record
	// of what boxes no longer get from this machine, whatever the project
	// picks (Library slice 2).
	NotCarried *libraryNotCarriedView `json:"not_carried,omitempty"`
}

// libraryNotCarriedView is, per kind, how many of the user's own items an
// account's boxes no longer get and that can still be added from this
// machine, and (the *_blocked members, RW1) how many of them "Add from this
// machine" lists with a reason they cannot be added, or does not list
// because their whole folder is refused (RW7: the skills folder). Counts
// only, never a name.
type libraryNotCarriedView struct {
	Skills         int `json:"skills"`
	MCP            int `json:"mcp"`
	Plugins        int `json:"plugins"`
	SkillsBlocked  int `json:"skills_blocked"`
	MCPBlocked     int `json:"mcp_blocked"`
	PluginsBlocked int `json:"plugins_blocked"`
}

// handleProfileLibrary is GET /api/profiles/{name}/library?account=<account>:
// what a session of the saved project would do with its Library entries, in a box
// or, with ?tier=host, on Host (where only skills load, and not_carried, which is
// about boxes, is not sent). In a box:
// the servers and skills that load, and the coded reasons for those left out
// (design section 6.3), and for an account named in the Library's record, the
// counts of the user's own items its boxes no longer get (not_carried). It
// answers what a Box start of the project would do,
// the same question as the MCP left-out preview, and never probes or writes.
// Empty lists when no previewer is wired. The account defaults to the
// project's own. An error never echoes its text. Same auth and CSRF guard as
// every profile route.
func (s *Server) handleProfileLibrary(w http.ResponseWriter, r *http.Request, profile string) {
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
	host := false
	switch r.URL.Query().Get("tier") {
	case "", config.RuntimeBox:
	case config.RuntimeHost:
		host = true
	default:
		writeErr(w, http.StatusBadRequest, "unknown tier")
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
	var pv session.LibraryPreview
	if host {
		if s.LibraryHostPreview != nil {
			pv = s.LibraryHostPreview(acct, p)
		}
		writeJSON(w, http.StatusOK, newLibraryPreviewView(pv))
		return
	}
	if s.LibraryPreview != nil {
		if pv, err = s.LibraryPreview(profile, acct, p); err != nil {
			writeErr(w, http.StatusInternalServerError, "could not read the library")
			return
		}
	}
	view := newLibraryPreviewView(pv)
	if s.LibraryNotCarried != nil {
		if c, ok := s.LibraryNotCarried(acct.Name); ok {
			view.NotCarried = &libraryNotCarriedView{Skills: c.Skills, MCP: c.MCP, Plugins: c.Plugins,
				SkillsBlocked: c.SkillsBlocked, MCPBlocked: c.MCPBlocked, PluginsBlocked: c.PluginsBlocked}
		}
	}
	writeJSON(w, http.StatusOK, view)
}

func newLibraryPreviewView(pv session.LibraryPreview) libraryPreviewView {
	out := libraryPreviewView{MCP: []libraryMCPView{}, Skills: []string{}, LeftOut: []libraryLeftOutView{}, SkillCalls: pv.SkillCalls}
	for _, m := range pv.MCP {
		out.MCP = append(out.MCP, libraryMCPView{Name: m.Name, Entry: m.Entry, Plugin: m.Plugin})
	}
	out.Skills = append(out.Skills, pv.Skills...)
	out.Plugins = append(out.Plugins, pv.Plugins...)
	for _, f := range pv.Folders {
		out.Folders = append(out.Folders, previewFolderView{Name: f.Name, Programs: append([]string{}, f.Programs...)})
	}
	for _, t := range pv.Tools {
		out.Tools = append(out.Tools, previewToolView{Name: t.Name, Programs: append([]string{}, t.Programs...)})
	}
	for _, g := range pv.Remote {
		out.Remote = append(out.Remote, libraryRemoteView{Name: g.Name, Host: g.Host})
	}
	for _, d := range pv.LeftOut {
		if d.Code == "" {
			continue
		}
		v := libraryLeftOutView{Name: d.Name, Entry: d.Entry, Kind: d.Kind, Code: d.Code,
			Host: d.Host, Port: d.Port, Allowable: d.Allowable, Provider: d.Provider,
			Plugin: d.Kind == "mcp" && pv.OwnsServer(d.Name, d.Entry)}
		if slices.Contains([]string{bundle.CodeTokenKind, bundle.CodeFolderUnsafe, bundle.CodeToolShadow, bundle.CodeToolUnknown, bundle.CodeToolGone, bundle.CodeServerTool, bundle.CodeActsAlone, bundle.CodeTurnedOff}, d.Code) {
			v.Reason = d.Reason
		}
		out.LeftOut = append(out.LeftOut, v)
	}
	return out
}
