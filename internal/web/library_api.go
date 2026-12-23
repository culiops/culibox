package web

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/credtemplates"
	"github.com/culiops/culibox/internal/library"
)

// LibraryService is the Library as the web layer sees it. The wiring in
// cmd/culibox puts a *library.Store (List) and a *library.Service (Check, Add,
// Remove, File, StagedFile) behind it.
type LibraryService interface {
	List() []library.Entry
	// LoadErr is why the store refuses writes (library.ErrNewerFile or
	// library.ErrCorrupt), or nil. It never changes anything.
	LoadErr() error
	Check(ctx context.Context, r library.CheckRequest) (library.CheckResult, error)
	Add(ctx context.Context, checkID string, p library.AddPick, actor string) ([]library.Entry, error)
	Remove(k library.Kind, name, actor string) error
	File(k library.Kind, name, rel string) ([]byte, error)
	StagedFile(ctx context.Context, checkID, rel string) ([]byte, error)
}

const (
	libBrowserOnlyMsg = "changing the library needs this page's signed-in browser session"

	// Words of the errors this file writes besides a refusal's own text. Each
	// is one constant so the founder can change it in one place.
	libFailedMsg       = "Could not do that. The full error is in the CuliBox log."
	libExpiredMsg      = "This check has expired. Check the address again."
	libBadPathMsg      = "That file cannot be shown."
	libFileTooBigMsg   = "This file is too large to show here."
	libShippedMsg      = "This comes with CuliBox and cannot be removed."
	libNotFoundMsg     = "That is not in the library."
	libNewerFileMsg    = "library.json was written by a newer CuliBox. Update CuliBox to change the library."
	libDamagedFileMsg  = "The library file is damaged, so the library cannot be changed. Fix or delete library.json in CuliBox's data folder."
	libInConfigOneFmt  = "%s is set in config.json and uses this. Remove it there first."
	libInConfigManyFmt = "%s are set in config.json and use this. Remove it there first."
	// libNotSavedFmt takes the project's name. Draft words; no text of the
	// failed save is in it (that goes to the log).
	libNotSavedFmt = "CuliBox could not turn this off in %s. Open that project, fix what it shows and save it, then remove this again."
	// libChangedFmt takes the project's name (code project_changed). Draft words.
	libChangedFmt = "%s changed while CuliBox was turning this off. Try again."

	// libraryCheckTimeout bounds one POST /api/library/check: the probe and the
	// fetch inside it are each bounded too, this is the whole request.
	libraryCheckTimeout = 90 * time.Second
	// libraryBodyMax is the cap of a request body (the same 64 KiB the profile
	// API takes).
	libraryBodyMax = 64 << 10
	// libraryViewTimeout bounds the view of a checked file: a folder of programs
	// is read where it is, which can be a network disk that hangs.
	libraryViewTimeout = 10 * time.Second
	// libraryCountWait is how long the list waits for the program counts of all
	// its folders. A local folder answers in milliseconds; one on a network disk
	// that hangs must not hold up the page.
	libraryCountWait = 2 * time.Second

	libraryKind = "library"
)

// libraryMaxDetail is the audit's bound on a detail (broker's maxCredDetail).
const libraryMaxDetail = 200

// LibraryAudit adapts a credential-audit recorder to the AuditFunc the Library
// store calls before every add and remove: kind "library", the name as
// "<kind>/<name>", and "<source> @ <version>" as the detail. The source is the
// repository (without "https://") and the skill's path, or the host of an MCP
// server's address; the version the short commit (and the tag), or "live
// service". A tool's is the host it is downloaded from and its exact version.
// The detail is cut to fit 200 bytes at the source, never the version.
// The detail of a folder is its path alone, with what does not print written out
// (library.ShownPath): it has no version.
// An update, a go back or a closed "What is new" (slice 1c) has
// libraryUpdateDetail's detail instead.
func LibraryAudit(rec CredRecorder) library.AuditFunc {
	return func(action string, e library.Entry, actor string) error {
		detail := libraryAuditSource(e)
		if action == "updated" || action == "went_back" || action == "declined" {
			detail = libraryUpdateDetail(e)
		}
		return rec.RecordCred(broker.CredEvent{Action: action, Kind: libraryKind,
			Name: string(e.Kind) + "/" + e.Name, Actor: actor, Detail: detail})
	}
}

func libraryAuditSource(e library.Entry) string {
	var src, ver string
	switch e.Source.Type {
	case library.SourceFolder:
		return library.ShownPath(e.Source.Path, libraryMaxDetail)
	case "git":
		src = strings.TrimPrefix(e.Source.Repo, "https://")
		if e.Source.Path != "" {
			src += " " + e.Source.Path
		}
		if c := e.Version.Commit; c != "" {
			ver = c[:min(len(c), 7)]
		}
		if e.Version.Tag != "" {
			ver += " (" + e.Version.Tag + ")"
		}
	case library.SourceHost:
		// A skill or plugin copied from this machine: its "~/..." path and the
		// short content digest.
		src = library.HostWhere + " " + e.Source.Path
		if c := e.Version.Commit; c != "" {
			ver = c[:min(len(c), 7)]
		}
	case library.SourceRelease:
		// A tool: the site it is downloaded from and the version it pins.
		if t := e.Tool; t != nil && len(t.Files) > 0 {
			src, ver = libraryURLHost(t.Files[0].URL), t.Version
		}
	case library.SourceTool:
		// An MCP server that runs from a tool has no version of its own.
		return string(library.KindTool) + "/" + e.Source.Tool + " " + e.Source.Command
	default:
		src = libraryURLHost(e.Source.URL)
		if e.FromHost {
			// An MCP server copied from this machine is an ordinary url entry;
			// only its audit row says where it came from.
			src = library.HostWhere + " " + src
		}
		ver = "live service"
	}
	if ver == "" {
		ver = "live service"
	}
	if e.Needs.Auth == library.AuthBearer && e.Needs.Token != "" {
		// The token's name only, never its value.
		ver += " · token " + e.Needs.Token
	}
	tail := " @ " + ver
	room := max(libraryMaxDetail-len(tail), 0)
	if len(src) > room {
		src = src[:room]
		for !utf8.ValidString(src) {
			src = src[:len(src)-1]
		}
	}
	return src + tail
}

// libraryURLHost is the host of an address ("" when it is not one).
func libraryURLHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// Views of the entries on the wire (the API contract in the plan).
type libraryEntryView struct {
	Name          string             `json:"name"`
	Kind          library.Kind       `json:"kind"`
	Origin        string             `json:"origin"`
	Description   string             `json:"description,omitempty"`
	Source        librarySourceView  `json:"source"`
	Version       libraryVersionView `json:"version"`
	Provider      string             `json:"provider,omitempty"`
	ProviderLabel string             `json:"provider_label,omitempty"`
	Auth          string             `json:"auth,omitempty"`
	Token         string             `json:"token,omitempty"`
	// LeaveOut: the token kinds this entry does not work with, each with the
	// words that say why (#460). The page leaves such tokens out of its choice.
	LeaveOut []library.KindLeaveOut `json:"leave_out,omitempty"`
	EveryBox bool                   `json:"every_box,omitempty"`
	Scripts  int                    `json:"scripts"`
	Extra    []string               `json:"extra"`
	OnIn     []string               `json:"on_in"`
	// TokenForm is the form that makes this entry's token, the same shape as a
	// Credentials tile. Present only when the entry has a token recipe.
	TokenForm *credtemplates.Template `json:"token_form,omitempty"`
	// Slice 1c (library_update_api.go fills them; only with Server.LibraryUpdates).
	Previous *libraryVersionView `json:"previous,omitempty"`
	Update   *libraryUpdateView  `json:"update,omitempty"`
	// Slice 2: a plugin entry's parts. Absent for every other kind.
	Plugin *libraryPluginView `json:"plugin,omitempty"`
	// What a tool entry pins. Absent for every other kind.
	Tool *libraryToolView `json:"tool,omitempty"`
	// A folder entry's folder and how many programs are in it now. Absent for
	// every other kind.
	Path     string             `json:"path,omitempty"`
	Programs *libraryFolderSize `json:"programs,omitempty"`
}

// libraryToolRecent is how young a release is flagged on its tool's row.
const libraryToolRecent = library.ToolRecent

// libraryToolView is what a tool entry pins, and how it stands on this
// computer. Installer is how it is installed (the source type) and Host the
// site it is downloaded from.
type libraryToolView struct {
	Version   string   `json:"version"`
	Installer string   `json:"installer"`
	Host      string   `json:"host"`
	Programs  []string `json:"programs"`
	Hosts     []string `json:"hosts"`
	Notice    string   `json:"notice,omitempty"`
	Published string   `json:"published,omitempty"` // RFC 3339; absent: unknown
	Recent    bool     `json:"recent"`              // published less than libraryToolRecent ago
	// For this computer's processor: "not_installed", "installing", "ready",
	// "failed", "no_arch" or "unknown", why it failed or is not known, and the
	// version that is installed, which can be older than Version. Absent without a
	// tool store.
	State      string `json:"state,omitempty"`
	FailedCode string `json:"failed_code,omitempty"`
	FailedText string `json:"failed_text,omitempty"`
	Installed  string `json:"installed,omitempty"`
	// NotShared: it is ready, and on this Mac no box gets it before the box VM has
	// restarted.
	NotShared bool `json:"not_shared,omitempty"`
}

func libraryToolInfo(e library.Entry) *libraryToolView {
	t := e.Tool
	v := &libraryToolView{Version: t.Version, Installer: e.Source.Type, Programs: []string{}, Hosts: append([]string{}, t.Hosts...),
		Notice: t.Notice, Published: libraryTime(t.Published), Recent: !t.Published.IsZero() && time.Since(t.Published) < libraryToolRecent}
	if len(t.Files) > 0 {
		v.Host = libraryURLHost(t.Files[0].URL)
	}
	for _, p := range t.Programs {
		v.Programs = append(v.Programs, p.Name)
	}
	return v
}

// libraryFolderSize is a folder's count of programs, -1 when the folder is gone.
// It is sent as null when it is not known: the folder did not answer in time or
// cannot be read, and the page then says nothing of it.
type libraryFolderSize struct{ n *int }

func (z libraryFolderSize) MarshalJSON() ([]byte, error) { return json.Marshal(z.n) }

// libraryPluginView is what a plugin entry holds, as the list shows it. The
// counts and the hook events are for a row; a plugin's server is named here and
// again, once a session loads it, as an mcp row of the project preview whose
// entry is the plugin.
type libraryPluginView struct {
	Skills   int                    `json:"skills"`
	Commands int                    `json:"commands"`
	Agents   int                    `json:"agents"`
	Hooks    []string               `json:"hooks"`
	Approves bool                   `json:"approves"`
	MCP      []libraryPluginServer  `json:"mcp"`
	LSP      int                    `json:"lsp"`
	Programs []libraryPluginProgram `json:"programs"`
	Runs     bool                   `json:"runs"`
	// Manifest: the plugin has a .claude-plugin/plugin.json (the file is optional); the page offers View only then.
	Manifest bool `json:"manifest"`
}

type libraryPluginServer struct {
	Name    string `json:"name"`
	Host    string `json:"host,omitempty"`
	LeftOut string `json:"left_out,omitempty"`
}

type libraryPluginProgram struct {
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Command string `json:"command,omitempty"`
}

// libraryPluginInfo is the plugin of an entry's inventory, nil for an entry
// that holds none. Extra of the entry is the manifest's other settings plus
// every part's header keys, de-duplicated and sorted.
func libraryPluginInfo(inv *library.Inventory) (*libraryPluginView, []string) {
	parts := inv.Plugin
	if parts == nil {
		return nil, nil
	}
	v := &libraryPluginView{Skills: len(parts.Skills), Commands: len(parts.Commands), Agents: len(parts.Agents),
		Hooks: []string{}, Approves: library.Approves(inv), MCP: []libraryPluginServer{}, LSP: len(parts.LSP),
		Programs: []libraryPluginProgram{}, Runs: parts.Runs(*inv), Manifest: inv.HasPluginManifest()}
	for _, h := range parts.Hooks {
		v.Hooks = append(v.Hooks, h.Event)
	}
	// One name per event: a row names what kinds of hooks run, not how many.
	slices.Sort(v.Hooks)
	v.Hooks = slices.Compact(v.Hooks)
	for _, m := range parts.MCP {
		v.MCP = append(v.MCP, libraryPluginServer{Name: m.Name, Host: m.Host, LeftOut: m.LeftOut})
	}
	for _, g := range parts.Programs {
		v.Programs = append(v.Programs, libraryPluginProgram{Kind: g.Kind, Path: g.Path, Command: g.Command})
	}
	extra := slices.Clone(parts.Other)
	for _, recs := range [][]library.PartRec{parts.Skills, parts.Commands, parts.Agents} {
		for _, r := range recs {
			extra = append(extra, r.Extra...)
		}
	}
	slices.Sort(extra)
	return v, slices.Compact(extra)
}

type librarySourceView struct {
	Type    string           `json:"type"`
	Repo    string           `json:"repo,omitempty"`
	Path    string           `json:"path,omitempty"`
	URL     string           `json:"url,omitempty"`
	Host    string           `json:"host,omitempty"`
	Follows *library.Follows `json:"follows,omitempty"`
	// Tool and Command are only of an MCP server that runs from a tool.
	Tool    string `json:"tool,omitempty"`
	Command string `json:"command,omitempty"`
}

// libraryVersionView always marshals as an object, "{}" for an entry with no
// version (an added MCP server): the stored Version drops out when empty.
type libraryVersionView struct {
	Label  string `json:"label,omitempty"`
	Commit string `json:"commit,omitempty"`
	Tag    string `json:"tag,omitempty"`
	// Slice 1c: RFC 3339, from library_update_api.go (a git skill with the
	// update service only).
	Seen  string `json:"seen,omitempty"`
	Since string `json:"since,omitempty"`
}

func libraryView(e library.Entry, onIn []string) libraryEntryView {
	v := libraryEntryView{Name: e.Name, Kind: e.Kind, Origin: e.Origin, Description: e.Description,
		Source:   librarySourceView{Type: e.Source.Type, Repo: e.Source.Repo, Path: e.Source.Path, URL: e.Source.URL, Follows: e.Source.Follows, Tool: e.Source.Tool},
		Version:  libraryVersionView{Label: e.Version.Label, Commit: e.Version.Commit, Tag: e.Version.Tag},
		Provider: e.Needs.Provider, ProviderLabel: e.Needs.ProviderLabel, Auth: e.Needs.Auth, Token: e.Needs.Token, LeaveOut: e.Needs.LeaveOut, EveryBox: e.EveryBox,
		Extra: []string{}, OnIn: []string{}}
	if r := e.Needs.Recipe; r != nil && e.Needs.Provider != "" {
		f := credtemplates.RecipeForm(*r, credtemplates.TileID(e.Name, e.Needs.Provider), e.Needs.Provider, e.Needs.ProviderLabel)
		v.TokenForm = &f
	}
	if e.Source.URL != "" {
		v.Source.Host = libraryURLHost(e.Source.URL)
	}
	if e.Source.Type == library.SourceTool {
		v.Source.Command = e.Source.Command
	}
	if e.Source.Type == library.SourceHost {
		// When this copy was made (the row's Version cell shows it): a copy is
		// pinned by its content and never updates, so this is the only date.
		v.Version.Seen = libraryTime(e.SeenOf(e.Version))
	}
	if inv := e.Version.Inventory; inv != nil {
		v.Scripts = len(inv.Scripts)
		v.Extra = append(v.Extra, inv.Extra...)
		if p, extra := libraryPluginInfo(inv); p != nil {
			v.Plugin = p
			v.Extra = append(v.Extra, extra...)
			slices.Sort(v.Extra)
			v.Extra = slices.Compact(v.Extra)
		}
	}
	if e.Tool != nil {
		v.Tool = libraryToolInfo(e)
	}
	v.OnIn = append(v.OnIn, onIn...)
	return v
}

// libraryFolderView is libraryView of a folder entry. counts is by path.
func libraryFolderView(e library.Entry, onIn []string, counts map[string]int) libraryEntryView {
	v := libraryView(e, onIn)
	v.Path, v.Programs = e.Source.Path, &libraryFolderSize{}
	if n, ok := counts[e.Source.Path]; ok {
		v.Programs.n = &n
	}
	return v
}

// libraryListView is the reply of GET /api/library.
func (s *Server) libraryListView() map[string]any {
	var on map[string][]string
	if s.Profiles != nil {
		on = s.Profiles.LibraryOn()
	}
	// An app is never a pick: where it is on is its instances (task F2).
	appsOn := s.Apps.onIn()
	entries := s.Library.List()
	var folders []string
	for _, e := range entries {
		if e.Kind == library.KindFolder {
			folders = append(folders, e.Source.Path)
		}
	}
	counts := s.folderCounts.Count(folders, libraryCountWait)
	rows := make([]libraryEntryView, 0, len(entries))
	for _, e := range entries {
		k := string(e.Kind) + "/" + e.Name
		if e.Kind == library.KindApp {
			rows = append(rows, libraryView(e, appsOn[k]))
			continue
		}
		if e.Kind == library.KindFolder {
			rows = append(rows, libraryFolderView(e, on[k], counts))
			continue
		}
		rows = append(rows, libraryView(e, on[k]))
	}
	out := map[string]any{"entries": rows}
	if s.LibraryUpdates != nil {
		out["updates"] = libraryUpdateRows(rows, entries, s.LibraryUpdates)
	}
	// from_host: "Add from this machine" is wired, so the page draws its button (its routes answer 404 otherwise).
	if s.LibraryFromHost != nil {
		out["from_host"] = true
	}
	s.libraryToolsInto(out, rows)
	return out
}

// libraryRoute splits the path after /api/library/ into its segments.
func libraryRoute(path string) []string {
	rest := strings.TrimPrefix(path, "/api/library/")
	if rest == "" {
		return nil
	}
	return strings.Split(rest, "/")
}

func libraryNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
}

// handleLibrary serves GET /api/library.
func (s *Server) handleLibrary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		libraryNotAllowed(w, "GET")
		return
	}
	writeJSON(w, http.StatusOK, s.libraryListView())
}

// handleLibrarySub serves everything below /api/library/.
func (s *Server) handleLibrarySub(w http.ResponseWriter, r *http.Request) {
	seg := libraryRoute(r.URL.Path)
	switch {
	case len(seg) == 1 && seg[0] == "check":
		s.handleLibraryCheck(w, r)
	case len(seg) == 1 && seg[0] == "add":
		s.handleLibraryAdd(w, r)
	case len(seg) == 1 && seg[0] == "host" && s.LibraryFromHost != nil:
		s.handleLibraryHost(w, r)
	case len(seg) == 2 && seg[0] == "host" && seg[1] == "check" && s.LibraryFromHost != nil:
		s.handleLibraryHostCheck(w, r)
	case len(seg) == 3 && seg[0] == "check" && seg[2] == "file" && seg[1] != "":
		s.handleLibraryStagedFile(w, r, seg[1])
	case len(seg) == 3 && seg[0] == "entries" && libraryEntryRef(seg[1], seg[2]):
		s.handleLibraryRemove(w, r, library.Kind(seg[1]), seg[2])
	case len(seg) == 4 && seg[0] == "entries" && seg[3] == "file" && libraryEntryRef(seg[1], seg[2]):
		s.handleLibraryFile(w, r, library.Kind(seg[1]), seg[2])
	case len(seg) == 4 && seg[0] == "entries" && seg[3] == "update" && libraryEntryRef(seg[1], seg[2]) && s.LibraryUpdates != nil:
		s.handleLibraryUpdate(w, r, library.Kind(seg[1]), seg[2])
	case len(seg) == 4 && seg[0] == "entries" && seg[3] == "back" && libraryEntryRef(seg[1], seg[2]) && s.LibraryUpdates != nil:
		s.handleLibraryBack(w, r, library.Kind(seg[1]), seg[2])
	case len(seg) == 4 && seg[0] == "entries" && seg[3] == "declined" && libraryEntryRef(seg[1], seg[2]) && s.LibraryUpdates != nil:
		s.handleLibraryDeclined(w, r, library.Kind(seg[1]), seg[2])
	case s.handleLibraryTool(w, r, seg): // library_tools_api.go
	default:
		writeErr(w, http.StatusNotFound, "not found")
	}
}

func libraryEntryRef(kind, name string) bool {
	return library.Kind(kind).Known() && library.ValidName(name)
}

func (s *Server) handleLibraryCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		libraryNotAllowed(w, "POST")
		return
	}
	if !browserOnly(w, r, libBrowserOnlyMsg) {
		return
	}
	var req struct {
		Address string `json:"address"`
		Plugin  string `json:"plugin"`
		Skills  bool   `json:"skills"`
		// Fingerprint is of a download: itself, or the address of the publisher's list.
		Fingerprint string `json:"fingerprint"`
	}
	if !decodeBodyMax(w, r, &req, libraryBodyMax) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), libraryCheckTimeout)
	defer cancel()
	res, err := s.Library.Check(ctx, library.CheckRequest{Address: req.Address, Plugin: req.Plugin, Skills: req.Skills, Fingerprint: req.Fingerprint, Actor: storeActor})
	if err != nil {
		writeLibraryErr(w, "check", err, nil)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleLibraryAdd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		libraryNotAllowed(w, "POST")
		return
	}
	if !browserOnly(w, r, libBrowserOnlyMsg) {
		return
	}
	var req struct {
		Check  string   `json:"check"`
		Skills []string `json:"skills"`
		Name   string   `json:"name"`
		Token  string   `json:"token"`
		Plugin string   `json:"plugin"`
		// Of a download that becomes a tool: its version and the programs to add.
		Version  string   `json:"version"`
		Programs []string `json:"programs"`
	}
	if !decodeBodyMax(w, r, &req, libraryBodyMax) {
		return
	}
	if req.Check == "" {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	// A token add asks the server once, so it has the same bound as a check.
	ctx, cancel := context.WithTimeout(r.Context(), libraryCheckTimeout)
	defer cancel()
	added, err := s.Library.Add(ctx, req.Check, library.AddPick{Skills: req.Skills, Name: req.Name, Token: req.Token, Plugin: req.Plugin, Version: req.Version, Programs: req.Programs}, storeActor)
	if err != nil {
		writeLibraryErr(w, "add", err, added)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"added": libraryAdded(added)})
}

type libraryAddedView struct {
	Kind library.Kind `json:"kind"`
	Name string       `json:"name"`
}

func libraryAdded(es []library.Entry) []libraryAddedView {
	out := make([]libraryAddedView, 0, len(es))
	for _, e := range es {
		out = append(out, libraryAddedView{Kind: e.Kind, Name: e.Name})
	}
	return out
}

// handleLibraryRemove: a shipped entry is refused; the projects that turn it
// on lose it first (an audited save each); a config.json project that names it
// makes the removal refuse with nothing changed; then the entry goes.
func (s *Server) handleLibraryRemove(w http.ResponseWriter, r *http.Request, k library.Kind, name string) {
	if r.Method != http.MethodDelete {
		libraryNotAllowed(w, "DELETE")
		return
	}
	if !browserOnly(w, r, libBrowserOnlyMsg) {
		return
	}
	idx := -1
	list := s.Library.List()
	for i, e := range list {
		if e.Kind == k && e.Name == name {
			idx = i
		}
	}
	switch {
	case idx < 0:
		// An unreadable library.json leaves no added entries to find, which
		// would read as "not in the library": answer the file's own code. Ask
		// LoadErr, never Remove: a Remove here could take out an entry a
		// concurrent Add just put in, with no TurnOffLibrary before it.
		if err := s.Library.LoadErr(); err != nil {
			writeLibraryErr(w, "remove", err, nil)
			return
		}
		writeErrCode(w, http.StatusNotFound, libNotFoundMsg, "not_found")
		return
	case list[idx].Origin == library.OriginShipped:
		writeErrCode(w, http.StatusForbidden, libShippedMsg, "shipped")
		return
	}
	// A tool that cannot be removed now must stay on in the projects, so its service
	// claims it first and calls turnOff then.
	turnOff := func() error { return s.turnOffLibrary(w, k, name) }
	var err error
	if k == library.KindTool && s.LibraryTools != nil {
		err = s.LibraryTools.RemoveTool(name, storeActor, turnOff)
	} else if err = turnOff(); err == nil {
		err = s.Library.Remove(k, name, storeActor)
	}
	if errors.Is(err, errLibraryAnswered) {
		return
	}
	if err != nil {
		// The store writes the index first and deletes the files after: when the
		// entry is gone (its row audited) only the files are left behind, which
		// is not the user's to act on. Log it and answer as for a removal.
		if !libraryHas(s.Library, k, name) {
			log.Printf("library: remove %s/%s: entry removed, but: %v", k, name, err)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeLibraryErr(w, "remove", err, nil)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// errLibraryAnswered says that the reply is already written.
var errLibraryAnswered = errors.New("answered")

// turnOffLibrary takes an entry out of the projects that turn it on. When it cannot,
// it answers the request and returns errLibraryAnswered.
func (s *Server) turnOffLibrary(w http.ResponseWriter, k library.Kind, name string) error {
	if s.Profiles == nil {
		return nil
	}
	inConfig, err := s.Profiles.TurnOffLibrary(string(k), name)
	if len(inConfig) > 0 {
		writeJSON(w, http.StatusConflict, map[string]any{"error": libInConfigText(inConfig), "code": "library_in_config", "projects": inConfig})
		return errLibraryAnswered
	}
	var pe *LibraryProjectError
	if errors.As(err, &pe) {
		log.Printf("library: turn off %s/%s: %v", k, name, err)
		writeJSON(w, http.StatusConflict, map[string]any{"error": strings.Replace(libNotSavedFmt, "%s", pe.Project, 1),
			"code": "project_not_saved", "projects": []string{pe.Project}})
		return errLibraryAnswered
	}
	var ch *LibraryProjectChanged
	if errors.As(err, &ch) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": strings.Replace(libChangedFmt, "%s", ch.Project, 1),
			"code": "project_changed", "projects": []string{ch.Project}})
		return errLibraryAnswered
	}
	if err != nil {
		log.Printf("library: turn off %s/%s: %v", k, name, err)
		writeErrCode(w, http.StatusInternalServerError, libFailedMsg, "failed")
		return errLibraryAnswered
	}
	return nil
}

func libraryHas(l LibraryService, k library.Kind, name string) bool {
	return slices.ContainsFunc(l.List(), func(e library.Entry) bool { return e.Kind == k && e.Name == name })
}

func libInConfigText(projects []string) string {
	if len(projects) == 1 {
		return strings.Replace(libInConfigOneFmt, "%s", projects[0], 1)
	}
	return strings.Replace(libInConfigManyFmt, "%s", strings.Join(projects, ", "), 1)
}

func (s *Server) handleLibraryFile(w http.ResponseWriter, r *http.Request, k library.Kind, name string) {
	if r.Method != http.MethodGet {
		libraryNotAllowed(w, "GET")
		return
	}
	if q := r.URL.Query(); q.Has("version") {
		s.handleLibraryFileAt(w, r, k, name, q.Get("version"))
		return
	}
	b, err := s.Library.File(k, name, r.URL.Query().Get("path"))
	if err != nil {
		writeLibraryErr(w, "file", err, nil)
		return
	}
	writeLibraryText(w, b)
}

// handleLibraryStagedFile shows a file of a checked repository. Only the
// page's own browser session may: the check holds a stranger's files. It is a
// GET, and a browser sends no Origin on a same-origin GET (see sameOrigin), so
// the gate is a cookie credential plus sameOrigin, not browserOnly's strict
// Origin match.
func (s *Server) handleLibraryStagedFile(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		libraryNotAllowed(w, "GET")
		return
	}
	if credKindOf(r) != credCookie || !sameOrigin(r) {
		writeErr(w, http.StatusForbidden, libBrowserOnlyMsg)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), libraryViewTimeout)
	defer cancel()
	b, err := s.Library.StagedFile(ctx, id, r.URL.Query().Get("path"))
	if err != nil {
		writeLibraryErr(w, "staged file", err, nil)
		return
	}
	writeLibraryText(w, b)
}

// writeLibraryText sends a library file as plain text. nosniff keeps a browser
// from reading a script or a page out of it.
func writeLibraryText(w http.ResponseWriter, b []byte) {
	setLibraryTextHeaders(w.Header())
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

// setLibraryTextHeaders are writeLibraryText's headers, for a reply that
// streams its text (the apps API's report.md).
func setLibraryTextHeaders(h http.Header) {
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox")
	h.Set("Cache-Control", "no-store")
}

// writeLibraryErr maps a service error to the coded reply the page acts on.
// A refusal carries its own words; a name clash (name_taken, name_reserved,
// bad_name) and a tool that is installing are a 409, busy a 429, store_locked a 423 and every other refusal
// (auth_form, token_refused, token_check_failed and token_choice among them)
// a 422. Anything else (a store or disk error, a deadline) gets one fixed
// line: the text can name a path, so it goes to the log only. added, from a
// partly done add, is sent along (an extra "added" member) so the page can
// tell what is in the library already.
func writeLibraryErr(w http.ResponseWriter, op string, err error, added []library.Entry) {
	status, code, msg := http.StatusInternalServerError, "failed", libFailedMsg
	var ref *library.Refusal
	switch {
	case errors.As(err, &ref):
		status, code, msg = http.StatusUnprocessableEntity, ref.Code, ref.Text
		switch ref.Code {
		case "name_taken", "name_reserved", "bad_name", "installing":
			status = http.StatusConflict
		case "busy":
			status = http.StatusTooManyRequests
		case "store_locked":
			status = http.StatusLocked
		}
	case errors.Is(err, library.ErrCheckExpired):
		status, code, msg = http.StatusGone, "check_expired", libExpiredMsg
	case errors.Is(err, library.ErrBadPath):
		status, code, msg = http.StatusBadRequest, "bad_path", libBadPathMsg
	case errors.Is(err, library.ErrNotFound):
		status, code, msg = http.StatusNotFound, "not_found", libNotFoundMsg
	case errors.Is(err, library.ErrFileTooLarge):
		status, code, msg = http.StatusRequestEntityTooLarge, "file_too_large", libFileTooBigMsg
	case errors.Is(err, library.ErrShipped):
		status, code, msg = http.StatusForbidden, "shipped", libShippedMsg
	case errors.Is(err, library.ErrNewerFile):
		status, code, msg = http.StatusConflict, "library_newer", libNewerFileMsg
	case errors.Is(err, library.ErrCorrupt):
		status, code, msg = http.StatusConflict, "library_damaged", libDamagedFileMsg
	case errors.Is(err, library.ErrListNotRead):
		status, code, msg = http.StatusConflict, "library_not_read", library.ListNotReadText
	default:
		log.Printf("library: %s: %v", op, err)
	}
	body := map[string]any{"error": msg, "code": code}
	if len(added) > 0 {
		body["added"] = libraryAdded(added)
	}
	writeJSON(w, status, body)
}
