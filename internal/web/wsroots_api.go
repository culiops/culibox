package web

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/gitrepo"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/wsroots"
)

const (
	rootsBrowserOnlyMsg = "changing workspace roots needs this page's signed-in browser session"
	rootsFailedMsg      = "Could not change the workspace roots. The full error is in the CuliBox log."
	rootsCorruptMsg     = "The workspace roots list is damaged, so it cannot be changed. Fix or delete workspace-roots.json in CuliBox's data folder."
	rootsKind           = "workspace_root"
)

// RootsAudit adapts a credential-audit recorder to the AuditFunc the
// workspace-roots service calls before every save: one row per added or
// removed root, the root's path as the name.
func RootsAudit(rec CredRecorder) wsroots.AuditFunc {
	return func(action, path, actor string) error {
		return rec.RecordCred(broker.CredEvent{Action: action, Kind: rootsKind, Name: path, Actor: actor})
	}
}

// rootRow is one entry of GET /api/workspace-roots.
type rootRow struct {
	Path      string     `json:"path"`
	Added     *time.Time `json:"added,omitempty"`
	LastUsed  *time.Time `json:"last_used,omitempty"`
	Available bool       `json:"available"`
	Always    bool       `json:"always,omitempty"`
}

// placeRow is one entry of "elsewhere".
type placeRow struct {
	Path  string `json:"path"`
	Label string `json:"label"`
}

// elsewhere is the "Other places" list: the scan's project folders minus any
// that home or a root already reaches. Never nil, so it encodes as [].
func (s *Server) elsewhere(ctx context.Context) []placeRow {
	out := []placeRow{}
	for _, p := range s.Roots.Elsewhere(ctx) {
		if s.Roots.Covering(p.Path) == "" {
			out = append(out, placeRow{Path: p.Path, Label: p.Label})
		}
	}
	return out
}

// rootsView is the reply of GET (and of a successful POST or DELETE): home
// first, then each added root. Only a GET from the signed-in browser (scan
// true: a cookie, not a device token) runs the "Other places" scan; any other
// reply carries an empty list, and the page keeps the one it has.
func (s *Server) rootsView(ctx context.Context, scan bool) map[string]any {
	// Home is shown as the resolved spelling Covering and the check use, so the
	// client sees one spelling of it.
	rows := []rootRow{{Path: resolvedOrClean(s.Home), Always: true, Available: isDir(s.Home)}}
	list, err := s.Roots.List()
	paths := make([]string, 0, len(list))
	for _, r := range list {
		paths = append(paths, r.Path)
	}
	live := s.rootHealth.live(paths)
	for _, r := range list {
		row := rootRow{Path: r.Path, Available: live[r.Path] && s.rootAllowed(r.Path)}
		if !r.Added.IsZero() {
			a := r.Added
			row.Added = &a
		}
		if !r.LastUsed.IsZero() {
			l := r.LastUsed
			row.LastUsed = &l
		}
		rows = append(rows, row)
	}
	places := []placeRow{}
	if scan {
		places = s.elsewhere(ctx)
	}
	return map[string]any{
		"roots":     rows,
		"elsewhere": places,
		"corrupt":   err != nil,
	}
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// rootAllowed is the rest of "the file API would serve this root now", given
// that the root is live (rootHealth: still a directory, not redirected through
// a symlink since it was added): not a forbidden folder, CuliBox's own data
// folder included (a hand-edited file can name one). With liveness it mirrors
// the fs policy's drop rules, so "not available" is what the Files view shows.
func (s *Server) rootAllowed(path string) bool {
	return wsroots.Refusal(filepath.Clean(path), wsroots.Env{Home: resolvedOrClean(s.Home), DataDir: resolvedOrClean(s.DataDir)}) == ""
}

func resolvedOrClean(p string) string {
	if p == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}

// writeRootsErr maps a root-service error to the coded reply the page acts on.
func writeRootsErr(w http.ResponseWriter, err error) {
	var ref *wsroots.RefusedError
	switch {
	case errors.As(err, &ref):
		writeErrCode(w, http.StatusBadRequest, ref.Reason, "refused")
	case errors.Is(err, wsroots.ErrCovered):
		writeErrCode(w, http.StatusConflict, err.Error(), "covered")
	case errors.Is(err, wsroots.ErrCap):
		writeErrCode(w, http.StatusConflict, err.Error(), "cap")
	case errors.Is(err, wsroots.ErrCorrupt):
		log.Printf("workspace roots: %v", err)
		writeErrCode(w, http.StatusConflict, rootsCorruptMsg, "list_corrupt")
	case errors.Is(err, wsroots.ErrNotDir):
		writeErrCode(w, http.StatusBadRequest, err.Error(), "not_dir")
	case errors.Is(err, wsroots.ErrNotFound):
		writeErrCode(w, http.StatusNotFound, err.Error(), "not_found")
	default:
		// Audit and OS errors carry data-dir paths: the log has them, the page
		// gets fixed copy.
		log.Printf("workspace roots: %v", err)
		writeErr(w, http.StatusInternalServerError, rootsFailedMsg)
	}
}

// handleWorkspaceRoots serves /api/workspace-roots (GET list, POST add, DELETE
// remove). Writes are browser-only: a token holder, and so any agent, must not
// widen what the web UI can open.
func (s *Server) handleWorkspaceRoots(w http.ResponseWriter, r *http.Request) {
	if s.Roots == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodGet && !browserOnly(w, r, rootsBrowserOnlyMsg) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.rootsView(r.Context(), credKindOf(r) == credCookie))
	case http.MethodPost, http.MethodDelete:
		var req struct {
			Path string `json:"path"`
		}
		if !decodeVMBody(w, r, &req) {
			return
		}
		var err error
		if r.Method == http.MethodPost {
			_, err = s.Roots.Add(req.Path, storeActor)
		} else {
			err = s.Roots.Remove(req.Path, storeActor)
		}
		if err != nil {
			writeRootsErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, s.rootsView(r.Context(), false))
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// folderCheck is what New session says of a folder. root covers it already, ""
// when none does: addRoot is then the folder that would become one, and refused
// is why it may not, "" when it may.
type folderCheck struct {
	path, root, addRoot, refused string
	exists, isDir                bool
}

func (s *Server) checkFolder(in string) folderCheck {
	c := folderCheck{path: gitrepo.Normalize(in)}
	fi, err := os.Stat(c.path)
	c.exists = err == nil
	c.isDir = c.exists && fi.IsDir()
	c.root = s.Roots.Covering(c.path)
	c.addRoot = c.path
	if c.isDir {
		if top := gitrepo.WorkspaceRoot(c.path); top != "" {
			c.addRoot = top
		}
	}
	// A covered path is already reachable: the refusal line applies only to a
	// folder that would have to become a root.
	if c.root == "" {
		// As Service.Add will, so the page does not offer what the add refuses.
		c.refused = wsroots.Refusal(c.addRoot, wsroots.Env{Home: resolvedOrClean(s.Home), DataDir: resolvedOrClean(s.DataDir), OnDisk: box.HostFolderRefusal})
	}
	return c
}

// SessionFolder reports whether New session takes path as a session's folder.
// path must be absolute.
func (s *Server) SessionFolder(path string) bool {
	if s.Roots == nil || strings.ContainsRune(path, 0) || !filepath.IsAbs(path) {
		return false
	}
	c := s.checkFolder(path)
	return c.isDir && c.refused == ""
}

// handleWorkspaceCheck serves GET /api/workspace/check?path=: what starting a
// session in one path would do to the workspace roots. It is an existence check
// on a single path and never lists contents.
func (s *Server) handleWorkspaceCheck(w http.ResponseWriter, r *http.Request) {
	if s.Roots == nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	in := r.URL.Query().Get("path")
	if in == "" || strings.ContainsRune(in, 0) || !filepath.IsAbs(in) {
		writeErr(w, http.StatusBadRequest, "path must be absolute")
		return
	}
	c := s.checkFolder(in)
	path, exists, isDir, root, addRoot, refused := c.path, c.exists, c.isDir, c.root, c.addRoot, c.refused
	reason, code, bad := unboxableCwdCode(path, s.Home, protectedNow(s.Protected, s.LiveProtected), s.Shares, readHostMounts)
	vmShared, vmPending := s.vmShared(addRoot)
	if bad && code == "" {
		code = "unboxable"
	}
	// A git folder boxes only as a private copy (#371): the page disables
	// "Box · in place" and opens the conversion from these. An unreadable .git
	// is left to the spawn refusal, which words it.
	var shape box.GitShape
	suggested := ""
	if isDir {
		shape, _ = box.GitShapeOf(path)
		if shape.Repo != "" {
			// Where this profile's private copy would go, by the same rule a needs_copy refusal uses.
			suggested = suggestCopyDir(s.Home, r.URL.Query().Get("profile"), shape.Repo)
		}
	}
	resp := map[string]any{
		"path":          path,
		"exists":        exists,
		"is_dir":        isDir,
		"root":          root,
		"would_add":     isDir && root == "" && refused == "",
		"add_root_path": addRoot,
		"refused":       refused,
		"box":           map[string]any{"ok": !bad, "reason": reason, "code": code},
		"vm_shared":     vmShared,
		"vm_pending":    vmPending, // listed in the VM folders, not applied yet: the page opens the list, not an add card (#424)
		"git_repo":      shape.Repo,
		"git_worktree":  shape.Worktree,
		"git_inside":    shape.Inside,
		"git_home":      gitIsHome(s.Home, shape.Repo),
		"git_lfs":       shape.LFS, // New session says the repo's LFS files arrive as pointer files (#414)
		"suggested":     suggested,
	}
	if shape.Worktree && credKindOf(r) == credCookie { // the signed-in browser only: a token's answer never lists what a folder holds
		if m := mainRepoOf(s.Home, shape.Repo); m != "" {
			resp["main_repo"] = m // the page offers it as the folder (#425)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// mainRepoOf is the main checkout of the linked worktree rooted at wt, for the page to offer as the folder (#425).
// It is gitrepo.WorkspaceRoot's own answer, so it holds only when the main checkout sits near the worktree and the
// gitdir walk follows no link; "" when it is the worktree itself (the main is not found), has no .git directory, or is
// the git repo at the home directory (never copied, so offering it would only lead to another refusal).
func mainRepoOf(home, wt string) string {
	wt = gitrepo.Normalize(wt)
	if r, ok := gitrepo.Locate(wt); !ok || !r.Linked || r.Top != wt {
		return "" // not the root of a linked worktree
	}
	m := gitrepo.WorkspaceRoot(wt)
	if m == "" || m == wt {
		return ""
	}
	if fi, err := os.Lstat(filepath.Join(m, ".git")); err != nil || !fi.IsDir() || gitIsHome(home, m) {
		return ""
	}
	return m
}

// vmShared reports whether the box VM can see p: always true without a VM
// (Linux), else p must lie inside a folder the running VM shares. pending: it
// cannot, but p lies inside a folder listed and not applied yet, so its fix is
// Apply, not an add (an add card for a listed folder is a mode change).
func (s *Server) vmShared(p string) (shared, pending bool) {
	if s.Shares == nil {
		return true, false
	}
	v, err := s.Shares()
	if err != nil {
		return false, false
	}
	err = v.Check(p, false)
	if err == nil {
		return true, false
	}
	var ns *box.NotSharedError
	return false, errors.As(err, &ns) && ns.Pending
}

// rootAdd is the "root" member of the 201 body of POST /api/sessions: whether
// the Start made its folder a workspace root, and why not when it did not.
type rootAdd struct {
	Added  bool   `json:"added"`
	Path   string `json:"path"`
	Reason string `json:"reason,omitempty"`
}

// rootAfterSpawn is the add_root step of a successful Start (#343 spec 6.3). Only
// for the signed-in browser (a cookie and a strict same-origin request; a bearer
// token or an agent never widens what the page reaches) it adds the session's repo
// top, or its folder when it is in no repo. It then notes the use of the covering
// root, after the add so a root just added counts. A clone-mode spawn is skipped:
// its folder is the box's own copy (R3). Nil means nothing to report: no service,
// not asked, a folder home or a root already reaches, or a clone.
//
// info.Cwd is the folder as typed (made absolute, links kept) while the roots
// and info.WorkspaceRoot are resolved, so the cwd is resolved once here: a
// covered folder typed through a link is still covered, and still a use.
func (a *API) rootAfterSpawn(r *http.Request, info session.Info, addRoot, cloneAsked bool) *rootAdd {
	if a.Roots == nil {
		return nil
	}
	cwd := gitrepo.Normalize(info.Cwd)
	res := a.addRootAfterSpawn(r, info, cwd, addRoot, cloneAsked)
	// After the add, so a root this Start just added is also this Start's use.
	a.Roots.Touch(cwd)
	return res
}

// addRootAfterSpawn adds the Start's repo top (else its resolved cwd) as a root
// when the request may and nothing reaches it yet; see rootAfterSpawn.
func (a *API) addRootAfterSpawn(r *http.Request, info session.Info, cwd string, addRoot, cloneAsked bool) *rootAdd {
	if !addRoot || credKindOf(r) != credCookie || !strictSameOrigin(r) || cloneAsked || info.CloneOf != "" {
		return nil
	}
	target := info.WorkspaceRoot
	if target == "" {
		target = cwd
	}
	if target == "" || !filepath.IsAbs(target) {
		return nil
	}
	// The folder itself decides "already reachable": a repo top above a root
	// must not widen the list to the top.
	if a.Roots.Covering(cwd) != "" || a.Roots.Covering(target) != "" {
		return nil
	}
	root, err := a.Roots.Add(target, storeActor)
	if err == nil {
		return &rootAdd{Added: true, Path: root.Path}
	}
	var refused *wsroots.RefusedError
	switch {
	case errors.As(err, &refused):
		return &rootAdd{Path: target, Reason: refused.Reason}
	case errors.Is(err, wsroots.ErrCovered):
		return nil
	case errors.Is(err, wsroots.ErrCap):
		return &rootAdd{Path: target, Reason: "the " + strconv.Itoa(wsroots.MaxRoots) + "-root limit is reached"}
	case errors.Is(err, wsroots.ErrCorrupt):
		return &rootAdd{Path: target, Reason: wsroots.FileName + " is damaged"}
	case errors.Is(err, wsroots.ErrNotDir):
		return &rootAdd{Path: target, Reason: "that folder is not a directory"}
	}
	// Anything else came from the audit callback. The raw error stays in the
	// log; the body gets a fixed phrase.
	log.Printf("web: workspace root %q not added after a start: %v", target, err)
	return &rootAdd{Path: target, Reason: "the audit log could not record it"}
}
