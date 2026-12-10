package web

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/clone"
)

// CloneReviewSel names one box branch of a private copy's repo: a profile and
// the branch's name after "box/", or a hand-back record id. Exactly one of the
// two forms is set.
type CloneReviewSel struct {
	Profile string
	Branch  string
	Record  string
}

// CloneReviewView is the files of one box branch's change that host tools load
// or run by themselves (#405). Rows is [] on the wire, never null; Error is a
// sentence saying the list could not be made (Rows then means nothing).
type CloneReviewView struct {
	Profile string `json:"profile"`
	Branch  string `json:"branch"` // after "box/"
	Base    string `json:"base"`
	// Repo is the repo the branch is in (the profile's clone_of) and Tip the
	// branch tip's short commit id: the page keys and names a file's tab by them.
	Repo  string           `json:"repo,omitempty"`
	Tip   string           `json:"tip,omitempty"`
	Rows  []clone.HostFile `json:"rows"`
	More  int              `json:"more"`
	Error string           `json:"error,omitempty"`
	// Edited is the scripts the box only edited (#420), set whenever the base
	// and tip were read.
	Edited *CloneEdited `json:"edited,omitempty"`
}

// CloneEdited is the live list of the scripts a box only edited: Rows are raw
// paths (at most clone.MaxEditedRows), Count is how many in all, Error a
// sentence when the list could not be made. Rows is [] on the wire, never null.
type CloneEdited struct {
	Rows  []string `json:"rows"`
	Count int      `json:"count"`
	Error string   `json:"error,omitempty"`
}

// CloneReviewService is the read-only review of a box branch (cmd/culibox
// cloneReview). Every string in an answer came from a box: data, never markup.
type CloneReviewService interface {
	// Review lists the host-run files of the branch. It runs host git, so the caller bounds ctx.
	Review(ctx context.Context, sel CloneReviewSel) (CloneReviewView, error)
	// File opens one changed path of the branch; ErrCloneReviewNotFound when the
	// branch does not change it.
	File(ctx context.Context, sel CloneReviewSel, path string) (CloneReviewFile, error)
	// Changes lists the commits and changed files of base..box/<b> (#426), bounded;
	// ErrCloneReviewNotFound when the branch does not exist.
	Changes(ctx context.Context, sel CloneReviewSel) (CloneReviewChanges, error)
}

// CloneReviewChanges is what a box branch changes against the base: its commits
// (newest first, at most 200) and every changed file (at most 2000), with a cut
// flag each when more was left out (#426). Subject is sanitized text, Path is raw
// (the file route takes it back), Status is one of A, M, D, T. Both lists are []
// on the wire, never null.
type CloneReviewChanges struct {
	Base       string              `json:"base"`
	Commits    []CloneChangeCommit `json:"commits"`
	CommitsCut bool                `json:"commits_cut"`
	Files      []CloneChangeFile   `json:"files"`
	FilesCut   bool                `json:"files_cut"`
}

// CloneChangeCommit is one commit of a branch's change.
type CloneChangeCommit struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
}

// CloneChangeFile is one changed path of a branch.
type CloneChangeFile struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

// CloneReviewFile is one file's change plus where it was read: the repo (clone_of),
// the profile that owns it ("" when a record's profile is gone), the base branch
// and the branch tip's short commit id at the moment of the read. The page names
// the diff by them, so a tab never claims a repo or a commit it was not read from.
type CloneReviewFile struct {
	clone.BranchFile
	Repo    string
	Profile string
	Base    string
	Tip     string
}

// ShortCommit is the short commit id the review pages show: 8 hex digits.
func ShortCommit(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

var (
	// ErrCloneReviewNotFound: no such record, branch, or changed path.
	ErrCloneReviewNotFound = errors.New("not found")
	// ErrCloneReviewBadInput: a branch name or path no git call may be given.
	ErrCloneReviewBadInput = errors.New("bad input")
)

const (
	cloneReviewTimeout = 30 * time.Second // a listing of a large branch, then one file
	cloneReviewMaxPath = 4096
	cloneReviewMaxArg  = 512 // profile, branch and record id
)

// handleCloneReview serves the review of a box branch, read-only:
//
//	GET /api/clone-review?profile=<name>&branch=<b>  (or ?record=<id>)
//	    -> {profile, branch, base, rows:[{path,kind}], more, error?}
//	GET /api/clone-review/changes?<same>
//	    -> {base, commits:[{id,subject}], commits_cut, files:[{path,status}], files_cut}
//	GET /api/clone-review/file?<same>&path=<repo path>
//	    -> {kind:"text", diff, truncated}
//	     | {kind:"binary"|"symlink"|"gitlink", size?, sha256?, mode?, exec?, target?, note?}
//	     | {kind:"deleted"}
//
// 400 for a selection or path that is malformed, 404 for an unknown profile,
// record, branch or a path the branch does not change. It runs host git in the
// user's repo on every call, so it is for this page's own signed-in browser
// session, with the same same-origin check as the came-home list.
func (s *Server) handleCloneReview(w http.ResponseWriter, r *http.Request) {
	var file, changes bool
	switch r.URL.Path {
	case "/api/clone-review":
	case "/api/clone-review/changes":
		changes = true
	case "/api/clone-review/file":
		file = true
	default:
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if credKindOf(r) != credCookie || !sameOrigin(r) {
		writeErr(w, http.StatusForbidden, "this review needs this page's signed-in browser session")
		return
	}
	if s.CloneReview == nil {
		writeErr(w, http.StatusNotFound, "not available")
		return
	}
	qv := r.URL.Query()
	sel, path, ok := cloneReviewQuery(w, qv, file)
	if !ok {
		return
	}
	if sel.Profile != "" {
		if _, ok := s.Profiles.Get(sel.Profile); !ok {
			writeErr(w, http.StatusNotFound, "no such profile")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), cloneReviewTimeout)
	defer cancel()
	if changes {
		v, err := s.CloneReview.Changes(ctx, sel)
		if cloneReviewRefused(w, err) {
			return
		}
		if err != nil {
			log.Printf("clone review: changes %+v: %v", sel, err)
			writeErr(w, http.StatusInternalServerError, "could not list the changes")
			return
		}
		if v.Commits == nil {
			v.Commits = []CloneChangeCommit{}
		}
		if v.Files == nil {
			v.Files = []CloneChangeFile{}
		}
		writeJSON(w, http.StatusOK, v)
		return
	}
	if !file {
		v, err := s.CloneReview.Review(ctx, sel)
		if cloneReviewRefused(w, err) {
			return
		}
		if err != nil {
			log.Printf("clone review: list %+v: %v", sel, err)
			writeErr(w, http.StatusInternalServerError, "could not list the files")
			return
		}
		if v.Rows == nil {
			v.Rows = []clone.HostFile{}
		}
		if v.Edited != nil && v.Edited.Rows == nil {
			v.Edited.Rows = []string{}
		}
		writeJSON(w, http.StatusOK, v)
		return
	}
	bf, err := s.CloneReview.File(ctx, sel, path)
	if cloneReviewRefused(w, err) {
		return
	}
	if err != nil {
		log.Printf("clone review: open %+v: %v", sel, err)
		writeErr(w, http.StatusInternalServerError, "could not read the file")
		return
	}
	at := cloneFileAt{Repo: bf.Repo, Profile: bf.Profile, Base: bf.Base, Tip: bf.Tip}
	if bf.Kind == clone.FileText {
		writeJSON(w, http.StatusOK, cloneFileText{Kind: bf.Kind, Diff: bf.Diff, Truncated: bf.Truncated, cloneFileAt: at})
		return
	}
	writeJSON(w, http.StatusOK, cloneFileMeta{Kind: bf.Kind, Size: bf.Size, SHA256: bf.SHA256, Mode: bf.Mode,
		Exec: bf.Exec, Target: bf.Target, Note: bf.Note, cloneFileAt: at})
}

// cloneFileText and cloneFileMeta are the two answer shapes of the file route:
// a text file always carries diff and truncated, the rest only what they have.
type cloneFileText struct {
	Kind      string `json:"kind"`
	Diff      string `json:"diff"`
	Truncated bool   `json:"truncated"`
	cloneFileAt
}

// cloneFileAt is where the file was read (CloneReviewFile), on every answer.
type cloneFileAt struct {
	Repo    string `json:"repo,omitempty"`
	Profile string `json:"profile,omitempty"`
	Base    string `json:"base,omitempty"`
	Tip     string `json:"tip,omitempty"`
}

type cloneFileMeta struct {
	Kind   string `json:"kind"`
	Size   *int64 `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Mode   string `json:"mode,omitempty"`
	Exec   *bool  `json:"exec,omitempty"`
	Target string `json:"target,omitempty"`
	Note   string `json:"note,omitempty"`
	cloneFileAt
}

// cloneReviewQuery reads the selection (and for the file route the path) from
// the query; every key may appear once. It answers 400 itself when it cannot.
func cloneReviewQuery(w http.ResponseWriter, qv url.Values, file bool) (sel CloneReviewSel, path string, ok bool) {
	bad := func(msg string) (CloneReviewSel, string, bool) {
		writeErr(w, http.StatusBadRequest, msg)
		return CloneReviewSel{}, "", false
	}
	get := func(key string, max int) (string, bool) {
		vs := qv[key]
		if len(vs) > 1 || (len(vs) == 1 && (len(vs[0]) > max || strings.ContainsRune(vs[0], 0))) {
			return "", false
		}
		if len(vs) == 0 {
			return "", true
		}
		return vs[0], true
	}
	var okP, okB, okR, okPath bool
	sel.Profile, okP = get("profile", cloneReviewMaxArg)
	sel.Branch, okB = get("branch", cloneReviewMaxArg)
	sel.Record, okR = get("record", cloneReviewMaxArg)
	path, okPath = get("path", cloneReviewMaxPath)
	if !okP || !okB || !okR || !okPath {
		return bad("a query value is repeated, too long or has a NUL")
	}
	byBranch := sel.Profile != "" && sel.Branch != "" && sel.Record == ""
	byRecord := sel.Record != "" && sel.Profile == "" && sel.Branch == ""
	if !byBranch && !byRecord {
		return bad("name a branch (profile and branch) or a record, not both")
	}
	if file && path == "" {
		return bad("path is required")
	}
	if !file {
		path = ""
	}
	return sel, path, true
}

// cloneReviewRefused answers the errors the user can act on and reports whether it did.
func cloneReviewRefused(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, ErrCloneReviewNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	case errors.Is(err, ErrCloneReviewBadInput):
		writeErr(w, http.StatusBadRequest, "that branch or path cannot be read")
	default:
		return cameHomeRefused(w, err)
	}
	return true
}
