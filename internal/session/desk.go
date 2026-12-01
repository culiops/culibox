package session

import (
	"log"
	"path/filepath"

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

// foldCase is whether paths compare ignoring case (desk.FoldCase: macOS).
var foldCase = desk.FoldCase

// The identity checks are internal/desk's, shared with the profile save, so a
// spawn and a save refuse the same paths. fold is a parameter so Linux tests
// pin the darwin behaviour.
func isDeskFolder(deskPath, cwd string, fold bool) bool { return desk.IsFolder(deskPath, cwd, fold) }
func inGuidesFolder(deskPath, cwd string, fold bool) bool {
	return desk.InGuides(deskPath, cwd, fold)
}
func holdsDesk(deskPath, ws string, fold bool) bool { return desk.Holds(deskPath, ws, fold) }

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

// mountsInWorkspace places Desk's read-only mounts where the box shows them
// through the workspace ws (a folder that holds Desk): the box mounts ws at its
// resolved spelling (what box.Wrap mounts), and a mount at Desk's own spelling
// would leave guides/ and the marker writable through ws when the two differ (a
// case variant on macOS, a bind alias). Each Box path is ws's resolved spelling
// joined with the mount's path below ws, found by identity (desk.RelUnder). A
// mount that is not below ws by identity keeps its path; box.Wrap refuses an
// identity-checked mount inside the workspace that the workspace would not cover.
func mountsInWorkspace(ws string, mounts []box.Mount) []box.Mount {
	real, err := filepath.EvalSymlinks(ws)
	if err != nil {
		return mounts
	}
	out := make([]box.Mount, len(mounts))
	for i, mt := range mounts {
		if rel, ok := desk.RelUnder(real, mt.Host); ok {
			mt.Box = filepath.Join(real, rel)
		}
		out[i] = mt
	}
	return out
}
