package web

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/library"
)

// LibraryUpdateService is the update side of the Library as the web layer
// sees it (slice 1c), apart from LibraryService so that slice 1b can change
// that one. The wiring in cmd/culibox puts a *library.Store and a
// *library.Service behind it with the host's clock, the wait
// (library.DefaultUpdateWait) and the config's switch for the daily check.
// Server.LibraryUpdates nil: no update fields and no update routes.
type LibraryUpdateService interface {
	// State is what e's row shows now (library.StateOf with the clock, the
	// wait and the switch).
	State(e library.Entry) library.State
	// On reports whether updates are checked.
	On() bool
	// UpdateView is the added skill or plugin (k) name with its update on
	// offer and what the update changes; library.ErrNoUpdate when none is on
	// offer.
	UpdateView(k library.Kind, name string) (library.Entry, library.Changes, error)
	// Switch updates to the ready version or goes back to the previous one,
	// to being the commit the user saw and, for an update, review the review
	// the page showed (library.ErrChanged when either differs), and returns
	// the entry afterwards.
	Switch(k library.Kind, name string, how library.SwitchKind, to string, review bool, actor string) (library.Entry, error)
	// Decline records that the user closed "What is new" without updating
	// (#446): one audit row, nothing else changes. library.ErrChanged unless
	// the update of name is on offer with a review and its ready commit is
	// to.
	Decline(k library.Kind, name, to, actor string) error
	// FileAt reads a file of the current, previous or ready version.
	FileAt(k library.Kind, name, commit, rel string) ([]byte, error)
}

// Words W37 and W38 (draft, plan): the refusals of a switch the user's page
// is out of date for. Each is one constant so the founder can change it in
// one place. UpdateChangedText also answers a view with no update on offer.
const (
	UpdateChangedText = "This update changed since you opened it. Open it again."
	NoPreviousText    = "The previous version is no longer kept."
)

// libraryUpdatable reports the kinds that have versions to update: an added
// skill and an added plugin. An MCP entry has none.
func libraryUpdatable(k library.Kind) bool { return k == library.KindSkill || k == library.KindPlugin }

// libraryUpdateView is the "update" member of a git skill's or plugin's row (the API
// contract): the state decided at this request with the server's clock. The
// page never works it out itself.
type libraryUpdateView struct {
	State       string              `json:"state"`
	To          *libraryVersionView `json:"to,omitempty"`
	OfferAt     string              `json:"offer_at,omitempty"`
	Review      bool                `json:"review,omitempty"`
	Reason      string              `json:"reason,omitempty"`
	Unreachable bool                `json:"unreachable,omitempty"`
}

// libraryUpdatesView is the "updates" member of the list: whether updates are
// checked and how many skills have one on offer.
type libraryUpdatesView struct {
	On     bool `json:"on"`
	Offers int  `json:"offers"`
}

// libraryTime is t as RFC 3339 in UTC, "" for the zero time.
func libraryTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// libraryVersionOf is v as the wire shows a version of e: its own fields and
// when this CuliBox first saw it (a 1a row reads the add time) and, for the
// current one, since when it is current.
func libraryVersionOf(e library.Entry, v library.Version) libraryVersionView {
	return libraryVersionView{Label: v.Label, Commit: v.Commit, Tag: v.Tag, Seen: libraryTime(e.SeenOf(v)), Since: libraryTime(v.Since)}
}

// libraryUpdateFields fills the update members of a row the list or a switch
// sends: the version's times, the previous version and the update state. A
// shipped entry has state "shipped" only; an entry that is not a git skill
// (an MCP server) gets nothing. It reports whether the row has an offer.
func libraryUpdateFields(v *libraryEntryView, e library.Entry, svc LibraryUpdateService) (offer bool) {
	if e.Origin == library.OriginShipped {
		v.Update = &libraryUpdateView{State: "shipped"}
		return false
	}
	if !libraryUpdatable(e.Kind) || e.Source.Type != "git" {
		return false
	}
	v.Version = libraryVersionOf(e, e.Version)
	if p := e.Previous; p != nil {
		pv := libraryVersionOf(e, *p)
		pv.Since = ""
		v.Previous = &pv
	}
	st := svc.State(e)
	u := &libraryUpdateView{State: st.State, OfferAt: libraryTime(st.OfferAt), Unreachable: st.Unreachable}
	if st.To != nil {
		to := libraryVersionOf(e, *st.To)
		u.To = &to
	}
	switch st.State {
	case "offer":
		u.Review = st.Review
	case "blocked":
		// Only the phrase (R24): the page composes the sentence with its own
		// label of the version, and the words live in the library's one table.
		u.Reason = library.BlockedWords(st.Reason)
		if u.Reason == "" {
			// A key this build does not know (a downgrade, a hand edit):
			// the generic refusal words, never an empty phrase.
			u.Reason = library.RefusedWords
		}
	}
	v.Update = u
	return st.State == "offer"
}

// libraryUpdateRows decorates the list's rows with their update members and
// returns the list's "updates" member. rows and entries are parallel.
func libraryUpdateRows(rows []libraryEntryView, entries []library.Entry, svc LibraryUpdateService) libraryUpdatesView {
	out := libraryUpdatesView{On: svc.On()}
	for i, e := range entries {
		if libraryUpdateFields(&rows[i], e, svc) {
			out.Offers++
		}
	}
	return out
}

// libraryUpdateDetail is the audit detail of an update or a go back (Words
// W39): "<source> @ <from> to <to>", each version as the short commit and,
// when it has one, " (<tag>)", the shape libraryAuditSource writes for one
// version. The store passes the entry as it is after the switch, with the
// version left as Previous (for a go back too, R37); with no Previous the
// commit gone back from names <from>. The source is cut to fit 200 bytes,
// never the versions.
func libraryUpdateDetail(e library.Entry) string {
	src := strings.TrimPrefix(e.Source.Repo, "https://")
	if e.Source.Path != "" {
		src += " " + e.Source.Path
	}
	var from string
	switch {
	case e.Previous != nil:
		from = libraryVersionShort(*e.Previous)
	case e.Update != nil:
		from = libraryVersionShort(library.Version{Commit: e.Update.WentBackFrom})
	}
	tail := " @ " + from + " to " + libraryVersionShort(e.Version)
	room := max(libraryMaxDetail-len(tail), 0)
	if len(src) > room {
		src = src[:room]
		for !utf8.ValidString(src) {
			src = src[:len(src)-1]
		}
	}
	return src + tail
}

// libraryVersionShort is a version as an audit row names it: the short
// commit and, when it has one, " (<tag>)" with the tag cut to
// libraryMaxDetailTag bytes (valid UTF-8). Two versions then take at most
// 2*(7+3+40) bytes plus " @ " and " to ", well inside libraryMaxDetail, so
// libraryUpdateDetail never has to cut <to>.
func libraryVersionShort(v library.Version) string {
	s := v.Commit[:min(len(v.Commit), 7)]
	if v.Tag != "" {
		tag := v.Tag
		if len(tag) > libraryMaxDetailTag {
			tag = tag[:libraryMaxDetailTag]
			for !utf8.ValidString(tag) {
				tag = tag[:len(tag)-1]
			}
		}
		s += " (" + tag + ")"
	}
	return s
}

// libraryMaxDetailTag is the most bytes of a tag an audit row names.
const libraryMaxDetailTag = 40

// libraryUpdateDetailView is the reply of GET .../update: what the update
// changes, for the "What is new" page.
type libraryUpdateDetailView struct {
	From   libraryVersionView `json:"from"`
	To     libraryVersionView `json:"to"`
	Review bool               `json:"review"`
	Items  []library.Change   `json:"items"`
	Text   bool               `json:"text"`
	UsedBy []string           `json:"used_by"`
}

// handleLibraryUpdate serves GET (what the update changes, browser only) and POST (update
// to it, browser only) on /api/library/entries/{skill|plugin}/{name}/update.
func (s *Server) handleLibraryUpdate(w http.ResponseWriter, r *http.Request, k library.Kind, name string) {
	if !libraryUpdatable(k) {
		writeErrCode(w, http.StatusNotFound, libNotFoundMsg, "not_found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.handleLibraryUpdateView(w, r, k, name)
	case http.MethodPost:
		s.handleLibrarySwitch(w, r, k, name, library.SwitchUpdate)
	default:
		libraryNotAllowed(w, "GET, POST")
	}
}

// handleLibraryBack serves POST .../back: go back to the previous version.
func (s *Server) handleLibraryBack(w http.ResponseWriter, r *http.Request, k library.Kind, name string) {
	if r.Method != http.MethodPost {
		libraryNotAllowed(w, "POST")
		return
	}
	if !libraryUpdatable(k) {
		writeErrCode(w, http.StatusNotFound, libNotFoundMsg, "not_found")
		return
	}
	s.handleLibrarySwitch(w, r, k, name, library.SwitchBack)
}

// handleLibraryDeclined serves POST .../declined: the user closed "What is new"
// without updating (#446). Browser only, like the update and the go back. It
// records one audit row when the update is on offer with a review and its ready
// commit is the "to" of the body; otherwise 409 update_changed and nothing is
// written. It never changes a version or the Library's file.
func (s *Server) handleLibraryDeclined(w http.ResponseWriter, r *http.Request, k library.Kind, name string) {
	if r.Method != http.MethodPost {
		libraryNotAllowed(w, "POST")
		return
	}
	if !libraryUpdatable(k) {
		writeErrCode(w, http.StatusNotFound, libNotFoundMsg, "not_found")
		return
	}
	if !browserOnly(w, r, libBrowserOnlyMsg) {
		return
	}
	var req struct {
		To string `json:"to"`
	}
	if !decodeBodyMax(w, r, &req, libraryBodyMax) {
		return
	}
	if req.To == "" {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	if err := s.LibraryUpdates.Decline(k, name, req.To, storeActor); err != nil {
		writeLibraryUpdateErr(w, "declined", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleLibraryUpdateView(w http.ResponseWriter, r *http.Request, k library.Kind, name string) {
	// "What is new" lists a stranger's script paths and header values, as the
	// files of the ready version do: the same gate (1c-G, R39), before the
	// service is asked, so a token learns neither the items nor whether an
	// update is on offer.
	if !libraryCookieOnly(w, r) {
		return
	}
	e, ch, err := s.LibraryUpdates.UpdateView(k, name)
	if err == nil && (e.Update == nil || e.Update.Ready == nil) {
		err = library.ErrNoUpdate
	}
	if err == nil && ch.Review() && !e.Update.Review {
		// The row (the stored Review) promised text only, and the comparison
		// made now finds new power: not the update the user was shown. The
		// switch refuses it the same way; the next daily check sets Review
		// right.
		err = library.ErrChanged
	}
	if err != nil {
		writeLibraryUpdateErr(w, "update view", err)
		return
	}
	ready := *e.Update.Ready
	to := libraryVersionOf(e, ready)
	if to.Seen == "" {
		to.Seen = libraryTime(e.Update.FirstSeen)
	}
	from := libraryVersionOf(e, e.Version)
	from.Since = ""
	items := ch.Items
	if items == nil {
		items = []library.Change{}
	}
	used := []string{}
	if s.Profiles != nil {
		used = append(used, s.Profiles.LibraryOn()[string(k)+"/"+name]...)
	}
	writeJSON(w, http.StatusOK, libraryUpdateDetailView{From: from, To: to, Review: e.Update.Review, Items: items, Text: ch.Text, UsedBy: used})
}

// handleLibrarySwitch is the update or the go back: a browser-only POST with
// the commit the user saw and, for an update, the review the page showed
// ("review": true when the page opened "What is new" first; absent is
// false). Nothing else in CuliBox switches a version.
func (s *Server) handleLibrarySwitch(w http.ResponseWriter, r *http.Request, k library.Kind, name string, how library.SwitchKind) {
	if !browserOnly(w, r, libBrowserOnlyMsg) {
		return
	}
	// review is the review the page showed for the update ("What is new"
	// first, or text only); a go back ignores it.
	var req struct {
		To     string `json:"to"`
		Review bool   `json:"review"`
	}
	if !decodeBodyMax(w, r, &req, libraryBodyMax) {
		return
	}
	if req.To == "" {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	e, err := s.LibraryUpdates.Switch(k, name, how, req.To, req.Review, storeActor)
	if err != nil {
		writeLibraryUpdateErr(w, "switch", err)
		return
	}
	var on map[string][]string
	if s.Profiles != nil {
		on = s.Profiles.LibraryOn()
	}
	v := libraryView(e, on[string(e.Kind)+"/"+e.Name])
	libraryUpdateFields(&v, e, s.LibraryUpdates)
	writeJSON(w, http.StatusOK, map[string]any{"entry": v})
}

// handleLibraryFileAt shows a file of one stored version of a skill or plugin: the
// current or the previous one (any authenticated caller, as 1a's reader), or
// the ready one, which the user has not accepted and is a stranger's: only
// this page's cookie on the same origin (R39), as the staged-file route. Any
// other commit is not found.
func (s *Server) handleLibraryFileAt(w http.ResponseWriter, r *http.Request, k library.Kind, name, commit string) {
	if s.LibraryUpdates == nil || !libraryUpdatable(k) || commit == "" {
		writeErrCode(w, http.StatusNotFound, libNotFoundMsg, "not_found")
		return
	}
	var kept, ready bool
	for _, e := range s.Library.List() {
		if e.Kind != k || e.Name != name || e.Origin != library.OriginAdded {
			continue
		}
		kept = commit == e.Version.Commit || (e.Previous != nil && commit == e.Previous.Commit)
		ready = e.Update != nil && e.Update.Ready != nil && commit == e.Update.Ready.Commit
	}
	if !kept && !ready {
		writeErrCode(w, http.StatusNotFound, libNotFoundMsg, "not_found")
		return
	}
	if !kept && !libraryCookieOnly(w, r) {
		return
	}
	b, err := s.LibraryUpdates.FileAt(k, name, commit, r.URL.Query().Get("path"))
	if err != nil {
		writeLibraryUpdateErr(w, "file", err)
		return
	}
	writeLibraryText(w, b)
}

// libraryCookieOnly is the gate of what the user has not accepted and is a
// stranger's (R39): this page's cookie on the same origin, never an API token.
// A GET carries no Origin, so this is sameOrigin, not the POST routes'
// strictSameOrigin (browserOnly). It answers 403 and returns false otherwise.
func libraryCookieOnly(w http.ResponseWriter, r *http.Request) bool {
	if credKindOf(r) != credCookie || !sameOrigin(r) {
		writeErr(w, http.StatusForbidden, libBrowserOnlyMsg)
		return false
	}
	return true
}

// writeLibraryUpdateErr maps an error of the update routes to its coded reply.
// Every text is one of this package's constants: a refusal of the store or
// the disk can name a path or a git message, so it goes to the log only.
// ErrCopyDamaged comes first: it wraps the cause of the damage, which may be
// any of the sentinels below, and the page gets the fixed failure line for it.
func writeLibraryUpdateErr(w http.ResponseWriter, op string, err error) {
	status, code, msg := http.StatusInternalServerError, "failed", libFailedMsg
	switch {
	case errors.Is(err, library.ErrCopyDamaged):
		status, code = http.StatusInternalServerError, "copy_damaged"
		log.Printf("library: %s: %v", op, err)
	case errors.Is(err, library.ErrChanged):
		status, code, msg = http.StatusConflict, "update_changed", UpdateChangedText
	case errors.Is(err, library.ErrNoPrevious):
		status, code, msg = http.StatusConflict, "no_previous", NoPreviousText
	case errors.Is(err, library.ErrNoUpdate):
		status, code, msg = http.StatusConflict, "no_update", UpdateChangedText
	case errors.Is(err, library.ErrNewerFile):
		status, code, msg = http.StatusConflict, "library_newer", libNewerFileMsg
	case errors.Is(err, library.ErrCorrupt):
		status, code, msg = http.StatusConflict, "library_damaged", libDamagedFileMsg
	case errors.Is(err, library.ErrShipped):
		status, code, msg = http.StatusForbidden, "shipped", libShippedMsg
	case errors.Is(err, library.ErrNotFound):
		status, code, msg = http.StatusNotFound, "not_found", libNotFoundMsg
	case errors.Is(err, library.ErrBadPath):
		status, code, msg = http.StatusBadRequest, "bad_path", libBadPathMsg
	case errors.Is(err, library.ErrFileTooLarge):
		status, code, msg = http.StatusRequestEntityTooLarge, "file_too_large", libFileTooBigMsg
	default:
		log.Printf("library: %s: %v", op, err)
	}
	writeErrCode(w, status, msg, code)
}
