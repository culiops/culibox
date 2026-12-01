package session

import (
	"log"
	"os"
	"path/filepath"
	"runtime"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/desk"
)

// DeskPrep is the Desk folder as a spawn sees it: where it is, what its profile
// is called, whether desk.json records it, and what to do before a session
// starts in it (refuse unless it is CuliBox's, refresh the guides, name the
// read-only mounts). *desk.Desk is the one implementation.
type DeskPrep interface {
	Path() string
	// ProfileName is the built-in Desk profile's name ("" when there is none).
	ProfileName() string
	// Recorded: desk.json names a Desk path, so the folder there is Desk's even
	// when it has since gone wrong. False before any Desk was made, when a folder
	// at the default path is the user's own and CuliBox never takes it over.
	Recorded() bool
	Prepare() (desk.Prepared, error)
}

// SetDesk installs Desk. Call once at boot. Without it no spawn is gated by
// folder, and the guides folder is not protected from a workspace.
func (m *Manager) SetDesk(d DeskPrep) {
	m.mu.Lock()
	m.desk = d
	m.mu.Unlock()
}

// foldCase is whether paths compare ignoring case: macOS, like box.Overlaps and
// the share check (APFS folds case by default).
var foldCase = runtime.GOOS == "darwin"

// pathForms is p as cleaned and, when it resolves, as resolved through symlinks:
// the spellings a folder can be reached by.
func pathForms(p string) []string {
	forms := []string{filepath.Clean(p)}
	if real, err := filepath.EvalSymlinks(p); err == nil && real != forms[0] {
		forms = append(forms, real)
	}
	return forms
}

// ancestors is p and each parent of it, up to the root.
func ancestors(p string) []string {
	var out []string
	for p = filepath.Clean(p); ; p = filepath.Dir(p) {
		out = append(out, p)
		if filepath.Dir(p) == p {
			return out
		}
	}
}

// statOf is the identity of what p names (symlinks followed), or nil.
func statOf(p string) os.FileInfo {
	fi, err := os.Stat(p)
	if err != nil {
		return nil
	}
	return fi
}

func sameWithin(a, b string, fold bool) bool {
	return box.Within(a, b, fold) && box.Within(b, a, fold)
}

// isDeskFolder: cwd is Desk's own folder. Decided by file identity, not by
// spelling (a case variant on macOS, a symlink, a bind alias are all the same
// folder); the lexical comparison, case-folded when fold is set, is the answer
// only when an identity cannot be read (a path that does not exist yet).
func isDeskFolder(deskPath, cwd string, fold bool) bool {
	if dst := statOf(deskPath); dst != nil {
		if cst := statOf(cwd); cst != nil {
			return os.SameFile(dst, cst)
		}
	}
	for _, df := range pathForms(deskPath) {
		for _, cf := range pathForms(cwd) {
			if sameWithin(cf, df, fold) {
				return true
			}
		}
	}
	return false
}

// inGuidesFolder: cwd is <desk>/guides or below it. When guides is a real folder
// the answer is by identity: cwd, or an existing ancestor of it, is that folder
// (so a case variant, a symlink or a bind alias is caught, and so is a path
// below it that does not exist yet). Otherwise (no guides folder to compare
// with, or it is a link) the lexical comparison decides, case-folded when fold is
// set; its false positive on a case-sensitive volume is the safe side, as for
// box.Overlaps.
func inGuidesFolder(deskPath, cwd string, fold bool) bool {
	guides := filepath.Join(deskPath, "guides")
	if gst, err := os.Lstat(guides); err == nil && gst.IsDir() {
		for _, cf := range pathForms(cwd) {
			for _, a := range ancestors(cf) {
				if st := statOf(a); st != nil && os.SameFile(st, gst) {
					return true
				}
			}
		}
		return false
	}
	for _, df := range pathForms(deskPath) {
		for _, cf := range pathForms(cwd) {
			if box.Within(cf, filepath.Join(df, "guides"), fold) {
				return true
			}
		}
	}
	return false
}

// holdsDesk: the workspace ws is a strict ancestor of Desk's folder, so a box
// that mounts ws writable shows Desk's guides and marker writable inside it. By
// identity as in isDeskFolder (an ancestor of Desk's path is ws), lexical
// (case-folded when fold is set) only when an identity cannot be read.
func holdsDesk(deskPath, ws string, fold bool) bool {
	if isDeskFolder(deskPath, ws, fold) {
		return false // Desk's own folder is the gate's, not an ancestor's
	}
	if wst := statOf(ws); wst != nil && statOf(deskPath) != nil {
		for _, df := range pathForms(deskPath) {
			for _, a := range ancestors(df)[1:] {
				if st := statOf(a); st != nil && os.SameFile(st, wst) {
					return true
				}
			}
		}
		return false
	}
	for _, df := range pathForms(deskPath) {
		for _, wf := range pathForms(ws) {
			if box.Within(df, wf, fold) {
				return true
			}
		}
	}
	return false
}

// deskFolder classifies cwd (absolute, as Spawn resolved it) against Desk:
// inGuides says it is Desk's guides folder or inside it (refused for every
// profile and tier: CuliBox replaces that folder on every sync), atDesk that it
// is Desk's own folder.
func deskFolder(dk DeskPrep, cwd string) (atDesk, inGuides bool) {
	if dk == nil || cwd == "" || !filepath.IsAbs(cwd) {
		return false, false
	}
	deskPath := dk.Path()
	if deskPath == "" {
		return false, false
	}
	return isDeskFolder(deskPath, cwd, foldCase), inGuidesFolder(deskPath, cwd, foldCase)
}

// deskHolds is holdsDesk for a Desk and a workspace, off when either is empty.
func deskHolds(dk DeskPrep, ws string) bool {
	if dk == nil || ws == "" || !filepath.IsAbs(ws) || dk.Path() == "" {
		return false
	}
	return holdsDesk(dk.Path(), ws, foldCase)
}

// gatesDesk: a spawn in Desk's own folder goes through Desk (Prepare, refused
// with desk.ErrNotReady unless Desk is CuliBox's) when it is the built-in Desk
// profile, or when desk.json records Desk's path. Before any Desk is recorded, a
// folder at the default path that CuliBox did not make is the user's own, and
// any other profile spawns there as in any folder: CuliBox never takes a folder
// over.
func gatesDesk(dk DeskPrep, agent string) bool {
	if name := dk.ProfileName(); name != "" && agent == name {
		return true
	}
	return dk.Recorded()
}

// prepareDesk runs Desk's Prepare for a spawn: the guides and placeholders are
// brought up to date and the read-only mounts named. Errors are returned as they
// are, for the API to map. The Notice is logged and returned for the session.
func prepareDesk(dk DeskPrep, agent string) (desk.Prepared, error) {
	p, err := dk.Prepare()
	if err != nil {
		return desk.Prepared{}, err
	}
	if p.Notice != "" {
		log.Printf("spawn %s: desk: %s", agent, p.Notice)
	}
	return p, nil
}
