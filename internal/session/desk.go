package session

import (
	"log"
	"path/filepath"

	"github.com/culiops/culibox/internal/desk"
)

// DeskPrep is the Desk folder as a spawn sees it: where it is, and what to do
// before a session starts in it (refuse unless it is CuliBox's, refresh the
// guides, name the read-only mounts). *desk.Desk is the one implementation.
type DeskPrep interface {
	Path() string
	Prepare() (desk.Prepared, error)
}

// SetDesk installs Desk. Call once at boot. Without it no spawn is gated by
// folder, and the guides folder is not protected from a workspace.
func (m *Manager) SetDesk(d DeskPrep) {
	m.mu.Lock()
	m.desk = d
	m.mu.Unlock()
}

// pathForms is p as cleaned and, when it resolves, as resolved through symlinks:
// the spellings a folder can be reached by.
func pathForms(p string) []string {
	forms := []string{filepath.Clean(p)}
	if real, err := filepath.EvalSymlinks(p); err == nil && real != forms[0] {
		forms = append(forms, real)
	}
	return forms
}

// deskFolder classifies cwd (absolute, as Spawn resolved it) against Desk:
// inGuides says it is Desk's guides folder or inside it (refused for every
// profile and tier: CuliBox replaces that folder on every sync), atDesk that it
// is Desk's own folder, whatever the profile. Both compare every spelling of
// each side, so a symlink to the folder, or Desk's path reached through one, is
// caught. The gate is by folder, not by profile.
func deskFolder(dk DeskPrep, cwd string) (atDesk, inGuides bool) {
	if dk == nil || cwd == "" || !filepath.IsAbs(cwd) {
		return false, false
	}
	deskPath := dk.Path()
	if deskPath == "" {
		return false, false
	}
	for _, df := range pathForms(deskPath) {
		for _, cf := range pathForms(cwd) {
			if cf == df {
				atDesk = true
			}
			if desk.InsideGuides(df, cf) {
				inGuides = true
			}
		}
	}
	return atDesk, inGuides
}

// prepareDesk is the Desk gate of a spawn whose folder is Desk's: it refuses
// unless Desk is CuliBox's (desk.ErrNotReady) or its guides folder cannot be
// made (desk.ErrGuides), and otherwise brings the guides and placeholders up to
// date. Errors are returned as they are, for the API to map. The Notice is
// logged and returned for the session.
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
