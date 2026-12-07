package session

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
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

// boxMountOf is the folder box.Wrap mounts for a boxed spawn in cwd (#404): cwd
// resolved as Wrap resolves it (filepath.EvalSymlinks); while part of it does not
// exist yet, its nearest existing folder resolved with the rest joined on
// (box.WalkPath), which is what Wrap resolves it to once it is made with no link
// in it; cwd cleaned when neither can be read (a link loop), which Wrap then
// matches only if it resolves to exactly that.
func boxMountOf(cwd string) string {
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		return real
	}
	if w, err := box.WalkPath(cwd); err == nil {
		return w.Folder
	}
	return filepath.Clean(cwd)
}

// deskRole is how a session uses Desk (#404). A box that can write a folder can
// leave a .git there that git run by a Host session in it, or below it, would
// follow, so the two roles never run at once on such a pair (see deskUse).
type deskRole int

const (
	deskRoleNone deskRole = iota
	deskRoleHost          // a Host session in Desk's own folder, or inside it
	deskRoleBox           // a boxed session in Desk's folder, in a workspace that holds it, or inside Desk; at spawn, also one outside Desk
)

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

// deskUse is how a session uses Desk (#404): its role, whether it conflicts with
// every session of the opposite role (whole: Desk's own folder, or a workspace
// that holds Desk, where the box can write Desk's root and its .git), and the
// folder it runs in. A box strictly inside Desk is not whole: it conflicts only
// with a Host session whose folder is the box's folder or inside it, because git
// there walks up, never down, or whose path is resolved through the box's folder,
// where the box can swap a name for a link (desk.Contains). A boxed spawn outside
// Desk takes a box use that is not whole either, so a Host Desk session whose path
// is resolved through its folder refuses it; deskUseOf gives a live session
// there no role, as the Host side's claim covers a box that runs first.
type deskUse struct {
	role  deskRole
	whole bool
	path  string
}

// deskConflict: the two uses have opposite roles and the box can write what git
// run by the Host session reads, or change where the Host session's path leads.
// The folders are compared by identity.
func deskConflict(a, b deskUse) bool { return deskConflictFold(a, b, foldCase) }

// deskConflictFold is deskConflict with the case folding as a parameter, for
// the lexical fallback (a folder that cannot be read), so Linux pins macOS.
func deskConflictFold(a, b deskUse, fold bool) bool {
	if a.role == deskRoleNone || b.role == deskRoleNone || a.role == b.role {
		return false
	}
	boxUse, hostUse := a, b
	if a.role == deskRoleHost {
		boxUse, hostUse = b, a
	}
	return boxUse.whole || desk.Contains(boxUse.path, hostUse.path, fold)
}

// deskUseOf is the use a session of this tier, profile and workspace makes of
// Desk, from the same checks the spawn gate uses. A Host session is in Desk's own
// folder or inside it; a boxed one is in Desk's folder or in a workspace that
// holds it (whole), or strictly inside Desk (its own folder). A clone or
// private-copy session is read the same way, from its box folder. It stats the
// disk: never under m.mu.
func deskUseOf(dk DeskPrep, runtime, agent, cwd string) deskUse {
	if dk == nil {
		return deskUse{}
	}
	gate := cwd != "" && filepath.IsAbs(cwd) && dk.Path() != "" &&
		isDeskFolder(dk.Path(), cwd, foldCase) && gatesDesk(dk, agent)
	switch {
	case runtime == config.RuntimeBox && (gate || deskHolds(dk, cwd)):
		return deskUse{role: deskRoleBox, whole: true, path: cwd}
	case runtime == config.RuntimeBox && deskInside(dk, cwd):
		return deskUse{role: deskRoleBox, path: cwd}
	case runtime != config.RuntimeBox && (gate || deskInside(dk, cwd)):
		return deskUse{role: deskRoleHost, path: cwd}
	}
	return deskUse{}
}

// deskLiveSession is what holdDesk reads of a live session under the locks.
type deskLiveSession struct {
	name, runtime, agent, cwd string
}

// holdDesk takes a spawn's Desk reservation for use and refuses it when a live
// session, or a spawn still in flight, conflicts with it. The reservation is
// recorded under m.mu before anyone looks, so two conflicting spawns together
// can both refuse but never both pass: the one that records second sees the
// first. The returned release drops it exactly once: the spawn defers it and
// calls it right after the session is published, so the published session is
// visible before the reservation goes. On a refusal the reservation is already
// released and the error is desk.ErrDeskBusy.
//
// The live sessions' uses come from their runtime, agent and cwd (for a boxed
// session, the folder its box mounts, its workspace, when that is known), so
// sessions adopted after a restart count and nothing new is persisted. A clone
// or private-copy session counts too: its box folder is where it writes, and
// one inside Desk is a use of that folder. Every comparison is made after m.mu
// is released: it stats the disk.
func (m *Manager) holdDesk(dk DeskPrep, use deskUse) (func(), error) {
	hostSpawn := use.role == deskRoleHost
	e := &use
	m.mu.Lock()
	var pending []deskUse
	for _, p := range m.deskPending {
		pending = append(pending, *p)
	}
	m.deskPending = append(m.deskPending, e)
	var snap []deskLiveSession
	for _, o := range m.sessions {
		o.mu.Lock()
		if o.status != statusExited {
			cwd := o.Cwd
			if o.Runtime == config.RuntimeBox && o.workspace != "" {
				// The folder its box mounts, fixed when the box was made, not
				// where Cwd leads now: a link on it may have changed since.
				cwd = o.workspace
			}
			snap = append(snap, deskLiveSession{o.name, o.Runtime, o.Agent, cwd})
		}
		o.mu.Unlock()
	}
	m.mu.Unlock()
	release := sync.OnceFunc(func() {
		m.mu.Lock()
		m.deskPending = slices.DeleteFunc(m.deskPending, func(p *deskUse) bool { return p == e })
		m.mu.Unlock()
	})
	var names []string
	for _, o := range snap {
		if (o.runtime == config.RuntimeBox) == (use.role == deskRoleBox) {
			continue // the same tier never conflicts: skip its stats
		}
		if deskConflict(use, deskUseOf(dk, o.runtime, o.agent, o.cwd)) {
			names = append(names, o.name)
		}
	}
	inFlight := slices.ContainsFunc(pending, func(p deskUse) bool { return deskConflict(use, p) })
	if len(names) == 0 && !inFlight {
		return release, nil
	}
	release()
	return func() {}, desk.DeskBusyError(hostSpawn, deskNames(names), len(names) > 1)
}

// DeskClaimer is what a Host spawn in Desk asks of the box layer: stop the idle
// boxes that can write the Host session's folder or change a name the walk to it
// reads (the box's workspace is, or holds, that folder or a folder the walk of
// cwd, or of a spelling in also, looks a name up in) and report any box that
// cannot be stopped, a live one or another instance's.
// *box.Manager.ClaimCovering is the one implementation. Optional, like the other
// extensions of Boxes: without it no box layer runs a box.
type DeskClaimer interface {
	ClaimCovering(ctx context.Context, cwd, self string, also ...string) (box.GrantBlock, error)
}

// deskClaimTimeout bounds the stop of idle boxes over a Host folder before a Host
// spawn.
const deskClaimTimeout = 30 * time.Second

// takeDeskHold is holdDesk plus, for a Host spawn, the box layer's boxes (use.path
// is the Host session's folder: Desk or inside it). A box outlives its last
// session by the idle TTL, and a process the agent left in it keeps write access
// to the folder, so a Host spawn also has CuliBox stop the idle boxes that can
// write its folder or change where its path leads (invisible: no session uses
// them). A box with a live session is refused through that session by holdDesk
// already, except a live box outside Desk whose folder holds a link on the path
// (it has no Desk role) and a live box whose session has no known workspace: the
// claim refuses those. A box that cannot be stopped, a check that fails, or
// another instance's box refuses the spawn. Docker not running means no box runs, so it
// goes on. The reservation is held throughout, so no boxed Desk spawn can join
// the idle box meanwhile, and m.mu is never held across the stop. On an error
// the reservation is released.
func (m *Manager) takeDeskHold(dk DeskPrep, use deskUse) (func(), error) {
	rel, err := m.holdDesk(dk, use)
	if err != nil || use.role != deskRoleHost {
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
		// Claimed on Desk's own spelling and on the one the session starts at.
		// Box labels are paths with symlinks resolved, so Desk's spelling finds a
		// box started through Desk's path when the Host folder is reached through
		// another (a bind alias is the same folder by identity, but the claim
		// compares paths). The session's own spelling is walked too: a link on it
		// that sits in a box's folder (outside Desk's path, say) is a name that
		// box can change.
		claim := use.path
		if sub, ok := desk.RelUnder(dk.Path(), use.path); ok {
			claim = filepath.Join(dk.Path(), sub)
		}
		var also []string
		if claim != use.path {
			also = []string{use.path}
		}
		gb, err := c.ClaimCovering(ctx, claim, "", also...)
		cancel()
		switch {
		case err != nil && (errors.Is(err, box.ErrDockerNotRunning) || errors.Is(err, box.ErrDockerDenied)):
			// Docker is not running, or does not let this user in: no box can be
			// running (one started under another permission is a known limit).
			log.Printf("desk: no box can be running (%v), so none uses the folder", err)
		case err != nil:
			log.Printf("desk: checking the boxes over the folder: %v", err)
			// A walk that failed inside the claim (a link on the path became a loop
			// since the first look) is no Docker failure: the folder's own read says
			// which, with its own step.
			if _, _, gerr := desk.GitFolder(dk.Path(), use.path, foldCase); gerr != nil {
				return fail(gerr)
			}
			return fail(desk.BoxCheckFailedError())
		case gb.Stopping:
			return fail(desk.BoxOverDeskError())
		case gb.Box != "":
			// The box layer's own sentence names the box and instance: server log
			// only, the refusal names neither.
			log.Printf("desk: a host start in %s is held by a live box: %s", use.path, gb.Why)
			return fail(desk.BoxRunningOverDeskError())
		case gb.Why != "":
			// No session of this CuliBox behind it (another instance's box, an
			// unreadable or unlabelled row, an older CuliBox's box): nothing here
			// to stop. The log is how the user finds the box.
			log.Printf("desk: a host start in %s is held by a box with no session of this CuliBox: %s", use.path, gb.Why)
			return fail(desk.BoxNotOursOverDeskError())
		}
	}
	// The look at .git and at the files of a git directory before the claim is
	// stale: a process left in the box may have planted one while it was
	// stopped. After this nothing runs over the folder, and the reservation
	// holds off a boxed spawn until the session is published.
	gf, ge, gerr := desk.GitFolder(dk.Path(), use.path, foldCase)
	switch {
	case gerr != nil:
		return fail(gerr)
	case gf != "":
		return fail(desk.GitInDeskError(gf, ge))
	}
	return rel, nil
}

// gitCeilingOf is the value of GIT_CEILING_DIRECTORIES that keeps git in a Host
// Desk session from walking above Desk: the parent of Desk's resolved path. Desk's
// refusal looks at the folders from the session's folder up to Desk and no
// further, and a box that held a folder holding Desk may have left a repository
// above it (a .git, or the files of a bare one), which git run from Desk would
// otherwise find and follow its config. Git counts only proper ancestors of the
// folder it starts in as a ceiling, so a ceiling equal to Desk would be ignored;
// hence the parent. Desk at the root of a filesystem has no parent to name: "" and
// no error, and nothing is set.
//
// Git splits the value on ':' with no way to escape one, so a parent whose path
// holds a ':' would be read as several folders and stop nothing. That is refused
// (desk.GitCeilingPathError, ErrGitInDesk) rather than started without the
// ceiling: the caller refuses the Host start before it holds or starts anything.
func gitCeilingOf(deskPath string) (string, error) {
	resolved, err := filepath.EvalSymlinks(deskPath)
	if err != nil {
		resolved = filepath.Clean(deskPath)
	}
	parent := filepath.Dir(resolved)
	if parent == resolved {
		return "", nil
	}
	if strings.Contains(parent, ":") {
		return "", desk.GitCeilingPathError(parent)
	}
	return parent, nil
}

// withGitCeiling sets GIT_CEILING_DIRECTORIES to ceiling (gitCeilingOf; "" leaves
// env unchanged). Git resolves each entry too, except after an empty entry, where
// it stops resolving: ours is already resolved and goes first, and any value the
// env had follows it after a ':' (git's separator on Linux and macOS). The result
// has exactly one entry of the name; env itself is never modified.
func withGitCeiling(env []string, ceiling string) []string {
	if ceiling == "" {
		return env
	}
	const name = "GIT_CEILING_DIRECTORIES"
	value := ceiling
	if old := envValue(env, name); old != "" {
		value += ":" + old
	}
	return append(withoutEnv(env, []string{name}), name+"="+value)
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
