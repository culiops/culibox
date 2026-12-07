package web

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/vmshares"
)

// estimateTimeout bounds one estimate: the .git walk stops at 5 s, and the HEAD
// listing of a very large repo gets the rest.
const estimateTimeout = 30 * time.Second

// cleanAbs is whether p is an absolute clean path with no control character.
func cleanAbs(p string) bool {
	return filepath.IsAbs(p) && filepath.Clean(p) == p &&
		!strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// maxEstimateBytes bounds the sizes a free-space-only estimate is sent back:
// far above any repo, and far below where the free-space rule would overflow.
const maxEstimateBytes = 1 << 50

// estimateRequest is the body of POST /api/clone/estimate. FreeOnly asks for
// the free space at dir alone, judged against sizes the page already got from
// an earlier full estimate of the same repo (GitBytes, TreeBytes): an edit of
// the copy location does not walk the repo again (#371 C4).
type estimateRequest struct {
	Of        string `json:"of"`
	Dir       string `json:"dir"`
	FreeOnly  bool   `json:"free_only"`
	GitBytes  int64  `json:"git_bytes"`
	TreeBytes int64  `json:"tree_bytes"`
}

// handleCloneEstimate is POST /api/clone/estimate {of, dir}: what a private
// copy of the repo would take and whether the disk holds it (#371). The hook
// refuses a repo a box owns before any git runs there. It is a POST because it
// does work on the host (a walk of the repo, host git, a statfs): a cookie POST
// passes csrfGuard's same-origin check, a cross-site GET navigation would not.
// With free_only it reads nothing in the repo: only the free space at dir.
func (s *Server) handleCloneEstimate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req estimateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "the body must be JSON: {\"of\": <repo>, \"dir\": <copy folder>}")
		return
	}
	if !cleanAbs(req.Of) || !cleanAbs(req.Dir) {
		writeErr(w, http.StatusBadRequest, "of and dir must be absolute clean paths")
		return
	}
	var (
		e   clone.Estimate
		err error
	)
	if req.FreeOnly {
		if req.GitBytes < 0 || req.TreeBytes < 0 || req.GitBytes > maxEstimateBytes || req.TreeBytes > maxEstimateBytes {
			writeErr(w, http.StatusBadRequest, "git_bytes and tree_bytes must be sizes from an earlier estimate")
			return
		}
		e, err = clone.FreeFor(req.Dir, req.GitBytes, req.TreeBytes)
	} else {
		ctx, cancel := context.WithTimeout(r.Context(), estimateTimeout)
		defer cancel()
		e, err = s.CloneEstimate(ctx, req.Of, req.Dir)
	}
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, estimateReply{Estimate: e, VM: copyVMAt(req.Dir, s.Home, s.Shares)})
	case errors.Is(err, box.ErrUnboxableWorkspace):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, box.ErrBoxUnavailable):
		writeErr(w, http.StatusServiceUnavailable, err.Error())
	default:
		log.Printf("clone estimate of %s: %v", req.Of, err)
		writeErr(w, http.StatusInternalServerError, "could not estimate the copy; see the CuliBox log")
	}
}

// handleCloneTrackedShares is GET /api/clone/tracked-shares?profile=<name>: the
// clone_share paths of the stored profile that its repo already tracks (#410).
// The repo, the copy and the shares come from the stored profile, never from the query,
// so the page cannot point host git at a repo of its choosing. The reply is
// {"tracked": [...]}, an array even when empty. The line it feeds is a hint, so
// a failure is logged and answers the same empty array.
//
// It runs host git and reads the repo on every call, so like GET
// /api/profiles/{name}/branches it answers only this page's own signed-in
// browser session on a same-origin request: a cross-site page cannot make a
// signed-in browser run it (csrfGuard lets a GET through).
func (s *Server) handleCloneTrackedShares(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if credKindOf(r) != credCookie || !sameOrigin(r) {
		writeErr(w, http.StatusForbidden, "this list needs this page's signed-in browser session")
		return
	}
	name := r.URL.Query().Get("profile")
	if name == "" {
		writeErr(w, http.StatusBadRequest, "profile is required")
		return
	}
	var p config.AgentConfig
	var ok bool
	if s.Profiles != nil {
		p, ok = s.Profiles.Get(name)
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "no such profile")
		return
	}
	tracked := []clone.TrackedShare{}
	c, err := p.Clone()
	switch {
	case err != nil:
		log.Printf("tracked shares of %s: %v", name, err)
	case c != nil && len(c.Shares) > 0:
		ctx, cancel := context.WithTimeout(r.Context(), estimateTimeout)
		defer cancel()
		got, err := s.CloneTrackedShares(ctx, c.Of, c.Dir, c.Shares)
		if err != nil {
			log.Printf("tracked shares of %s: %v", name, err)
		} else if got != nil {
			tracked = got
		}
	}
	writeJSON(w, http.StatusOK, map[string][]clone.TrackedShare{"tracked": tracked})
}

// copyNameOK is whether s can be the one path element of a suggested copy: a
// clean name of [A-Za-z0-9._-], not starting with a dot (no "." or "..", no
// hidden folder).
func copyNameOK(s string) bool {
	if s == "" || s[0] == '.' {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// DefaultCopyParent is the folder private copies go in by default (#371):
// <home>/box-clones. On macOS `culibox init` makes it a read & write box VM
// folder (#383), so the copy dialog's default location works there.
func DefaultCopyParent(home string) string {
	return filepath.Join(home, "box-clones")
}

// suggestCopyDir is where a git repo's private copy goes by default (#371):
// <home>/box-clones/<profile>, or <home>/box-clones/<repo's folder name> when
// the profile name is not usable as a folder name, else "copy". The user can
// change it; the save-time checks still judge whatever is chosen.
func suggestCopyDir(home, profile, repo string) string {
	name := "copy"
	switch base := filepath.Base(repo); {
	case copyNameOK(profile):
		name = profile
	case repo != "" && copyNameOK(base):
		name = base
	}
	return filepath.Join(DefaultCopyParent(home), name)
}

// estimateReply is POST /api/clone/estimate's answer: the estimate, and on
// macOS what the box VM allows at the copy location, so the dialog can say a
// location the save would refuse before Start, not after it (#383).
type estimateReply struct {
	clone.Estimate
	VM *copyVM `json:"vm,omitempty"`
}

// copyVM is whether a box can write a private copy at a location, as far as
// the box VM's folders go: OK, or the save's VM refusal as a State
// ("not_shared", "pending", "read_only") and the Folder its fix is about, in
// the page's form (~ for home). "read_only" is a read-only box VM folder that
// holds the location, listed or applied, and no read & write folder to apply.
type copyVM struct {
	OK     bool   `json:"ok"`
	State  string `json:"state,omitempty"`
	Folder string `json:"folder,omitempty"`
}

// copyVMAt is copyVM for dir, a copy location. nil when there is nothing to
// say: no box VM (Linux) or a folder list that cannot be read (the save then
// says why). dir is judged as the profile save judges a copy's default_cwd
// (UnboxableDefaultCwd and the clone share check): read & write, as given
// and with its symlinks resolved. The folder named is the copy's parent when
// no folder holds it (the location itself when that parent is home or the
// root: neither can be a VM folder), the listed folder when it is only
// pending (also when a read-only folder is applied but a listed read & write
// one would fix it), and the read-only folder that holds it otherwise.
func copyVMAt(dir, home string, shares box.SharesFunc) *copyVM {
	if shares == nil {
		return nil
	}
	v, err := shares()
	if err != nil {
		log.Printf("clone estimate: the box VM's folder list: %v", err)
		return nil
	}
	show := func(p string) string {
		if d := vmDisplay(p, v.Home); d != p {
			return d
		}
		return vmDisplay(p, home)
	}
	// holder is the first folder of list that holds p and has the wanted mode:
	// read-only when ro, read & write when rw, any when neither.
	holder := func(list []box.VMShare, p string, ro, rw bool) string {
		for _, s := range list {
			if ro && s.Writable || rw && !s.Writable {
				continue
			}
			if vmshares.Within(p, s.Path, v.Fold) {
				return s.Path
			}
		}
		return ""
	}
	paths := []string{dir}
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
		paths = append(paths, real)
	}
	for _, p := range paths {
		err := v.Check(p, true)
		if err == nil {
			continue
		}
		var ns *box.NotSharedError
		if !errors.As(err, &ns) {
			return nil
		}
		switch {
		case ns.ReadOnly:
			// A listed read & write folder that is not applied yet fixes it
			// with Apply alone, whatever read-only folder holds p now.
			if f := holder(v.Listed, p, false, true); f != "" {
				return &copyVM{State: "pending", Folder: show(f)}
			}
			if f := holder(v.Applied, p, true, false); f != "" {
				return &copyVM{State: "read_only", Folder: show(f)}
			}
		case ns.Pending:
			// A listed folder only helps when it is read & write: the save
			// refuses a read-only one, so applying it would not fix this.
			if f := holder(v.Listed, p, false, true); f != "" {
				return &copyVM{State: "pending", Folder: show(f)}
			}
			if f := holder(v.Listed, p, true, false); f != "" {
				return &copyVM{State: "read_only", Folder: show(f)}
			}
		}
		parent := filepath.Dir(dir)
		if parent == string(filepath.Separator) || resolvedOrClean(parent) == resolvedOrClean(home) {
			parent = dir
		}
		return &copyVM{State: "not_shared", Folder: show(parent)}
	}
	return &copyVM{OK: true}
}

// gitIsHome reports whether repo, a git repo root, is the user's home directory:
// the repo is a dotfiles repo at ~ and copying it would copy the whole home
// (#371). Both sides are resolved (the page's home may be unloaded or a
// symlink; the server's is the one that counts). No repo or no home is false.
func gitIsHome(home, repo string) bool {
	if home == "" || repo == "" {
		return false
	}
	return resolvedOrClean(home) == resolvedOrClean(repo)
}
