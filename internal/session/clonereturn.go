package session

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"slices"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
)

// What started a return: the session's agent exiting, the next spawn of the
// clone, the clone going idle after a turn, a host-tier spawn in the clone's
// repo, or the user's "Bring work home now".
const (
	ReturnOnSpawn = "spawn"
	ReturnOnExit  = "exit"
	ReturnOnIdle  = "idle"
	ReturnOnHost  = "host"
	ReturnNow     = "now"
	// ReturnNowFastForward is the profile page's "Bring work home now": an
	// explicit press like ReturnNow (the profile's auto-return switch does not
	// hold it back), but it never overwrites a box/<b> the host has moved on.
	ReturnNowFastForward = "now-ff"
)

// cloneSpawnReturnBudget bounds the spawn-time return, run before the refresh
// under the same per-clone lock. cloneExitReturnTimeout bounds one exit or "now"
// return: it runs after the agent is gone, so nothing waits on it.
const (
	cloneSpawnReturnBudget = 60 * time.Second
	// hostReturnBudget bounds the return run before a Host spawn on a repo that
	// has clones; what it does not reach continues in the background.
	hostReturnBudget = 20 * time.Second
	// hostReturnGrace is how long a Host spawn waits past the budget for the
	// return to hand back its summaries (a run killed at the deadline cleans up).
	hostReturnGrace        = 2 * time.Second
	cloneExitReturnTimeout = 15 * time.Minute
	// cloneIdleReturnTimeout bounds one idle-triggered return: the agent may be
	// working again by then, so it is shorter than an exit return.
	cloneIdleReturnTimeout = 5 * time.Minute
)

var (
	// ErrNotClone is BringHome on a session that has no clone to bring home.
	ErrNotClone = errors.New("not a clone-mode session")
	// ErrReturning is BringHome while a "now" return for the session still runs.
	ErrReturning = errors.New("already bringing this session's work home")
)

// ReturnOpts is what a trigger tells ReturnWork.
type ReturnOpts struct {
	Trigger string
	// LiveSession reports whether another boxed session still uses the clone.
	// Like RefreshOpts.LiveSession, the hooks call it only after taking the
	// per-clone lock. nil means false.
	LiveSession func() bool
	// Overwrite is, for a ReturnNow or a ReturnNowFastForward, the branches
	// whose box/<b> the user confirmed overwriting by name; every other branch
	// only fast-forwards. Ignored by the other triggers.
	Overwrite []string
	// AllowOldHistory is, for a ReturnNowFastForward, the branch whose refused
	// history the user confirmed bringing home anyway (the profile page's
	// "Bring home anyway"); it still only fast-forwards. Ignored by the other
	// triggers.
	AllowOldHistory []string
	// BringBack is, for a ReturnNowFastForward, the deleted work a person asked
	// to have back (the page's "Bring it back"): the list of deleted branches
	// does not leave it out. It is no override. Ignored by the other triggers.
	BringBack []clone.Asked
	// Actor is who asked for this return, as the web names them (spawnActor):
	// every override it makes is audited in their name before the ref moves.
	// "" for a return no one asked for, which may not override anything.
	Actor string
	// HostRunPrev is the bare names of the branches the session's last return
	// listed host-run files for (ReturnSummary.HostRun), so this return lists
	// them again even when it brings nothing home: the phone's line stays while
	// the branch waits unmerged (#405). Empty when there is none.
	HostRunPrev []string
}

// NotHomeBranch is one clone branch that did not come home, and why. Strings
// are sanitized by the clone layer.
type NotHomeBranch struct {
	Branch string `json:"branch"`
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
	// Overridable: a refused history the page may offer to bring home anyway
	// (clone.NotHome.Overridable).
	Overridable bool `json:"overridable,omitempty"`
}

// MergeNote is the last automatic merge of a returned box/X into the host's
// checked-out X (#370): what it did, or the reason it did not. It mirrors
// clone.MergeResult field for field (session does not import clone). Strings
// are sanitized by the clone layer.
type MergeNote struct {
	At      time.Time `json:"at"`
	Branch  string    `json:"branch"`
	From    string    `json:"from,omitempty"`
	To      string    `json:"to,omitempty"`
	Merged  bool      `json:"merged,omitempty"`
	Commits int       `json:"commits,omitempty"`
	Files   int       `json:"files,omitempty"`
	Reason  string    `json:"reason,omitempty"`
	Rule    string    `json:"rule,omitempty"`
	Detail  string    `json:"detail,omitempty"`
	Paths   []string  `json:"paths,omitempty"`
	// Attempted: `git merge` ran and git refused it (reason "failed"); false for a
	// failure before it, which the UI words differently.
	Attempted bool `json:"attempted,omitempty"`
}

// copy returns an independent MergeNote, nil for nil.
func (m *MergeNote) copy() *MergeNote {
	if m == nil {
		return nil
	}
	out := *m
	out.Paths = slices.Clone(m.Paths)
	return &out
}

// HostRunNote is one branch that came home with files host tools run by
// themselves (#405) and no flagged note: how many, or that the list could not
// be made (Failed, never a silent empty). Branch is the bare name, no "box/".
type HostRunNote struct {
	Branch string `json:"branch"`
	Count  int    `json:"count"`
	Failed bool   `json:"failed,omitempty"`
}

// HomeCopy is what a return copied out of the box besides branches: docs and
// notes that came home, copies kept, and what the host loads in the box's
// place (#459, #316). Counts and paths only, never content. Paths are as the
// clone layer sanitized them.
type HomeCopy struct {
	Docs            int      `json:"docs,omitempty"`
	Notes           int      `json:"notes,omitempty"`
	Kept            int      `json:"kept,omitempty"`
	NotIgnored      int      `json:"not_ignored,omitempty"`
	HostLoaded      int      `json:"host_loaded,omitempty"`
	HostLoadedWhere string   `json:"host_loaded_where,omitempty"`
	Paths           []string `json:"paths,omitempty"`
	KeptPaths       []string `json:"kept_paths,omitempty"`
	// Error is why bringing notes or docs home failed, one sanitized line; set
	// only when it is new against the clone's previous run.
	Error string `json:"error,omitempty"`
}

func (h *HomeCopy) copy() *HomeCopy {
	if h == nil {
		return nil
	}
	out := *h
	out.Paths = slices.Clone(h.Paths)
	out.KeptPaths = slices.Clone(h.KeptPaths)
	return &out
}

// ReturnSummary is the outcome of one return. Skipped is why nothing was
// attempted ("in-use", "other-instance", "unavailable"). Immutable once stored
// on a session; Info hands out copies.
type ReturnSummary struct {
	Trigger  string          `json:"trigger"`
	At       time.Time       `json:"at"`
	Skipped  string          `json:"skipped,omitempty"`
	Base     string          `json:"base,omitempty"`
	Home     []string        `json:"home,omitempty"`
	NotHome  []NotHomeBranch `json:"not_home,omitempty"`
	Warnings []string        `json:"warnings,omitempty"`
	Error    string          `json:"error,omitempty"`
	// Flagged lists the branches that came home with files flagged for review
	// (#346): one note per branch, with the count and the record to read them
	// from. Absent when nothing was flagged.
	Flagged []HandbackNote `json:"flagged,omitempty"`
	// ByTip is clone.ReturnResult.ByTip, for the page's note on a "Bring it
	// back" that just ran; nothing keeps or sends it.
	ByTip map[string]string `json:"-"`
	// HostRun lists, for the branches that came home WITHOUT a Flagged note, how
	// many files host tools run by themselves they change (#405), so the phone
	// can show one line to the list. Sorted by branch; absent when none.
	HostRun []HostRunNote `json:"host_run,omitempty"`
	// Uncommitted is how many files the clone's work tree holds that no commit
	// has: nil means unknown (never zero), UncommittedCut that the count is a
	// floor. Profile names the profile the clone belongs to.
	Uncommitted    *int   `json:"uncommitted,omitempty"`
	UncommittedCut bool   `json:"uncommitted_cut,omitempty"`
	Profile        string `json:"profile,omitempty"`
	// Merge is what the automatic merge into the checked-out branch did; absent
	// when the profile does not opt in or the return did not reach it.
	Merge *MergeNote `json:"merge,omitempty"`
	// Copied is what came home besides branches (docs, notes); absent when
	// nothing did.
	Copied *HomeCopy `json:"copied,omitempty"`
}

// copy returns an independent ReturnSummary, nil for nil.
func (r *ReturnSummary) copy() *ReturnSummary {
	if r == nil {
		return nil
	}
	out := *r
	out.Home = slices.Clone(r.Home)
	out.NotHome = slices.Clone(r.NotHome)
	out.Warnings = slices.Clone(r.Warnings)
	out.Flagged = slices.Clone(r.Flagged)
	out.HostRun = slices.Clone(r.HostRun)
	if r.Uncommitted != nil {
		n := *r.Uncommitted
		out.Uncommitted = &n
	}
	out.Merge = r.Merge.copy()
	out.Copied = r.Copied.copy()
	return &out
}

// BackgroundReturnTimeout bounds a return that continues in the background after
// a host spawn's budget ran out: it runs under no spawn, so it gets the exit
// return's time.
const BackgroundReturnTimeout = cloneExitReturnTimeout

// copyReturns is an independent copy of a list of summaries, nil for empty.
func copyReturns(in []ReturnSummary) []ReturnSummary {
	if len(in) == 0 {
		return nil
	}
	out := make([]ReturnSummary, len(in))
	for i := range in {
		out[i] = *in[i].copy()
	}
	return out
}

// NotHomeState is the profile row's view of a clone's state file: what was
// not home at the last return.
type NotHomeState struct {
	At       time.Time       `json:"at"`
	Base     string          `json:"base,omitempty"`
	Branches []NotHomeBranch `json:"branches,omitempty"`
	Error    string          `json:"error,omitempty"`
	// Uncommitted and UncommittedCut are as on ReturnSummary.
	Uncommitted    *int `json:"uncommitted,omitempty"`
	UncommittedCut bool `json:"uncommitted_cut,omitempty"`
	// Merge is the last automatic merge result, as on ReturnSummary.
	Merge *MergeNote `json:"merge,omitempty"`
}

// cloneLive returns the scan "does a non-exited boxed session use this clone
// dir". except is a session that is exiting: Kill finalizes it before its
// status turns exited, so it would count itself and no kill would bring work
// home. The scan takes m.mu, so the hooks call it only once they hold the
// per-clone lock. The folders are compared without it: that reads the disk.
func (m *Manager) cloneLive(dir string, except *Session) func() bool {
	return func() bool {
		m.mu.Lock()
		var live []string
		for _, o := range m.sessions {
			if o == except || o.Runtime != config.RuntimeBox {
				continue
			}
			o.mu.Lock()
			if o.status != statusExited {
				live = append(live, o.Cwd)
			}
			o.mu.Unlock()
		}
		m.mu.Unlock()
		return box.OverlapsAny(dir, live)
	}
}

// returnWork brings a clone session's work home and stores the result on the
// session. It runs synchronously; callers choose the goroutine. The profile is
// re-resolved because it may have been edited since spawn: the return runs only
// when the profile still names this session's clone, never on the strength of a
// stale spawn-time snapshot.
func (m *Manager) returnWork(sess *Session, trigger string) {
	m.returnWorkTimeout(sess, trigger, nil, "", cloneExitReturnTimeout)
}

// returnWorkTimeout is returnWork with the return's time limit chosen by the
// caller: exit and "now" use cloneExitReturnTimeout, idle a shorter one.
// overwrite is ReturnOpts.Overwrite (a "now" return's confirmed branches) and
// actor ReturnOpts.Actor (who confirmed them).
func (m *Manager) returnWorkTimeout(sess *Session, trigger string, overwrite []string, actor string, timeout time.Duration) {
	m.mu.Lock()
	h := m.clone
	m.mu.Unlock()
	if h == nil || sess.Runtime != config.RuntimeBox || sess.CloneOf == "" {
		return
	}
	var cl *config.Clone
	if cr, ok := m.launcher.(CloneResolver); ok {
		var err error
		if cl, err = cr.CloneFor(sess.Agent); err != nil {
			log.Printf("session %s: no return, profile %q: %v", sess.ID, sess.Agent, err)
			cl = nil
		}
	}
	if cl == nil || filepath.Clean(cl.Dir) != filepath.Clean(sess.Cwd) || cl.Of != sess.CloneOf {
		log.Printf("session %s: no return, profile %q no longer names this session's clone", sess.ID, sess.Agent)
		if trigger == ReturnNow {
			// The user asked: say why nothing happened rather than do nothing.
			sess.setReturn(&ReturnSummary{Trigger: trigger, At: time.Now(), Skipped: "unavailable", HostRun: sess.hostRunNow()})
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	prev := sess.hostRunNow()
	var prevNames []string
	for _, n := range prev {
		prevNames = append(prevNames, n.Branch)
	}
	sum := h.ReturnWork(ctx, *cl, ReturnOpts{Trigger: trigger, LiveSession: m.cloneLive(cl.Dir, sess), Overwrite: overwrite, Actor: actor, HostRunPrev: prevNames})
	if sum.Skipped != "" || sum.Error != "" {
		// A return that did not run (or could not read the repo) says nothing about the branches it did not look at.
		sum.HostRun = prev
	}
	sess.setReturn(&sum)
}

// hostRunNow is an independent copy of the host-run notes of the session's last return, nil when it has none.
func (s *Session) hostRunNow() []HostRunNote {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ret == nil {
		return nil
	}
	return slices.Clone(s.ret.HostRun)
}

func (s *Session) setReturn(r *ReturnSummary) {
	s.mu.Lock()
	s.ret = r
	s.mu.Unlock()
}

// BringHome starts a "now" return for a clone session and returns at once; the
// result lands on Info.Return. It works on an exited, retained session too.
// overwrite names the branches whose box/<b> the user confirmed overwriting
// (the menu names each one the host moved on); every other branch only
// fast-forwards, so a box/<b> the host moved since is kept and reported not-ff.
// actor is who asked (the web's spawnActor): an overwrite is audited in their
// name before the ref moves.
func (m *Manager) BringHome(id string, overwrite []string, actor string) error {
	overwrite = slices.Clone(overwrite) // the return runs after the caller has moved on
	m.mu.Lock()
	s, ok := m.sessions[id]
	h := m.clone
	m.mu.Unlock()
	if !ok {
		return ErrNoSession
	}
	if h == nil || s.Runtime != config.RuntimeBox || s.CloneOf == "" {
		return ErrNotClone
	}
	s.mu.Lock()
	if s.returning {
		s.mu.Unlock()
		return ErrReturning
	}
	s.returning = true
	s.mu.Unlock()
	go func() {
		defer func() {
			s.mu.Lock()
			s.returning = false
			s.mu.Unlock()
		}()
		m.returnWorkTimeout(s, ReturnNow, overwrite, actor, cloneExitReturnTimeout)
	}()
	return nil
}

// notHomeReader is the optional half of CloneHooks that answers a clone
// profile's last return state (cmd/culibox's hooks implement it). Without it the
// end-of-session row reads only the session's own return.
type notHomeReader interface {
	NotHome(config.Clone) *NotHomeState
}

// endNotHome is what a clone session leaves behind when it ends: branches not
// home and files no commit has. It reads the session's last return when that
// return ran, else the profile's state (the session never returned, or its
// last return was skipped or failed and says nothing). Never waits for a return
// that is running: s.ret is the last one finished. zero means nothing to say.
func (m *Manager) endNotHome(s *Session) (branches, uncommitted int, cut bool) {
	s.mu.Lock()
	ret := s.ret.copy()
	s.mu.Unlock()
	if ret != nil && ret.Skipped == "" && ret.Error == "" {
		return len(ret.NotHome), derefInt(ret.Uncommitted), ret.UncommittedCut
	}
	m.mu.Lock()
	h := m.clone
	m.mu.Unlock()
	nr, ok := h.(notHomeReader)
	if !ok {
		return 0, 0, false
	}
	cr, ok := m.launcher.(CloneResolver)
	if !ok {
		return 0, 0, false
	}
	cl, err := cr.CloneFor(s.Agent)
	if err != nil || cl == nil {
		return 0, 0, false
	}
	st := nr.NotHome(*cl)
	if st == nil {
		return 0, 0, false
	}
	return len(st.Branches), derefInt(st.Uncommitted), st.UncommittedCut
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// auditEndNotHome writes the session_end_not_home row (#427) for a clone
// session being ended with work not home. The counts are read now; the write is
// best-effort and off the end's path: an error is logged, no auditor means no
// row, and the end never waits on the store.
func (m *Manager) auditEndNotHome(s *Session, actor string) {
	if s.Runtime != config.RuntimeBox || s.CloneOf == "" {
		return
	}
	branches, uncommitted, cut := m.endNotHome(s)
	if branches == 0 && uncommitted == 0 {
		return
	}
	m.mu.Lock()
	a := m.spawnAudit
	m.mu.Unlock()
	if a == nil {
		return
	}
	if actor == "" {
		actor = "culibox"
	}
	// The counts above are what the user saw and are read now; the write goes on
	// in its own goroutine, so a locked audit.db (SQLite's busy timeout) never
	// delays the end.
	rec := SessionEndRecord{SessionID: s.ID, Profile: s.Agent, Actor: actor,
		Branches: branches, Uncommitted: uncommitted, UncommittedCut: cut}
	go func() {
		if err := a.RecordSessionEndNotHome(rec); err != nil {
			log.Printf("session %s: session_end_not_home audit: %v; ended anyway", rec.SessionID, err)
		}
	}()
}
