package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/clone"
)

// CameHomeService is the profile page's "Came home" list of a private copy's
// box/* branches and the return that brings its work home (cmd/culibox
// cameHome). Everything in a view came from a repo or a box: it is data, never
// markup or a command to run (Review is the exception the page may offer to
// copy, and it is shell-quoted by the service).
type CameHomeService interface {
	// Branches lists the profile's repo. It runs host git, so the caller bounds ctx.
	Branches(ctx context.Context, profile string) (CameHomeView, error)
	// BringHome starts the return in the background; actor is who asked, as
	// spawnActor names them. It returns once the return is audited and running.
	BringHome(profile, actor string) error
	// BringHomeOverride is BringHome with one override a not-home row offers:
	// it re-reads the return state and answers *CameHomeStale when the branch
	// is no longer listed the way o needs; else the run may override that
	// branch only, and audits the override before the ref moves.
	BringHomeOverride(profile, actor string, o CameHomeOverride) error
	// DeleteBranches deletes the box/* branches of want that are merged into the
	// base, still at the sent tip, checked out nowhere and not flagged for
	// review, and says which it kept and why. Every deleted branch is audited
	// first (actor is who asked); a row that cannot be written means nothing is
	// deleted (ErrCameHomeAudit), a ref that moved ErrCameHomeMoved.
	DeleteBranches(ctx context.Context, profile, actor string, want []CameHomeDelete) (CameHomeDeleted, error)
	// DiscardBranch deletes one box/* branch although its work may be nowhere
	// else, and remembers it so no return brings it back. It is audited first.
	// A guard that says no is a *CameHomeRefused.
	DiscardBranch(ctx context.Context, profile, actor string, b CameHomeDelete) error
	// BringBack starts a return that brings b home although it is in the
	// deleted list; b leaves the list once the host has it. When it does not
	// come, the view's Last says why. *CameHomeStale when the list has no such
	// entry.
	BringBack(profile, actor string, b CameHomeDelete) error
	// Counts is the sidebar's light read, one entry per repo of a private
	// copy, [] when there is none. It runs host git; the error is ctx ending.
	Counts(ctx context.Context) ([]CameHomeRepoCount, error)
}

// CameHomeRepoCount is what waits in one repo. A repo that cannot be read has
// its Error set and counts nothing.
type CameHomeRepoCount struct {
	Repo     string   `json:"repo"`
	Profiles []string `json:"profiles"` // the projects that are copies of it, sorted
	Base     string   `json:"base"`
	Waiting  int      `json:"waiting"`
	Cut      bool     `json:"cut"`    // the listing stopped at its bound
	Newest   int64    `json:"newest"` // unix seconds of the newest waiting commit, 0 unknown
	Error    string   `json:"error"`
}

// CameHomeOverride is the one override a bring-home from a not-home row asks
// for: the branch (its name after "box/") and the word. Nothing else from the
// page is used: the service reads the reason, the host's tip and the box's tip
// itself.
type CameHomeOverride struct {
	Branch   string `json:"branch"`
	Override string `json:"override"`
}

// The words of CameHomeOverride.Override: overwrite a box/<b> the host moved
// on (a not-ff row), or bring home a history the host refused (a refused row
// marked overridable).
const (
	CameHomeOverwrite  = "overwrite"
	CameHomeOldHistory = "old-history"
)

// CameHomeRefused is a delete a guard said no to: Code is the page's word for
// it, Msg the sentence to show.
type CameHomeRefused struct{ Code, Msg string }

func (e *CameHomeRefused) Error() string { return e.Msg }

// The codes of CameHomeRefused.
const (
	CameHomeFlagged    = "flagged"
	CameHomeMoved      = "moved"
	CameHomeCheckedOut = "checked-out"
	CameHomeNotPlain   = "not-plain"
	CameHomeBusy       = "busy"
)

// CameHomeStale is an override or a bring-back for a row the page drew that no
// longer holds: the branch is not listed, or not for the reason the word needs.
// The page reloads the profile; nothing ran.
type CameHomeStale struct{ Branch, Override string }

// CameHomeBringBack is CameHomeStale's Override for a bring-back: the deleted
// list has no entry of that branch at that tip.
const CameHomeBringBack = "bring-back"

func (e *CameHomeStale) Error() string {
	if e.Override == CameHomeBringBack {
		return "box/" + e.Branch + " is not in the list of deleted branches any more; the list is up to date now"
	}
	is := "diverged on the host"
	if e.Override == CameHomeOldHistory {
		is = "a refused history that can be brought home anyway"
	}
	return "box/" + e.Branch + " is no longer " + is + "; the list is up to date now"
}

// CameHomeDelete is one branch the page asks to delete: its name after "box/"
// and the tip the page saw.
type CameHomeDelete struct {
	Branch string `json:"branch"`
	Tip    string `json:"tip"`
}

// CameHomeDeleted is the answer to a delete; both lists are [] on the wire,
// never null.
type CameHomeDeleted struct {
	Deleted []string       `json:"deleted"`
	Kept    []CameHomeKept `json:"kept"`
}

// CameHomeKept is a requested branch that was not deleted, and why.
type CameHomeKept struct {
	Branch string `json:"branch"`
	Why    string `json:"why"`
}

// CameHomeView is one profile's repo against its base branch.
type CameHomeView struct {
	Repo     string           `json:"repo"`
	Base     string           `json:"base"`
	Branches []CameHomeBranch `json:"branches"` // the waiting ones; [] on the wire, never null
	// OnBase is the branches whose work is already on the base, merged or the
	// same changes under other commits; [] on the wire, never null. OnBaseCut
	// says it stopped at its bound.
	OnBase    []CameHomeOnBase `json:"on_base"`
	OnBaseCut bool             `json:"on_base_cut,omitempty"`
	// Unchecked and TooLarge count branches in Branches whose check against the
	// base is not finished yet or gave up; they are listed as waiting.
	Unchecked int `json:"unchecked,omitempty"`
	TooLarge  int `json:"too_large,omitempty"`
	// Undetailed counts rows in Branches that were not checked for host-run
	// files (only the newest are). Always sent: the box writes the dates that
	// decide which, so a row must never look checked when it was not.
	Undetailed int `json:"undetailed"`
	// Unfinished says the time ran out on this list (a check against the base, a
	// commit count, a row's files): the next read goes on from there.
	Unfinished bool `json:"unfinished,omitempty"`
	// WorktreesUnknown says the repo's worktree list could not be read: every
	// OnBase entry then reads as checked out (none is offered for delete), but
	// the page must not say a worktree has them.
	WorktreesUnknown bool `json:"worktrees_unknown,omitempty"`
	// Skipped counts refs the list left out (a name git would not be given); it
	// is not a total. Cut says the list stopped at its bound and is incomplete.
	Skipped   int  `json:"skipped,omitempty"`
	Cut       bool `json:"cut,omitempty"`
	Returning bool `json:"returning,omitempty"`
	// Last is how the latest Bring work home from this page ended when it did
	// not do its job; absent when there was none or the latest one succeeded.
	Last *CameHomeLast `json:"last,omitempty"`
	// Error is a state to show (no base, a box-owned clone_of, git failed),
	// already sanitized.
	Error string `json:"error,omitempty"`
	// Deleted is the repo's branches a person deleted although their work is
	// nowhere else, newest first, without those whose commit the host has again;
	// [] on the wire, never null. DeletedError says the list could not be read
	// (Deleted is then empty and means nothing).
	Deleted      []CameHomeDeletedBranch `json:"deleted"`
	DeletedError string                  `json:"deleted_error,omitempty"`
}

// CameHomeDeletedBranch is one entry of the deleted list.
type CameHomeDeletedBranch struct {
	Branch string `json:"branch"`
	Tip    string `json:"tip"`
	At     string `json:"at"` // RFC 3339, UTC
}

// CameHomeLast is a return that was skipped or failed, so the page can say why
// instead of showing nothing. Skipped is the return's fixed reason word and
// Error a short sanitized text; one of them is set.
type CameHomeLast struct {
	At      string `json:"at"` // RFC3339, UTC
	Skipped string `json:"skipped,omitempty"`
	Error   string `json:"error,omitempty"`
	// Back names the deleted branch of a "Bring it back" that did not bring it.
	// Error is then a whole sentence of its own.
	Back string `json:"back,omitempty"`
	// Tip is the deleted commit a Back note is about, and Dropped says the run
	// itself took its entry off the list. Both decide when the note goes; the
	// page needs neither.
	Tip     string `json:"-"`
	Dropped bool   `json:"-"`
}

// CameHomeOnBase is one box/* branch whose work is on the base: How is
// "merged" (git reports it merged) or "same-changes" (every commit has an
// identical patch on the base under another id). CheckedOut is a worktree of
// the repo having it checked out; Flagged the files a pending hand-back record
// flagged for review. Tip is the commit the entry was judged at.
type CameHomeOnBase struct {
	Branch     string `json:"branch"`
	Tip        string `json:"tip"`
	How        string `json:"how"`
	CheckedOut bool   `json:"checked_out,omitempty"`
	Flagged    int    `json:"flagged,omitempty"`
}

// CameHomeBranch is one box/* branch with work its base lacks.
type CameHomeBranch struct {
	Branch string `json:"branch"`
	Tip    string `json:"tip"`
	// When is the commit's date in unix seconds, absent when it cannot be read.
	// The box wrote it: it labels and orders rows and decides nothing.
	When       int64 `json:"when,omitempty"`
	CheckedOut bool  `json:"checked_out,omitempty"`
	// Details says the costly reads were made for this row (the newest ones):
	// only then are Ahead, HostFiles and Edited set.
	Details bool   `json:"details"`
	Ahead   int    `json:"ahead,omitempty"`
	Review  string `json:"review"`
	Flagged int    `json:"flagged,omitempty"`
	Record  string `json:"record,omitempty"` // pending hand-back record id, for Review
	// HostFiles is what the branch's change holds that host tools run by
	// themselves (#405); absent when the service could not be asked at all.
	HostFiles *CameHomeHostFiles `json:"host_files,omitempty"`
	// Edited is how many scripts the box only edited (#420); absent when there
	// are none and the count could be made.
	Edited *CameHomeEdited `json:"edited,omitempty"`
}

// CameHomeEdited is a came-home row's count of the scripts its box only edited.
// Error is a sentence saying the count could not be made (Count is then 0 and
// means nothing, never "none").
type CameHomeEdited struct {
	Count int    `json:"count"`
	Error string `json:"error,omitempty"`
}

// CameHomeHostFiles is a came-home row's short list of the files a branch
// changes that host tools load or run by themselves: the first few paths and
// the full count. Error is a sentence saying the list could not be made (Rows
// is then empty and means nothing, never "none found").
type CameHomeHostFiles struct {
	Rows  []clone.HostFile `json:"rows"` // [] on the wire, never null
	Count int              `json:"count"`
	Error string           `json:"error,omitempty"`
}

var (
	ErrCameHomeNotClone = errors.New("this profile is not a private copy")
	ErrCameHomeNoCopy   = errors.New("this profile's private copy has not been made yet")
	ErrCameHomeBusy     = errors.New("already bringing this profile's work home")
	ErrCameHomeMoved    = errors.New("the branches changed while deleting; nothing was deleted")
	ErrCameHomeAudit    = errors.New("could not record the delete; nothing was deleted")
)

// CameHomeUnavailable is a refusal the user can read: clone mode cannot run.
type CameHomeUnavailable struct{ Reason string }

func (e *CameHomeUnavailable) Error() string { return e.Reason }

// cameHomeListTimeout bounds one listing: a few host git calls in the user's repo.
const cameHomeListTimeout = 10 * time.Second

// cameHomeRoute splits a /api/profiles/ remainder of the form
// <profile>/branches, /bring-home, /delete-branches, /discard-branch or
// /bring-back. A profile name has no "/", so a
// profile that is itself called "branches" is never mistaken for one.
func cameHomeRoute(p string) (profile, sub string, ok bool) {
	profile, rest, found := strings.Cut(p, "/")
	if !found || profile == "" {
		return "", "", false
	}
	switch rest {
	case "branches", "bring-home", "delete-branches", "discard-branch", "bring-back":
		return profile, rest, true
	}
	return "", "", false
}

// handleCameHome serves, for a profile that is a private copy:
//
//	GET  /api/profiles/{name}/branches    the box/* branches of its repo
//	POST /api/profiles/{name}/bring-home  start the return ("Bring work home now");
//	     an optional body {"branch","override"} asks for one not-home row's override
//	POST /api/profiles/{name}/delete-branches  delete the merged box/* branches it names
//	POST /api/profiles/{name}/discard-branch   delete one box/* branch, merged or not
//	POST /api/profiles/{name}/bring-back       return, bringing one deleted branch too
//
// All are for the page's own signed-in browser session (the list runs host git
// on every call and the return moves branches in the user's repo); a POST
// also needs the strict same-origin check. There is no merge here.
func (s *Server) handleCameHome(w http.ResponseWriter, r *http.Request, profile, sub string) {
	method := http.MethodGet
	if sub != "branches" {
		method = http.MethodPost
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if sub == "branches" {
		if credKindOf(r) != credCookie || !sameOrigin(r) {
			writeErr(w, http.StatusForbidden, "this list needs this page's signed-in browser session")
			return
		}
	} else if sub == "delete-branches" || sub == "discard-branch" {
		if !browserOnly(w, r, "deleting branches needs this page's signed-in browser session") {
			return
		}
	} else if !browserOnly(w, r, "bringing work home needs this page's signed-in browser session") {
		return
	}
	if _, ok := s.Profiles.Get(profile); !ok {
		writeErr(w, http.StatusNotFound, "no such profile")
		return
	}
	if s.CameHome == nil {
		writeErr(w, http.StatusNotFound, "not available")
		return
	}
	if sub == "branches" {
		ctx, cancel := context.WithTimeout(r.Context(), cameHomeListTimeout)
		defer cancel()
		v, err := s.CameHome.Branches(ctx, profile)
		if cameHomeRefused(w, err) {
			return
		}
		if err != nil {
			log.Printf("came home: list the branches of %q: %v", profile, err)
			writeErr(w, http.StatusInternalServerError, "could not list the branches")
			return
		}
		if v.Branches == nil {
			v.Branches = []CameHomeBranch{}
		}
		if v.OnBase == nil {
			v.OnBase = []CameHomeOnBase{}
		}
		if v.Deleted == nil {
			v.Deleted = []CameHomeDeletedBranch{}
		}
		writeJSON(w, http.StatusOK, v)
		return
	}
	switch sub {
	case "delete-branches":
		s.handleCameHomeDelete(w, r, profile)
		return
	case "discard-branch":
		s.handleCameHomeDiscard(w, r, profile)
		return
	case "bring-back":
		s.handleCameHomeBringBack(w, r, profile)
		return
	}
	o, ok := cameHomeOverrideBody(w, r)
	if !ok {
		return
	}
	var err error
	if o == nil {
		err = s.CameHome.BringHome(profile, spawnActor(r))
	} else {
		err = s.CameHome.BringHomeOverride(profile, spawnActor(r), *o)
	}
	if cameHomeRefused(w, err) {
		return
	}
	if err != nil {
		log.Printf("came home: bring %q home: %v", profile, err)
		writeErr(w, http.StatusInternalServerError, "bring home failed")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"started": true})
}

// cameHomeOverrideBody is the optional body of POST .../bring-home: none (nil,
// today's fast-forward bring-home) or exactly {"branch": <a name
// clone.ValidBranch accepts>, "override": "overwrite" | "old-history"}, at most
// cameHomeOverrideBodyMax bytes. Anything else answers 400 and ok is false.
func cameHomeOverrideBody(w http.ResponseWriter, r *http.Request) (o *CameHomeOverride, ok bool) {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, cameHomeOverrideBodyMax))
	dec.DisallowUnknownFields()
	var req CameHomeOverride
	switch err := dec.Decode(&req); {
	case errors.Is(err, io.EOF):
		return nil, true
	case err != nil:
		writeErr(w, http.StatusBadRequest, "bad request")
		return nil, false
	}
	// One value and nothing after it (the bound covers the rest too).
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad request")
		return nil, false
	}
	if req.Override != CameHomeOverwrite && req.Override != CameHomeOldHistory {
		writeErr(w, http.StatusBadRequest, `override must be "overwrite" or "old-history"`)
		return nil, false
	}
	if clone.ValidBranch(req.Branch) != nil {
		writeErr(w, http.StatusBadRequest, "the branch name is not valid")
		return nil, false
	}
	return &req, true
}

// cameHomeOverrideBodyMax bounds a bring-home body: a branch name is at most
// 200 bytes.
const cameHomeOverrideBodyMax = 4 << 10

// The most one delete request may carry: the page lists at most this many merged
// branches. The body bound holds 500 entries of the longest name ValidBranch
// takes (200 bytes) and a 64-digit tip, about 150 KiB, with room to spare.
const (
	cameHomeDeleteMax  = 500
	cameHomeDeleteBody = 256 << 10
)

// cameHomeTip is a full commit id as git prints it: 40 (sha-1) or 64 (sha-256)
// lowercase hex digits.
func cameHomeTip(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// handleCameHomeDelete is POST .../delete-branches, after the browser-session
// gate. The body is {"branches":[{"branch":"x","tip":"<sha>"}]}: 1 to 500
// entries, each a name clone.ValidBranch accepts (the service puts "box/" in
// front of it) and a full commit id. Anything else is a 400 before the service
// runs.
func (s *Server) handleCameHomeDelete(w http.ResponseWriter, r *http.Request, profile string) {
	var req struct {
		Branches []CameHomeDelete `json:"branches"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, cameHomeDeleteBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.More() {
		writeErr(w, http.StatusBadRequest, "bad request")
		return
	}
	if n := len(req.Branches); n < 1 || n > cameHomeDeleteMax {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("send 1 to %d branches", cameHomeDeleteMax))
		return
	}
	// A name asked twice with one tip is asked once; with two tips it is refused.
	var want []CameHomeDelete
	seen := map[string]string{}
	for _, b := range req.Branches {
		if clone.ValidBranch(b.Branch) != nil || !cameHomeTip(b.Tip) {
			writeErr(w, http.StatusBadRequest, "a branch name or tip is not valid")
			return
		}
		if tip, dup := seen[b.Branch]; dup {
			if tip != b.Tip {
				writeErr(w, http.StatusBadRequest, "a branch is listed twice with different tips")
				return
			}
			continue
		}
		seen[b.Branch] = b.Tip
		want = append(want, b)
	}
	ctx, cancel := context.WithTimeout(r.Context(), cameHomeListTimeout)
	defer cancel()
	res, err := s.CameHome.DeleteBranches(ctx, profile, spawnActor(r), want)
	if cameHomeRefused(w, err) {
		return
	}
	if err != nil {
		log.Printf("came home: delete branches of %q: %v", profile, err)
		writeErr(w, http.StatusInternalServerError, "could not delete the branches")
		return
	}
	if res.Deleted == nil {
		res.Deleted = []string{}
	}
	if res.Kept == nil {
		res.Kept = []CameHomeKept{}
	}
	writeJSON(w, http.StatusOK, res)
}

// handleCameHomeCounts serves GET /api/came-home, what waits per repo. It runs
// host git on every call and a GET passes csrfGuard with the cookie attached,
// so it is gated as GET .../branches is.
func (s *Server) handleCameHomeCounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if credKindOf(r) != credCookie || !sameOrigin(r) {
		writeErr(w, http.StatusForbidden, "this list needs this page's signed-in browser session")
		return
	}
	if s.CameHome == nil {
		writeErr(w, http.StatusNotFound, "not available")
		return
	}
	// The count is bounded by itself; the margin lets its answer arrive.
	// A request may wait for the running count and then for its own.
	ctx, cancel := context.WithTimeout(r.Context(), 2*cameHomeListTimeout+2*time.Second)
	defer cancel()
	repos, err := s.CameHome.Counts(ctx)
	if err != nil {
		log.Printf("came home: count: %v", err)
		writeErr(w, http.StatusInternalServerError, "could not count the branches")
		return
	}
	if repos == nil {
		repos = []CameHomeRepoCount{}
	}
	writeJSON(w, http.StatusOK, map[string][]CameHomeRepoCount{"repos": repos})
}

// cameHomeOneBranch is the body of discard-branch and bring-back: exactly
// {"branch": <a name clone.ValidBranch accepts>, "tip": <a full commit id>}.
// Anything else answers 400 and ok is false.
func cameHomeOneBranch(w http.ResponseWriter, r *http.Request) (b CameHomeDelete, ok bool) {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, cameHomeOverrideBodyMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request")
		return b, false
	}
	// One value and nothing after it (the bound covers the rest too).
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad request")
		return b, false
	}
	if clone.ValidBranch(b.Branch) != nil || !cameHomeTip(b.Tip) {
		writeErr(w, http.StatusBadRequest, "a branch name or tip is not valid")
		return b, false
	}
	return b, true
}

// handleCameHomeDiscard is POST .../discard-branch, after the browser-session
// gate.
func (s *Server) handleCameHomeDiscard(w http.ResponseWriter, r *http.Request, profile string) {
	b, ok := cameHomeOneBranch(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), cameHomeListTimeout)
	defer cancel()
	err := s.CameHome.DiscardBranch(ctx, profile, spawnActor(r), b)
	if cameHomeRefused(w, err) {
		return
	}
	if err != nil {
		log.Printf("came home: delete a branch of %q: %v", profile, err)
		writeErr(w, http.StatusInternalServerError, "could not delete the branch; nothing was deleted")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// handleCameHomeBringBack is POST .../bring-back, after the browser-session
// gate.
func (s *Server) handleCameHomeBringBack(w http.ResponseWriter, r *http.Request, profile string) {
	b, ok := cameHomeOneBranch(w, r)
	if !ok {
		return
	}
	err := s.CameHome.BringBack(profile, spawnActor(r), b)
	if cameHomeRefused(w, err) {
		return
	}
	if err != nil {
		log.Printf("came home: bring a branch of %q back: %v", profile, err)
		writeErr(w, http.StatusInternalServerError, "could not bring the branch back")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"started": true})
}

// cameHomeRefused answers the errors the user can act on and reports whether it did.
func cameHomeRefused(w http.ResponseWriter, err error) bool {
	var unavailable *CameHomeUnavailable
	var stale *CameHomeStale
	var refused *CameHomeRefused
	switch {
	case err == nil:
		return false
	case errors.As(err, &refused):
		writeErrCode(w, http.StatusConflict, refused.Msg, refused.Code)
	case errors.As(err, &stale):
		writeErrCode(w, http.StatusConflict, stale.Error(), "stale")
	case errors.Is(err, ErrCameHomeNotClone), errors.Is(err, ErrCameHomeNoCopy), errors.Is(err, ErrCameHomeBusy), errors.Is(err, ErrCameHomeMoved):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrCameHomeAudit):
		writeErr(w, http.StatusInternalServerError, ErrCameHomeAudit.Error())
	case errors.As(err, &unavailable):
		writeErr(w, http.StatusServiceUnavailable, unavailable.Reason)
	default:
		return false
	}
	return true
}
