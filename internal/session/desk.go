package session

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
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

// deskRole is how a session uses Desk's folder (#404). A box that can write it
// can leave a .git there that git run by a Host session in it would follow, so
// the two roles never run at once.
type deskRole int

const (
	deskRoleNone deskRole = iota
	deskRoleHost          // a Host session in Desk's own folder
	deskRoleBox           // a boxed session in Desk's folder, or in a workspace that holds it
)

func (r deskRole) opposite() deskRole {
	switch r {
	case deskRoleHost:
		return deskRoleBox
	case deskRoleBox:
		return deskRoleHost
	}
	return deskRoleNone
}

// deskInside: cwd is a folder strictly inside Desk's folder and Desk is recorded
// (CuliBox's own). Git run there walks up to Desk's .git, so a Host session
// there is held like one in Desk. A Desk that is not recorded is a folder at the
// default path that may be the user's own: nothing is held for it.
func deskInside(dk DeskPrep, cwd string) bool {
	if dk == nil || cwd == "" || !filepath.IsAbs(cwd) || dk.Path() == "" || !dk.Recorded() {
		return false
	}
	return desk.Below(dk.Path(), cwd, foldCase)
}

// deskRoleOf is the role of a session of this tier, profile and workspace, from
// the same checks the spawn gate uses (a clone or private-copy spawn has none
// and is not asked). A Host session is in Desk's own folder or inside it; a
// boxed one is in Desk's folder or in a workspace that holds it (a box inside
// Desk cannot reach Desk's own folder). It stats the disk: never under m.mu.
func deskRoleOf(dk DeskPrep, runtime, agent, cwd string) deskRole {
	if dk == nil {
		return deskRoleNone
	}
	gate := cwd != "" && filepath.IsAbs(cwd) && dk.Path() != "" &&
		isDeskFolder(dk.Path(), cwd, foldCase) && gatesDesk(dk, agent)
	switch {
	case runtime == config.RuntimeBox && (gate || deskHolds(dk, cwd)):
		return deskRoleBox
	case runtime != config.RuntimeBox && (gate || deskInside(dk, cwd)):
		return deskRoleHost
	}
	return deskRoleNone
}

// deskLiveSession is what holdDesk reads of a live session under the locks.
type deskLiveSession struct {
	name, runtime, agent, cwd string
}

// holdDesk takes a spawn's Desk reservation of role and refuses it when a live
// session, or a spawn still in flight, has the opposite role. The reservation is
// counted under m.mu before anyone looks, so two opposite spawns together can
// both refuse but never both pass. The returned release drops it exactly once:
// the spawn defers it and calls it right after the session is published, so the
// published session is visible before the reservation goes. On a refusal the
// reservation is already released and the error is desk.ErrDeskBusy.
//
// The live sessions' roles come from their runtime, agent and cwd, so sessions
// adopted after a restart count and nothing is persisted. They are computed
// after m.mu is released: they stat the disk.
func (m *Manager) holdDesk(dk DeskPrep, role deskRole) (func(), error) {
	opp := role.opposite()
	m.mu.Lock()
	m.deskPending[role]++
	pending := m.deskPending[opp]
	var snap []deskLiveSession
	for _, o := range m.sessions {
		o.mu.Lock()
		if o.status != statusExited && o.CloneOf == "" {
			snap = append(snap, deskLiveSession{o.name, o.Runtime, o.Agent, o.Cwd})
		}
		o.mu.Unlock()
	}
	m.mu.Unlock()
	release := sync.OnceFunc(func() {
		m.mu.Lock()
		m.deskPending[role]--
		m.mu.Unlock()
	})
	var names []string
	for _, o := range snap {
		if deskRoleOf(dk, o.runtime, o.agent, o.cwd) == opp {
			names = append(names, o.name)
		}
	}
	if len(names) == 0 && pending == 0 {
		return release, nil
	}
	release()
	return func() {}, desk.DeskBusyError(role == deskRoleHost, deskNames(names), len(names) > 1)
}

// DeskClaimer is what a Host spawn in Desk asks of the box layer: stop the idle
// boxes over Desk's folder and report any box that cannot be stopped, a live
// one or another instance's. *box.Manager.ClaimForGrant is the one
// implementation (the write-window grant's own check). Optional, like the other
// extensions of Boxes: without it no box layer runs a box.
type DeskClaimer interface {
	ClaimForGrant(ctx context.Context, cwd, self string) (box.GrantBlock, error)
}

// deskClaimTimeout bounds the stop of idle boxes over Desk before a Host spawn.
const deskClaimTimeout = 30 * time.Second

// takeDeskHold is holdDesk plus, for a Host spawn, the box layer's boxes (cwd is
// the Host session's folder: Desk or inside it). A box
// outlives its last session by the idle TTL, and a process the agent left in it
// keeps write access to Desk's folder, so a Host spawn also has CuliBox stop the
// idle boxes over Desk (invisible: no session uses them). A box with a live
// session is refused through that session by holdDesk already; a box that
// cannot be stopped, a check that fails, or another instance's box refuses the
// spawn. Docker not answering runs no box, so it goes on. The reservation is
// held throughout, so no boxed Desk spawn can join the idle box meanwhile, and
// m.mu is never held across the stop. On an error the reservation is released.
func (m *Manager) takeDeskHold(dk DeskPrep, role deskRole, cwd string) (func(), error) {
	rel, err := m.holdDesk(dk, role)
	if err != nil || role != deskRoleHost {
		return rel, err
	}
	fail := func(err error) (func(), error) {
		rel()
		return func() {}, err
	}
	m.mu.Lock()
	boxes := m.boxes
	m.mu.Unlock()
	if c, ok := boxes.(DeskClaimer); ok {
		ctx, cancel := context.WithTimeout(context.Background(), deskClaimTimeout)
		gb, err := c.ClaimForGrant(ctx, dk.Path(), "")
		cancel()
		switch {
		case err != nil && (errors.Is(err, box.ErrDockerNotRunning) || errors.Is(err, box.ErrDockerDenied)):
			// Docker is not running, or does not let this user in: no box can be
			// running (one started under another permission is a known limit).
			log.Printf("desk: no box can be running (%v), so none uses Desk's folder", err)
		case err != nil:
			log.Printf("desk: checking the boxes over Desk's folder: %v", err)
			return fail(desk.BoxCheckFailedError())
		case gb.Stopping:
			return fail(desk.BoxOverDeskError())
		case gb.Why != "":
			return fail(desk.BoxRunningOverDeskError())
		}
	}
	// The look at .git before the claim is stale: a process left in the box may
	// have planted one while it was stopped. After this nothing runs over Desk,
	// and the reservation holds off a boxed spawn until the session is published.
	gf, gerr := desk.GitFolder(dk.Path(), cwd, foldCase)
	switch {
	case gerr != nil:
		return fail(gerr)
	case gf != "":
		return fail(desk.GitInDeskError(gf))
	}
	return rel, nil
}

// deskNames lists at most three session names in quotes, then "and N more". ""
// when there is none (only a spawn in flight conflicts).
func deskNames(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = `"` + n + `"`
	}
	switch n := len(q); {
	case n == 0:
		return ""
	case n == 1:
		return q[0]
	case n <= 3:
		return strings.Join(q[:n-1], ", ") + " and " + q[n-1]
	default:
		return fmt.Sprintf("%s and %d more", strings.Join(q[:3], ", "), n-3)
	}
}
