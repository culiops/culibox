package web

import (
	"context"
	"errors"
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
}

// CameHomeLast is a return that was skipped or failed, so the page can say why
// instead of showing nothing. Skipped is the return's fixed reason word and
// Error a short sanitized text; one of them is set.
type CameHomeLast struct {
	At      string `json:"at"` // RFC3339, UTC
	Skipped string `json:"skipped,omitempty"`
	Error   string `json:"error,omitempty"`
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
	Branch  string `json:"branch"`
	Ahead   int    `json:"ahead"`
	Review  string `json:"review"`
	Flagged int    `json:"flagged,omitempty"`
	Record  string `json:"record,omitempty"` // pending hand-back record id, for Review
	// HostFiles is what the branch's change holds that host tools run by
	// themselves (#405); absent when the service could not be asked at all.
	HostFiles *CameHomeHostFiles `json:"host_files,omitempty"`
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
)

// CameHomeUnavailable is a refusal the user can read: clone mode cannot run.
type CameHomeUnavailable struct{ Reason string }

func (e *CameHomeUnavailable) Error() string { return e.Reason }

// cameHomeListTimeout bounds one listing: a few host git calls in the user's repo.
const cameHomeListTimeout = 10 * time.Second

// cameHomeRoute splits a /api/profiles/ remainder of the form
// <profile>/branches or <profile>/bring-home. A profile name has no "/", so a
// profile that is itself called "branches" is never mistaken for one.
func cameHomeRoute(p string) (profile, sub string, ok bool) {
	profile, rest, found := strings.Cut(p, "/")
	if !found || profile == "" {
		return "", "", false
	}
	switch rest {
	case "branches", "bring-home":
		return profile, rest, true
	}
	return "", "", false
}

// handleCameHome serves, for a profile that is a private copy:
//
//	GET  /api/profiles/{name}/branches    the box/* branches of its repo
//	POST /api/profiles/{name}/bring-home  start the return ("Bring work home now")
//
// Both are for the page's own signed-in browser session (the list runs host git
// on every call and the return moves branches in the user's repo); the POST
// also needs the strict same-origin check. There is no merge here.
func (s *Server) handleCameHome(w http.ResponseWriter, r *http.Request, profile, sub string) {
	method := http.MethodGet
	if sub == "bring-home" {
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
		writeJSON(w, http.StatusOK, v)
		return
	}
	err := s.CameHome.BringHome(profile, spawnActor(r))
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

// cameHomeRefused answers the errors the user can act on and reports whether it did.
func cameHomeRefused(w http.ResponseWriter, err error) bool {
	var unavailable *CameHomeUnavailable
	switch {
	case err == nil:
		return false
	case errors.Is(err, ErrCameHomeNotClone), errors.Is(err, ErrCameHomeNoCopy), errors.Is(err, ErrCameHomeBusy):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.As(err, &unavailable):
		writeErr(w, http.StatusServiceUnavailable, unavailable.Reason)
	default:
		return false
	}
	return true
}
