// Package session is the daemon-owned source of truth for agent sessions.
// Each session owns one child process on its own PTY for the process's whole
// lifetime. A pump goroutine drains the PTY into a ring buffer (never blocking
// on any viewer); a per-subscriber delivery goroutine tails the ring to a
// WebSocket (may block on a slow viewer, harmlessly). A single reaper owns
// cmd.Wait() and closing done. No tmux, no external multiplexer.
package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credref"
	"github.com/culiops/culibox/internal/desk"
	"github.com/culiops/culibox/internal/gitrepo"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/pastsessions"
	"github.com/culiops/culibox/internal/ptyrun"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/sesstoken"
)

// Env composition (base policy, Claude-marker stripping, secret injection) lives
// in the launcher; this package consumes the composed (argv, env) verbatim.

// ErrNotFound is returned by Manager.Kill for an unknown id (so the API can map
// it to 404, incl. the TOCTOU where the retention pruner removes it mid-request).
var ErrNotFound = errors.New("session: not found")

// errNoPTY is what input to a restored (stopped or ended) session reports: it has
// no terminal behind it.
var errNoPTY = errors.New("session: no terminal (the session is not running)")

// Session status values. A session is `live` while its agent runs and we are
// attached; `exited` once the agent is gone; `detached` when we lost our attach
// pipe but the agent (under abduco) is still alive — recoverable on next daemon
// restart. `detached` only occurs with a persistence Backend.
const (
	statusLive     = "live"
	statusExited   = "exited"
	statusDetached = "detached"
)

// idleThreshold: a live session with no PTY output for this long reads as
// "waiting" (a proxy for "wants your input") rather than "working".
const idleThreshold = 10 * time.Second

// attachRepaintGrace: output produced within this window after a resize or a
// forced redraw is a repaint WE triggered by attaching a viewer, not the agent
// working — so it must not count toward activity. A SIGWINCH repaint finishes in
// well under this window; only a burst that both starts and ends inside it is
// hidden, which in practice is only the repaint.
const attachRepaintGrace = 1 * time.Second

// activityOf classifies a session for the UI. Pure: no locks, no clock — the
// caller passes `now`. Exit dominates the idle test because a just-exited
// session's lastActivity is stale. exitKnown gates crashed (see below).
//
// Silence alone is not "needs you": a quiet shell, or an agent nobody has given
// a turn yet, is "idle". Only an agent (agent) that has had at least one
// Enter-submitted input (submitted) reads "waiting" once it goes quiet. The
// wire value "waiting" keeps meaning "needs you" so every consumer stays right.
//
// exitKnown gates crashed: for abduco/boxed sessions the reaped code is the
// attach process's, not the agent's, so it must not be trusted into a red
// "crashed".
func activityOf(exited, exitKnown bool, exitCode int, lastActivity, now time.Time, idle time.Duration, agent, submitted bool) string {
	if exited {
		if exitKnown && exitCode != 0 {
			return "crashed"
		}
		return "done"
	}
	if now.Sub(lastActivity) < idle {
		return "working"
	}
	if agent && submitted {
		return "waiting"
	}
	return "idle"
}

// quietActivity is what Info's activity would read for this live session once
// its PTY has gone silent ("waiting" for an agent given a turn, else "idle"),
// and how long the PTY has been silent. regActivity uses the first when the
// registry says the turn has ended, the second to distrust a stale busy.
func (s *Session) quietActivity() (string, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	return activityOf(false, false, 0, time.Time{}, now, idleThreshold, s.agentKind, s.submitted), now.Sub(s.lastActivityAt)
}

// recordActivity reports whether output observed at `now` should count as agent
// activity: it does, unless `now` is still at or inside the muted window set by a
// control-action repaint (see muteActivity).
func recordActivity(now, mutedUntil time.Time) bool {
	return now.After(mutedUntil)
}

// noteOutput records PTY output as agent activity unless we are inside the
// post-control-action grace window. Caller holds s.mu.
func (s *Session) noteOutput(now time.Time) {
	s.stir(now)
	if recordActivity(now, s.activityMutedUntil) {
		if now.Sub(s.lastActivityAt) >= idleThreshold {
			s.workStart = now // output after a quiet spell: a stretch of work began
		}
		s.lastActivityAt = now
	}
}

// stir notes that the terminal moved. Caller holds s.mu.
func (s *Session) stir(now time.Time) {
	if now.Sub(s.stirredAt) >= idleThreshold {
		s.stillAt = now
	}
	s.stirredAt = now
}

// muteActivity suppresses activity attribution for the next attachRepaintGrace,
// so a repaint triggered by our own resize/forced-redraw is not read as work.
// Caller holds s.mu.
func (s *Session) muteActivity(now time.Time) {
	s.activityMutedUntil = now.Add(attachRepaintGrace)
}

// inputMuteMax is the input-mute budget per idleThreshold window: viewer input
// may keep activity muted for at most this long in each window, so at least
// 7 s of every 10 s is unmuted and real work on the PTY fallback always shows,
// however the input is spaced (a per-run cap let input every 1.01 s mute ~99%
// of the time, since each write just past the grace began a new run).
const inputMuteMax = 3 * time.Second

// noteInput mutes activity for viewer input written at now (see Write): up to
// attachRepaintGrace past now, drawn from the current window's budget. The
// window starts at the first input after the previous one ended and lasts
// idleThreshold; a pause does not refill it. It never shortens a longer mute
// already set by a resize or forced redraw.
//
// A write holding '\r' or '\n' outside a paste is a submitted line, not an echo: it mutes
// nothing and ends the mute its keystrokes started (and any resize mute, which
// at worst reads as work just as the agent starts some), so the line's echo
// and the agent's start of work count. That also makes a second SendMessage
// right after see "working". Caller holds s.mu.
//
// It reports whether p has an Enter ('\r' outside a paste).
func (s *Session) noteInput(now time.Time, p []byte) (enter bool) {
	enter, lf := s.paste.lineBreaks(now, p)
	if enter || lf {
		s.endInputMute()
		return enter
	}
	if now.Sub(s.inputBudgetStart) >= idleThreshold {
		s.inputBudgetStart, s.inputMuteUsed = now, 0
	}
	from := now
	if s.inputMuteUntil.After(from) {
		from = s.inputMuteUntil // already muted up to here: only the extension costs budget
	}
	grant := now.Add(attachRepaintGrace).Sub(from)
	if left := inputMuteMax - s.inputMuteUsed; grant > left {
		grant = left
	}
	if grant <= 0 {
		return false
	}
	s.inputMuteUsed += grant
	s.inputMuteUntil = from.Add(grant)
	if s.inputMuteUntil.After(s.activityMutedUntil) {
		s.activityMutedUntil = s.inputMuteUntil
	}
	return false
}

// endInputMute ends any activity mute now (a submitted line or a control
// action: what follows is the agent's reaction). The window's budget is not
// refilled. Caller holds s.mu.
func (s *Session) endInputMute() {
	s.activityMutedUntil = time.Time{}
	s.inputMuteUntil = time.Time{}
}

// Backend is an optional session-persistence layer (abduco). When a Manager has
// one, sessions run under it and survive a daemon restart; the daemon holds a
// replaceable attach process. When nil, the Manager owns the agent PTY directly
// (ephemeral: sessions die with the daemon) — used by the streaming-core tests.
type Backend interface {
	Create(id, cwd string, argv, env []string) error
	// Attach returns the attach process, its PTY master (input, resize, Close)
	// and the reader its output comes from.
	Attach(id string, rows, cols uint16) (*exec.Cmd, *os.File, io.Reader, error)
	Alive(id string) bool
	InnerAlive(id string) bool
	// InnerGone reports that the agent is known to have ended. Both are false when
	// that cannot be read, and such a session is not over.
	InnerGone(id string) bool
	Kill(id string) error
	List() ([]string, error)
}

// AttachedCreator is implemented by a Backend that can create a session with its
// first client already on it, so that nothing the program prints first is lost
// (Create then Attach leaves a gap). It returns what Attach returns; on an error
// it has cleaned up after itself. Optional, like RuntimeResolver, so fakes stay
// two calls; a shell on a Backend without it starts with Create and Attach.
type AttachedCreator interface {
	CreateAttached(id, cwd string, argv, env []string, rows, cols uint16) (*exec.Cmd, *os.File, io.Reader, error)
}

// Boxes is the optional containment layer. A nil Boxes means boxing is
// unavailable (no docker, or no image) and every spawn runs on the host tier.
// Kept as an interface here so the session package does not depend on the box
// package and stays unit-testable with a fake.
type Boxes interface {
	// Prepare readies containment for a boxed spawn; an ErrBoxUnavailable
	// error carries a user-facing remedy.
	Prepare(ctx context.Context) error
	// BoxName is the name Wrap will give the box for (cwd, key): the same
	// function, so a caller can prepare something for the box (its broker
	// socket) before it exists. The key must be complete.
	BoxName(cwd string, key box.BoxKey) (string, error)
	Wrap(ctx context.Context, cwd, sessionID string, key box.BoxKey, argv, env []string, extraRO []box.Mount) (argvOut, envOut []string, boxName string, err error)
	AdoptBox(boxName string)
	ReleaseBox(boxName string)
	// KillSession ends the session's agent in its box; an error means that it may
	// still run. EndSession is that for a session whose docker client is gone: it
	// signals only a process proven to be the agent, and ended is false when it
	// runs on or that cannot be known.
	KillSession(ctx context.Context, boxName, sessionID string) error
	EndSession(ctx context.Context, boxName, sessionID string) (ended bool, err error)
	Runtime() string
}

// LiveMountChecker is implemented by box layers that can say whether a box
// serves sessions and was started without a mount. Optional on Boxes, like
// RuntimeResolver on a launcher: without it a box counts as able to take the
// mount.
type LiveMountChecker interface {
	// LiveWithout reports that box name runs sessions and does not mount
	// boxPath, so a spawn that requires it there would be refused. A doubt
	// (docker cannot say) answers true.
	LiveWithout(name, boxPath string) bool
}

// HoldChecker is implemented by box layers that can say, before a spawn does any work,
// that its folder is closed to it (box.Manager.FolderHeld). Optional on Boxes, like
// LiveMountChecker: Wrap makes the check that counts.
type HoldChecker interface {
	FolderHeld(ctx context.Context, cwd string, exclusive bool) error
}

// RuntimeResolver is implemented by launchers that understand tiers. It is an
// optional interface so existing fake builders keep compiling.
type RuntimeResolver interface {
	RuntimeFor(spec launcher.SpawnSpec) (string, error)
}

// TierRequester is implemented by launchers that can say which tier a spawn
// explicitly asked for (its own override, the profile's, or the instance
// default), as opposed to the tier it would fall back to. Optional, like
// RuntimeResolver.
type TierRequester interface {
	RequestedRuntime(launcher.SpawnSpec) (string, error)
}

// BinResolver is implemented by launchers that can name an agent's binary, which
// is how a config-bundle layout is chosen. Optional, like RuntimeResolver.
type BinResolver interface {
	BinFor(spec launcher.SpawnSpec) (string, error)
}

// AccountForResolver is implemented by launchers that resolve which agent
// account a spawn runs under. Optional, like BinResolver: without it every
// session runs under the default account.
type AccountForResolver interface {
	AccountFor(spec launcher.SpawnSpec) (account.Resolved, error)
}

// ConfigDirResolver is implemented by launchers that can say, before Build, which
// config folder a Host start on the default account reads; "" = not known yet.
// Optional, like AccountForResolver: without it only the env Build answers says.
type ConfigDirResolver interface {
	ConfigDirFor(spec launcher.SpawnSpec) string
}

// LoginDirResolver is implemented by launchers that can name an account's own
// login folder, the only folder a login session runs in (#384). Optional, like
// AccountForResolver: without it a login spawn is refused. The production
// launcher is the one object the Manager holds, so Spawn finds this by type
// assertion on it, the way it finds AccountFor.
type LoginDirResolver interface {
	LoginDir(account string) (string, error)
}

// ProjectMemoryLinker is implemented by launchers that can link a host
// session's project memory folder on an account that inherits the personal
// config (#459). Optional, like LoginDirResolver: without it nothing is linked.
type ProjectMemoryLinker interface {
	LinkProjectMemory(account, cwd string) error
}

// CloneMemory is what Prepare needs of the spawn's account to give a box its
// memory. The zero value is the default account. Account is the name the box
// layer keys conversations on, Dir the account's config folder, Inherit its
// "inherit personal config" tick.
type CloneMemory struct {
	Account string
	Dir     string
	Inherit bool
}

// ReplyResolver is implemented by launchers that know a profile's reply
// default. Optional, like BinResolver: without it every session starts with
// replies off.
type ReplyResolver interface {
	ReplyableFor(spec launcher.SpawnSpec) bool
}

// OptionsResolver reports which per-spawn option overrides the launcher
// accepted, so a restart re-applies exactly those. Optional.
type OptionsResolver interface {
	AcceptedOptions(spec launcher.SpawnSpec) map[string]any
}

// BypassResolver is implemented by launchers that know whether a spawn runs its
// agent with the bypass option (launcher.AgentLauncher.BypassesPermissions).
// Optional, like BinResolver: without it no box home is asked to pre-accept the
// bypass-permissions warning, and the dialog shows as before.
type BypassResolver interface {
	BypassesPermissions(spec launcher.SpawnSpec) bool
}

// AWSResolver is implemented by launchers that know a profile's AWS binding.
// Optional, like BinResolver: without it no session is ever bound.
type AWSResolver interface {
	AWSFor(agent string) *config.AWSBinding
}

// AWSConnResolver is implemented by launchers that know a profile's named AWS
// connections: deep copies sorted by name. An error is a refusal (a name the
// instance does not define, or a profile-binding rule that no longer holds).
// Optional, like AWSResolver.
type AWSConnResolver interface {
	AWSConnectionsFor(agent string) ([]config.AWSConnection, error)
}

// GitHubResolver is implemented by launchers that know a profile's GitHub
// binding. Optional, like AWSResolver.
type GitHubResolver interface {
	GitHubFor(agent string) *config.GitHubBinding
}

// TokenResolver is implemented by launchers that know a profile's static-token
// bindings: the entries it binds (tokens) and the entries its GitHub owners use
// as personal access tokens (pats), each sorted by name, pats deduped. An error
// names an entry the instance does not define. Optional, like AWSResolver.
type TokenResolver interface {
	TokensFor(agent string) (tokens, pats []config.StaticToken, err error)
}

// EgressResolver is implemented by launchers that know a profile's network
// policy: extra allowlist hosts and the open flag. Optional, like AWSResolver:
// without it a session has no policy. It matters only to a bound session.
type EgressResolver interface {
	EgressFor(agent string) (allow []string, open bool)
}

// CloneResolver is implemented by launchers that know a profile's clone spec.
// Optional, like AWSResolver: without it no session is a clone session. A nil,
// nil answer means the profile has no clone_of.
type CloneResolver interface {
	CloneFor(agent string) (*config.Clone, error)
}

// HostBlockResolver is implemented by launchers that know why a profile may not
// run on the host (config.HostBlock): "" when the host is allowed, else one
// reason clause. Optional, like CloneResolver: without it only the binding,
// context-path and clone checks in Spawn guard the host tier.
type HostBlockResolver interface {
	HostBlockFor(agent string) (string, error)
}

// HostDropsResolver is implemented by launchers that know what a host run of a
// profile changes: what it drops (HostDropsFor, config.HostDrops: context paths
// and box-only settings) and which bindings it keeps as its default credentials
// (HostGuardrailFor, config.HostGuardrail), each as a short noun phrase; nil
// when nothing. Optional, like HostBlockResolver: without it a host spawn lists
// nothing, and the binding and context-path checks in Spawn still refuse a
// profile that carries any.
type HostDropsResolver interface {
	HostDropsFor(agent string) ([]string, error)
	HostGuardrailFor(agent string) ([]string, error)
}

// SavedTierResolver is implemented by launchers that know the tier a profile is
// saved with: SavedOnHost is true when that is "host", and the save is then the
// acknowledgement for the credentials a Host run keeps. Optional, like
// HostBlockResolver: without it every Host start with bindings needs
// HostDropsAck.
type SavedTierResolver interface {
	SavedOnHost(agent string) bool
}

// savedAsHost reports whether agent's project is saved as Host now; false for a
// launcher that cannot say.
func (m *Manager) savedAsHost(agent string) bool {
	sr, ok := m.launcher.(SavedTierResolver)
	return ok && sr.SavedOnHost(agent)
}

// UnreadProfilesResolver is implemented by launchers that know that
// profiles.json could not be read. SavedOnHost is false for every project then,
// and a refusal must not claim that one was saved as Box. SavedTierUnknown is
// true for a project that config.json has on Host.
type UnreadProfilesResolver interface {
	ProfilesUnread() bool
	SavedTierUnknown(agent string) bool
}

// unknownSaved is why agent's project is not taken as saved as Host when it is
// not known what it is saved as; "" when the projects were read. It names the
// file only: the browser gets it, and CuliBox's log has the path.
func (m *Manager) unknownSaved(agent string) string {
	if ur, ok := m.launcher.(UnreadProfilesResolver); !ok || !ur.ProfilesUnread() {
		return ""
	}
	return "CuliBox could not read profiles.json, so it cannot tell whether " + agent + " is still saved as Host"
}

// unknownSavedRefusal refuses a start or a Restart for why (unknownSaved), with
// what there is to do about it. Without boxes New session has no card to pick
// Host on.
func (m *Manager) unknownSavedRefusal(why string) error {
	m.mu.Lock()
	boxes := m.boxes
	m.mu.Unlock()
	if boxes == nil {
		return refusal(why + ". Fix the file and restart CuliBox.")
	}
	return refusal(why + ". Fix the file and restart CuliBox, or start it from New session and pick Host.")
}

// BoxOnlyOptionResolver is implemented by launchers that know which box-only
// option the spawn's merged options turn on (config.BoxOnlyOptionReason): ""
// when none, else one reason clause. Optional, like HostBlockResolver: a host
// spawn that turns one on is refused with that reason.
type BoxOnlyOptionResolver interface {
	BoxOnlyOptionFor(spec launcher.SpawnSpec) (string, error)
}

// ContextResolver is implemented by launchers that know a profile's
// context_paths. Optional, like CloneResolver: without it no session mounts
// context. A nil, nil answer means the profile has none.
type ContextResolver interface {
	ContextPathsFor(agent string) ([]string, error)
}

// ImportsResolver is implemented by launchers that know a profile's imports_off
// switch. Optional, like ContextResolver: without it the imports are mounted.
type ImportsResolver interface {
	ImportsOffFor(agent string) bool
}

// spawnBoxOwnedHint ends the refusal of a host-tier spawn in a box-owned directory. The reason BoxOwned gives names the
// CLI's way out (culibox clone fetch); someone in the web UI needs to be told to pick another folder. Only the spawn
// carries it: the same BoxOwned reason also ends the profile-save refusals (clone_of, context_paths), where it reads off.
const spawnBoxOwnedHint = "; in the web UI, pick a folder outside the copy, such as the original repo"

// CloneHooks is what spawning a clone-mode session needs from the clone layer,
// kept as an interface so this package does not import it. A nil CloneHooks
// means clone mode is unavailable, and clone profiles are refused.
type CloneHooks interface {
	// Prepare makes the clone ready on the host (creating it if absent) and
	// returns the box identity and read-only mounts for it. mem names the
	// spawn's account (zero for the default one) so the clone layer can give
	// the box that account's memory. created reports that this call made the
	// clone (it did not exist before).
	Prepare(ctx context.Context, c config.Clone, mem CloneMemory) (box.CloneMounts, bool, error)
	// Refresh brings an existing clone up to date with host main before the box
	// starts. Never an error: failures are in the result. release must be
	// called once the new session is published in m.sessions, or the spawn
	// failed; it is never nil.
	Refresh(ctx context.Context, c config.Clone, o RefreshOpts) (CloneInfo, func())
	// BoxOwned reports whether cwd is inside any profile's clone, with the
	// reason a host-tier spawn there is refused.
	BoxOwned(cwd string) (reason string, owned bool)
	// CopyDirOf is the clone directory (symlinks resolved) that real, an already
	// resolved path, is at or under, and whether there is one. Only a positive
	// match answers ok: an unreadable record or a directory that cannot be
	// resolved is "no", never "owned" (BoxOwned fails the other way, for the host
	// tier).
	CopyDirOf(real string) (dir string, ok bool)
	// HostOrigin is the host repo's remote.origin.url ("" when unset). It reads
	// `of`, the user's repo, never the box's clone.
	HostOrigin(ctx context.Context, of string) (string, error)
	// ReturnWork brings the clone's branches home (or, with c.NoAutoReturn and a
	// non-"now" trigger, records what is not home). Never an error: failures are
	// in the summary. It takes the clone's lock; with Trigger "exit" it skips
	// ("in-use") when o.LiveSession reports true after the lock is held (idle,
	// host and "now" returns run beside a live session).
	ReturnWork(ctx context.Context, c config.Clone, o ReturnOpts) ReturnSummary
	// ReturnForRepo brings home the branches of every clone whose clone_of is
	// cwd or contains it, before a Host session starts there (trigger "host"),
	// one summary per clone. It shares ctx's budget: a clone the budget did not
	// reach gets a "deferred" summary and is continued in the background, so
	// the spawn never waits past it. Never an error.
	ReturnForRepo(ctx context.Context, cwd string) []ReturnSummary
}

// cloneRefreshTimeout bounds one Refresh. It is best-effort and never fails a
// spawn, so a slow or wedged one is cut off rather than waited for.
const cloneRefreshTimeout = 60 * time.Second

// RefreshOpts is what Spawn tells Refresh about the clone it is about to start.
type RefreshOpts struct {
	Created bool
	// LiveSession reports whether a non-exited boxed session in this manager has
	// a Cwd overlapping the clone dir. The hooks must call it only AFTER taking
	// the per-clone lock: a spawn that holds the lock publishes its session
	// before releasing it, so a call made after waiting for the lock sees it.
	// nil means false.
	LiveSession func() bool
	// ReturnBudget > 0 runs the spawn-time return first, bounded by this.
	ReturnBudget time.Duration
}

// CloneInfo is the outcome of the clone refresh done before a clone-mode box
// started, for the UI. Skipped is why nothing was fetched ("created", "in-use",
// "other-instance", "no-base"). Box output is display-only here: the clone
// layer has already validated and sanitized every string. Immutable once the
// session is published; Info hands out copies.
type CloneInfo struct {
	Refreshed     bool     `json:"refreshed"`
	Skipped       string   `json:"skipped,omitempty"`
	Error         string   `json:"error,omitempty"` // sanitized
	Base          string   `json:"base,omitempty"`  // "main" | "master"
	Branch        string   `json:"branch,omitempty"`
	Ahead         int      `json:"ahead"`
	Behind        int      `json:"behind"`
	FFFrom        string   `json:"ff_from,omitempty"`
	FFTo          string   `json:"ff_to,omitempty"`
	FFCount       int      `json:"ff_count,omitempty"`
	FFRefused     bool     `json:"ff_refused,omitempty"`
	HeadInHost    *bool    `json:"head_in_host,omitempty"` // absent = unknown
	StaleBranches []string `json:"stale_branches,omitempty"`
	Rewritten     bool     `json:"rewritten,omitempty"`
	Unverified    bool     `json:"unverified,omitempty"`
	// PushRepo is "owner/repo" when the GitHub binding can push to the clone's
	// origin, so a plain `git push` in the box reaches GitHub.
	PushRepo string `json:"push_repo,omitempty"`
	// Return is the spawn-time return that ran before this refresh.
	Return *ReturnSummary `json:"return,omitempty"`
}

// copy returns an independent CloneInfo (own slice, own pointer), nil for nil.
func (c *CloneInfo) copy() *CloneInfo {
	if c == nil {
		return nil
	}
	out := *c
	out.StaleBranches = slices.Clone(c.StaleBranches)
	out.Return = c.Return.copy()
	if c.HeadInHost != nil {
		v := *c.HeadInHost
		out.HeadInHost = &v
	}
	return &out
}

// cloneGHRepo is "owner/repo" for a clone-mode box when the host repo's origin
// is a GitHub repository the binding covers, else "". In a clone the box's
// origin is a host path, so gh cannot find the repo on its own. Any failure
// only costs the GH_REPO hint, never the spawn.
func cloneGHRepo(h CloneHooks, of string, g *config.GitHubBinding) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	origin, err := h.HostOrigin(ctx, of)
	if err != nil {
		log.Printf("session: clone_of %s: cannot read its origin, so no GH_REPO: %v", of, err)
		return ""
	}
	owner, repo, ok := config.ParseGitHubRepo(origin)
	if !ok {
		if origin != "" {
			log.Printf("session: clone_of %s: origin is not a plain GitHub repository, so no GH_REPO", of)
		}
		return ""
	}
	entry, ok := g.OwnerEntry(owner)
	if !ok || !slices.ContainsFunc(entry.Repos, func(r string) bool { return strings.EqualFold(r, repo) }) {
		log.Printf("session: clone_of %s: origin %s/%s is outside the GitHub binding, so no GH_REPO", of, owner, repo)
		return ""
	}
	return owner + "/" + repo
}

// withGitPushRewrite routes `git push` of the clone's origin (a host path) to
// GitHub: GIT_CONFIG_COUNT grows by one and a pushInsteadOf pair is appended at
// the new index, so fetches still use the local path. Any pair already at that
// index is dropped first. A missing or non-numeric count returns env unchanged
// (fail closed: no rewrite). env itself is never modified.
//
// pushInsteadOf is a prefix match, so of=/a/x also rewrites an origin /a/x2 to
// a repository that is not bound. The broker refuses that, so it is harmless.
func withGitPushRewrite(env []string, of, ownerRepo string) []string {
	n := -1
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "GIT_CONFIG_COUNT="); ok {
			c, err := strconv.Atoi(v)
			if err != nil || c < 0 {
				return env
			}
			n = c
			break
		}
	}
	if n < 0 {
		return env
	}
	idx := strconv.Itoa(n)
	out := withoutEnv(env, []string{"GIT_CONFIG_KEY_" + idx, "GIT_CONFIG_VALUE_" + idx})
	for i, kv := range out {
		if strings.HasPrefix(kv, "GIT_CONFIG_COUNT=") {
			out[i] = "GIT_CONFIG_COUNT=" + strconv.Itoa(n+1)
		}
	}
	return append(out,
		"GIT_CONFIG_KEY_"+idx+"=url.https://github.com/"+ownerRepo+".git.pushInsteadOf",
		"GIT_CONFIG_VALUE_"+idx+"="+of)
}

// BrokerHooks is what spawning a bound session needs from the credential
// broker, kept as an interface so this package does not import it (the broker
// adapter implements it). A nil BrokerHooks means the broker is not running,
// and every bound profile is refused rather than started without it.
type BrokerHooks interface {
	// NewNonce returns a fresh per-spawn secret. Session ids are reused, so the
	// token is bound to (id, nonce), never to the id alone.
	NewNonce() string
	// Token is the bearer token the session's box presents to the broker.
	Token(sessionID, nonce string) string
	// BoxFor prepares the binding's host files and returns the read-only
	// mounts and the env (NAME=value) that point a box's AWS and GitHub tooling at the
	// broker. The values reach the box by name only (box.Wrap's `-e NAME`).
	// base is the spawn's base-role probe results (nil without AWS), which the
	// box's aws.json carries per connection.
	BoxFor(bs config.Bindings, base map[string]awsprobe.Result) (mounts []box.Mount, env []string, err error)
	// BrokerEnv is the env (NAME=value) that points a box's tools at the
	// broker, without a binding: what a session whose only broker need is a
	// Library entry that needs a token gets (with its token, set per spawn).
	BrokerEnv() []string
	// AcquireBox takes a reference on the named box's own broker socket and
	// returns the read-only mount that carries it into the box (none on macOS,
	// where the box is identified per request). Every call that returns a nil
	// error is paired with exactly one ReleaseBox: on every spawn failure after
	// it, and when the session ends.
	AcquireBox(boxName string) ([]box.Mount, error)
	// AdoptBox is AcquireBox for a live session restored after a daemon restart:
	// the socket returns in the directory the running box already mounts. Paired
	// with ReleaseBox like AcquireBox.
	AdoptBox(boxName string) error
	// ReleaseBox drops one reference; at zero the box's socket closes.
	ReleaseBox(boxName string)
	// ProbeBase checks, at spawn, whether each bound AWS base role can write.
	// The map is keyed "" for the legacy binding, else by connection name, and
	// never nil. A warning, never a gate: any failure is an unverified result.
	ProbeBase(sessionID, agent string, bs config.Bindings) map[string]awsprobe.Result
	// WatchBase asks for a re-probe of the session's keys whose result is not
	// definite, after their next successful base mint. Every watched session
	// must eventually be Forget-ed.
	WatchBase(sessionID string, keys []string)
	// SetBaseNotify installs the sink a re-probe result is delivered to.
	SetBaseNotify(f func(sessionID, key string, r awsprobe.Result))
	// WriteAWSListing rewrites the binding dir's aws.json with new base-role
	// results; a no-op without named connections.
	WriteAWSListing(bs config.Bindings, base map[string]awsprobe.Result) error
	// CheckGitHub reports whether every App a GitHub binding names is usable
	// (configured, key loads; no network call). Doctor-style: never key bytes.
	CheckGitHub(g config.GitHubBinding) error
	// StripEnv names every variable a bound session must not inherit from its
	// profile: static credentials and anything that would shadow the broker.
	StripEnv() []string
	// StripGitHubEnv names the extra variables a session with a GitHub binding
	// must not inherit (static-token routes, git and gh settings). Applied only
	// to such sessions, so an AWS-only session keeps its profile's own values.
	StripGitHubEnv() []string
	// Forget drops the broker's per-session state (cache, stats) once a
	// session is gone from the registry.
	Forget(sessionID string)
	// RevokeGitHub revokes, at GitHub, the installation tokens minted for the
	// session. It returns at once (the broker revokes in the background) and
	// is idempotent. Called when the agent exits, not when it merely detaches.
	RevokeGitHub(sessionID string)
	// AWSState is the broker-held state a session list shows: when the
	// session's write window ends (zero = none), the connection it is for (""
	// = the legacy binding), and the sign-in a human must renew on the host
	// ("" = none). Read-only; it takes only the broker's lock.
	AWSState(sessionID string) (elevatedUntil time.Time, conn string, ssoExpired string)
	// AWSConnState maps each named connection waiting on a human sign-in to
	// its sign-in key. Read-only; it takes only the broker's lock.
	AWSConnState(sessionID string) map[string]string
	// StoreLockedFor reports whether the session's last read of the encrypted
	// store was refused because it is locked. Read-only; broker lock only.
	StoreLockedFor(sessionID string) bool
	// WriteSessionMCP writes the session's own MCP config (the entry servers a
	// token binding adds) into the binding dir and returns its path inside the
	// box. key names the file; the document carries no secret.
	WriteSessionMCP(bs config.Bindings, key string, doc []byte) (string, error)
	// HostFor prepares a bound Host session (#360): a reference on the
	// session's own broker socket, its files in CuliBox's data dir, and the env
	// (NAME=value, no token, no PATH) that points its tools at them, plus that
	// dir. realGH is the absolute path of the real gh on the session PATH, or
	// "". Every nil-error call is paired with exactly one ReleaseHost.
	HostFor(sessionID string, bs config.Bindings, base map[string]awsprobe.Result, realGH string) (env []string, dir string, err error)
	// WriteHostMCP writes a Host session's own MCP config (the entry servers a
	// token binding adds) into the dir HostFor made, and returns its path. The
	// document carries no secret.
	WriteHostMCP(sessionID string, doc []byte) (path string, err error)
	// ReleaseHost drops the reference HostFor took. remove deletes the
	// session's dir once none is left (the session ended); without it the dir
	// stays for the session to be found again after a daemon restart.
	ReleaseHost(sessionID string, remove bool)
	// SweepHostDirs deletes the host dirs of every session not in keep and not
	// holding its socket. Run once at daemon start, after the reattach.
	SweepHostDirs(keep []string)
	// HostStripEnv names every variable a bound Host session must not inherit
	// before HostFor's env is added (token entries' names excepted).
	HostStripEnv(bs config.Bindings, keepAWS bool) []string
}

// EgressHooks is what spawning a bound session needs from the egress proxy,
// kept as an interface so this package does not import it. A nil EgressHooks
// means egress control is not running, and bound profiles are refused: a bound
// box with no proxy in front of it would have the open network the allowlist
// exists to close.
type EgressHooks interface {
	// SpawnEnv readies the egress path (network + listener) and returns the env
	// (NAME=value) that points a bound box's tools at the proxy, carrying this
	// spawn's token. Values reach the box by name only (box.Wrap's `-e NAME`).
	SpawnEnv(ctx context.Context, sessionID, nonce string) ([]string, error)
	// StripEnv names every variable a bound session must not inherit: proxy
	// settings that would point elsewhere or exempt hosts.
	StripEnv() []string
	// Forget drops the proxy's per-session state (counters, open tunnels) once
	// the session has left the registry.
	Forget(sessionID string)
}

// brokerTokenEnv carries the session's token into its box (the broker
// package's TokenEnv; this package does not import it).
const brokerTokenEnv = "AGENTBOX_BROKER_TOKEN"

// AWSInfo is the wire view of a session's AWS binding: what it can reach, never
// how it authenticates (no source profile, no nonce, no token).
type AWSInfo struct {
	Label     string `json:"label"`
	AccountID string `json:"account_id"`
	RoleARN   string `json:"role_arn"`
	Prod      bool   `json:"prod"`
	// Mode is "sso_direct" when the agent holds the SSO permission set's own
	// credentials; absent for the usual assumed agent role. Hours is how long
	// those credentials were valid at spawn, rounded up; absent otherwise.
	Mode  string `json:"mode,omitempty"`
	Hours int    `json:"hours,omitempty"`
	// Elevate is the write role a human may widen the session to; absent when
	// the binding allows none. It names no source profile: how the daemon signs
	// in stays off the list (the sign-in command travels only in GET .../aws).
	Elevate *ElevateInfo `json:"elevate,omitempty"`
	// ElevatedUntil is when the live write window ends; absent with none.
	// Filled by List only.
	ElevatedUntil *time.Time `json:"elevated_until,omitempty"`
	// SSOExpired is the sign-in key the session waits on a human to renew;
	// absent with none. Filled by List only.
	SSOExpired string `json:"sso_expired,omitempty"`
	// Fields is the base role's write probe (base_access and friends).
	awsprobe.Fields
}

// AWSConnInfo is the wire view of one of a session's named AWS connections:
// what it can reach, never how it authenticates (no source profile, no
// nonce, no token).
type AWSConnInfo struct {
	Name      string `json:"name"`
	Label     string `json:"label"`
	AccountID string `json:"account_id"`
	RoleARN   string `json:"role_arn"`
	Region    string `json:"region"`
	Prod      bool   `json:"prod"`
	// Mode and Hours as in AWSInfo.
	Mode  string `json:"mode,omitempty"`
	Hours int    `json:"hours,omitempty"`
	// FullAccess: an sso_direct connection that carried a full-access
	// acknowledgement when the session spawned (#374). The inline AWSInfo never
	// has it.
	FullAccess bool `json:"full_access,omitempty"`
	// WriteCapable: the connection names an elevate role, so a human may widen
	// it to write.
	WriteCapable bool         `json:"write_capable"`
	Elevate      *ElevateInfo `json:"elevate,omitempty"`
	// ElevatedUntil and SSOExpired are filled by List only (the broker owns the
	// state); absent otherwise.
	ElevatedUntil *time.Time `json:"elevated_until,omitempty"`
	SSOExpired    string     `json:"sso_expired,omitempty"`
	// Fields is the base role's write probe (base_access and friends).
	awsprobe.Fields
}

// GitHubInfo is the wire view of a session's GitHub binding: which owners and
// how many repositories it can reach, never an App, a token or a nonce.
type GitHubInfo struct {
	Owners []string `json:"owners"`
	Repos  int      `json:"repos"`
}

// ElevateInfo is the wire view of a binding's elevate block.
type ElevateInfo struct {
	RoleARN    string `json:"role_arn"`
	MaxMinutes int    `json:"max_minutes"`
	AllowIAM   bool   `json:"allow_iam"`
	// The two opt-in prefixes (#211, #302), shown on the grant panel so the
	// user sees what a window can reach. Not secrets; omitted when unset.
	BoxBucketPrefix string `json:"box_bucket_prefix,omitempty"`
	PassRolePrefix  string `json:"pass_role_prefix,omitempty"`
}

// elevateInfo is the wire view of an elevate block; nil for none.
func elevateInfo(e *config.AWSElevate) *ElevateInfo {
	if e == nil {
		return nil
	}
	return &ElevateInfo{RoleARN: e.RoleARN, MaxMinutes: e.Max(), AllowIAM: e.AllowIAM,
		BoxBucketPrefix: e.BoxBucketPrefix, PassRolePrefix: e.PassRolePrefix}
}

// Bundles supplies the pinned agent-config bundle for a boxed session. Nil means
// no bundle: sessions still run, just without user config.
type Bundles interface {
	// For returns the read-only mounts a box carries (the same for every bin,
	// because sessions of different bins share a box) and the extra argv flags
	// bin's agent needs, plus the bundle hash for the log line. A bin with no
	// layout (a shell, or "" when unresolved) gets the mounts and no flags.
	For(bin string, withImports bool) (bundle.Grant, error)
	// SessionMCP builds the MCP config of a bound boxed session: the bundle's
	// servers (when includeUser), the token entries' and the image's. drops is
	// the bundle grant's; the result's Drops is what to report. reach, when not
	// nil, leaves out the remote servers the box cannot connect to (#409), each
	// a coded drop, counted in LeftOut. g is the spawn's grant from For (nil:
	// none), whose bundle it composes from instead of ensuring it again.
	SessionMCP(g *bundle.Grant, includeUser bool, drops []bundle.Drop, entries []bundle.EntryServer, reach bundle.Reach) (bundle.SessionMCP, error)
	// SessionMCPLib is SessionMCP with the project's Library servers as one
	// more source. Its document is one session's own (no Key): it goes to the
	// session's Library folder, never to a file shared by key.
	SessionMCPLib(g *bundle.Grant, includeUser bool, drops []bundle.Drop, entries []bundle.EntryServer, lib []bundle.LibServer, reach bundle.Reach) (bundle.SessionMCP, error)
	// SessionMCPMount and WriteSessionMCP carry a session config that holds the
	// user's personal servers (includeUser). It must not go in the binding dir,
	// which every account's box with that binding mounts, so it has a directory
	// of its own that only a box of an inheriting account mounts. bindingKey is
	// the binding's hash.
	SessionMCPMount(bindingKey string) (box.Mount, error)
	WriteSessionMCP(bindingKey, key string, doc []byte) (boxPath string, err error)
}

// TokenInfo is the wire view of one bound static-token entry: what it is called
// and which MCP server uses it, never its value, its reference or its hosts.
type TokenInfo struct {
	Name      string `json:"name"`
	Provider  string `json:"provider,omitempty"`
	Label     string `json:"label,omitempty"`
	Prod      bool   `json:"prod,omitempty"`
	MCPServer string `json:"mcp_server,omitempty"`
}

// Info is a read-only snapshot for listing.
type Info struct {
	ID    string `json:"id"`
	Agent string `json:"agent"`
	Cwd   string `json:"cwd,omitempty"`
	// CwdResolved is Cwd with its symlinks resolved, only when that differs (macOS: a session in /tmp/x is in
	// /private/tmp/x). Workspace roots are stored resolved, so this is the spelling the page compares with them
	// to know the session's folder is one it may browse; Cwd stays the folder as typed. Resolved once, at spawn
	// and at load (cwdFormsOf), never per poll. Absent without a link, so a plain session's wire shape is unchanged.
	CwdResolved string    `json:"cwd_resolved,omitempty"`
	Created     time.Time `json:"created"`
	Exited      bool      `json:"exited"`
	Status      string    `json:"status"`
	// Stopped is true for a session whose agent died while CuliBox was down (a
	// reboot): it comes back as an exited row with no PTY, and StoppedAt is
	// when the daemon first found it so. An ended row restored from the record
	// (it exited on its own) is exited but not stopped.
	Stopped   bool       `json:"stopped,omitempty"`
	StoppedAt *time.Time `json:"stopped_at,omitempty"`
	// StateSince is when the session entered the state the row shows (stateWord),
	// absent when not known. Filled only in List.
	StateSince *time.Time `json:"state_since,omitempty"`
	// RestartBlocked is ErrParentStopped's text for a stopped shell whose parent
	// is stopped too: it comes back with the parent, so the page offers no
	// restart of its own. Filled only in List.
	RestartBlocked string `json:"restart_blocked,omitempty"`
	// AppOpen marks an app's Open session (appopen.go): a prebuilt box with no
	// folder of the user's, no Restart and no companion shell.
	AppOpen bool `json:"app_open,omitempty"`
	// Reattach says what becomes of a detached session: ReattachTrying while
	// CuliBox attaches to it again by itself, ReattachFailed once it gave up (the
	// agent still runs; POST .../reattach asks for one more attempt). "" for any
	// other session.
	Reattach string `json:"reattach,omitempty"`
	// Reopening marks a stopped session queued by "Reopen all" that has not had
	// its turn end yet. ReopenErr is why its last reopen failed (the row stays
	// stopped): the raw spawn error, which can name a secret or a path, so it is
	// never encoded (json:"-"). The web layer fills ReopenError, the sentence
	// that is safe to show, from it.
	Reopening   bool   `json:"reopening,omitempty"`
	ReopenErr   error  `json:"-"`
	ReopenError string `json:"reopen_error,omitempty"`
	// ReopenAt is when a stopped session opens by itself: its folder is closed until
	// write credentials from before expire (#495). ReopenErr is the refusal. It stays
	// while the session opens then (Reopening).
	ReopenAt time.Time `json:"reopen_at,omitzero"`
	// ReopenSessionID is the session that has the conversation, when that is why
	// the reopen failed. Filled with ReopenError.
	ReopenSessionID string `json:"reopen_session_id,omitempty"`
	// Activity is a UI-facing classification: working|waiting|idle|done|crashed|detached.
	// List can RAISE this to "waiting" for a claude session the live registry
	// says is blocked on a prompt (see needOf) — it never lowers it. That raise
	// happens only in List, the same way Claude below is only filled there: a
	// Get/Spawn response is never rendered as a row, so it carries the
	// un-raised value. In List the agent's own live status, when it reports
	// one, decides it (regActivity).
	Activity string `json:"activity"`
	// ActivitySource says what decided Activity for a live session in List:
	// "agent" (the agent's own status report) or "pty" (the PTY-silence
	// fallback, which output blips can flip; the client debounces only it).
	ActivitySource string `json:"activity_source,omitempty"`
	// ReplyReady is whether SendMessage would accept a reply right now (the
	// same replyGate), so the UI offers exactly the sends the server takes.
	// Filled only in List; absent elsewhere, so a client can tell "not ready"
	// from "an older server that does not say".
	ReplyReady *bool  `json:"reply_ready,omitempty"`
	Name       string `json:"name"`              // mutable display label (id is the stable key)
	Runtime    string `json:"runtime,omitempty"` // box | host
	// Box is the container name of a boxed session ("" on the host tier). A refused start names the box it
	// ran into, and the page ends the sessions listed under that name (#425).
	Box string `json:"box,omitempty"`
	// ParentID is the session this one is a companion shell of ("" = top-level).
	ParentID string `json:"parent_id,omitempty"`
	// Seat stays the same through every restart, while ID does not (seat.go);
	// ParentSeat is the seat of the session ParentID names, "" when it was linked
	// before there were seats.
	Seat       string `json:"seat,omitempty"`
	ParentSeat string `json:"parent_seat,omitempty"`
	// Options are the per-spawn option overrides this session started with
	// (bools and enum choices — never secrets). Duplicate pre-fills from them.
	Options map[string]any `json:"options,omitempty"`
	// Attached reports that a viewer is subscribed right now. It says only THAT
	// someone is watching, never who: every client authenticates with the same
	// credentials, so the daemon has no identity to report and inventing one
	// would be a lie.
	Attached bool `json:"attached"`
	// Summary is the first line of the agent's last message, elided to
	// summaryMax runes. Empty for a non-claude session or one whose transcript
	// cannot be read — the client tells those apart via the /peek endpoint.
	Summary string `json:"summary,omitempty"`
	// Page is the .html file the agent shows at the end of its turn, a name the agent
	// gave: not checked, relative or absolute. List sets it for a boxed session whose
	// need is "turn"; the browser asks /api/fs/resolve before it offers it.
	// PageWritten is the page it wrote in the turn, when Page is one it only named: what
	// to offer if Page is not there.
	Page        string `json:"page,omitempty"`
	PageWritten string `json:"page_written,omitempty"`
	Replyable   bool   `json:"replyable"`
	// Claude reports isClaudeBin(Bin) — the seam every peek/reply feature is
	// scoped by. The client needs it to decide whether a session HAS a peek at
	// all, which it cannot infer from Summary (empty also means "transcript
	// unreadable") nor from Agent (a profile name, which may be anything).
	// Filled by List, the only caller that reads Bin under m.mu — the Spawn and
	// Get responses leave it false. That is safe only because the client always
	// re-lists after a spawn and never renders a row from those responses; a
	// new surface that needs it must go through List or take m.mu itself.
	Claude bool `json:"claude"`
	// AgentPrompt is the capability "this session has an agent prompt that
	// takes a typed message" (launcher.AcceptsPrompt), so the review bar's
	// Paste can refuse a shell, whose prompt would run the notes as commands
	// (#352). Not Replyable: that is the remote-reply opt-in. Filled by List
	// only, like Claude.
	AgentPrompt bool `json:"agent_prompt,omitempty"`
	// ShellPrompt is the capability "this session is a shell, whose prompt runs
	// a typed line" (launcher.AcceptsCommand): a saved command goes only there.
	// Never set together with AgentPrompt, and not its opposite: another program
	// has neither. From the session's own Bin, not its project's settings, which
	// can be edited while it runs (after a restart of CuliBox too: binForMeta).
	// Filled by List only, like Claude.
	ShellPrompt bool `json:"shell_prompt,omitempty"`
	// CostUSD is the summed analytics cost of every conversation this session
	// has had since spawn. Present only for a claude session whose whole
	// conversation history is known (costComplete) while a cost source is set:
	// a partial history would understate it, and an understated price is a
	// guess. Present and 0 means no cost has been ingested yet (ingest lags the
	// transcript), not that the session is free. Filled by List only.
	CostUSD *float64 `json:"cost_usd,omitempty"`
	// Need says why a waiting claude session needs you: "ask" (blocked on a
	// permission/choice prompt) or "turn" (it finished its turn); or "sso" (a
	// bound session, claude or not, whose AWS sign-in on the host has expired;
	// it replaces "" and "turn", never "ask"); or "login" (a Host session whose
	// agent's own sign-in was refused, see applyLoginNeed). Empty for
	// every other session, including a waiting one whose transcript cannot be
	// read — that one is still amber, just without a label. Like the registry
	// raise itself (see needOf), filled by List only.
	Need string `json:"need,omitempty"`
	// Ask is Peek.Ask for a Need=="ask" session: the tool call it wants to run.
	Ask string `json:"ask,omitempty"`
	// AskFull is Peek.AskFull for a Need=="ask" session that is registry-
	// blocked AND replyable — the one case the card can answer (Manager.Answer
	// refuses every other). Filled by List only.
	AskFull string `json:"ask_full,omitempty"`
	// LoginRefused goes with Need=="login" (the agent could not sign in): how, as
	// "expired", "refused", "none" or "key" (Peek.LoginRefused).
	LoginRefused string `json:"login_refused,omitempty"`
	// SavedToken goes with it too: what can stand in for this machine's own sign-in.
	// "saved", "locked" (once the store is unlocked), "none", or "refused" when the
	// session runs on that very token; "checking" until that is known, "unknown"
	// when the agent did not say which sign-in there is, and "other" when it is not
	// the login that was refused, or the session can go to another address with it:
	// LoginOther then says what. All three are filled by List only.
	SavedToken string                `json:"saved_token,omitempty"`
	LoginOther *launcher.OtherSignIn `json:"login_other,omitempty"`
	// SignedIn is only in the answer to UseSavedToken: "token", or why the new
	// session is not on it: "new_login", "own_login" (see refusedlogin.go).
	SignedIn string `json:"signed_in,omitempty"`
	// AgentUpdate is the installed version of the session's agent, when that is later
	// than the one it runs and UpdateAgent can move it there. Filled by List only.
	AgentUpdate string `json:"agent_update,omitempty"`
	// Attention is how the session asks for the operator, one word for the
	// desktop sidebar's groups: "block" (blocked on you), "done" (finished its
	// turn), "background" (finished its turn, a background task still running)
	// or empty. Derived from Exited, Activity, Need and Background (see attentionOf),
	// so it is provider-neutral and never set on an exited session. Filled by
	// List only, after every raise above has settled.
	Attention string `json:"attention,omitempty"`
	// Background: the agent reports a background task still running while its
	// turn is finished (the registry says shell, after regStaleAfter of PTY
	// silence; Need is "turn"). Provider-neutral, never set with another need,
	// and the desktop shows it as its own neutral state with no needs-you
	// notification (see backgroundTurn). Filled by List only.
	Background bool `json:"background,omitempty"`
	// Resumable: an exited session of an agent that resumes, whose
	// conversation id is known and whose project still runs such an agent
	// (restartResume) — Restart will try to continue it (`--resume`); for a
	// boxed one that still depends on the transcript being in the box at restart
	// time. Filled by List only.
	Resumable bool `json:"resumable,omitempty"`
	// ResumeSkipped is set on the NEW session of a boxed restart that had to
	// start a fresh conversation because the old one's transcript was not in
	// the box's home. The UI turns it into one toast.
	ResumeSkipped string `json:"resume_skipped,omitempty"`
	// StartNotice is a line the user should see once, when the session starts:
	// today, Desk's "Guides could not be refreshed: ... This session sees the
	// previous copy." Provider-neutral, set before publication, not persisted.
	// The UI shows it as a toast.
	StartNotice string `json:"start_notice,omitempty"`
	// Account is the agent account the session runs under; empty for the
	// default account, so a default session's wire shape is unchanged.
	Account string `json:"account,omitempty"`
	// ConfigDir is Session.ConfigDir, a host path: never on the wire.
	ConfigDir string `json:"-"`
	// AWS is the binding the session was spawned with; nil (absent) for an
	// unbound session, so its wire shape is unchanged.
	AWS *AWSInfo `json:"aws,omitempty"`
	// AWSConnections are the named AWS connections the session was spawned
	// with, sorted by name; absent without any, so a legacy or unbound
	// session's wire shape is unchanged.
	AWSConnections []AWSConnInfo `json:"aws_connections,omitempty"`
	// GitHub is the GitHub binding the session was spawned with; nil (absent)
	// without one, so an AWS-only or unbound session's wire shape is unchanged.
	GitHub *GitHubInfo `json:"github,omitempty"`
	// Tokens are the static-token entries the session was spawned with; absent
	// without any, so a session with none keeps its wire shape. Never a value.
	Tokens []TokenInfo `json:"tokens,omitempty"`
	// Egress is the session's network posture: "allowlist" (bound, only its
	// binding's hosts), "open" (unbound, any host through the authenticated
	// proxy) or "" (no egress control: host tier). Never the nonce.
	Egress string `json:"egress,omitempty"`
	// EgressChange is set when a profile edit changed the session's egress
	// policy since spawn, or its box holds back part of what its profile asks
	// for (#95); absent otherwise.
	EgressChange *EgressChangeInfo `json:"egress_change,omitempty"`
	// BundleDrops is what the box's config bundle left out and why (a config
	// key, an MCP server, the plugin set, or the whole bundle). Boxed sessions
	// whose bundle was consulted, and a host session whose project turns Library
	// entries on; absent otherwise, so any other host session's
	// wire shape is unchanged. Reasons are fixed strings, never an error text.
	// A remote MCP server the box's websites list refuses (#409) is a coded
	// row: Code, Host, Port and Allowable set, never its url.
	BundleDrops []bundle.Drop `json:"bundle_drops,omitempty"`
	// LibrarySkills is the Library skills a Host session was given at its start
	// (#485). What was left out is in BundleDrops, coded.
	LibrarySkills []LibrarySkill `json:"library_skills,omitempty"`
	// HostDropped is what this host session runs without because the host has
	// no box layer: the profile's context paths and box-only settings
	// (config.HostDrops), as noun phrases. A session of an older release may also
	// have its bindings here: up to v0.87 they needed a node on the session's
	// PATH. Host sessions of such a profile only; absent otherwise, so every other
	// session's wire shape is unchanged.
	HostDropped []string `json:"host_dropped,omitempty"`
	// HostOwnLogin is what this host session takes from the machine's own
	// login instead of its profile's binding (#375): "github" and/or "aws".
	// Absent for a box session and for a host session that kept every binding.
	HostOwnLogin []string `json:"host_own_login,omitempty"`
	// HostBroker: a host session whose bindings reach it through the broker, on
	// its own socket (#360). Absent otherwise.
	HostBroker bool `json:"host_broker,omitempty"`
	// Clone is what refreshing the clone before this spawn did. Clone-mode
	// sessions only; absent otherwise.
	Clone *CloneInfo `json:"clone,omitempty"`
	// HostReturn is what bringing home the clones of this folder's repo did
	// before this Host session started (one summary per clone). Host sessions
	// only; absent when no clone is of this repo.
	HostReturn []ReturnSummary `json:"host_return,omitempty"`
	// KeptNew is the folders a boxed agent wrote outside the repo that this
	// spawn's profile now keeps and nobody has been told about yet (home-relative
	// paths, box-chosen text). Boxed sessions only; absent when there is none.
	// The spawn toast reads it; it is not stored.
	KeptNew []string `json:"kept_new,omitempty"`
	// Return is the latest return of a clone-mode session (after an agent turn,
	// at exit, or "Bring work home now"); absent until one has run. A Host
	// session's own return is HostReturn.
	Return *ReturnSummary `json:"return,omitempty"`
	// Handback is what the scan of this session's in-place workspace flagged at
	// its exit. In-place boxed sessions only; absent until a scan has run.
	Handback *HandbackNote `json:"handback,omitempty"`
	// ContextPaths are the host paths the box can read (the profile's
	// context_paths at spawn, mounted read-only at the same path); CloneOf is
	// the host repo a clone-mode session was cloned from. Both are snapshots
	// taken at spawn: a later profile edit never changes a running session's.
	// Absent without them, so a plain session's wire shape is unchanged.
	ContextPaths []string `json:"context_paths,omitempty"`
	CloneOf      string   `json:"clone_of,omitempty"`
	// WorkspaceRoot is the repository the session belongs to, so a client can
	// group sessions by repo: a clone session's CloneOf, else the repo holding its
	// cwd (a linked worktree reports its main repo), normalised; a shell reports
	// its parent's. Set once at spawn and at load, never recomputed. Empty outside
	// a repo ("Other").
	WorkspaceRoot string `json:"workspace_root,omitempty"`
	// LockedFiles are the workspace files the box layer keeps locked on the
	// host while this session's box runs (macOS on a case-insensitive volume,
	// where the box could otherwise change a guarded file through another
	// letter case), as of the spawn. Absent without any.
	LockedFiles []string `json:"locked_files,omitempty"`
	// GuardDropped are the guarded files whose read-only bind this live boxed
	// session's box has lost (#400): a file replaced on the host while the box
	// runs (Linux). Each is relative to Cwd when inside it, else absolute. Set
	// by Manager.List from the box layer; absent without any, for an exited
	// session and for a host session.
	GuardDropped []string `json:"guard_dropped,omitempty"`
	// BoxNetwork is the sentence that says this live boxed session's box has no
	// network now, and why (Linux, #491). Set by Manager.List from the box layer;
	// absent while nothing is wrong.
	BoxNetwork string `json:"box_network,omitempty"`
}

// Session owns one agent child process and its PTY.
type Session struct {
	ID      string
	Agent   string
	Cwd     string
	Created time.Time
	// createdGuessed: Created is not the real start (a sidecar record with no
	// start time; an orphan with no record at all is also marked, though it is
	// a host session and never scanned), so a handback scan cannot use it as the
	// start of the window. Set before publication, never mutated.
	createdGuessed bool
	// workspace is the boxed workspace's real path as it was when the box was
	// made (the value the box layer labels the container with), "" when it is
	// not known or the session is not boxed. A handback scan walks this path and
	// never re-resolves Cwd: by exit another box may have put a symlink in its
	// place. Set before publication, never mutated.
	workspace string
	// transcriptKey is the key of the conversations folder the session's box
	// mounts over its projects dir (box.ConversationsKey, #330), "" when it
	// mounts none: a host session, or a box from before the folder. Recorded
	// at spawn so a profile renamed or removed later does not lose it. Set
	// before publication; rekeyEnded changes an ended session's, under m.mu and
	// s.mu.
	transcriptKey string
	// stateAccount is the account name the box's keys were hashed with when it
	// is not Account ("" = it is): see stateAccountFor. Set before publication,
	// never mutated.
	stateAccount string
	// canonAccount maps Account to the name to show (Manager.canonicalAccount);
	// nil shows it as it is. Set before publication, never mutated.
	canonAccount func(string) string

	Runtime string // box | host; immutable for the session's lifetime
	Box     string // container name for a boxed session; "" on the host tier
	Bin     string // resolved agent binary (for claude-only features like usage)
	// ParentID is the session this is a companion shell of, and parentSeat the seat
	// that one is on ("" for a link from before seats). Written before publication
	// and by linkTo under s.mu; read under s.mu once published.
	ParentID   string
	parentSeat string
	// seat is the seat this session is on (seat.go); immutable once published.
	seat string
	// Account is the agent account the session runs under ("" = default).
	// ConfigDir is that account's config dir, set only for a host-tier session
	// under a non-default account: a boxed session's config lives in its box,
	// and the default account's dir is never ours to record. Both are set
	// before publication. ChatMoved clears an ended session's ConfigDir, under
	// m.mu and s.mu; Account is never mutated.
	Account   string
	ConfigDir string
	// AWS is the binding the session was spawned with; immutable, read without
	// the lock. A later profile edit never changes a running session's scope.
	AWS *config.AWSBinding
	// AWSConns are the named AWS connections the session was spawned with
	// (deep copies, sorted by name); exclusive with AWS. Immutable and read
	// without the lock, like AWS: a later edit or removal in aws_connections
	// never changes a running session's scope.
	AWSConns []config.AWSConnection
	// GitHub is the GitHub binding the session was spawned with; immutable,
	// read without the lock, like AWS.
	GitHub *config.GitHubBinding
	// Tokens are the static-token entries the session was spawned with and PATs
	// the entries its GitHub owners use as personal access tokens (deep copies,
	// sorted by name). Immutable and read without the lock, like AWS: a later
	// edit to static_tokens never changes a running session's scope.
	Tokens, PATs []config.StaticToken
	// EgressAllow and EgressOpen are the profile's network policy as spawned
	// (see config.Bindings). Immutable and read without the lock: they are in
	// Bindings().Hash(), which names the box and the broker's binding directory.
	// What the proxy enforces now is egress (#95).
	EgressAllow []string
	EgressOpen  bool
	// egress is the live policy of a bound boxed session (#95): the spawn-time
	// one until a profile edit changes it. Guarded by mu.
	egress egressLive
	// BrokerNonce is this spawn's broker-token nonce (set iff the session needs
	// the broker: a binding, or Library grants; needsBroker). Immutable, read
	// without the lock. Never put it on the wire: Info leaves it out.
	BrokerNonce string
	// Library is the grants of the Library entries that need a token and that
	// actually loaded in this session (after every fallback): the only entries
	// the broker's MCP route forwards for it. Immutable, read without the lock,
	// like AWS. Not in Bindings: it never changes the egress mode, the box key
	// or the credential note.
	Library []config.LibraryGrant
	// EgressNonce is this spawn's egress-token nonce, set for every session
	// whose box has egress (bound or open). Immutable, read without the lock.
	// Never put it on the wire: Info leaves it out.
	EgressNonce string
	// BundleDrops is what the config bundle left out for this boxed session
	// (see Info.BundleDrops). Immutable after publication, read without the
	// lock; Info hands out a copy.
	BundleDrops []bundle.Drop
	// LibrarySkills is Info.LibrarySkills; the same rules.
	LibrarySkills []LibrarySkill
	// HostDropped is Info.HostDropped; immutable after publication, read
	// without the lock; Info hands out a copy.
	HostDropped []string
	// HostOwnLogin is Info.HostOwnLogin; hostOwnActor is who asked for it (the
	// spawn's OwnLoginActor, else its Actor, "web" when empty), so a Restart
	// audits the same chooser.
	// hostOwnDefaulted: HostOwnLogin is the server default of a start that sent
	// no host_own_login (D8, #414). All immutable after publication; none is on
	// the wire but the first.
	HostOwnLogin     []string
	hostOwnActor     string
	hostOwnDefaulted bool
	// hostAckSaved: the Host start relied on the project being saved as Host, so
	// nobody confirmed it then and no later start of it confirms it either
	// (restartConsent). False for a start that was acknowledged. Immutable after
	// publication, like the fields above.
	hostAckSaved bool
	// hostAckKinds is the credential kinds ("AWS", "GitHub", "token") covered by
	// the acknowledgement of this Host session: all that a later start may carry
	// it to. A start that carried one keeps to what it covered, also where the
	// saved tier let it have more. Empty and not nil when it covers none; nil is
	// not known (a Box session, a record from before). Immutable after
	// publication.
	hostAckKinds []string
	// Login marks a session that exists only to sign an account in (#384). It
	// runs in the account's own login folder, and a Restart or a reattach keeps
	// it a login session. Immutable after publication.
	Login bool
	// accountToken: a boxed session whose env got its account's token
	// (BoxFile.AccountToken). Set before publication and never mutated.
	accountToken bool
	// hostSignIn: which sign-in this Host session of the default account started
	// with (hostSignInOwn, hostSignInToken), "" for any other session. Set before
	// publication and never mutated.
	hostSignIn string
	// refused is that sign-in while the session shows that it was refused, else
	// nil (noteRefusedSignIn). switching: a change that ends it and starts it again runs (switchLive). Guarded by mu.
	refused   *refusedSignIn
	switching bool
	// agentVersion is what the agent of a Host session says it runs. Guarded by mu.
	agentVersion string
	// endMode is the permission mode a Restart starts in, in place of the one in
	// options; "" for that one (keepMode). Guarded by mu.
	endMode string
	// HostBroker is Info.HostBroker: a host session holding (or, restored after
	// a restart whose HostFor failed, owning) its own broker socket and dir.
	// HostDir is that dir ("" when unknown); never on the wire. Both immutable
	// after publication, read without the lock.
	HostBroker bool
	HostDir    string
	// Clone is the clone refresh result for a clone-mode session. Immutable
	// after publication, read without the lock; Info hands out a deep copy.
	Clone *CloneInfo
	// HostReturn is Info.HostReturn: the pre-start return of the clones of this
	// session's repo. Immutable after publication; Info hands out a deep copy.
	HostReturn []ReturnSummary
	// KeptNew is Info.KeptNew. Immutable after publication; Info clones it.
	KeptNew []string
	// ret is the latest exit or "now" return, returning that a "now" is running.
	// Both guarded by mu; ret is not persisted (a restart drops it, the clone's
	// state file keeps the truth).
	ret       *ReturnSummary
	returning bool
	// handback is the exit scan's note (see Info.Handback); guarded by mu, not
	// persisted, immutable once stored.
	handback *HandbackNote
	// handbackEnd ends the exit scan announced at the box release
	// (handbackBegin); guarded by mu, nil when none is pending.
	handbackEnd func()
	// ContextPaths and CloneOf are the spawn-time snapshots Info reports (see
	// Info.ContextPaths). Immutable after publication, read without the lock;
	// Info hands out a copy.
	ContextPaths []string
	CloneOf      string
	// WorkspaceRoot is Info.WorkspaceRoot; immutable after publication.
	WorkspaceRoot string
	// LockedFiles is Info.LockedFiles; immutable after publication.
	LockedFiles []string
	// Exclusive: this session's box is its own (an elevate binding). Immutable;
	// the broker refuses a grant without it.
	Exclusive bool

	// base is the base-role probe result per AWS binding key ("" = the legacy
	// binding, else the connection name). Guarded by mu, unlike the binding
	// fields: a re-probe changes it. nil for a record from before the probe,
	// which reads as "not checked".
	base map[string]awsprobe.Result
	// sso is what the sso_direct gate left per AWS binding key at spawn (hours
	// of validity, the account). Fixed before the session is published, so it
	// needs no lock; nil without an sso_direct binding.
	sso map[string]ssoSpawnInfo
	// persistMu serializes a re-probe's snapshot of base with its writes to
	// the sidecar and aws.json, so two re-probes landing together never
	// persist an older snapshot last. Outermost: taken with no other lock held.
	persistMu sync.Mutex

	// Replyable is guarded by s.mu: unlike Runtime it changes during the
	// session's life, from the peek panel's toggle.
	replyable bool

	// submitted: at least one Enter (\r) has been written to this session —
	// the only input that means "the operator gave it a turn". Guarded by mu.
	submitted bool
	// agentKind mirrors isAgentBin(Bin) under mu, so Info() can gate "waiting"
	// without m.mu (Bin itself is guarded by m.mu: ResolveBins backfills it).
	agentKind bool
	// onSubmitted persists the false->true edge of submitted. Set before the
	// session is published to m.sessions and never changed, so it needs no
	// lock; called with NO lock held.
	onSubmitted func()

	// options are the accepted per-spawn overrides (OptionsResolver). Set
	// before publication and never mutated, so read without a lock.
	options map[string]any

	// claudeSessionID is Claude Code's conversation id: what the session was
	// started to resume, set when it is published, and from then on what locate
	// last validated (registry), so it follows /clear. "" for a new conversation
	// until the first locate. Guarded by mu.
	claudeSessionID string
	// resumeAsked is the conversation this session was started to resume, "" for
	// a new one. It counts as the current one while claudeSessionID is "" (see
	// conversationLocked). Set before publication, immutable.
	resumeAsked string
	// claudeSessionIDs is every conversation id noted since spawn, oldest
	// first, at most maxConversationIDs; costComplete says it is the whole
	// history (see sessionMeta.CostComplete). Guarded by mu.
	claudeSessionIDs []string
	costComplete     bool
	// restoredUnchecked is set when the session was re-attached after a daemon
	// restart and no registry read has happened since: the first sid noted
	// decides whether a /clear slipped by while nobody was watching. Memory
	// only; guarded by mu.
	restoredUnchecked bool
	// launch is what this session's start could reach and its permission mode;
	// nil for one from before they were kept, or whose program has no
	// conversation to resume. Set before publication, immutable.
	launch *LaunchFacts
	// givenID is the conversation the host itself started this session on: the id
	// it gave a new one, or the one a person resumed. "" when the agent chose. Set
	// before publication, immutable.
	givenID string
	// nameGiven: a person typed the name, CuliBox did not make it up. Guarded by mu.
	nameGiven bool
	// pastRefused: the record would not take a conversation of this session, and
	// the log says so. Guarded by Manager.pastMu.
	pastRefused bool
	// convMu orders the sidecar writes of a session's conversations and of refused:
	// taken before the snapshot, held across the write.
	convMu sync.Mutex
	// cwdFormsCache is cwdFormsOf(Cwd), filled on first use (cwdForms); Cwd is
	// immutable, so it is never invalidated. Guarded by mu.
	cwdFormsCache []string
	// resumeSkipped: see Info.ResumeSkipped. Set before publication, immutable.
	resumeSkipped string
	// startNotice: see Info.StartNotice. Set before publication, immutable.
	startNotice string
	// restarting latches the first Restart of an exited session, so a double
	// click cannot start two replacements. Guarded by mu.
	restarting bool
	// ended: the user ends the session (KillAs), so nothing starts it again. Guarded by mu.
	ended bool
	// chatMoving: that Restart waits for the chat to leave the old account
	// folder, so the restart alone does not keep the chat in use (moveChat).
	chatMoving bool
	// reopening and reopenErr belong to "Reopen all" (reopen.go): queued and not
	// yet done, and why the last reopen of this row failed (guarded by mu).
	reopening bool
	reopenErr error
	// reopenAt and reopenTimer: the row opens by itself then (setReopenFailed).
	// Guarded by mu; the zero time: it does not.
	reopenAt    time.Time
	reopenTimer *time.Timer
	// agentGone: the agent of this boxed session is known not to run in its box any
	// more, which the end of the session does not say (leftagent.go). endAsked: the
	// user ended the session. Both guarded by mu; endMu orders the tries.
	agentGone, endAsked bool
	endMu               sync.Mutex

	// brokerBox is the box whose broker socket this session holds a reference on
	// ("" = none: an unbound session, or a restored one whose adopt failed, which
	// therefore never releases another session's reference). Set before
	// publication and never mutated.
	brokerBox string
	// releaseOnce makes the box release idempotent. Two different paths finalize
	// a session (the retention goroutine, and Kill), and a DETACHED session is
	// abandoned by the retention goroutine entirely — so both must be able to
	// release without the risk of double-counting.
	releaseOnce sync.Once
	// hostReleaseOnce is releaseOnce for a HostBroker session's socket and dir.
	hostReleaseOnce sync.Once
	hostLibraryOnce sync.Once // its Library folder (endHostLibrary)
	// appOpen marks an app's Open session (appopen.go); nil for every other
	// session. appOpenEnd is its End, run once through appOpenOnce
	// (releaseAppOpen). Set before publication and never mutated.
	appOpen     *AppOpenRecord
	appOpenEnd  func()
	appOpenOnce sync.Once

	// client is what the session is seen through now, or was last (reattach.go);
	// cmd and ptmx are its process and PTY. ptmx is nil while there is none.
	// trying is a client an attempt has started and not handed over yet; ending
	// refuses any further one; reattach is Info.Reattach. All guarded by mu.
	client, trying *client
	cmd            *exec.Cmd
	ptmx           *os.File
	ending         bool
	reattach       string
	// lost hands watchRetention the client that ended under a running agent; asks
	// is how Reattach reaches it.
	lost chan *client
	// lostAt is when that was, for markGap (guarded by mu).
	lostAt time.Time
	asks   chan askAttach

	// sizeMu orders every PTY size change (Resize, ForceRedraw and its restore)
	// with the size it records; taken before mu, never inside it. redrawSeq
	// (guarded by sizeMu) names the latest ForceRedraw, the only one that restores;
	// redrawHeld (guarded by sizeMu) is true from a nudge until its restore;
	// redrawAgain (guarded by sizeMu) is a Redraw that came during that hold.
	sizeMu      sync.Mutex
	redrawSeq   uint64
	redrawHeld  bool
	redrawAgain bool

	mu   sync.Mutex
	cond *sync.Cond
	rb   *ring
	rows uint16
	cols uint16

	done         chan struct{}
	closeOnce    sync.Once
	exited       bool
	status       string // statusLive | statusExited | statusDetached (guarded by mu)
	name         string // mutable display label (guarded by mu)
	exitAt       time.Time
	pumpFinished bool // pump drained the PTY fully (ring is complete)
	// stopped, restoredEnded and stoppedAt mark a session Reconcile rebuilt from a
	// record with no live agent behind it: no PTY, no process, no goroutines
	// (guarded by mu). stopped has no ended_at (the machine took it down);
	// restoredEnded had exited on its own. Never both.
	stopped, restoredEnded bool
	stoppedAt              time.Time

	paste          pasteInput // the bracketed paste the input may be in (guarded by mu)
	lastActivityAt time.Time  // last non-empty PTY output (guarded by mu)
	// activityMutedUntil: output before this instant is a control-action repaint
	// (resize/forced-redraw on attach), not agent work, so it must not count as
	// activity. Guarded by mu.
	activityMutedUntil time.Time
	// The state's age (statesince.go; guarded by mu). workStart is the latest
	// output after a quiet spell. stateWord, stateSince and stateSeenAt are the
	// last reading; hasDone and doneSince the finished turn it can return to.
	// restored marks a session rebuilt from a record, settleUntil holds back
	// times after a re-attach, and exitGuessed says exitAt is not a known time.
	workStart, stateSince, doneSince time.Time
	stateSeenAt, settleUntil         time.Time
	stateWord                        string
	hasDone, restored, exitGuessed   bool
	inputBudgetStart                 time.Time     // start of the current input-mute budget window (noteInput; mu)
	inputMuteUsed                    time.Duration // input mute granted in that window (noteInput; mu)
	inputMuteUntil                   time.Time     // end of the latest input mute (noteInput; mu)
	exitCode                         int           // agent exit code; meaningful only when exitCodeKnown
	exitCodeKnown                    bool          // true only for ephemeral sessions (cmd IS the agent)
	removed                          chan struct{}
	removedOnce                      sync.Once

	backend Backend       // nil for an ephemeral (daemon-owned-PTY) session
	sub     *subscription // current subscriber (at most one)

	// answerMu serializes Manager.Answer for THIS session: the gate-check
	// (peekAndBlocked + the lastAnswered memo below) through the Write is one
	// critical section, so two concurrent or rapidly-repeated Answer calls on
	// an unchanged prompt cannot both pass the gates and both write — see
	// Answer's doc comment. answerMu is the OUTERMOST lock: Answer takes it
	// only after releasing mu and the Manager's mu from its earlier reads,
	// and peekAndBlocked's own m.locate call DOES take the Manager's mu (and
	// nested under it, mu) WHILE answerMu is still held — that nesting is
	// fine and expected. What must never happen is the reverse: acquiring
	// answerMu while mu or the Manager's mu is already held.
	answerMu sync.Mutex
	// lastAnswered is the pending-prompt identity Answer last wrote a key
	// for (zero value = none yet). Guarded by answerMu; only answerPrompt touches
	// it.
	lastAnswered answerState
	// remoteActed is the last prompt RemoteAnswer sent a key for ("" = none yet).
	// Guarded by answerMu, which SendMessage and RemoteAnswer hold too.
	remoteActed string
	// stirredAt is when a byte last came from the terminal or went to it, or it was
	// resized, and inputs counts the latter two. RemoteAnswer goes by these: nothing
	// is left out, where a mute of activity hides a prompt that opens in it. Guarded
	// by mu.
	stirredAt time.Time
	// stillAt is when a silence of idleThreshold last ended (restless).
	stillAt time.Time
	inputs  int64

	// escMu guards lastEscAt, shared by Interrupt (agent Esc) and
	// Answer("no") so the two paths debounce each other's Esc — see
	// escGate. Independent of answerMu: Interrupt never takes it.
	escMu     sync.Mutex
	lastEscAt time.Time // guarded by escMu; zero = no Esc sent yet
}

// KnownStart is when the session started, or the zero time when that is not
// known: a session whose start is a guess (createdGuessed) reports none rather
// than the time it was adopted. Read-only after publication (createdGuessed
// and Created are set before the session is published and never mutated), so
// it takes no lock.
func (s *Session) KnownStart() time.Time {
	if s.createdGuessed {
		return time.Time{}
	}
	return s.Created
}

type subscription struct {
	out      chan []byte
	stop     chan struct{}
	stopOnce sync.Once
	stopped  bool // guarded by Session.mu (for the cond predicate)
	// superseded distinguishes "a newer Subscribe evicted you" from every other
	// reason this channel can close (the caller cancelled, the session exited).
	// Only the eviction branch in Subscribe sets it. Guarded by Session.mu.
	superseded bool
}

func newSession(id, agent, name, cwd string, created time.Time, cmd *exec.Cmd, ptmx *os.File, ringCap int, backend Backend) *Session {
	return newSessionFrom(id, agent, name, cwd, created, cmd, ptmx, ptmx, ringCap, backend)
}

// newSessionFrom is newSession with the pump reading out instead of ptmx.
func newSessionFrom(id, agent, name, cwd string, created time.Time, cmd *exec.Cmd, ptmx *os.File, out io.Reader, ringCap int, backend Backend) *Session {
	c := newClient(cmd, ptmx, out, backend != nil)
	s := &Session{
		ID: id, Agent: agent, Cwd: cwd, Created: created,
		client: c, cmd: cmd, ptmx: ptmx,
		lost:    make(chan *client, 1),
		asks:    make(chan askAttach),
		rb:      newRing(ringCap),
		done:    make(chan struct{}),
		removed: make(chan struct{}),
		rows:    24, cols: 80,
		status:         statusLive,
		name:           name,
		backend:        backend,
		lastActivityAt: created,
	}
	s.cond = sync.NewCond(&s.mu)
	go s.pump(c)
	go s.reap(c)
	return s
}

// pump: client c's PTY -> ring. The sole appender. Never blocks on a subscriber,
// so the child can never stall on a full PTY.
func (s *Session) pump(c *client) {
	// On exit, mark the ring complete so delivery goroutines flush the child's
	// final output before closing — not merely when the process is reaped
	// (cmd.Wait can return before the last PTY bytes are read).
	defer func() {
		s.mu.Lock()
		if c.trim != nil {
			if rest := c.trim.flush(); len(rest) > 0 {
				s.rb.append(rest)
			}
		}
		if s.client == c { // a later client's stream goes on
			s.pumpFinished = true
		}
		s.cond.Broadcast()
		s.mu.Unlock()
	}()
	buf := make([]byte, 4096)
	for {
		n, err := c.out.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if c.trim != nil {
				chunk = c.trim.filter(chunk)
			}
			if len(chunk) > 0 {
				s.mu.Lock()
				s.rb.append(chunk)
				s.noteOutput(time.Now())
				s.cond.Broadcast()
				s.mu.Unlock()
			}
		}
		if err != nil {
			return
		}
	}
}

// reap: waits on client c (the agent for an ephemeral session, or the abduco
// attach process for a persistent one) and classifies the exit. For a persistent
// session the attach dying does NOT mean the agent died: unless the agent (inner pid)
// is known to have ended we mark the session `detached` and do NOT finalize, and
// watchRetention gets it another client (reconnect). Only a genuine agent exit
// finalizes.
func (s *Session) reap(c *client) {
	<-c.gone
	detached := s.backend != nil && !s.backend.InnerGone(s.ID)
	s.mu.Lock()
	if detached {
		s.status, s.reattach, s.lostAt = statusDetached, ReattachTrying, time.Now()
		s.ptmx = nil
	} else {
		s.status = statusExited
		s.exited = true
		s.exitAt = time.Now()
		if s.backend == nil { // ephemeral: cmd IS the agent, so its code is real
			s.exitCodeKnown = true
			if c.err == nil {
				s.exitCode = 0
			} else if ee, ok := c.err.(*exec.ExitError); ok {
				s.exitCode = ee.ExitCode()
			} else {
				s.exitCodeKnown = false
			}
		}
	}
	s.cond.Broadcast()
	s.mu.Unlock()
	if detached {
		_ = c.ptmx.Close() // the (EOF'd) attach PTY of a client that is gone
		s.lost <- c        // room for one, and the next client comes only after it is taken
		return
	}
	s.finalize()
}

// finalize marks this Session torn down by closing `done` exactly once. `done`
// means "being finalized" (agent exited OR killed) — NOT merely "agent exited" —
// so Kill and the retention pruner can both rely on it even for a detached
// session that reap left open.
func (s *Session) finalize() {
	s.closeOnce.Do(func() { close(s.done) })
}

// Subscribe returns a channel of terminal output. At most one subscriber: a new
// Subscribe cancels the previous (its channel closes). The returned channel is
// closed by its own delivery goroutine — never by anyone else — so there is no
// send-on-closed hazard even across a subscriber swap (each has its own channel).
//
// The third return reports whether THIS subscription was evicted by a later
// Subscribe. A closed channel alone cannot say that, and the difference matters
// to a viewer: one that was taken over must stop reconnecting (or the two
// viewers evict each other forever), while one whose session ended or whose
// server died must keep reconnecting.
func (s *Session) Subscribe() (<-chan []byte, func(), func() bool) {
	s.mu.Lock()
	if s.sub != nil {
		s.sub.superseded = true
		s.sub.stopped = true
		s.sub.stopOnce.Do(func() { close(s.sub.stop) })
	}
	sub := &subscription{out: make(chan []byte, 64), stop: make(chan struct{})}
	s.sub = sub
	cursor := s.rb.start // atomic snapshot+register under the lock
	s.cond.Broadcast()   // wake any prior delivery so it observes stopped
	s.mu.Unlock()

	go s.deliver(sub, cursor)

	cancel := func() {
		s.mu.Lock()
		sub.stopped = true
		sub.stopOnce.Do(func() { close(sub.stop) })
		s.cond.Broadcast()
		s.mu.Unlock()
	}
	superseded := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return sub.superseded
	}
	return sub.out, cancel, superseded
}

// deliver: ring -> out for one subscription. Blocks on a slow WS write (only
// this viewer lags); if the cursor is evicted it force-resyncs with a terminal
// reset so the client repaints rather than showing a silent gap.
func (s *Session) deliver(sub *subscription, cursor int64) {
	// Deregister before closing. A finished subscription must stop being the
	// session's current one, or a later Subscribe would retro-mark it superseded
	// — telling a viewer whose session merely ended that another tab took it,
	// a state that deliberately stops reconnecting and so never self-corrects.
	// The identity check matters: an eviction has already installed its
	// replacement, and this must not null that out.
	defer func() {
		s.mu.Lock()
		if s.sub == sub {
			s.sub = nil
		}
		s.mu.Unlock()
		close(sub.out)
	}()

	// The ring goes out as exactly two frames, both always sent (even empty),
	// before any live output: the output some viewer was already sent, then the
	// output nobody was sent yet (a new session's startup, or what arrived while
	// nobody watched). The browser takes both as the replay (no copy gesture
	// counts until they are parsed, #107), and drops xterm's answers to terminal
	// queries (cursor position, device attributes, colours) in the first only: a
	// viewer answered those when they were live, and answered again they reach
	// the PTY as typed text, one more set per refresh (2026-12-02). A program
	// still waiting on a query in the second gets its answer. The first starts with
	// the modes a program set in output the ring no longer holds (lostModes).
	s.mu.Lock()
	if sub.stopped {
		s.mu.Unlock()
		return
	}
	if cursor < s.rb.start {
		cursor = s.rb.start
	}
	seen := s.rb.seenEnd()
	if seen < cursor {
		seen = cursor
	}
	old := append(s.rb.lost.prelude(), s.rb.bytesRange(cursor, seen)...)
	cursor = s.rb.end()
	unseen := s.rb.bytesRange(seen, cursor)
	s.mu.Unlock()
	for _, frame := range [][]byte{old, unseen} {
		select {
		case sub.out <- frame:
		case <-sub.stop:
			return
		}
	}
	s.markSeen(cursor)

	for {
		s.mu.Lock()
		for cursor >= s.rb.end() && !s.pumpFinished && !sub.stopped {
			s.cond.Wait()
		}
		if sub.stopped {
			s.mu.Unlock()
			return
		}
		var chunk []byte
		if cursor < s.rb.start {
			cursor = s.rb.start
			chunk = append([]byte("\x1bc"), s.rb.lost.prelude()...) // RIS reset + resync
			chunk = append(chunk, s.rb.bytesFrom(cursor)...)
			cursor = s.rb.end()
		} else if cursor < s.rb.end() {
			chunk = s.rb.bytesFrom(cursor)
			cursor = s.rb.end()
		}
		// Terminate only once the pump has fully drained the PTY (ring complete)
		// AND we've sent everything — so a live viewer never misses final output.
		pumpDone := s.pumpFinished
		end := s.rb.end()
		s.mu.Unlock()

		if len(chunk) > 0 {
			select {
			case sub.out <- chunk:
				s.markSeen(cursor)
			case <-sub.stop:
				return
			}
		}
		if pumpDone && cursor >= end {
			return
		}
	}
}

// markSeen records that a viewer was handed every byte before off (see deliver).
// It is marked as soon as the bytes are handed over, so a viewer that reconnects
// right after (a fast refresh) already finds them seen.
func (s *Session) markSeen(off int64) {
	s.mu.Lock()
	s.rb.markSeen(off)
	s.mu.Unlock()
}

// Write sends input to the PTY. An Enter anywhere in p marks the session as
// having been given a turn (see submitted). Focus reports, CPR/DA replies and
// text without Enter do not count: xterm emits the former on its own. Nor do
// the line breaks of a bracketed paste (pasteInput).
//
// A write without Enter also mutes activity for attachRepaintGrace (budgeted
// per window, see noteInput): a TUI repaints within milliseconds of a
// focus/mouse report or a keystroke (measured, #77), and that echo is the
// viewer's doing, not agent work. The mute is set BEFORE the bytes reach the
// PTY so the echo cannot land ahead of it. A submitted line is never muted, so
// the agent's start of work counts at once. A live registry status overrides
// all of this (regActivity); the mute matters for the PTY fallback.
func (s *Session) Write(p []byte) (int, error) { return s.write(p, false) }

// writeAction writes a control action's key (Interrupt's Esc/Ctrl+C, Answer's
// 1/Esc). Like a submitted line it is never muted and ends any input mute:
// the agent's reaction to it is real activity.
func (s *Session) writeAction(p []byte) (int, error) { return s.write(p, true) }

func (s *Session) write(p []byte, action bool) (int, error) {
	var enter bool
	s.mu.Lock()
	ptmx := s.ptmx
	if ptmx == nil { // a restored or detached session has no PTY: no input to note either
		s.mu.Unlock()
		return 0, errNoPTY
	}
	s.inputs++
	s.stir(time.Now())
	if action {
		s.endInputMute()
		enter, _ = s.paste.lineBreaks(time.Now(), p)
	} else {
		enter = s.noteInput(time.Now(), p)
	}
	pasting := s.paste.in
	s.mu.Unlock()
	n, err := ptmx.Write(p)
	if pasting {
		s.mu.Lock()
		s.paste.wrote(time.Now())
		s.mu.Unlock()
	}
	if n > 0 && enter {
		s.markSubmitted()
	}
	return n, err
}

// markSubmitted sets submitted and fires onSubmitted on the false->true edge
// only — one sidecar write per session lifetime.
func (s *Session) markSubmitted() {
	s.mu.Lock()
	first := !s.submitted
	s.submitted = true
	cb := s.onSubmitted
	s.mu.Unlock()
	if first && cb != nil {
		cb()
	}
}

// Resize resizes the PTY and records the size for ForceRedraw. sizeMu holds
// the record and the ioctl together, so a delayed restore cannot set an older
// size between them.
func (s *Session) Resize(rows, cols uint16) error {
	s.sizeMu.Lock()
	defer s.sizeMu.Unlock()
	s.mu.Lock()
	s.rows, s.cols = rows, cols
	s.inputs++
	s.stir(time.Now())
	s.muteActivity(time.Now())
	ptmx := s.ptmx
	s.mu.Unlock()
	if ptmx == nil {
		return errNoPTY
	}
	return setPTYSize(ptmx, rows, cols)
}

// redrawGap is how long ForceRedraw holds its nudged size. MEASURED (#126):
// Claude Code reads its size when its event loop reaches the SIGWINCH, so a
// nudge undone at once was read as "unchanged" and nothing repainted; a 10 ms
// hold gave a full repaint. 100 ms leaves room for abduco's or docker exec's
// extra hop and an agent whose event loop is busy. A var only for tests.
var redrawGap = 100 * time.Millisecond

// ForceRedraw makes a TUI repaint over the best-effort replay on attach: the
// PTY goes one column narrower for redrawGap, then back. Narrower, so the frame
// painted in between fits the viewer's grid instead of wrapping. The restore
// runs on a timer (the caller's read loop must not sleep) and sets the size
// recorded when it fires, so a resize during the hold wins. Only the latest
// redraw restores: an earlier timer must not cut a later hold short. The one
// activity mute covers both repaints (attachRepaintGrace > redrawGap).
func (s *Session) ForceRedraw() {
	s.sizeMu.Lock()
	defer s.sizeMu.Unlock()
	s.redrawLocked()
}

// Redraw is a viewer's request for one repaint once its size has settled (#416):
// the ask strip takes rows from the pane while the agent waits, and a TUI that
// does not repaint for the smaller grid leaves its bottom rows out of view until
// it next prints. It is ForceRedraw's hold. While a hold is pending it does not
// start another (a client that sends redraw in a loop keeps one hold and one
// timer per session): it asks for one more hold when the pending one ends,
// because the size may have changed inside it (a first resize, a second one and
// a redraw arriving together after a stalled link), and an agent that read only
// the final size saw a rows-only change. Reports whether it nudged now.
func (s *Session) Redraw() bool {
	s.sizeMu.Lock()
	defer s.sizeMu.Unlock()
	if s.redrawHeld {
		s.redrawAgain = true
		return false
	}
	return s.redrawLocked()
}

// redrawLocked holds the PTY one column narrower for redrawGap, then restores
// the size recorded when the timer fires. The caller holds sizeMu. Reports
// whether it nudged (a PTY under 2 columns has no narrower size, and a restored
// or detached session has no PTY).
func (s *Session) redrawLocked() bool {
	s.mu.Lock()
	ptmx, r, c := s.ptmx, s.rows, s.cols
	if ptmx == nil {
		s.mu.Unlock()
		return false
	}
	s.muteActivity(time.Now())
	if c >= 2 {
		s.inputs++ // a resize like any other
		s.stir(time.Now())
	}
	s.mu.Unlock()
	if c < 2 {
		return false
	}
	s.redrawSeq++
	seq := s.redrawSeq
	s.redrawHeld = true
	s.redrawAgain = false // this hold starts at the latest size: it answers any request so far
	_ = setPTYSize(ptmx, r, c-1)
	time.AfterFunc(redrawGap, func() {
		s.sizeMu.Lock()
		defer s.sizeMu.Unlock()
		if s.redrawSeq != seq {
			return
		}
		if s.redrawAgain { // a Redraw came during the hold: hold once more at the latest size
			s.redrawAgain = false
			if s.redrawLocked() {
				return
			}
		}
		s.redrawHeld = false
		s.mu.Lock()
		ptmx, r, c := s.ptmx, s.rows, s.cols
		s.mu.Unlock()
		if ptmx != nil { // a client that came during the hold is at the size already
			_ = setPTYSize(ptmx, r, c)
		}
	})
	return true
}

// setPTYSize sets the PTY size through the file's own reference. pty.Setsize
// reads the raw fd number (f.Fd()) with no hold on it; a restore that fires
// while the session closes could race the close or reach a PTY that reused the
// number. Control holds the fd for the ioctl and fails on a closed file.
func setPTYSize(f *os.File, rows, cols uint16) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ierr error
	if err := rc.Control(func(fd uintptr) {
		ierr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: rows, Col: cols})
	}); err != nil {
		return err
	}
	return ierr
}

// Done is closed when the child exits.
func (s *Session) Done() <-chan struct{} { return s.done }

// Exited reports whether the child has exited.
func (s *Session) Exited() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exited
}

// Info returns a listing snapshot.
func (s *Session) Info() Info {
	acct := s.Account
	if s.canonAccount != nil {
		acct = s.canonAccount(acct)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	activity := statusDetached
	if s.status != statusDetached {
		activity = activityOf(s.exited, s.exitCodeKnown, s.exitCode, s.lastActivityAt, time.Now(), idleThreshold, s.agentKind, s.submitted)
	}
	in := Info{ID: s.ID, Agent: s.Agent, Cwd: s.Cwd, Created: s.Created, Exited: s.exited, Status: s.status, Activity: activity, Name: s.name, Runtime: s.Runtime, Box: s.Box, ParentID: s.ParentID, Seat: s.seat, ParentSeat: s.parentSeat, Attached: s.sub != nil, Replyable: s.replyable, Options: s.options, Account: acct, ConfigDir: s.ConfigDir, ResumeSkipped: s.resumeSkipped, StartNotice: s.startNotice}
	if s.stopped {
		in.Stopped = true
		t := s.stoppedAt
		in.StoppedAt = &t
	}
	in.Reopening, in.ReopenErr = s.reopening, s.reopenErr
	if at := s.reopenAt; !at.IsZero() {
		in.ReopenAt = wallEnd(at, time.Now(), time.Until(at))
	}
	in.Reattach = s.reattach
	in.Egress = EgressMode(s.EgressNonce != "", s.Bindings().Any() && !s.egressLocked().applied.Open)
	if s.appOpen != nil { // G4: its own step principal, the agent's hosts only (the apps layer's grant)
		in.Egress = EgressMode(true, true)
	}
	in.AppOpen = s.appOpen != nil
	in.EgressChange = s.egressChangeLocked()
	in.BundleDrops = slices.Clone(s.BundleDrops)
	in.LibrarySkills = slices.Clone(s.LibrarySkills)
	in.HostDropped = slices.Clone(s.HostDropped)
	in.HostOwnLogin = slices.Clone(s.HostOwnLogin)
	in.HostBroker = s.HostBroker
	in.Clone = s.Clone.copy()
	in.HostReturn = copyReturns(s.HostReturn)
	in.KeptNew = slices.Clone(s.KeptNew)
	in.Return = s.ret.copy()
	in.Handback = s.handback.copy()
	in.ContextPaths = slices.Clone(s.ContextPaths)
	in.CloneOf = s.CloneOf
	in.WorkspaceRoot = s.WorkspaceRoot
	if len(s.cwdFormsCache) > 1 { // [Cwd, resolved] when a link in it makes the two differ (cwdFormsOf)
		in.CwdResolved = s.cwdFormsCache[1]
	}
	in.LockedFiles = slices.Clone(s.LockedFiles)
	if s.AWS != nil {
		in.AWS = &AWSInfo{Label: s.AWS.Label, AccountID: awsscope.AccountOf(s.AWS.RoleARN), RoleARN: s.AWS.RoleARN, Prod: s.AWS.Prod,
			Elevate: elevateInfo(s.AWS.Elevate), Fields: awsprobe.Lookup(s.base, "").Fields()}
		if s.AWS.SSODirect() {
			in.AWS.Mode, in.AWS.Hours, in.AWS.AccountID = config.AWSModeSSODirect, s.sso[""].Hours, s.sso[""].AccountID
		}
	}
	for _, c := range s.AWSConns {
		ci := AWSConnInfo{Name: c.Name, Label: c.Label, AccountID: awsscope.AccountOf(c.RoleARN),
			RoleARN: c.RoleARN, Region: c.Region, Prod: c.Prod, WriteCapable: c.Elevate != nil, Elevate: elevateInfo(c.Elevate),
			Fields: awsprobe.Lookup(s.base, c.Name).Fields()}
		if c.SSODirect() {
			ci.Mode, ci.Hours, ci.AccountID = config.AWSModeSSODirect, s.sso[c.Name].Hours, s.sso[c.Name].AccountID
			ci.FullAccess = c.FullAccess()
		}
		in.AWSConnections = append(in.AWSConnections, ci)
	}
	slices.SortFunc(in.AWSConnections, func(a, b AWSConnInfo) int { return strings.Compare(a.Name, b.Name) })
	if g := s.GitHub; g != nil {
		gi := &GitHubInfo{Owners: make([]string, len(g.Owners))}
		for i, o := range g.Owners {
			gi.Owners[i] = o.Owner
			gi.Repos += len(o.Repos)
		}
		in.GitHub = gi
	}
	for _, e := range s.Tokens {
		ti := TokenInfo{Name: e.Name, Provider: e.Provider, Label: e.Label, Prod: e.Prod}
		if e.MCP != nil {
			ti.MCPServer = e.MCP.Server
		}
		in.Tokens = append(in.Tokens, ti)
	}
	return in
}

// EgressMode is the network posture a session reports (callers pass bound=false
// for an egress_open profile, which is not limited to an allowlist): "allowlist" (egress
// control on and at least one credential binding: only its hosts), "open"
// (egress control on, unbound: any host through the authenticated proxy) or ""
// (no egress control). Info and the profile list both use it, so a profile
// previews exactly what its session will show.
func EgressMode(egress, bound bool) string {
	switch {
	case egress && bound:
		return "allowlist"
	case egress:
		return "open"
	}
	return ""
}

// BaseAccess is a copy of the session's base-role probe results.
func (s *Session) BaseAccess() map[string]awsprobe.Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.base)
}

// awsKeys are the session's base-role probe keys: "" for the legacy binding,
// else the connection names; none without AWS. Immutable fields, no lock.
func (s *Session) awsKeys() []string {
	return awsKeysOf(s.Bindings())
}

func awsKeysOf(bs config.Bindings) []string {
	if bs.AWS != nil {
		return []string{""}
	}
	keys := make([]string, 0, len(bs.AWSConns))
	for _, c := range bs.AWSConns {
		keys = append(keys, c.Name)
	}
	return keys
}

// Bindings is the set of credential bindings the session was spawned with.
// Immutable, so it needs no lock.
func (s *Session) Bindings() config.Bindings {
	return config.Bindings{AWS: s.AWS, AWSConns: s.AWSConns, GitHub: s.GitHub, Tokens: s.Tokens, PATs: s.PATs,
		EgressAllow: s.EgressAllow, EgressOpen: s.EgressOpen}
}

// claudeSID returns the last validated Claude conversation id ("" if none).
func (s *Session) claudeSID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.claudeSessionID
}

// conversations returns a copy of every conversation id this session has had
// since spawn and whether that list is the whole history.
func (s *Session) conversations() (ids []string, complete bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.claudeSessionIDs), s.costComplete
}

// addConversationLocked appends sid to the history unless it is already there.
// A sid that fails sessionIDRe, or one past maxConversationIDs, is not
// recorded and leaves the history incomplete. It reports whether anything
// changed. s.mu must be held.
func (s *Session) addConversationLocked(sid string) (changed bool) {
	if slices.Contains(s.claudeSessionIDs, sid) {
		return false
	}
	if !sessionIDRe.MatchString(sid) || len(s.claudeSessionIDs) >= maxConversationIDs {
		changed = s.costComplete
		s.costComplete = false
		return changed
	}
	s.claudeSessionIDs = append(s.claudeSessionIDs, sid)
	return true
}

// inheritConversations folds a predecessor's history in front of this
// session's own (Restart: the replacement is a new session that resumes the
// old conversation). It is complete only if both were. It returns the merged
// state for the caller to persist.
func (s *Session) inheritConversations(ids []string, wasComplete bool) ([]string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	own := s.claudeSessionIDs
	s.claudeSessionIDs = nil
	s.costComplete = s.costComplete && wasComplete
	for _, sid := range slices.Concat(ids, own) {
		s.addConversationLocked(sid)
	}
	return slices.Clone(s.claudeSessionIDs), s.costComplete
}

// Name is the mutable display label. It takes only the session's own lock.
func (s *Session) Name() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.name
}

// SetName updates the mutable display label.
func (s *Session) SetName(name string) {
	s.mu.Lock()
	s.name = name
	s.mu.Unlock()
}

// SetReplyable flips the operator's opt-in and persists it. Turning it OFF must
// always work for a live session; turning it ON is the act that carries risk,
// and is deliberate.
//
// Granting is gated on isClaudeBin — the same seam SendMessage enforces, so the
// UI cannot offer an opt-in the send path would then refuse, and no future
// caller can grant it by going around the handler. REVOKING is never gated: a
// session that somehow holds the flag (restored from a sidecar, or whose Bin
// resolved differently later) must always be able to give it up.
func (m *Manager) SetReplyable(id string, v bool) error {
	m.mu.Lock()
	s := m.sessions[id]
	sc := m.sidecar
	repliesOn := m.repliesOn
	var bin string
	if s != nil {
		bin = s.Bin // guarded by m.mu: ResolveBins backfills it post-reconcile
	}
	m.mu.Unlock()
	if s == nil {
		return ErrNoSession
	}
	// Granting while the kill-switch is off is refused; revoking never is.
	if v && !repliesOn {
		return ErrRepliesDisabled
	}
	if v && !isClaudeBin(bin) {
		return ErrNotClaude
	}
	s.mu.Lock()
	s.replyable = v
	s.mu.Unlock()
	if sc != nil {
		sc.setReplyable(id, v)
	}
	m.replyPast(s, v)
	return nil
}

// submittedHook persists a session's first submitted input. Takes m.mu only
// long enough to read the sidecar pointer; Write never holds m.mu, so the lock
// order stays m.mu -> s.mu with nothing inverted.
func (m *Manager) submittedHook(id string) func() {
	return func() {
		m.mu.Lock()
		sc := m.sidecar
		m.mu.Unlock()
		if sc != nil {
			sc.setSubmitted(id)
		}
	}
}

// signal sends sig to the process group of the session's client (client.signal).
func (s *Session) signal(sig syscall.Signal) error {
	s.mu.Lock()
	c := s.client
	s.mu.Unlock()
	if c == nil { // a restored session has no process
		return nil
	}
	return c.signal(sig)
}

// Manager is the in-memory session registry.
type Manager struct {
	versions installedVersions // of the agents on this machine; has its own lock

	mu       sync.Mutex
	autoRet  *autoReturner // schedules idle returns of clone sessions; nil in bare test Managers
	sessions map[string]*Session
	claims   []*claim // conversations reserved by a start that is not published yet (reserve.go)
	launcher launcher.Builder
	backend  Backend  // nil = ephemeral (daemon-owned PTY); set = abduco persistence
	sidecar  *sidecar // nil = no metadata persistence
	counters map[string]int

	// What the list knows for the card of a refused sign-in (refusedlogin.go).
	// signInMu is held for one question to an agent, so that many refused sessions
	// ask one after the other.
	signInMu   sync.Mutex
	savedToken savedTokenLook

	survived      map[string]bool // what Reconcile found running (SurvivingSessions)
	survivedKnown bool

	ringCap   int
	retention time.Duration
	// endedSettle is how long an exit must stand before ended_at is written
	// (tests set it directly); shuttingDown is set at the shutdown signal, after
	// which no exit is recorded as ended (a reboot kills the agents).
	endedSettle  time.Duration
	shuttingDown atomic.Bool
	// The clock of a lost attach client (reattach.go; tests set it directly).
	reattachIn                             []time.Duration
	clientSettle, clientStable, agentCheck time.Duration
	// modesMu makes recordTermModes one step. Taken before mu.
	modesMu sync.Mutex
	// detaching is set by DetachAll; attachMu is read-held while an attempt starts
	// a client, so DetachAll can wait for it.
	detaching atomic.Bool
	attachMu  sync.RWMutex
	// seenOnce arms the retention of restored ended rows at the first browser
	// list load (MarkSeen).
	seenOnce  sync.Once
	boxes     Boxes         // nil = containment unavailable; every spawn is host tier
	noBoxNext func() string // next step for a boxed spawn with no box layer; nil or "" = the doctor fallback
	bundles   Bundles       // nil = boxed sessions run without user config
	library   LibraryHooks  // nil = no box mounts the Library and no session gets Library content
	broker    BrokerHooks   // nil = credential broker not running; bound profiles are refused
	// personal is what the account store says of the combined account
	// (SetPersonal); nil = nothing is combined.
	personal atomic.Pointer[PersonalHooks]
	// pastMu makes a look at the record of past conversations and the change that
	// follows from it one step (withPast). Taken with neither mu nor a session's mu
	// held; both are taken under it. pastStore is nil when nothing is recorded.
	pastMu    sync.Mutex
	pastStore *pastsessions.Store
	// pastNoFacts: the projects logNoFacts said it of. Guarded by pastMu.
	pastNoFacts map[string]bool
	// past is what the list of past conversations keeps (pastlist.go). Its lock is
	// a leaf: nothing else is taken under it.
	past pastLooks
	// hostBudget and hostGrace override hostReturnBudget and hostReturnGrace
	// (tests only; zero means the default).
	hostBudget, hostGrace time.Duration
	// left is every session that is gone from sessions while its agent may still
	// run in its box (leftagent.go). Guarded by mu.
	left []*Session
	// egressMu serialises live egress refreshes (#95), so two never interleave
	// a box's meet; taken before mu, never under it. egressLiveOn (guarded by
	// mu) is set by the first RefreshEgress: per-box refreshes wait for it.
	egressMu     sync.Mutex
	egressLiveOn bool
	// idMark is the highest id number ever issued per agent, persisted at
	// idStatePath ("" = not persisted); see idfloor.go.
	idMark      map[string]int
	idStatePath string
	// storeLocked reports whether the encrypted store is locked right now.
	// Nil = no store: no session ever needs it unlocked.
	storeLocked func() bool
	// reopenMu guards reopen, the state of the current or last "Reopen all"
	// run. It nests outside m.mu and is never held across a restart.
	reopenMu   sync.Mutex
	reopen     ReopenStatus
	heldSem    chan struct{}             // the rows that open by themselves, reopenParallel at a time (reopenHeld)
	egress     EgressHooks               // nil = egress control not running; bound profiles are refused
	egressAll  bool                      // every boxed spawn needs egress; see SetEgressAll
	clone      CloneHooks                // nil = clone mode unavailable; clone profiles are refused
	handback   HandbackHooks             // nil = no scan of an in-place workspace at a session's exit
	spawnAudit SpawnAudit                // nil = a host_own_login spawn is refused (#375)
	home       string                    // daemon user's home; where a host session's ~/.claude lives
	stateDir   string                    // data dir; a boxed session's ~/.claude lives under <stateDir>/boxstate/<box>
	costSrc    CostSource                // prices a session's conversations (analytics); nil = off, no session reports a cost
	listedAt   atomic.Pointer[time.Time] // when the last List ended (WatchStates)
	repliesOn  bool                      // config replies_enabled kill-switch; false = no reply, answer or opt-in

	// machineLogins lists the kinds this machine has its own login for (D8,
	// #414), for the default of a Host start that sent no host_own_login. Nil =
	// none, so nothing is ever defaulted.
	machineLogins func() []string

	// contextCheck is the on-disk check of one context path (existence,
	// symlinks, sockets, protected dirs). Nil = it cannot run, so a profile
	// with context_paths is refused rather than mounted unchecked.
	// It returns the path's host identity (box.CheckContextPathID), read by the
	// same walk that refused symlinks. Nil on macOS: a Mac inode number is not
	// the one the box sees, so the box layer reads the identity inside the VM
	// instead (box.Mount.CheckID, box.Options.VMIDs).
	contextCheck func(path string) (*box.FileID, error)
	// toolFolders is the Library's folders of programs (SetToolFolders), nil for
	// none. toolHolds is, per session, how to let go of the ones it has mounted.
	toolFolders ToolFolders
	toolHolds   map[string]func()
	// storeTools is the Library's tool store (SetStoreTools), nil for none.
	storeTools StoreTools
	// reconciled is set once Reconcile knows which sessions run (KeepsTool).
	reconciled bool
	// desk is the Desk folder (SetDesk): a spawn in it is prepared, and none
	// may be in its guides folder. Nil: neither applies.
	desk DeskPrep
	// deskPending is the uses of the spawns that hold a Desk reservation and are
	// not yet published (holdDesk). Guarded by mu; each entry is dropped once.
	deskPending []*deskUse

	// boxedRecorder persists a workspace as box-written before a boxed Wrap
	// starts a box in it. Nil = nothing is recorded (tests, hosts without
	// containment).
	// copyDir is the private copy the workspace is in ("" = none, an in-place spawn).
	boxedRecorder func(cwd, copyDir string) error

	// peekMu guards peekCache. It is SEPARATE from m.mu on purpose: PeekFor is
	// called from List after m.mu is released, and sharing the mutex would make
	// that ordering fragile.
	peekMu    sync.Mutex
	peekCache map[string]peekEntry

	// remoteMu guards the two caches, like peekMu its own: remoteTailOf's and
	// helperAsks'. A map in remoteHelpers is replaced, never changed.
	remoteMu      sync.Mutex
	remoteCache   map[string]remoteCached
	remoteHelpers map[string]map[string]helperSeen

	// usageMu guards usageWide, UsageFor's cache of the widened (multi-MB)
	// transcript read, one entry per session, dropped by peekForget. Separate
	// from m.mu for the same reason as peekMu.
	usageMu   sync.Mutex
	usageWide map[string]usageWideEntry

	// timelineMu guards timelines, the per-session incremental activity
	// parses (timeline_cache.go). Like peekMu it is separate from m.mu and
	// never taken while m.mu is held.
	timelineMu sync.Mutex
	timelines  map[string]*timelineState

	// procStart reads a pid's starttime for the registry's pid-reuse guard.
	// NewManager sets procStartOf; a nil value (struct-literal test managers)
	// disables the registry path, leaving the session unbound.
	procStart procStartFunc
}

// SetPaths records where transcripts live: the daemon home (host-tier sessions)
// and the data dir (boxed sessions, under boxstate/<box>). Optional — unset
// leaves UsageFor unable to locate transcripts, which it reports as "no usage".
func (m *Manager) SetPaths(home, stateDir string) {
	m.mu.Lock()
	m.home, m.stateDir = home, stateDir
	m.mu.Unlock()
}

// SetRepliesEnabled sets the instance-wide reply kill-switch (config
// replies_enabled). Call once at boot, before Reconcile and Spawn: both read it
// to decide whether a session may be replyable. Default (never called) is off.
func (m *Manager) SetRepliesEnabled(v bool) {
	m.mu.Lock()
	m.repliesOn = v
	m.mu.Unlock()
}

// SetBundles installs the config-bundle provider. Call once at boot.
func (m *Manager) SetBundles(b Bundles) {
	m.mu.Lock()
	m.bundles = b
	m.mu.Unlock()
}

// SetBroker installs the credential-broker hooks and registers the re-probe
// sink with them. Call once at boot, before Reconcile.
func (m *Manager) SetBroker(h BrokerHooks) {
	m.mu.Lock()
	m.broker = h
	m.mu.Unlock()
	if h != nil {
		h.SetBaseNotify(m.baseProbed) // outside m.mu: the broker takes its own lock
	}
}

// CostSource prices conversations by their Claude conversation id. The
// analytics service implements it; it is an interface so this package does not
// import analytics.
type CostSource interface {
	CostOf(sids []string) float64
}

// SetCostSource sets where List reads each session's cost. A nil interface, or
// a typed nil (a nil *Service stored in the interface, which compares non-nil
// and would panic on first use), means "no source".
func (m *Manager) SetCostSource(c CostSource) {
	if c != nil {
		if v := reflect.ValueOf(c); v.Kind() == reflect.Pointer && v.IsNil() {
			c = nil
		}
	}
	m.mu.Lock()
	m.costSrc = c
	m.mu.Unlock()
}

// SetStoreLocked installs the store's current-state probe. A listed session the
// broker saw refused for a locked store needs the operator only while this still
// says locked. Call once at boot.
func (m *Manager) SetStoreLocked(f func() bool) {
	m.mu.Lock()
	m.storeLocked = f
	m.mu.Unlock()
}

// baseProbed is the broker's re-probe sink: a watched base role was probed
// again after a successful mint. It updates the session, its sidecar entry and,
// for a session with named connections, the binding dir's aws.json (the legacy
// binding has none). The broker calls it with its lock released, possibly
// concurrently for two keys of one session, and possibly racing the session's
// removal: an unknown id or key is ignored.
func (m *Manager) baseProbed(id, key string, r awsprobe.Result) {
	m.mu.Lock()
	s := m.sessions[id]
	sc := m.sidecar
	brk := m.broker
	m.mu.Unlock()
	if s == nil || !slices.Contains(s.awsKeys(), key) {
		return
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.mu.Lock()
	if s.base == nil { // a record from before the probe: the very sessions that are watched
		s.base = map[string]awsprobe.Result{}
	}
	s.base[key] = r
	snap := maps.Clone(s.base)
	s.mu.Unlock()
	if sc != nil {
		sc.setBaseAccess(id, snap)
	}
	if brk != nil && len(s.AWSConns) > 0 {
		if err := brk.WriteAWSListing(s.Bindings(), snap); err != nil {
			log.Printf("session %s: aws base-role re-probe: rewriting aws.json: %v", id, err)
		}
	}
	log.Printf("session %s: aws base-role re-probe %q → %s", id, key, r.Normalize().State)
}

// SetEgress installs the egress-proxy hooks. Call once at boot, with SetBroker.
func (m *Manager) SetEgress(h EgressHooks) {
	m.mu.Lock()
	m.egress = h
	m.mu.Unlock()
}

// SetEgressAll makes egress mandatory for every boxed spawn, bound or not: an
// unbound box gets the same proxy env in open mode, and is refused when egress
// control is not running. Call once at boot, with SetEgress.
func (m *Manager) SetEgressAll(all bool) {
	m.mu.Lock()
	m.egressAll = all
	m.mu.Unlock()
}

// SetClone installs the clone-mode hooks. Call once at boot, with
// SetBoxes. Nil means clone mode is unavailable: clone profiles are refused.
func (m *Manager) SetClone(h CloneHooks) {
	m.mu.Lock()
	m.clone = h
	m.mu.Unlock()
}

// SetContextCheck installs the per-path check a spawn runs on every
// context_paths entry, the same one a profile save runs. Call once at boot.
// Nil means context_paths cannot be checked and such profiles are refused.
func (m *Manager) SetContextCheck(f func(path string) (*box.FileID, error)) {
	m.mu.Lock()
	m.contextCheck = f
	m.mu.Unlock()
}

// SetBoxedRecorder installs the hook Spawn calls with spec.Cwd right before a
// boxed Wrap. The record must be durable before the box can write anything: a
// workspace the host does not know a box wrote in is one the fs API would treat
// as host-owned. An error fails the spawn ("record boxed workspace: ...", a
// box.ErrUnboxableWorkspace as it is) and Wrap is not called. Call once at boot. Nil records nothing.
func (m *Manager) SetBoxedRecorder(f func(cwd, copyDir string) error) {
	m.mu.Lock()
	m.boxedRecorder = f
	m.mu.Unlock()
}

// SetBoxes installs the containment layer. Call once at boot, before Reconcile.
func (m *Manager) SetBoxes(b Boxes) {
	m.mu.Lock()
	m.boxes = b
	m.mu.Unlock()
}

// SetNoBoxNext installs the next step a boxed spawn is told when this instance
// has no box layer (from the boot's build error). Nil, or a func that returns
// "", means the generic doctor sentence.
func (m *Manager) SetNoBoxNext(f func() string) {
	m.mu.Lock()
	m.noBoxNext = f
	m.mu.Unlock()
}

// refusal is a spawn refusal whose text is the whole message. It reports
// box.ErrUnboxableWorkspace, so the UI shows it verbatim (writeSpawnErr), without
// that sentinel's "workspace cannot be contained" prefix, which misleads for a
// profile setting.
type refusal string

func (r refusal) Error() string { return string(r) }

func (r refusal) Unwrap() error { return box.ErrUnboxableWorkspace }

// profileRefusal is `profile "<name>": <reason>`.
func profileRefusal(agent, reason string) error {
	return refusal(fmt.Sprintf("profile %q: %s", agent, reason))
}

// causedRefusal is a refusal that keeps its cause in the chain, so a locked
// secret store under it still reads as one.
type causedRefusal struct {
	msg   string
	cause error
}

func (r causedRefusal) Error() string { return r.msg }

func (r causedRefusal) Unwrap() []error { return []error{box.ErrUnboxableWorkspace, r.cause} }

// hostBindRefusal is a Host spawn's refusal for a profile whose settings or
// bindings could not be resolved or checked: msg as is, as a refusal, never
// "containment unavailable", since the user chose Host (#360). A box spawn
// words the same failure as a containment one.
func hostBindRefusal(msg string, cause error) error {
	return causedRefusal{msg: msg, cause: cause}
}

// runtimeFor resolves the tier for a spawn. Without a tier-aware launcher or a
// box layer the answer is host — containment is never assumed, only granted,
// and never silently withdrawn from a request that named it: with no box layer,
// a spawn that asked for box (its own Runtime, else the profile's or instance's
// tier via TierRequester) is refused rather than quietly run uncontained. The
// refusal puts the safe fix first, then Host with its consequence; the fix text
// comes from the boot's build error through SetNoBoxNext.
func (m *Manager) runtimeFor(spec launcher.SpawnSpec) (string, error) {
	m.mu.Lock()
	boxes := m.boxes
	noBoxNext := m.noBoxNext
	m.mu.Unlock()
	if boxes == nil {
		asked := spec.Runtime
		if asked == "" {
			if tr, ok := m.launcher.(TierRequester); ok {
				if rt, err := tr.RequestedRuntime(spec); err == nil {
					asked = rt
				}
			}
		}
		if asked == config.RuntimeBox {
			next := ""
			if noBoxNext != nil {
				next = noBoxNext()
			}
			if next == "" {
				next = "CuliBox could not set up boxes when it started. Run `culibox doctor` to see why."
			}
			return "", fmt.Errorf("%w: boxes are not available: %s To run this session without a box, start it on Host (not contained).", box.ErrBoxUnavailable, next)
		}
		return config.RuntimeHost, nil
	}
	rr, ok := m.launcher.(RuntimeResolver)
	if !ok {
		return config.RuntimeHost, nil
	}
	rt, err := rr.RuntimeFor(spec)
	if err != nil || rt == "" {
		return config.RuntimeHost, nil
	}
	return rt, nil
}

// SetSidecarPath enables metadata persistence + restart reconcile by loading the
// sidecar at path (a missing file is an empty sidecar). Call once at boot before
// Reconcile/serving. Without it, sessions still run but are not recoverable.
func (m *Manager) SetSidecarPath(path string) error {
	sc, err := openSidecar(path)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.sidecar = sc
	m.mu.Unlock()
	return nil
}

// NewManager builds a registry. backend may be nil (ephemeral sessions).
// ringCap<=0 defaults 128 KiB; retention<=0 defaults 15m.
func NewManager(l launcher.Builder, backend Backend, ringCap int, retention time.Duration) *Manager {
	if ringCap <= 0 {
		ringCap = 128 * 1024
	}
	if retention <= 0 {
		retention = 15 * time.Minute
	}
	m := &Manager{
		sessions:    map[string]*Session{},
		launcher:    l,
		versions:    installedVersions{program: hostProgramOf(l), ask: launcher.AgentVersion},
		backend:     backend,
		counters:    map[string]int{},
		idMark:      map[string]int{},
		ringCap:     ringCap,
		retention:   retention,
		endedSettle: 60 * time.Second,
		procStart:   procStartOf,
		heldSem:     make(chan struct{}, reopenParallel),

		reattachIn:   reattachIn(),
		clientSettle: clientSettle,
		clientStable: clientStable,
		agentCheck:   agentCheck,
	}
	m.autoRet = m.newAutoReturner()
	return m
}

// build runs the launcher once and, when it can say them
// (launcher.NamedBuilder), the env and secret names that very run put in the
// env: the spawn_env row names those (#414 D6). A launcher that cannot say them
// has no names, so its spawns write no such row.
func (m *Manager) build(spec launcher.SpawnSpec) ([]string, []string, launcher.SpawnEnvNames, error) {
	if nb, ok := m.launcher.(launcher.NamedBuilder); ok {
		return nb.BuildNamed(spec)
	}
	argv, env, err := m.launcher.Build(spec)
	return argv, env, launcher.SpawnEnvNames{}, err
}

// Spawn builds the agent command and starts a session — under the persistence
// backend (abduco) if present, else a daemon-owned PTY directly. Every spawn,
// refused or started, logs one line saying how long each phase took (#411).
func (m *Manager) Spawn(spec launcher.SpawnSpec) (*Session, error) {
	return m.spawnResume(spec, resumePlan{})
}

// spawnResume is Spawn with a demand on the conversation it resumes.
func (m *Manager) spawnResume(spec launcher.SpawnSpec, plan resumePlan) (*Session, error) {
	st := newSpawnTimer(time.Now)
	st.setProfile(spec.Agent)
	s, err := m.spawn(spec, st, plan)
	log.Print(st.line(err))
	return s, err
}

// spawnRefusal is why the launcher refuses every start now, nil when it does
// not or cannot say.
func (m *Manager) spawnRefusal() error {
	if r, ok := m.launcher.(interface{ SpawnRefusal() error }); ok {
		return r.SpawnRefusal()
	}
	return nil
}

// spawn is Spawn's body; st times the phases it runs and learns the session id
// and the tier once they are known. plan is what it demands of spec.Resume.
func (m *Manager) spawn(spec launcher.SpawnSpec, st *spawnTimer, plan resumePlan) (*Session, error) {
	// Every start funnels through here (the API, Restart, a clone, a shell), so
	// this is where a launcher that cannot vouch for its profiles stops them all
	// before anything is prepared (#291).
	if err := m.spawnRefusal(); err != nil {
		return nil, err
	}
	if spec.ParentID != "" { // the seat too, when only the id was given: the parent can be replaced before the end of this
		m.mu.Lock()
		spec.ParentID, spec.ParentSeat = m.linkLocked(spec.ParentID, spec.ParentSeat)
		m.mu.Unlock()
	}
	// Decide the tier FIRST and make it authoritative on the spec, so the
	// launcher composes for the tier the session will actually run on. Deciding
	// it in two places let a host-tier session be built with boxed semantics
	// (curated env, no login wrap) whenever containment was unavailable.
	// asked is the tier the spawn itself named. A clone profile reaches the host
	// only when the user picked Host explicitly, never because it resolved there.
	asked := spec.Runtime
	runtime, err := m.runtimeFor(spec)
	if err != nil {
		return nil, err
	}
	if plan.demands() && asked != "" && runtime != asked {
		// A person picked a conversation of the other tier: never the one for the other.
		if asked == config.RuntimeBox {
			return nil, fmt.Errorf("%w: this conversation ran in a box, and no box can be used now, so it was not started", box.ErrBoxUnavailable)
		}
		return nil, ErrResumeChanged
	}
	spec.Runtime = runtime
	st.setRuntime(runtime)
	// The first look at what the start can reach, before anything below reads the
	// project. asGiven is spec for the second one: the start adds to its own.
	asGiven := spec
	launch, err := m.startFacts(asGiven, plan)
	if err != nil {
		return nil, err
	}

	// The host is closed to a profile only by its box_only lock, by any route: a
	// per-spawn "host", a host-tier profile, or an instance with no box layer.
	// ErrUnboxableWorkspace so the UI shows the reason (writeSpawnErr) rather
	// than "could not start session". The bindings reach a host run through the
	// broker as its default credentials, a guardrail and not a limit (#360);
	// everything else a box setup carries (context paths, box-only settings) is
	// DROPPED on the host. Both only with the user's say-so, and a spawn without
	// it is refused with the list. For the bindings, a project saved as Host is
	// that say-so; for one saved as Box, and always for the drops, it is the
	// caller's HostDropsAck. Gate order: lock, the spawn's own box-only option,
	// then the guardrail and drops.
	var hostDropped, hostGuard []string
	var ackKeeps, ackDrops []string // what was agreed to: audited (#427) once every refusal is behind us
	var ackSaved bool               // the start relies on the project being saved as Host
	var hostKinds []string          // Session.hostAckKinds
	if runtime != config.RuntimeBox {
		if hr, ok := m.launcher.(HostBlockResolver); ok {
			reason, err := hr.HostBlockFor(spec.Agent)
			if err != nil {
				return nil, err
			}
			if reason != "" {
				return nil, profileRefusal(spec.Agent, reason)
			}
		}
		// A box-only option the spawn's own overrides turn on (the critical-rm
		// skip) has no meaning, and no safe form, on the host: refused, not
		// dropped, and the ack does not lift it.
		if br, ok := m.launcher.(BoxOnlyOptionResolver); ok {
			reason, err := br.BoxOnlyOptionFor(spec)
			if err != nil {
				return nil, err
			}
			if reason != "" {
				return nil, profileRefusal(spec.Agent, reason)
			}
		}
		if dr, ok := m.launcher.(HostDropsResolver); ok {
			drops, err := dr.HostDropsFor(spec.Agent)
			if err != nil {
				return nil, err
			}
			guard, err := dr.HostGuardrailFor(spec.Agent)
			if err != nil {
				return nil, err
			}
			// Read after the guard: a save between the two reads then cannot
			// pair an earlier "saved as Host" with credentials a Box save added.
			saved := m.savedAsHost(spec.Agent)
			if (len(drops) > 0 || (len(guard) > 0 && !saved)) && !spec.HostDropsAck {
				// Not known, the project is not said to be saved as anything, and the
				// refusal names the file.
				if ur, ok := m.launcher.(UnreadProfilesResolver); ok && ur.SavedTierUnknown(spec.Agent) {
					return nil, m.unknownSavedRefusal(m.unknownSaved(spec.Agent))
				}
				return nil, hostAckRefusal(spec.Agent, guard, drops)
			}
			if !saved && addsKinds(guard, plan.Acked) {
				return nil, hostKindsRefusal(spec.Agent)
			}
			hostDropped, hostGuard = drops, guard
			// The save covers the credentials, never a drop: a run that drops
			// something was agreed to at its start.
			ackSaved = saved && len(guard) > 0 && len(drops) == 0
			ackDrops = slices.Clone(drops)
			for _, g := range guard {
				ackKeeps = append(ackKeeps, strings.TrimSuffix(g, " binding"))
			}
			hostKinds = append([]string{}, ackKeeps...) // none is a list too, not "not known"
			if plan.Acked != nil {
				// A carried acknowledgement covers no more than it did, whatever
				// the saved tier lets this start have.
				hostKinds = slices.DeleteFunc(hostKinds, func(k string) bool { return !slices.Contains(plan.Acked, k) })
			}
		}
	}
	// A launcher that lists drops decides here what the host run lacks, so the
	// context resolver below runs for a box only: a host run reads no context
	// path. The bindings are resolved for every tier: a host run whose launcher
	// listed them as its guardrail gets them through the broker (hostBound), and
	// a launcher that cannot list them keeps the refusals below, which stop a
	// bound profile on the host. The egress policy is a box's alone.
	_, listsDrops := m.launcher.(HostDropsResolver)
	resolveCtx := runtime == config.RuntimeBox || !listsDrops
	hostBound := runtime != config.RuntimeBox && len(hostGuard) > 0

	// Resolve the agent binary once, up front: it gates claude-only features
	// (usage, replies) and feeds the boxed config bundle below. Best-effort —
	// an unresolvable bin just means no usage, no replies and no bundle.
	bin := ""
	if br, ok := m.launcher.(BinResolver); ok {
		if b, err := br.BinFor(spec); err == nil {
			bin = b
		}
	}
	// A demand nobody could check is not met: a program that is not known to
	// resume and to keep a transcript, or no id.
	if plan.Must && !(resumesConversation(bin) && keepsTranscript(bin)) {
		return nil, resumeGone(spec, "", "its program does not resume a conversation by id")
	}
	if plan.Must && resumeFor(bin, spec.Resume) == "" {
		return nil, resumeGone(spec, "", "bad id")
	}

	// The account is resolved before anything is prepared or started, so a
	// refused one (unknown, codex, a profile carrying its own auth) costs
	// nothing. Without a resolver every session is the default account.
	acct := account.DefaultResolved("")
	if ar, ok := m.launcher.(AccountForResolver); ok {
		r, err := ar.AccountFor(spec)
		if err != nil {
			return nil, err
		}
		acct = r
	}
	// A login session (#384) exists only to sign an account in: it runs in that
	// account's own empty login folder and nowhere else, so a login can never
	// start in, or read, a work folder. Checked before anything is prepared or
	// started. A login on the default account or in a box is left to Build's own
	// refusals. The cause of a failure goes to the log, never into the error the
	// browser shows (it would carry a path).
	if spec.Login && !acct.IsDefault && runtime != config.RuntimeBox {
		lr, ok := m.launcher.(LoginDirResolver)
		if !ok {
			log.Printf("session: login for account %q refused: the launcher has no login folder", acct.Name)
			return nil, fmt.Errorf("%w: account %q's login folder cannot be made ready; the reason is in CuliBox's log", launcher.ErrAccountConflict, acct.Name)
		}
		dir, err := lr.LoginDir(acct.Name)
		if err != nil {
			log.Printf("session: login for account %q refused: %v", acct.Name, err)
			return nil, fmt.Errorf("%w: account %q's login folder cannot be made ready; the reason is in CuliBox's log", launcher.ErrAccountConflict, acct.Name)
		}
		if spec.Cwd != "" && filepath.Clean(spec.Cwd) != filepath.Clean(dir) {
			return nil, fmt.Errorf("%w: a login session runs only in account %q's own folder", launcher.ErrAccountConflict, acct.Name)
		}
		spec.Cwd = dir
	}
	acctName, cfgDir := "", ""
	if !acct.IsDefault {
		acctName = acct.Name
		if runtime != config.RuntimeBox {
			cfgDir = acct.ConfigDir
		}
	}
	// chatDir is the config folder a Host start reads its chats in, "" while the
	// project's own env can still name another.
	chatDir := cfgDir
	if cr, ok := m.launcher.(ConfigDirResolver); ok && acct.IsDefault && runtime != config.RuntimeBox && spec.Resume != "" {
		chatDir = cr.ConfigDirFor(spec)
	}
	// One conversation, one agent: claimed before its chat is moved and before
	// anything is prepared, and held until the session that is on it is published
	// or this start fails. A new conversation claims nothing.
	var held *claim
	if spec.Resume != "" {
		held, err = m.claimConversation(m.placesOf(runtime, spec.Cwd, acctName, spec.Agent), spec.Resume, chatDir)
		if err != nil {
			return nil, err
		}
		defer held.release()
		if plan.From != "" && !held.at(plan.From) {
			return nil, resumeGone(spec, "", "the project keeps its conversations in another place now")
		}
	}
	if acct.IsDefault && runtime != config.RuntimeBox {
		// Here, not in Restart: the account is only sure once it is resolved.
		if err := m.moveChatFirst(spec.Resume, held, plan.Must); err != nil {
			return nil, err
		}
	}
	if plan.Must && runtime != config.RuntimeBox {
		// The cheap look, before anything is prepared, where the folder is known by
		// now. The one after the last build decides: it has the agent's own env.
		// Absolute, as the checks below make it: the agent's folder is named after it.
		if cwd, err := filepath.Abs(spec.Cwd); err == nil && chatDir != "" {
			if cause := hostChatGone(chatDir, spec.Resume, cwdFormsOf(cwd)); cause != "" {
				return nil, resumeGone(spec, chatDir, cause)
			}
		}
	}

	// An AWS binding runs only through the broker: in a box, or on the host
	// when the caller confirmed the guardrail (hostBound). Where a launcher could
	// not list the guardrail, the refusal below stops a bound host spawn before
	// anything is prepared, built or issued, and no token is minted for a spawn
	// that is refused. A GitHub binding is the same: bound means "has any
	// binding".
	var binding *config.AWSBinding
	var ghBinding *config.GitHubBinding
	var awsConns []config.AWSConnection
	var tokens, pats []config.StaticToken
	var egressAllow []string
	var egressOpen bool
	if r, ok := m.launcher.(AWSResolver); ok {
		binding = r.AWSFor(spec.Agent)
	}
	if r, ok := m.launcher.(GitHubResolver); ok {
		ghBinding = r.GitHubFor(spec.Agent)
	}
	if r, ok := m.launcher.(AWSConnResolver); ok {
		var err error
		awsConns, err = r.AWSConnectionsFor(spec.Agent)
		if err != nil {
			if runtime != config.RuntimeBox {
				return nil, hostBindRefusal(err.Error(), err) // it names the profile
			}
			// ErrBoxUnavailable so the UI shows which profile and why.
			return nil, fmt.Errorf("%w: %w", box.ErrBoxUnavailable, err)
		}
	}
	if r, ok := m.launcher.(TokenResolver); ok {
		var err error
		tokens, pats, err = r.TokensFor(spec.Agent)
		if err != nil {
			if runtime != config.RuntimeBox {
				return nil, hostBindRefusal(err.Error(), err) // it names the profile
			}
			// ErrBoxUnavailable so the UI shows which profile and why.
			return nil, fmt.Errorf("%w: %w", box.ErrBoxUnavailable, err)
		}
	}
	// The bindings above were read after the gate, and the project can have been
	// saved in between: what is about to be handed over is checked once more. The
	// consent is for what the gate saw (hostGuard), whatever the project has by
	// now: a save that also removed the credentials must not lift the check.
	if dr, ok := m.launcher.(HostDropsResolver); ok && runtime != config.RuntimeBox {
		guard, err := dr.HostGuardrailFor(spec.Agent)
		if err != nil {
			return nil, err
		}
		saved := m.savedAsHost(spec.Agent)
		added := slices.ContainsFunc(guard, func(g string) bool { return !slices.Contains(hostGuard, g) })
		if len(hostGuard) > 0 && !saved && !spec.HostDropsAck {
			return nil, hostAckRefusal(spec.Agent, hostGuard, hostDropped)
		}
		if !saved && addsKinds(hostGuard, plan.Acked) {
			return nil, hostKindsRefusal(spec.Agent)
		}
		if added {
			return nil, hostAckRefusal(spec.Agent, guard, hostDropped)
		}
		// Only a start that had its own acknowledgement stops relying on the
		// save: one that relied on it was refused above.
		ackSaved = ackSaved && (saved || !spec.HostDropsAck)
	}
	// Egress control is a box's: a host process has the host's network, and
	// its policy must not split the binding hash a host session's files carry.
	if r, ok := m.launcher.(EgressResolver); ok && runtime == config.RuntimeBox {
		egressAllow, egressOpen = r.EgressFor(spec.Agent)
	}
	// host_own_login (#375): a Host run takes GitHub and/or AWS from this
	// machine's own login. The kind leaves the bindings here, before the guard
	// and the broker see them. A Box run ignores the field.
	own, err := launcher.NormalizeHostOwnLogin(spec.HostOwnLogin)
	if err != nil {
		return nil, profileRefusal(spec.Agent, err.Error())
	}
	if runtime == config.RuntimeBox {
		own = nil
	}
	// D8 (#414): a Host start that sent no host_own_login gets GitHub from this
	// machine's login when the profile binds GitHub and the machine has one. A
	// defaulted kind is a bound one, so the check below never refuses it, and
	// it is audited (fail-closed) like a picked one.
	defaulted := false
	if spec.HostOwnLoginDefault && runtime != config.RuntimeBox && len(own) == 0 {
		own = defaultOwnLogin(boundOwnLoginKinds(binding, awsConns, ghBinding, pats), m.ownLogins())
		defaulted = len(own) > 0
	}
	ownActor := spec.Actor
	if ownActor == "" {
		ownActor = "web"
	}
	// The host_own_login row names who chose the machine login; spawn_env names
	// who asked for this start. They differ only on a Restart.
	ownLoginActor := spec.OwnLoginActor
	if ownLoginActor == "" {
		ownLoginActor = ownActor
	}
	if len(own) > 0 {
		bound := boundOwnLoginKinds(binding, awsConns, ghBinding, pats)
		var missing []string
		for _, k := range own {
			if !slices.Contains(bound, k) {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
			return nil, profileRefusal(spec.Agent, "host_own_login names "+strings.Join(missing, " and ")+", which this profile does not bind")
		}
		if slices.Contains(own, launcher.OwnLoginGitHub) {
			ghBinding, pats = nil, nil
		}
		if slices.Contains(own, launcher.OwnLoginAWS) {
			binding, awsConns = nil, nil
		}
	}
	bs := config.Bindings{AWS: binding, AWSConns: awsConns, GitHub: ghBinding, Tokens: tokens, PATs: pats,
		EgressAllow: egressAllow, EgressOpen: egressOpen}
	if !bs.Any() {
		// No binding: the box is open already, so the policy has no effect and
		// must not split the box key or the binding hash.
		egressAllow, egressOpen = nil, false
		bs.EgressAllow, bs.EgressOpen = nil, false
	}
	m.mu.Lock()
	brk := m.broker
	eg := m.egress
	egressAll := m.egressAll
	m.mu.Unlock()
	needEgress := runtime == config.RuntimeBox && (bs.Any() || egressAll)
	if bs.Any() {
		kind := bindingKind(bs)
		if runtime != config.RuntimeBox && !hostBound {
			// ErrUnboxableWorkspace so the UI shows the refusal (writeSpawnErr).
			return nil, profileRefusal(spec.Agent, "has "+kind+", so it can only run in a box, never on the host tier")
		}
		if brk == nil {
			return nil, fmt.Errorf("profile %q has %s but the credential broker is not running", spec.Agent, kind)
		}
		if runtime == config.RuntimeBox && eg == nil {
			// ErrBoxUnavailable: a containment refusal the UI shows verbatim.
			return nil, box.WithNext(fmt.Errorf("%w: profile %q has %s but egress control is not running, so it cannot spawn",
				box.ErrBoxUnavailable, spec.Agent, kind), box.NextRestartServe)
		}
	} else if needEgress && eg == nil {
		// Fail closed before Prepare: a box with no proxy in front of it would
		// have the open network the egress control exists to close.
		return nil, box.WithNext(fmt.Errorf("%w: egress control is not running, so no box can start", box.ErrBoxUnavailable), box.NextRestartServe)
	}

	// A clone profile runs only in a box, only in its own clone. Refused before
	// anything is prepared, built or created: the host tier would run the agent
	// (and its tools) inside a tree a box can rewrite, and a spawn anywhere but
	// the clone root would mount a subdirectory and leave the .git and the share
	// mountpoints out (spec §6.1). The reverse also holds (§6.4): a host-tier
	// spawn inside any clone is refused, because the clone is the box's.
	var cl *config.Clone
	m.mu.Lock()
	ch := m.clone
	m.mu.Unlock()
	if r, ok := m.launcher.(CloneResolver); ok {
		c, err := r.CloneFor(spec.Agent)
		if err != nil {
			if runtime != config.RuntimeBox {
				return nil, hostBindRefusal(fmt.Sprintf("profile %q: %v", spec.Agent, err), err)
			}
			// ErrBoxUnavailable so the UI shows which profile and why.
			return nil, fmt.Errorf("%w: profile %q: %w", box.ErrBoxUnavailable, spec.Agent, err)
		}
		cl = c
	}
	// The per-spawn choice (spec.Clone) overrides the profile. false: the spawn
	// treats the profile as if clone_of, clone_share and clone_no_auto_return were
	// absent, so cl stays nil for every use below (the clone dir and its mounts,
	// the clone-gated GH_REPO and push rewrite, the guidance, the session's
	// CloneOf); bindings, egress, context paths and the account are untouched.
	// true: the profile must have a setup. nil: the profile decides, as before.
	if spec.Clone != nil {
		if !*spec.Clone {
			// Dropping the clone must not be the way a clone profile reaches the
			// host: the refusal below is skipped once cl is nil, so repeat it here
			// for a host tier the spawn did not ask for. Restart passes the
			// recorded runtime, so an in-place host session restarts fine.
			if cl != nil && runtime != config.RuntimeBox && asked != config.RuntimeHost {
				return nil, fmt.Errorf("%w: profile %q is a clone-mode profile, so it can only run in a box, never on the host tier",
					box.ErrUnboxableWorkspace, spec.Agent)
			}
			cl = nil
		} else if cl == nil {
			// ErrUnboxableWorkspace so the UI shows the refusal (writeSpawnErr).
			return nil, profileRefusal(spec.Agent, "this profile has no clone setup")
		}
	}
	// context_paths are read-only mounts of host paths, which only a box has:
	// a host session reads any path already. The paths are re-validated purely
	// on every spawn (a hand-edited profiles.json), the disk check runs below.
	var ctxPaths []string
	var lockedFiles []string // what the box layer locked on the host (macOS), set after Wrap
	if r, ok := m.launcher.(ContextResolver); ok && resolveCtx {
		p, err := r.ContextPathsFor(spec.Agent)
		if err != nil {
			if runtime != config.RuntimeBox {
				return nil, hostBindRefusal(fmt.Sprintf("profile %q: %v", spec.Agent, err), err)
			}
			return nil, fmt.Errorf("%w: profile %q: %w", box.ErrBoxUnavailable, spec.Agent, err)
		}
		ctxPaths = p
	}
	var importsOff bool
	if r, ok := m.launcher.(ImportsResolver); ok {
		importsOff = r.ImportsOffFor(spec.Agent)
	}
	if len(ctxPaths) > 0 && runtime != config.RuntimeBox {
		// ErrUnboxableWorkspace so the UI shows the refusal (writeSpawnErr).
		return nil, fmt.Errorf("%w: profile %q: %w", box.ErrUnboxableWorkspace, spec.Agent, config.ErrContextNeedsBox)
	}
	// Both checks compare an absolute path: a relative cwd never compares as
	// under an absolute clone dir, yet the process resolves it against the
	// daemon's own cwd. Fail closed when it cannot be made absolute.
	absCwd, absErr := filepath.Abs(spec.Cwd)
	// Everything below (the box, the boxed record, the process, the saved session)
	// uses the path these checks saw. filepath.Abs cleans `..` lexically against
	// the logical cwd; the kernel would resolve a raw `..` from the PHYSICAL cwd,
	// so through a symlinked directory (macOS /tmp and /var, a symlinked home) the
	// raw spelling names another directory (#313). "" stays "": the daemon's own
	// cwd is not a workspace to record.
	if spec.Cwd != "" && absErr == nil {
		spec.Cwd = absCwd
	}
	// Desk (#397). No workspace, of any profile or tier, may be Desk's guides
	// folder or inside it: CuliBox replaces it on every sync. Whether the spawn is
	// in Desk's own folder, and what Desk then does, is decided below, once the
	// tier and any clone are known. Both are decided by file identity (deskFolder),
	// so another spelling of a folder (case on macOS, a link) is the same folder.
	m.mu.Lock()
	dk := m.desk
	m.mu.Unlock()
	// deskCwd is the folder the Desk checks below judge (#404). For a boxed spawn
	// it is the folder its box mounts, resolved once here (boxMountOf): Wrap is
	// told it (BoxKey.Resolved) and refuses when its own resolution differs, so a
	// link on the path changed in between cannot have the box mount a folder
	// these checks did not judge. A Host spawn starts at spec.Cwd as spelled, and
	// is judged on it. spec.Cwd itself (shown, saved) does not change.
	deskCwd, boxMount := spec.Cwd, ""
	if dk != nil && runtime == config.RuntimeBox && spec.Cwd != "" && absErr == nil {
		boxMount = boxMountOf(spec.Cwd)
		deskCwd = boxMount
	}
	atDesk, inGuides := deskFolder(dk, deskCwd)
	if inGuides {
		return nil, desk.GuidesWorkspaceError(spec.Cwd)
	}
	switch {
	case cl != nil:
		if runtime != config.RuntimeBox {
			// ErrUnboxableWorkspace so the UI shows the refusal (writeSpawnErr).
			return nil, fmt.Errorf("%w: profile %q is a clone-mode profile, so it can only run in a box, never on the host tier",
				box.ErrUnboxableWorkspace, spec.Agent)
		}
		if ch == nil {
			return nil, fmt.Errorf("%w: clone mode is not available on this instance", box.ErrBoxUnavailable)
		}
		if absErr != nil || absCwd != cl.Dir {
			return nil, fmt.Errorf("%w: profile %q runs only in its clone %s, not %s", box.ErrUnboxableWorkspace, spec.Agent, cl.Dir, spec.Cwd)
		}
	case runtime != config.RuntimeBox && ch != nil:
		if absErr != nil {
			return nil, fmt.Errorf("%w: cannot resolve working directory %q: %v%s", box.ErrBoxOwned, spec.Cwd, absErr, spawnBoxOwnedHint)
		}
		if reason, owned := ch.BoxOwned(absCwd); owned {
			return nil, fmt.Errorf("%w: %s%s", box.ErrBoxOwned, reason, spawnBoxOwnedHint)
		}
	}
	// A git work tree never boxes in place (#371): it boxes as a private copy.
	// Refused here, before Prepare starts the box VM; Wrap refuses it too, from
	// its own resolution of the path. A path that does not resolve is left to
	// Wrap, which words that refusal.
	//
	// copyDir: the folder (as resolved here) is at or under a known private copy,
	// a clone directory: the quick shell beside a clone session, and its restart,
	// run there with no clone setup of their own. The refusal does not apply, and
	// Wrap is given the directory (BoxKey.CopyDir) to confirm against its own
	// resolution; the guards still apply. CopyDirOf is asked only once a folder is
	// refused, so a spawn in a folder that is not git never consults it.
	copyDir := ""
	if cl == nil && runtime == config.RuntimeBox && spec.Cwd != "" && absErr == nil {
		if real, err := filepath.EvalSymlinks(absCwd); err == nil {
			if nerr := box.NeedsCopy(real); nerr != nil {
				if ch != nil {
					copyDir, _ = ch.CopyDirOf(real)
				}
				if copyDir == "" {
					return nil, nerr
				}
			}
		}
	}

	// checkContext refuses a context path that is unsafe now: deleted, swapped
	// for a symlink or made unsafe since the profile was saved, or overlapping
	// the workspace (already mounted, and a read-only mount over part of a
	// writable one would shadow it). The message names the path, so it never
	// surfaces as a docker bind error. It runs before Prepare (cheap refusal,
	// before the box VM starts) and again right before Wrap, to narrow the window
	// between the check and the mount.
	checkContext := func() ([]*box.FileID, error) { return nil, nil }
	if len(ctxPaths) > 0 {
		m.mu.Lock()
		check := m.contextCheck
		m.mu.Unlock()
		if check == nil {
			return nil, fmt.Errorf("%w: profile %q has context_paths but they cannot be checked on this host", box.ErrBoxUnavailable, spec.Agent)
		}
		if absErr != nil {
			return nil, fmt.Errorf("%w: profile %q: cannot resolve working directory %q: %v", box.ErrBoxUnavailable, spec.Agent, spec.Cwd, absErr)
		}
		ws := absCwd // in clone mode this is the clone dir (enforced above)
		if real, err := filepath.EvalSymlinks(ws); err == nil {
			ws = real
		}
		checkContext = func() ([]*box.FileID, error) {
			ids := make([]*box.FileID, 0, len(ctxPaths))
			for _, p := range ctxPaths {
				id, err := check(p)
				if err != nil {
					return nil, fmt.Errorf("%w: profile %q: %w", box.ErrBoxUnavailable, spec.Agent, err)
				}
				if box.Overlaps(p, ws) {
					return nil, fmt.Errorf("%w: profile %q: context_paths %s overlaps the session workspace %s; the workspace is already mounted",
						box.ErrBoxUnavailable, spec.Agent, p, spec.Cwd)
				}
				ids = append(ids, id)
			}
			return ids, nil
		}
		if _, err := checkContext(); err != nil {
			return nil, err
		}
	}
	// The project's tools and folders of programs (toolpath.go), whatever the
	// agent: a shell that went without them would get another box. Checked like the
	// context paths, but one that does not pass is left out, not a refusal.
	var tools toolSpawn
	if runtime == config.RuntimeBox {
		if tools, err = m.toolsFor(spec.Agent, absCwd, ctxPaths); err != nil {
			return nil, err
		}
		// Until this returns nobody removes a tool version of it. By then the
		// session's record names them, or no box has them.
		defer tools.letGo()
	}

	// After every cheap refusal and before the box VM starts. Desk's mounts
	// (guides/ and the marker, read-only) join the box's below, and its guides and
	// placeholders are brought up to date, in two cases:
	//   - the spawn is in Desk's own folder and goes through Desk (gatesDesk: the
	//     Desk profile, or a Desk desk.json records). Desk must be CuliBox's
	//     (desk.ErrNotReady otherwise); a Host spawn is prepared too and has no
	//     mounts to take. Before any Desk is recorded a folder at the default path
	//     is the user's own, and another profile spawns there as in any folder.
	//   - a box's in-place workspace holds Desk's folder (a user-picked Desk path
	//     inside it): the box would show guides/ and the marker writable, so when
	//     Desk is CuliBox's they are mounted read-only there too. A Desk that is not
	//     CuliBox's is nothing to protect (the spawn goes on as any); a guides
	//     folder that cannot be made fails the spawn, as in Desk's folder.
	// Neither is for a clone or private-copy spawn: its workspace is the copy.
	//
	// The mounts must land where the box shows the workspace, or guides/ and the
	// marker stay writable through it. In Desk's folder the workspace becomes
	// Desk's own path (the folder is the same by identity; the user's spelling may
	// be a case variant or an alias), which is where Desk names its mounts. In a
	// workspace that holds Desk, each mount is placed below the workspace's own
	// spelling (mountsInWorkspace). box.Wrap refuses an identity-checked mount
	// inside the workspace that the workspace mount would not cover.
	var deskMounts []box.Mount
	var startNotice string
	deskGate := false
	// A Host spawn that took a Desk hold with the Host role: git in it never
	// walks above Desk (withGitCeiling). gitCeiling is the value, worked out
	// before the hold is taken so a path git cannot use refuses the start with
	// nothing to release.
	hostInDesk := false
	gitCeiling := ""
	// The Desk reservation (#404), held until the new session is published or the
	// spawn fails, so a spawn of the other tier on an overlapping folder started
	// meanwhile refuses.
	releaseDesk := func() {}
	defer func() { releaseDesk() }()
	if dk != nil && cl == nil && copyDir == "" {
		gate := atDesk && gatesDesk(dk, spec.Agent)
		deskGate = gate
		holds := !gate && runtime == config.RuntimeBox && deskHolds(dk, deskCwd)
		if gate || holds {
			p, err := prepareDesk(dk, spec.Agent)
			switch {
			case err == nil && gate && p.Git != "":
				// Desk never makes a .git or the files of a git directory: a
				// boxed agent may have, and git on the host would follow its
				// config. On either tier, as a box start is refused for a git
				// folder anyway and points at Host.
				return nil, desk.GitInDeskError(dk.Path(), p.Git)
			case err == nil:
				// After the .git refusal: a boxed and a Host session never use
				// Desk's folder at once.
				role := deskRoleBox
				if runtime != config.RuntimeBox {
					role = deskRoleHost
					if gitCeiling, err = gitCeilingOf(dk.Path()); err != nil {
						return nil, err
					}
				}
				rel, herr := m.takeDeskHold(dk, deskUse{role: role, whole: role == deskRoleBox, path: deskCwd})
				if herr != nil {
					return nil, herr
				}
				releaseDesk = rel
				hostInDesk = role == deskRoleHost
				deskMounts, startNotice = p.Mounts, p.Notice
				if gate {
					spec.Cwd = dk.Path()
					absCwd = spec.Cwd
					if boxMount != "" {
						// Desk's own path is what the box mounts now. The hold
						// is for the whole of Desk, whatever the spelling.
						boxMount = boxMountOf(spec.Cwd)
					}
				} else {
					deskMounts = mountsInWorkspace(deskCwd, deskMounts)
				}
			case holds && errors.Is(err, desk.ErrNotReady):
				// Desk is not CuliBox's (nothing to mount), but the box still can
				// write the folder a Host Desk session may be using.
				rel, herr := m.takeDeskHold(dk, deskUse{role: deskRoleBox, whole: true, path: deskCwd})
				if herr != nil {
					return nil, herr
				}
				releaseDesk = rel
			default:
				return nil, err
			}
		} else if runtime != config.RuntimeBox && deskInside(dk, spec.Cwd) {
			// A Host session in a folder inside Desk: git there walks up to Desk's
			// .git, so the same refusal and hold as in Desk itself. Desk is not
			// prepared (the folder is not Desk's, and its mounts are the box's).
			if gf, ge, gerr := desk.GitFolder(dk.Path(), spec.Cwd, foldCase); gerr != nil {
				return nil, gerr
			} else if gf != "" {
				return nil, desk.GitInDeskError(gf, ge)
			}
			var cerr error
			if gitCeiling, cerr = gitCeilingOf(dk.Path()); cerr != nil {
				return nil, cerr
			}
			rel, herr := m.takeDeskHold(dk, deskUse{role: deskRoleHost, path: spec.Cwd})
			if herr != nil {
				return nil, herr
			}
			releaseDesk = rel
			hostInDesk = true
		} else if runtime == config.RuntimeBox && deskInside(dk, deskCwd) {
			// A boxed session in a folder inside Desk can write what git run by a
			// Host session in that folder, or below it, walks up through. Desk is
			// not prepared and no mount is taken (the folder cannot reach guides/ or
			// the marker; guides/ itself is refused above): only the hold, against
			// the Host sessions that folder covers.
			rel, herr := m.takeDeskHold(dk, deskUse{role: deskRoleBox, path: deskCwd})
			if herr != nil {
				return nil, herr
			}
			releaseDesk = rel
		} else if runtime == config.RuntimeBox {
			// A boxed session outside Desk can still change any name in its
			// folder, so a Host Desk session whose path is resolved through that
			// folder (a link there, or a chain through one, that ends back in
			// Desk) would follow where the box points it. The Host side's claim
			// refuses such a box when it runs first; this holds the other order and
			// a Host spawn in flight. Only Host Desk sessions are compared, each by
			// the walk of its path, so a box off every such walk is not held.
			rel, herr := m.takeDeskHold(dk, deskUse{role: deskRoleBox, path: deskCwd})
			if herr != nil {
				return nil, herr
			}
			releaseDesk = rel
		}
	} else if dk != nil {
		// A clone or private-copy session: the folder its box mounts writable is
		// spec.Cwd (a clone's is its clone directory). It makes the use of Desk
		// that deskUseOf reads for a live session of that folder, so a box use
		// (inside Desk, or in a folder that holds it) and a Host session on an
		// overlapping folder never run at once. Nothing is prepared and nothing is
		// mounted: the copy is not Desk, and guides/ is refused above.
		u := deskUseOf(dk, runtime, spec.Agent, deskCwd)
		if u.role != deskRoleBox && runtime == config.RuntimeBox {
			// Outside Desk: held against the Host Desk sessions whose path is
			// resolved through its folder, as for a boxed session above.
			u = deskUse{role: deskRoleBox, path: deskCwd}
		}
		if u.role == deskRoleBox {
			rel, herr := m.takeDeskHold(dk, u)
			if herr != nil {
				return nil, herr
			}
			releaseDesk = rel
		}
	}

	// A host session on a linked account that inherits the personal config
	// reaches that config's project memory through a link the launcher makes
	// (#459). A failure is logged and never stops the spawn: the session runs,
	// only without the shared memory. Not under m.mu.
	if runtime != config.RuntimeBox && !spec.Login && !acct.IsDefault && acct.InheritPersonal && spec.Cwd != "" {
		if pl, ok := m.launcher.(ProjectMemoryLinker); ok {
			if err := pl.LinkProjectMemory(acct.Name, spec.Cwd); err != nil {
				log.Printf("session: project memory of account %q not linked: %v", acct.Name, err)
			}
		}
	}

	if runtime == config.RuntimeBox {
		m.mu.Lock()
		boxes := m.boxes
		m.mu.Unlock()
		// Before the bundle: its MCP probe runs a container, which on macOS
		// needs the box VM up. An ErrBoxUnavailable reaches the user as-is.
		stop := st.mark("box-prepare")
		err := boxes.Prepare(context.Background())
		stop()
		if err != nil {
			return nil, err
		}
		// A folder that is closed (a write window, or credentials one left) refuses the
		// spawn at Wrap. Making or refreshing the copy for that takes minutes and moves
		// the project's code under whoever holds it.
		if hc, ok := boxes.(HoldChecker); ok && cl != nil {
			if err := hc.FolderHeld(context.Background(), cl.Dir, hasElevate(binding, awsConns)); err != nil {
				return nil, err
			}
		}
	}

	// boxAcct is the name the box and the clone's memory are keyed with, and
	// boxProfile the profile whose folders the box is made with.
	boxAcct, boxProfile := acctName, spec.Agent
	if runtime == config.RuntimeBox && (acct.IsDefault || plan.Must) {
		m.mu.Lock()
		boxes, bundled := m.boxes, m.bundles != nil && acct.InheritPersonal
		m.mu.Unlock()
		key := oldBoxKey(bs, cl, ctxPaths, importsOff && bundled)
		key.Tools = tools.key()
		ownBox := hasElevate(binding, awsConns)
		if acct.IsDefault {
			boxAcct, boxProfile = m.stateAccountFor(boxes, spec, key, bin, ownBox)
		}
		if plan.Must {
			// The cheap look, before a copy or a box is made. The one after Wrap
			// decides: it knows what the box mounts.
			key.Account = boxAcct
			if dir, cause := m.chatGoneEarly(boxes, spec.Cwd, spec.Resume, boxProfile, key, ownBox, m.takesLibraryPicks(spec.Agent, bin)); cause != "" {
				return nil, resumeGone(spec, dir, cause)
			}
		}
	}

	// The clone is made (or verified) on the host only after every cheap
	// refusal above, and before the box exists: Wrap's mounts are fixed at
	// container start. Creating a repo copy can take minutes; the error is
	// returned as is because it already carries its own remedy.
	var cloneMounts *box.CloneMounts
	var cloneInfo *CloneInfo
	var cloneGH string // "owner/repo" of the clone's origin when the binding covers it
	// Held until the new session is published (or the spawn fails): a second
	// concurrent spawn of this clone must then see the first as a live session.
	releaseClone := func() {}
	defer func() { releaseClone() }()
	if cl != nil {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		stop := st.mark("clone-prepare")
		var mem CloneMemory
		if !acct.IsDefault {
			mem = CloneMemory{Dir: acct.ConfigDir, Inherit: acct.InheritPersonal}
		}
		mem.Account = boxAcct
		cm, created, err := ch.Prepare(cctx, *cl, mem)
		stop()
		cancel()
		if err != nil {
			return nil, err
		}
		cloneMounts = &cm
		// The scan runs under m.mu but only when the hooks call it, after they
		// hold the per-clone lock. Refresh itself runs outside m.mu: it can
		// take a while and must not stall the manager.
		rctx, rcancel := context.WithTimeout(context.Background(), cloneRefreshTimeout+cloneSpawnReturnBudget)
		stop = st.mark("clone-refresh")
		info, release := ch.Refresh(rctx, *cl, RefreshOpts{Created: created, LiveSession: m.cloneLive(cl.Dir, nil), ReturnBudget: cloneSpawnReturnBudget})
		stop()
		rcancel()
		releaseClone = sync.OnceFunc(release)
		cloneInfo = &info
		if bs.GitHub != nil {
			// Asked once: the answer feeds both GH_REPO and the push rewrite.
			cloneGH = cloneGHRepo(ch, cl.Of, bs.GitHub)
			if owner, repo, ok := strings.Cut(cloneGH, "/"); ok && bs.GitHub.CanPush(owner, repo) {
				cloneInfo.PushRepo = cloneGH
			}
		}
	}

	// The bundle is resolved BEFORE Build: its flags must sit ahead of the "--"
	// that ends options (a first message follows it), and Build alone owns the
	// argv order. Its mounts are fixed when Wrap starts the container below, and
	// they are the box's, not the agent's: every boxed spawn asks, whatever its
	// bin, so a box a shell starts already carries what a claude session that
	// reuses it will need (brain #131). Only the flags depend on bin.
	var mounts []box.Mount
	var bundleHash string
	var bundleFailed bool // mounts unknown, not empty: see box.BoxKey.PartialMounts
	var preTrust bool     // the agent gets --setting-sources user: see box.BoxKey.PreTrust
	var noImports bool    // the bundle was asked without the CLAUDE.md imports: see box.BoxKey.NoImports
	var importMounts int  // CLAUDE.md import mounts the bundle granted
	var bundleDrops []bundle.Drop
	var grant *bundle.Grant // the bundle For granted this spawn, nil when none
	var mcpPlan boxMCPPlan  // boxed only: the MCP config decision, read again at the box check (C7)
	var lib *libSession     // boxed only: the session's Library part, nil when none
	var libHooks LibraryHooks
	var noteParts []string // boxed only: the start note's parts before the Library's, which the box step completes
	var noteValue string   // the note as it stands in spec.ExtraArgs; "" when the agent takes none
	if runtime == config.RuntimeBox {
		m.mu.Lock()
		bundles := m.bundles
		libHooks = m.library
		m.mu.Unlock()
		// An account gets the personal config only when its tick is on (the
		// default account too, since Library slice 2: its tick lives in
		// default-account.json): the bundle carries the default login's
		// CLAUDE.md, settings, agents and commands. The account is part of the
		// box key but its tick is not: a tick flipped while a box lives changes
		// this gate for the next session that shares that box, so two sessions
		// of one box can differ here (a live box keeps the mounts it was made
		// with until it is recreated).
		if bundles != nil && acct.InheritPersonal {
			stop := st.mark("bundle")
			g, err := bundles.For(bin, !importsOff)
			stop()
			noImports = importsOff
			if err != nil {
				bundleFailed = true
				// One row, not silence. The reason is a fixed string: err can
				// carry host paths and stays in the log line below only.
				bundleDrops = []bundle.Drop{{Kind: bundle.KindBundle, Name: "*", Reason: bundle.ReasonBundleFailed}}
				log.Printf("spawn %s: config bundle unavailable (%v); the box will run without user config", spec.Agent, err)
			}
			mounts, bundleHash = g.Mounts, g.Hash
			if err == nil {
				bundleDrops = g.Drops
				importMounts = g.Imports
				grant = &g
			}
			// The flag itself, not "the bundle applied": only the claude layout
			// carries it, so a shell, codex or wrapper-bin spawn that creates the
			// box leaves the dialog in place for any claude run there later.
			preTrust = settingsLimitedToUser(g.Flags)
			spec.ExtraArgs = append(spec.ExtraArgs, g.Flags...)
		}
		// A token entry's MCP server lives in a config of this session's own,
		// which replaces the shared bundle's path, and so does a bound box's
		// config without the remote servers its websites list refuses (#409).
		includeUser := acct.InheritPersonal
		plan, err := boxMCP(spec, brk, bs, bundles, grant, bin, includeUser, bundleFailed, bundleDrops)
		if err != nil {
			return nil, err
		}
		// The project's Library entries: plan stays as it is (the fallback for a
		// box that cannot show the session's Library folder goes back to it).
		lib = m.libraryPlan(libHooks, spec.Agent, bin, bs, bundles, grant, includeUser, bundleFailed, bundleDrops, plan, brk != nil, tools.mcp)
		mcpPlan = plan
		if mcpPlan.mount != nil {
			mounts = append(slices.Clip(mounts), *mcpPlan.mount)
		}
		spec.ExtraArgs, bundleDrops = mcpPlan.args, mcpPlan.drops
		if lib != nil {
			spec.ExtraArgs = lib.args // its drops are decided at the box below
		}
		if mcpPlan.fallback == nil {
			// Else said after the box check below, which may keep them in.
			logLeftOut(spec.Agent, bundleDrops)
		}
		// Claude only: a shell is never handed agent flags. Flag and value are
		// separate argv elements, ahead of the "--" Build adds for a first message.
		// The clone line and the credential note are provider-neutral text that
		// reaches claude as ONE --append-system-prompt value.
		if appendsSystemPrompt(bin) {
			var guide []string
			if cl != nil {
				guide = append(guide, cloneGuidance(cl.Of, cloneInfo.PushRepo != "", !cl.NoAutoReturn))
			}
			if s := credGuidance(bs); s != "" {
				guide = append(guide, s)
			}
			guide = append(guide, pageGuidance)
			// The Library's part closes the note for every boxed spawn, after the
			// programs of the user's folders. Which entries loaded and which
			// programs run is only known at the box step, so the note is set here
			// with none named and completed there (setStartNote).
			noteParts = guide
			noteValue = strings.Join(append(slices.Clone(guide), libraryGuidance(nil, nil, nil)), " ")
			spec.ExtraArgs = append(slices.Clip(spec.ExtraArgs), "--append-system-prompt", noteValue)
		}
	}
	// Desk can run on the host (its tier is the user's): such a session is told
	// it is not contained, whatever Desk's own notes say.
	if runtime == config.RuntimeHost && deskGate && appendsSystemPrompt(bin) {
		spec.ExtraArgs = append(slices.Clip(spec.ExtraArgs), "--append-system-prompt", deskHostGuidance)
	}

	// The Library's skills on Host (#485): copied before the launcher runs, so the
	// command names the session's real folder in every shape it takes (a login
	// shell runs the agent as one quoted string). The id is taken here for that,
	// and every way out before publication removes the folder.
	started := false
	var id string
	var hostLib hostLibrary
	if runtime != config.RuntimeBox && !spec.Login { // a login only signs an account in
		hostLib = m.hostLibraryPlan(spec, bin)
		if len(hostLib.copies) > 0 {
			m.mu.Lock()
			id = m.nextIDLocked(spec.Agent)
			m.mu.Unlock()
			defer func() {
				if !started {
					m.endHostLibrary(id)
				}
			}()
			hostLib.write(id)
			spec.ExtraArgs = append(slices.Clip(spec.ExtraArgs), hostLib.flags...)
		}
	}

	if spec.Resume == "" {
		spec.ConversationID = launcher.NewConversationID()
	}
	spec.LoginCheck = &launcher.LoginCheck{}
	argv, env, envNames, err := m.build(spec)
	if err == nil && plan.Unseen && runtime != config.RuntimeBox && noTranscript(agentConfigDir(env, spec.Cwd), spec.Resume) {
		// Nobody wrote in it, and the agent would refuse to resume it.
		spec.Resume, spec.ConversationID = "", launcher.NewConversationID()
		argv, env, envNames, err = m.build(spec)
	}
	if err != nil {
		return nil, err
	}
	if len(argv) == 0 {
		return nil, fmt.Errorf("session: launcher produced empty argv")
	}
	// Fail CLOSED: a nil cmd.Env makes exec inherit the daemon's FULL environment
	// (every secret). Force a non-nil (possibly empty) slice so "deny by default"
	// can never silently become "inherit everything".
	if env == nil {
		env = []string{}
	}

	if id == "" {
		m.mu.Lock()
		id = m.nextIDLocked(spec.Agent)
		m.mu.Unlock()
	}
	st.setID(id)

	// baseAccess is the base-role probe's results (AWS-bound sessions only). A key
	// it leaves unverified is watched before the box starts, so the watch is in
	// place for the box's first mint; a spawn that fails after that must drop
	// the watch, or the broker would keep it for an id that never ran.
	var baseAccess map[string]awsprobe.Result
	var ssoInfo map[string]ssoSpawnInfo // the sso_direct gate's per-key info
	watched := false
	// heldBrokerBox is the box whose broker socket this spawn took a reference
	// on. Until the session is published every way out gives it back (the defer
	// below); after that the session owns it and gives it back when it ends.
	var heldBrokerBox string
	// libGrants are the grants of the Library servers that loaded as the pipe
	// (Session.Library); boxed only, set at the box step.
	var libGrants []config.LibraryGrant
	// heldHost: this spawn holds its Host socket and dir (HostFor). The same
	// rule as heldBrokerBox: every way out before publication gives it back and
	// removes the dir; after that the session's end does.
	heldHost := false
	// libFolder is the box whose Library folder this spawn wrote for it; the
	// same rule: every way out before publication removes the folder.
	var libFolder string
	defer func() {
		if libFolder != "" && !started {
			m.endLibrary(libFolder, id)
		}
		if !started {
			m.releaseToolFolders(id)
		}
		if watched && !started {
			brk.Forget(id)
		}
		if heldBrokerBox != "" && !started {
			brk.ReleaseBox(heldBrokerBox)
		}
		if heldHost && !started {
			brk.ReleaseHost(id, true)
		}
	}()

	// Containment is applied here, between the launcher and the process start,
	// so abduco persistence and the whole session lifecycle stay untouched.
	var boxName string
	var nonce, enonce string
	var exclusive bool
	var cwdForms []string    // seeds Session.cwdFormsCache: a boxed session's at Wrap, every other one's before publication
	var wsPath string        // boxed only: the workspace's real path when the box was made (Session.workspace)
	var resumeSkipped string // boxed only: set when --resume was dropped
	var transcriptKey string // boxed only: the conversations folder the box mounts (Session.transcriptKey)
	var spawnBoxes Boxes     // boxed only: the layer this spawn used (for KeptNew)
	if runtime == config.RuntimeBox {
		m.mu.Lock()
		boxes := m.boxes
		recordBoxed := m.boxedRecorder
		m.mu.Unlock()
		spawnBoxes = boxes
		// Profile is not identity: it names the conversations folder a box this
		// spawn creates mounts (#330), shared by the profile's boxes in this folder.
		key := box.BoxKey{Account: boxAcct, PartialMounts: bundleFailed, Clone: cloneMounts, PreTrust: preTrust, NoImports: noImports, Profile: boxProfile, CopyDir: copyDir, Resolved: boxMount}
		// The bypass option the user chose for the profile or this spawn is the
		// consent: the box home it creates pre-accepts the warning that nothing
		// would answer in an unattended session. Not tied to the bundle or the
		// account, since the dialog is Claude Code's own and shows for every box.
		if br, ok := m.launcher.(BypassResolver); ok {
			key.PreAcceptBypass = br.BypassesPermissions(spec)
		}
		if len(ctxPaths) > 0 {
			key.Context = config.ContextHash(ctxPaths)
		}
		key.Tools = tools.key()
		// A session with Library grants holds a broker token for them: its box
		// is shared only with sessions of the same grants (box.BoxKey.Library).
		// Bindings, the egress mode and the credential note are unchanged.
		if lib != nil {
			key.Library = libraryKey(lib.grants)
		}
		var bm []box.Mount
		var benv, penv []string
		var plannedBox string // the box this spawn's broker socket and Library folder are prepared for
		if bs.Any() {
			// The box's name is its key's hash, so the key is completed first and
			// the name asked for here, before the broker mount is built. Wrap must
			// then report this same name (checked below), or the spawn is refused.
			key.Binding = bs.Hash()
			if hasElevate(binding, awsConns) {
				// An elevatable binding (or any elevatable connection) gets a box of its own (M3b §7.1):
				// processes in a shared box can read each other's broker token
				// from /proc, and an elevated token must not be readable by
				// another session.
				key.Session = id
			}
			var nerr error
			if plannedBox, nerr = boxes.BoxName(spec.Cwd, key); nerr != nil {
				return nil, fmt.Errorf("spawn %s: naming its box: %w", spec.Agent, nerr)
			}
			// Wrap computes the name again from the workspace path. It is told this
			// one, and refuses before it creates anything if the two differ (a
			// symlink on the path flipped in between): a box made with the mounts
			// prepared for another box would be taken for that box.
			key.Expect = plannedBox
		} else if libHooks != nil {
			// The Library folder is the box's too, so an unbound spawn names its
			// box the same way. A workspace that cannot be named only leaves the
			// Library out here: Wrap words that refusal as it always has.
			if name, err := boxes.BoxName(spec.Cwd, key); err == nil {
				plannedBox, key.Expect = name, name
			}
		}
		// With no binding, a Library server that needs a token is the only
		// reason for the broker: its socket is taken before the folder is
		// written, so a box that cannot reach the broker gets no pipe.
		var libSock []box.Mount
		libBrokered := false
		if !bs.Any() {
			if argv, libSock, libBrokered = libraryBroker(brk, boxes, lib, plannedBox, spec.Agent, argv); libBrokered {
				heldBrokerBox = plannedBox
			}
		}
		libOwnsMCP := false        // the session's MCP config is the one in its Library folder
		var libLines []bundle.Drop // the Library's drops, after the MCP ones
		var got libAtBox
		if libHooks != nil {
			var err error
			got, err = libraryAtBox(libHooks, lib, boxes, plannedBox, id, spec.Agent, argv, bundleDrops)
			if got.written {
				libFolder = plannedBox
			}
			if err != nil {
				return nil, err
			}
			argv, bundleDrops, libOwnsMCP, libLines, libGrants = got.argv, got.drops, got.ownsMCP, got.lines, got.grants
			if got.mount != nil {
				mounts = append(slices.Clip(mounts), *got.mount)
			}
			if libOwnsMCP {
				// The session-MCP mount serves the box's other sessions only.
				mounts = libOptional(mounts)
			}
		}
		if len(tools.drops) > 0 { // with or without the Library's hooks
			libLines = slices.Concat(libLines, tools.drops)
			bundleDrops = slices.Concat(bundleDrops, tools.drops)
		}
		if libBrokered && len(libGrants) == 0 {
			// The Library fallback: no pipe loaded, nothing needs the socket.
			brk.ReleaseBox(heldBrokerBox)
			heldBrokerBox, libBrokered, libSock = "", false, nil
		}
		mounts = append(slices.Clip(mounts), libSock...)
		if bs.Any() {
			if libOwnsMCP {
				// #409 C7 is about the session-MCP config, which this session does
				// not use: its config, drops and mounts stay as decided above.
				if mcpPlan.fallback != nil {
					logLeftOut(spec.Agent, mcpPlan.drops)
				}
			} else if fb := mcpPlan.fallback; fb != nil {
				// #409 C7: the mount is required only for the left-out servers. A
				// live box started without it would refuse this spawn, so the
				// session keeps the bundle's config, servers and all, as before
				// this feature, until the box is recreated. Never a refusal.
				if lc, ok := boxes.(LiveMountChecker); ok && lc.LiveWithout(plannedBox, bundle.BoxSessionMCPDir) {
					argv = fb.apply(argv)
					mounts = slices.DeleteFunc(slices.Clone(mounts), func(mt box.Mount) bool { return mt.Box == bundle.BoxSessionMCPDir })
					bundleDrops = slices.Concat(fb.drops, libLines)
					log.Printf("spawn %s: box %s was started without the session MCP mount; %d remote MCP server(s) its websites list refuses stay in this session until the box is recreated", spec.Agent, plannedBox, fb.n)
				} else {
					logLeftOut(spec.Agent, bundleDrops)
				}
			}
			var err error
			if baseAccess, ssoInfo, err = bindingPrechecks(brk, bs, id, spec.Agent, false, &watched); err != nil {
				return nil, err
			}
			bm, benv, err = brk.BoxFor(bs, baseAccess)
			if err != nil {
				return nil, fmt.Errorf("spawn %s: preparing %s access: %w", spec.Agent, bindingNames(bs), err)
			}
			nonce = brk.NewNonce()
			sm, err := brk.AcquireBox(plannedBox)
			if err != nil {
				return nil, fmt.Errorf("spawn %s: preparing %s access: %w", spec.Agent, bindingNames(bs), err)
			}
			heldBrokerBox = plannedBox
			bm = append(slices.Clip(bm), sm...) // never write into the hooks' own array
		}
		if needEgress {
			// The proxy URL carries a token derived from this nonce, so a
			// restored session's box keeps working. A failure here refuses the
			// spawn: no proxy, no network, no session.
			enonce = sesstoken.NewNonce()
			ectx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			var err error
			stop := st.mark("egress")
			penv, err = eg.SpawnEnv(ectx, id, enonce)
			stop()
			cancel()
			if err != nil {
				// Shown to the user (writeSpawnErr): these are operator remedies
				// (a network to remove, a port in use), and the token is only
				// derived after Ready succeeds, so it can never be in err.
				return nil, fmt.Errorf("%w: spawn %s: preparing egress: %w", box.ErrBoxUnavailable, spec.Agent, err)
			}
		}
		if bs.Any() {
			// Strip before adding: whatever the profile or daemon env says about
			// AWS must neither bypass credential_process nor shadow a broker
			// value. The broker's own names are stripped too, so each is set
			// exactly once, by the broker.
			strip := append(slices.Clone(brk.StripEnv()), brokerTokenEnv) // never append into the hooks' own slice
			strip = append(strip, eg.StripEnv()...)
			if bs.GitHub != nil {
				// Only a GitHub-bound session loses a profile's own GH_TOKEN and
				// friends; an AWS-only session keeps them.
				strip = append(strip, brk.StripGitHubEnv()...)
			}
			for _, e := range bs.Tokens {
				// An entry's variables are delivered by agentbox-env, per child
				// process: a profile's own value for one must not sit in the
				// session env beside it.
				strip = append(strip, e.Names()...)
			}
			for _, kv := range slices.Concat(benv, penv) {
				if i := strings.IndexByte(kv, '='); i > 0 {
					strip = append(strip, kv[:i])
				}
			}
			env = withoutEnv(env, strip)
			env = append(env, benv...)
			env = append(env, penv...)
			env = append(env, brokerTokenEnv+"="+brk.Token(id, nonce))
			if cl != nil && bs.GitHub != nil {
				// After the strip, which drops a profile's own GH_REPO.
				if cloneGH != "" {
					env = append(env, "GH_REPO="+cloneGH)
				}
				if cloneInfo.PushRepo != "" {
					env = withGitPushRewrite(env, cl.Of, cloneInfo.PushRepo)
				}
			}
			mounts = append(slices.Clip(mounts), bm...) // never write into the bundle provider's array
		} else if needEgress {
			// Open mode: the same proxy env, no broker. The profile's own proxy
			// settings are stripped so each name is set exactly once.
			strip := slices.Clone(eg.StripEnv())
			for _, kv := range penv {
				if i := strings.IndexByte(kv, '='); i > 0 {
					strip = append(strip, kv[:i])
				}
			}
			env = withoutEnv(env, strip)
			env = append(env, penv...)
		}
		if libBrokered {
			nonce = brk.NewNonce()
			env = withLibraryBroker(env, brk, id, nonce)
		}
		// The variable is agent-box's alone: whatever the profile or daemon env
		// says is dropped, so it is set exactly once and only for a context
		// profile. The mounts are read-only extras like the bundle's; the key's
		// hash gives a changed list a box of its own (reuseMounts compares
		// destinations only).
		env = withoutEnv(env, []string{config.ContextPathsEnv})
		if len(ctxPaths) > 0 {
			// Last look before the mount: the bundle, broker and egress work above
			// can take a while.
			ids, err := checkContext()
			if err != nil {
				return nil, err
			}
			for i, p := range ctxPaths {
				// The identity the check's own no-symlink walk saw. Docker follows
				// symlinks in a bind source, so a path or parent swapped after the
				// check mounts something else; Wrap compares the identity inside the
				// running box before the agent starts. On macOS the walk records none
				// (ids[i] is nil): CheckID has the box layer read it inside the VM
				// before the mount (box.Options.VMIDs) and compare the same way.
				mounts = append(slices.Clip(mounts), box.Mount{Host: p, Box: p, ID: ids[i], CheckID: true})
			}
			env = append(env, config.ContextPathsEnv+"="+config.ContextPathsEnvValue(ctxPaths))
			log.Printf("session %s (profile %s): context paths %v", id, spec.Agent, ctxPaths)
		}
		if len(deskMounts) > 0 {
			// Read-only over the same path in the box, so no session in Desk's
			// folder can edit the guides or the marker. A live box without them is
			// refused, an idle one recreated (reuseMounts).
			mounts = append(slices.Clip(mounts), deskMounts...)
		}
		// After every other layer of env, which could carry the variable, and after
		// the context mounts, which the box layer names by position.
		toolMounts, toolEnv, seen, err := m.toolsAtBox(id, tools, env)
		if err != nil {
			return nil, err
		}
		// The note and the lines are of one look, so they cannot disagree.
		noteTools, noteFolders, shadows := seen.runs()
		bundleDrops = slices.Concat(bundleDrops, shadows)
		if noteValue != "" {
			if s := toolsGuidance(noteFolders); s != "" {
				noteParts = append(noteParts, s)
			}
			noteParts = append(noteParts, libraryGuidanceAs(got.mcp, got.skills, got.plugins, got.skillAs, noteTools))
			argv = setStartNote(argv, noteValue, strings.Join(noteParts, " "))
		}
		mounts, env = append(slices.Clip(mounts), toolMounts...), toolEnv
		if recordBoxed != nil {
			// Last step before the box exists: from here the agent may write in
			// the workspace, so the host must already remember that it did.
			if err := recordBoxed(spec.Cwd, key.CopyDir); errors.Is(err, box.ErrUnboxableWorkspace) {
				return nil, err // worded for the user, as Wrap's own
			} else if err != nil {
				return nil, fmt.Errorf("record boxed workspace %q: %w", spec.Cwd, err)
			}
		}
		agentArgv := slices.Clone(argv) // the pre-Wrap argv: the tail Wrap must leave intact
		stop := st.mark("box")
		wrapped, wrappedEnv, name, err := boxes.Wrap(context.Background(), spec.Cwd, id, key, argv, env, mounts)
		stop()
		if err != nil {
			if errors.Is(err, box.ErrContextMountChanged) {
				// Shaped like the other context refusals, which name the profile.
				return nil, fmt.Errorf("%w: profile %q: %w", box.ErrBoxUnavailable, spec.Agent, err)
			}
			// A refusal already carries its own actionable message; wrapping it
			// again would print the remedy twice. A containment-check failure
			// gets no "run on the host" hint either: that is the one thing to
			// push the user away from right after containment failed.
			if errors.Is(err, box.ErrUnboxableWorkspace) || errors.Is(err, box.ErrBoxUnavailable) || errors.Is(err, box.ErrWorkspaceHeld) {
				return nil, err
			}
			// The cause only, no way out: this text reaches the page's start-failed dialog (#425), whose one
			// step is Report it. A hint to start on Host would be a second step, push the user off
			// containment, and be wrong for a clone.
			return nil, fmt.Errorf("session: starting box for %q: %w", spec.Cwd, err)
		}
		if heldBrokerBox != "" && name != heldBrokerBox {
			// Fail closed: the socket mounted into this box was prepared for another
			// box's name. Give back what Wrap took (the defer gives back the socket).
			m.releaseBoxNamed(name)
			return nil, box.WithNext(fmt.Errorf("%w: spawn %s: box %s is not %s, the box its broker access was prepared for; not starting",
				box.ErrBoxUnavailable, spec.Agent, name, heldBrokerBox), box.NextRetry)
		}
		argv, env, boxName = wrapped, wrappedEnv, name
		wsPath = spawnWorkspace(boxes, spec.Cwd, key, name)
		transcriptKey = boxTranscriptKey(boxes, name)
		if lf, ok := boxes.(interface{ LockedFiles(box string) []string }); ok {
			lockedFiles = lf.LockedFiles(name)
		}
		exclusive = key.Session != ""
		cwdForms = cwdFormsOf(spec.Cwd)
		if spec.Resume != "" {
			// A boxed claude started with an id whose transcript is not in its own
			// home exits at once. The box home is the same expression locate uses;
			// an unknown name or state dir means no look is possible, so no resume.
			m.mu.Lock()
			stateDir := m.stateDir
			m.mu.Unlock()
			// Where the box's claude looks: the conversations folder it mounts,
			// else its home. Only that one: a copy the mount hides does not count.
			var seen transcriptRoot
			if boxName != "" && stateDir != "" {
				seen = boxTranscriptRoots(stateDir, boxName, transcriptKey)[0]
			}
			mounted := mountPlace(boxName, transcriptKey)
			var cause string
			switch {
			case plan.From != "" && !held.at(mounted):
				// The box of another project was joined: an id in its folder is that
				// one's agents' word, not the conversation that was picked.
				cause = "the box keeps its conversations in another place"
			case plan.Must:
				cause = boxedChatGone(seen, spec.Resume, cwdForms)
			default:
				cause = boxedTranscriptGone(seen, spec.Resume, cwdForms)
			}
			if cause != "" {
				if plan.Must {
					// Before the audit rows and the process: with the box given
					// back, and the deferred clean-ups, nothing is left.
					m.releaseBoxNamed(boxName)
					return nil, resumeGone(spec, seen.dir, cause)
				}
				// Drop only on the agent argv's own tail of the wrapped argv: the
				// wrapper's prefix (docker args, a profile's args) may hold a "--"
				// that would stop dropResume short. Fail closed: a claude started
				// with --resume <missing id> exits at once.
				n := len(agentArgv)
				if len(argv) < n || !slices.Equal(argv[len(argv)-n:], agentArgv) {
					m.releaseBoxNamed(boxName)
					return nil, fmt.Errorf("session: box %s: wrapped argv does not end with the agent argv; not starting with a resume that cannot be dropped", boxName)
				}
				spec.ConversationID = launcher.NewConversationID() // it is a new one instead
				tail, ok := dropResume(argv[len(argv)-n:], spec.Resume, func(rest []string) []string {
					return launcher.ConversationIDFlags(bin, rest, spec.ConversationID)
				})
				if !ok {
					m.releaseBoxNamed(boxName)
					return nil, fmt.Errorf("session: box %s: could not drop --resume from the agent argv; not starting", boxName)
				}
				out := make([]string, 0, len(argv)-n+len(tail))
				out = append(out, argv[:len(argv)-n]...)
				argv = append(out, tail...)
				resumeSkipped = resumeSkippedNote
				log.Printf("session %s: resume %s skipped: transcript not in box %s", id, spec.Resume, boxName)
			} else if err := held.extendInBox(mounted); err != nil {
				// Another project's session has it, in the box this one joined, or
				// the agent of an ended session may.
				m.releaseBoxNamed(boxName)
				return nil, err
			}
		}
		if bundleHash != "" {
			// Logged per spawn so a box still carrying an older bundle is
			// visible rather than silent.
			log.Printf("session %s: box %s, config bundle %s", id, boxName, bundleHash)
		}
		if importMounts > 0 {
			log.Printf("session %s (profile %s): %d CLAUDE.md import(s) mounted read-only", id, spec.Agent, importMounts)
		}
	}

	var hostDir string
	if runtime != config.RuntimeBox && bs.Any() {
		// hostBound holds here (the refusals above), and so does brk != nil.
		// Before anything is looked up on it (gh, a token's MCP server).
		env = withDefaultPath(env)
		// Before PATH gets the shim dir: the real gh can never be our own shim.
		realGH := launcher.SessionLookPath(env, "gh")
		var err error
		if baseAccess, ssoInfo, err = bindingPrechecks(brk, bs, id, spec.Agent, true, &watched); err != nil {
			return nil, err
		}
		nonce = brk.NewNonce()
		henv, dir, err := brk.HostFor(id, bs, baseAccess, realGH)
		if err != nil {
			// The user chose a bound profile: refuse rather than start it
			// without its bindings. The reason (a socket path over the OS
			// limit names the path) is shown as is.
			return nil, profileRefusal(spec.Agent, fmt.Sprintf("cannot prepare its %s access on Host: %v", bindingNames(bs), err))
		}
		heldHost, hostDir = true, dir
		// The note and the MCP config name the dir, which exists only now,
		// after the launcher (a box's flags are known before it): with
		// something to add, the launcher runs again with them, and its env
		// replaces the first run's.
		flags, drops, ferr := hostAgentFlags(brk, id, dir, bin, bs, own, env, bundleDrops)
		if ferr != nil {
			return nil, fmt.Errorf("spawn %s: preparing token MCP servers: %w", spec.Agent, ferr)
		}
		bundleDrops = drops
		if len(flags) > 0 {
			spec.ExtraArgs = append(slices.Clip(spec.ExtraArgs), flags...)
			if argv, env, envNames, err = m.build(spec); err != nil {
				return nil, err
			}
			if len(argv) == 0 {
				return nil, fmt.Errorf("session: launcher produced empty argv")
			}
			env = withDefaultPath(env) // never nil: fail closed, as after the first run
		}
		// Strip before adding, as for a box: whatever the profile or daemon
		// env says about AWS, GitHub or a token entry must neither bypass the
		// broker nor shadow one of its values. Every name set below is set
		// exactly once.
		strip := append(slices.Clone(brk.HostStripEnv(bs, slices.Contains(own, launcher.OwnLoginAWS))), brokerTokenEnv, "PATH") // never append into the hooks' own slice
		for _, e := range bs.Tokens {
			strip = append(strip, e.Names()...)
		}
		for _, kv := range henv {
			if i := strings.IndexByte(kv, '='); i > 0 {
				strip = append(strip, kv[:i])
			}
		}
		sessionPath := envValue(env, "PATH")
		env = withoutEnv(env, strip)
		env = append(env, henv...)
		env = append(env, brokerTokenEnv+"="+brk.Token(id, nonce))
		env = append(env, "PATH="+filepath.Join(dir, "bin")+string(os.PathListSeparator)+sessionPath)
	}

	if runtime != config.RuntimeBox {
		// After the last build: its env says which settings the agent reads.
		hostLib.settings(env, spec.Cwd)
		bundleDrops = slices.Concat(bundleDrops, hostLib.drops)
		hostLib.log(id, spec.Agent)
	}
	if len(hostDropped) > 0 {
		log.Printf("session %s: host run of profile %q without %s", id, spec.Agent, config.JoinKinds(hostDropped))
	}
	// onChat: the conversation is where the agent will read it. A box's was seen
	// after Wrap.
	onChat := spec.Resume != "" && resumeSkipped == ""
	if spec.Resume != "" && runtime != config.RuntimeBox {
		// The look that decides, after the last build and in the folder its env
		// names: a project can have a HOME or a config folder of its own. A login
		// shell's rc files can still name another; that is not seen here.
		dir := agentConfigDir(env, spec.Cwd)
		look := hostTranscriptGone
		if plan.Must {
			look = hostChatGone
		}
		cause := look(dir, spec.Resume, cwdFormsOf(spec.Cwd))
		if plan.Must && cause != "" {
			return nil, resumeGone(spec, dir, cause)
		}
		onChat = cause == ""
		// Again: that folder may be another, and a terminal may have opened the
		// conversation since.
		if err := m.openElsewhere(spec.Resume, dir); err != nil {
			return nil, err
		}
	}
	// givenID: what the host started the session on, "" when it left that to the
	// agent. Read off the finished command: a launcher can leave the id out.
	givenID := ""
	if onChat && !plan.Reported {
		givenID = spec.Resume
	} else if id := spec.ConversationID; id != "" && slices.ContainsFunc(argv, func(a string) bool { return strings.Contains(a, id) }) {
		givenID = id // inside a longer one when a login shell runs the agent
	}
	if err := m.factsHold(asGiven, plan, launch); err != nil {
		m.releaseBoxNamed(boxName)
		return nil, err
	}
	// #427: the answers that unlock a Host start are rows before the process
	// exists, and a failed write refuses the start (the deferred cleanup releases
	// the Host socket): the acknowledgement of what the run keeps and drops, and a
	// login on this machine.
	if len(ackKeeps) > 0 || len(ackDrops) > 0 {
		if err := m.auditHostAck(HostAckRecord{SessionID: id, Profile: spec.Agent, Actor: ownActor, Saved: ackSaved, Keeps: ackKeeps, Drops: ackDrops}); err != nil {
			return nil, err
		}
	}
	if spec.Login && !acct.IsDefault && runtime != config.RuntimeBox {
		if err := m.auditHostLogin(HostLoginRecord{SessionID: id, Profile: spec.Agent, Account: acct.Name, Actor: ownActor}); err != nil {
			return nil, err
		}
	}
	if len(own) > 0 {
		log.Printf("session %s: host run of profile %q uses this machine's login for %s", id, spec.Agent, config.JoinKinds(own))
		// The row is written before the process starts, and a failed write
		// refuses the spawn: the deferred cleanup releases the Host socket.
		if err := m.auditHostOwnLogin(HostOwnLoginRecord{SessionID: id, Profile: spec.Agent, Cwd: spec.Cwd, Actor: ownLoginActor, Kinds: slices.Clone(own)}); err != nil {
			return nil, err
		}
	}
	// D6 (#414): on both tiers, a start that passes the profile's env or
	// secrets, or an account token, writes one spawn_env row of names before
	// the process starts. The names are the ones the Build whose env the process
	// gets put in it (m.build), never a second read of the profile, which a save
	// during box creation could have changed. With a secret or the token a
	// failed write refuses the spawn: the box goes back here, the deferred
	// cleanup releases the Host socket.
	if len(envNames.Env) > 0 || len(envNames.Secrets) > 0 || envNames.AccountToken {
		tier := config.RuntimeHost
		if runtime == config.RuntimeBox {
			tier = config.RuntimeBox
		}
		if err := m.auditSpawnEnv(SpawnEnvRecord{SessionID: id, Profile: spec.Agent, Tier: tier, Actor: ownActor,
			Env: envNames.Env, Secrets: envNames.Secrets, AccountToken: envNames.AccountToken}); err != nil {
			m.releaseBoxNamed(boxName)
			return nil, err
		}
	}

	if plan.From != "" {
		if err := m.auditResume(ResumeRecord{SessionID: id, Profile: spec.Agent, Actor: ownActor, Place: string(plan.From), AgentSessionID: spec.Resume}); err != nil {
			m.releaseBoxNamed(boxName)
			return nil, err
		}
	}

	// Every refusal of a Host spawn is behind us: bring home the work of any
	// clone of this repo, so the agent starts on what the boxes made. Never
	// fails the spawn, and never waits past hostReturnBudget plus a short grace.
	var hostReturn []ReturnSummary
	if runtime != config.RuntimeBox && ch != nil && cl == nil && absErr == nil {
		stop := st.mark("host-return")
		hostReturn = m.hostReturnWithin(ch, id, absCwd)
		stop()
	}

	if hostInDesk {
		// Last, after every other change to env. env is never nil here (forced
		// non-nil above, fail closed), so a nil env never becomes a one-entry
		// env by this append.
		env = withGitCeiling(env, gitCeiling)
	}
	stop := st.mark("start")
	cmd, ptmx, out, err := m.startProcess(id, spec, argv, env, launcher.AcceptsCommand(bin))
	stop()
	if err != nil {
		m.releaseBoxNamed(boxName) // never leak a box for a session that failed to start
		return nil, err
	}
	started = true // from here the session is published; its removal forgets it

	// Replies start at the profile default (or this spawn's override) and stay
	// a claude-only feature whatever the profile says — SetReplyable's seam.
	replyable := false
	if rr, ok := m.launcher.(ReplyResolver); ok {
		replyable = rr.ReplyableFor(spec)
	}
	// The kill-switch wins over the profile default and the spawn override.
	m.mu.Lock()
	repliesOn := m.repliesOn
	m.mu.Unlock()
	replyable = replyable && isClaudeBin(bin) && repliesOn
	var opts map[string]any
	if ar, ok := m.launcher.(OptionsResolver); ok {
		opts = ar.AcceptedOptions(spec)
	}
	// A first message IS the operator's first turn: the agent was given its
	// task, so its silence afterwards means "your turn", not "idle".
	submitted := spec.Prompt != ""

	created := time.Now()
	base := deriveName(spec.Name, spec.Cwd, id)
	// Once per spawn, before the session is published: cl is the resolved clone
	// setup (nil after clone:false), so an in-place session of a clone profile
	// reads its cwd, not the profile's clone_of.
	cloneOf := ""
	if cl != nil {
		cloneOf = cl.Of
	}
	wsRoot := m.workspaceRootFor(spec, cloneOf)
	if cwdForms == nil && spec.Cwd != "" {
		// Outside m.mu, like wsRoot: Info's cwd_resolved reads it, so the page can match a cwd typed through a link
		// (macOS /tmp) with the resolved workspace roots without a symlink walk per poll.
		cwdForms = cwdFormsOf(spec.Cwd)
	}
	// Outside m.mu: it waits on a store lock and reads the disk, and every Get/List needs m.mu.
	keptNew := takeKeptNews(spawnBoxes, transcriptKey)
	// The accounts can be combined while a spawn runs: the record never starts
	// with the old name, and the box keeps the name it was made with.
	recAcct, stateAcct := m.canonicalAccount(acctName), ""
	if runtime == config.RuntimeBox && boxAcct != recAcct {
		stateAcct = boxAcct
	}
	m.mu.Lock()
	// Uniqueness is resolved in the SAME critical section that inserts
	// m.sessions[id] below, so two concurrent spawns can never both win the
	// same label. A session counts as "taken" only if it is not exited (read
	// under its own s.mu, nested inside m.mu — the same m.mu-then-s.mu order
	// locate() already uses to read another session's status): an exited
	// namesake must not force a suffix, which is exactly what lets Restart
	// keep the old name (the old, exited session is still in m.sessions when
	// Spawn runs for the replacement).
	name := uniqueName(base, func(n string) bool {
		for _, other := range m.sessions {
			other.mu.Lock()
			collide := other.name == n && other.status != statusExited
			other.mu.Unlock()
			if collide {
				return true
			}
		}
		return false
	})
	sess := newSessionFrom(id, spec.Agent, name, spec.Cwd, created, cmd, ptmx, out, m.ringCap, m.backend)
	sess.Runtime = runtime
	sess.Box = boxName
	sess.Bin = bin
	sess.Account, sess.stateAccount, sess.canonAccount = recAcct, stateAcct, m.canonicalAccount
	sess.accountToken = runtime == config.RuntimeBox && envNames.AccountToken
	if runtime != config.RuntimeBox && acct.IsDefault {
		switch {
		case envNames.AccountToken:
			sess.hostSignIn = hostSignInToken
		case envNames.OwnLogin:
			sess.hostSignIn = hostSignInOwn
		}
	}
	sess.ConfigDir = cfgDir
	sess.AWS = binding
	sess.AWSConns = awsConns
	sess.GitHub = ghBinding
	sess.Tokens, sess.PATs = tokens, pats
	sess.EgressAllow, sess.EgressOpen = egressAllow, egressOpen
	sess.egress = newEgressLive(egressPolicy{Allow: egressAllow, Open: egressOpen}, nil)
	sess.HostDropped = slices.Clone(hostDropped)
	sess.HostOwnLogin = slices.Clone(own)
	if len(own) > 0 {
		sess.hostOwnActor = ownLoginActor
	}
	sess.hostOwnDefaulted = defaulted
	sess.hostAckSaved, sess.hostAckKinds = ackSaved, hostKinds
	sess.Login = spec.Login && !acct.IsDefault && runtime != config.RuntimeBox
	sess.HostBroker, sess.HostDir = heldHost, hostDir // published: the session now owns the Host socket and dir
	sess.BrokerNonce = nonce
	sess.EgressNonce = enonce
	sess.brokerBox = heldBrokerBox // published: the session now owns the reference
	sess.Library = libGrants
	sess.BundleDrops = bundleDrops
	sess.LibrarySkills = hostLib.skills
	sess.Clone = cloneInfo
	sess.HostReturn = hostReturn
	sess.KeptNew = keptNew
	sess.ContextPaths = slices.Clone(ctxPaths)
	sess.LockedFiles = slices.Clone(lockedFiles)
	sess.CloneOf = cloneOf
	sess.WorkspaceRoot = wsRoot
	sess.Exclusive = exclusive
	sess.cwdFormsCache = cwdForms
	// Only a claude session born here has seen every conversation it will
	// have; its history starts empty and is complete until proven otherwise.
	sess.costComplete = isClaudeBin(bin)
	sess.resumeSkipped = resumeSkipped
	if resumeSkipped == "" {
		sess.resumeAsked = spec.Resume
	}
	if onChat {
		// Known now, not at the first read of the agent's registry: until then
		// nothing else says that this conversation is open. One that was not seen
		// is not recorded: a restart would ask for it again each time.
		sess.claudeSessionID = spec.Resume
		sess.addConversationLocked(spec.Resume)
	}
	sess.startNotice = startNotice
	sess.base = maps.Clone(baseAccess) // its own: a re-probe writes into it
	sess.sso = ssoInfo
	sess.onSubmitted = m.submittedHook(id)
	sess.agentKind = isAgentBin(bin) // before publication: no reader can see sess yet
	sess.replyable = replyable
	sess.submitted = submitted
	sess.options = opts
	nameGiven := strings.TrimSpace(spec.Name) != "" && !spec.NameAuto
	sess.launch, sess.givenID, sess.nameGiven = launch, givenID, nameGiven
	sess.ParentID, sess.parentSeat = m.linkLocked(spec.ParentID, spec.ParentSeat)
	sess.seat = seatOf(id, created)
	sess.workspace = wsPath
	sess.transcriptKey = transcriptKey
	// Never wider than the box it joins (#95): its token works from the
	// publication just below, before refreshEgressBox can run. m.mu is held.
	liveMeta := m.joinBoxEgressLocked(sess, created)
	var gone []replaced
	var shells []string
	if plan.Over != nil {
		gone, shells = m.handOverLocked(sess, plan.Over())
	}
	// For the record below: once published, the poll writes these.
	chatID, chatIDs, costComplete := sess.claudeSessionID, slices.Clone(sess.claudeSessionIDs), sess.costComplete
	link, linkSeat := sess.ParentID, sess.parentSeat
	m.sessions[id] = sess
	held.releaseLocked() // the session has the conversation from here
	sc := m.sidecar
	m.mu.Unlock()
	releaseClone() // published: the next spawn of this clone sees this session as live
	releaseDesk()  // published: a spawn of the other Desk tier sees this session as live

	if sc != nil {
		sc.handOver(id, sessionMeta{Agent: spec.Agent, Bin: bin, Name: name, Cwd: spec.Cwd, Workspace: wsPath, TranscriptKey: transcriptKey, Created: created, Runtime: runtime, Box: boxName,
			Replyable: replyable, Submitted: boolPtr(submitted), Options: opts,
			Account: recAcct, StateAccount: stateAcct, AccountToken: sess.accountToken, HostSignIn: sess.hostSignIn, ConfigDir: cfgDir, AWS: binding, AWSConns: awsConns, GitHub: ghBinding, Tokens: tokens, PATs: pats, EgressAllow: egressAllow, EgressOpen: egressOpen, EgressLive: liveMeta, BrokerNonce: nonce, EgressNonce: enonce, BundleDrops: bundleDrops, LibrarySkills: hostLib.skills, HostDropped: slices.Clone(hostDropped), HostOwnLogin: slices.Clone(own), HostOwnActor: sess.hostOwnActor, HostOwnLoginDefaulted: sess.hostOwnDefaulted, HostAckSaved: ackSaved, HostAckKinds: hostKinds, Login: sess.Login, HostBroker: heldHost, Clone: cloneInfo.copy(), Exclusive: exclusive,
			ContextPaths: slices.Clone(ctxPaths), ToolFolders: tools.folderPaths(), Tools: tools.versions(), CloneOf: sess.CloneOf, WorkspaceRoot: wsRoot, LockedFiles: slices.Clone(lockedFiles),
			BaseAccess: maps.Clone(baseAccess), SSODirect: maps.Clone(ssoInfo), ParentID: link, Seat: sess.seat, ParentSeat: linkSeat, CostComplete: costComplete, ClaudeSessionID: chatID, ClaudeSessionIDs: chatIDs, Library: libGrants, Launch: launch, GivenSessionID: givenID, NameGiven: nameGiven}, gone, shells)
	}
	m.recordStart(sess, onChat)
	if onChat && givenID == "" {
		m.recordReported(sess, spec.Resume) // it has its id already: no report brings it to the record
	}
	m.watchRetention(id, sess)
	m.startAutoReturn(sess)
	// A new member of a box whose policy may have changed live joins its
	// meet, and pulls it down if its own profile is narrower (#95).
	m.refreshEgressBox(sess)
	return sess, nil
}

// workspaceRootOf is the repository a session belongs to: a clone session's
// clone_of, else the repo holding cwd (gitrepo.WorkspaceRoot reads the
// filesystem only). Both are normalised, so one repo reached through a symlink
// is one group. "" means no repo.
func workspaceRootOf(cwd, cloneOf string) string {
	if cloneOf != "" {
		return gitrepo.Normalize(cloneOf)
	}
	return gitrepo.WorkspaceRoot(cwd)
}

// workspaceRootFor is workspaceRootOf for a new session, except that a companion
// shell takes its parent's value (its own cwd may be the agent's clone dir). A
// parent that is not registered leaves the shell to its own cwd. WorkspaceRoot
// is immutable once published, so the parent is read after the lock is released.
func (m *Manager) workspaceRootFor(spec launcher.SpawnSpec, cloneOf string) string {
	m.mu.Lock()
	p := m.parentLocked(spec.ParentID, spec.ParentSeat)
	m.mu.Unlock()
	if p != nil {
		return p.WorkspaceRoot
	}
	return workspaceRootOf(spec.Cwd, cloneOf)
}

// workspaceRootOfMeta is the load-time value for a record without one. A shell
// whose parent's record is in meta takes the parent's, recorded or computed from
// the parent's own cwd and clone_of, so the answer does not depend on which of
// the two is reattached first.
func workspaceRootOfMeta(md sessionMeta, meta map[string]sessionMeta) string {
	if md.ParentID != "" {
		if pm, ok := meta[md.ParentID]; ok {
			if pm.WorkspaceRoot != "" {
				return pm.WorkspaceRoot
			}
			return workspaceRootOf(pm.Cwd, pm.CloneOf)
		}
	}
	return workspaceRootOf(md.Cwd, md.CloneOf)
}

// boxEntryLauncher is the command a box's token MCP server runs: the box
// image's agentbox-env. A Library server is resolved and composed with the
// same one.
const boxEntryLauncher = bundle.EntryLauncher

// tokenServers is the MCP servers the bound token entries declare, in entry
// order, and drops with one row added for each entry whose server cannot be
// built (an extra it names is not bound). drops is never modified.
func tokenServers(bs config.Bindings, drops []bundle.Drop) ([]bundle.EntryServer, []bundle.Drop) {
	bound := make(map[string]bool, len(bs.Tokens))
	for _, e := range bs.Tokens {
		bound[e.Name] = true
	}
	var entries []bundle.EntryServer
	drops = slices.Clone(drops)
	for _, e := range bs.Tokens {
		if e.MCP == nil {
			continue
		}
		args, err := config.EntryMCPArgs(e, bound)
		if err != nil {
			drops = append(drops, bundle.Drop{Kind: "mcp", Name: e.MCP.Server, Reason: err.Error()})
			continue
		}
		entries = append(entries, bundle.EntryServer{Server: e.MCP.Server, Entry: e.Name, Command: e.MCP.Command, Args: args})
	}
	return entries, drops
}

// hostDefaultPath is the PATH of a bound Host session whose env has none: the
// launcher's own default. A variable, so a test can name a folder it planted.
var hostDefaultPath = "/usr/local/bin:/usr/bin:/bin"

// withDefaultPath is env with hostDefaultPath when it has no PATH, or an empty
// one. The shim dir goes before the PATH, and an empty entry after it is the
// current folder: a file of the project would be a command of the session. Never
// nil.
func withDefaultPath(env []string) []string {
	if envValue(env, "PATH") != "" {
		return env
	}
	return append(withoutEnv(env, []string{"PATH"}), "PATH="+hostDefaultPath)
}

// hostAgentFlags is what a bound Host session's agent is handed that depends
// on its host dir (#360): the session's own mcp.json when a token entry
// declares an MCP server whose command is on the session PATH (D6), and the
// credential note (D5). The flags are appended to the spawn's: a profile's own
// --mcp-config stays, and --strict-mcp-config is never added, so the user's
// own servers keep working. drops is what the caller holds; the result adds a
// row for each server left out.
func hostAgentFlags(brk BrokerHooks, id, dir, bin string, bs config.Bindings, own []string, env []string, drops []bundle.Drop) ([]string, []bundle.Drop, error) {
	var flags []string
	if takesMCPConfig(bin) && len(bs.Tokens) > 0 {
		entries, d := tokenServers(bs, drops)
		drops = d
		var kept []bundle.EntryServer
		for _, e := range entries {
			if !hostCommandFound(env, e.Command) {
				drops = append(drops, bundle.Drop{Kind: "mcp", Name: e.Server,
					Reason: "command " + e.Command + " was not found on this session's PATH"})
				continue
			}
			kept = append(kept, e)
		}
		if len(kept) > 0 {
			// Nothing is probed again (the commands were looked up just above) and
			// there is no image or host server set to merge: the agent reads the
			// user's own config itself.
			servers, d := bundle.ComposeSessionMCP(nil, nil, nil, drops, kept, filepath.Join(dir, "bin", "agentbox-env"))
			doc, err := bundle.MarshalSessionMCP(servers)
			if err != nil {
				return nil, nil, err
			}
			path, err := brk.WriteHostMCP(id, doc)
			if err != nil {
				return nil, nil, err
			}
			flags, drops = append(flags, "--mcp-config", path), d
		}
	}
	if appendsSystemPrompt(bin) {
		if note := hostCredGuidance(bs, own); note != "" {
			flags = append(flags, "--append-system-prompt", note)
		}
	}
	return flags, drops, nil
}

// hostCommandFound reports whether an MCP server's command is an executable
// the session will find: on its own PATH (the daemon's is never used), or an
// absolute path.
func hostCommandFound(env []string, cmd string) bool {
	if strings.Contains(cmd, "/") {
		fi, err := os.Stat(cmd)
		return filepath.IsAbs(cmd) && err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0
	}
	return launcher.SessionLookPath(env, cmd) != ""
}

// hasTokenMCP reports whether any bound entry declares a box-side MCP server.
func hasTokenMCP(ts []config.StaticToken) bool {
	return slices.ContainsFunc(ts, func(e config.StaticToken) bool { return e.MCP != nil })
}

// bindingKinds lists the kinds of binding present, in a fixed order.
func bindingKinds(bs config.Bindings) []string {
	var k []string
	if bs.AWS != nil || len(bs.AWSConns) > 0 {
		k = append(k, "AWS")
	}
	if bs.GitHub != nil {
		k = append(k, "GitHub")
	}
	if len(bs.Tokens) > 0 {
		k = append(k, "token")
	}
	return k
}

// addsKinds reports whether guard (config.HostGuardrail) has a credential kind
// that acked, the kinds an earlier start was let through with, lacks. A nil
// acked is not known, and nothing is compared.
func addsKinds(guard, acked []string) bool {
	return acked != nil && slices.ContainsFunc(guard, func(g string) bool {
		return !slices.Contains(acked, strings.TrimSuffix(g, " binding"))
	})
}

// hostKindsRefusal refuses to carry a session's acknowledgement to credentials
// it was not given for. A person reads it, so it names where to pick Host again.
func hostKindsRefusal(agent string) error {
	return refusal(agent + " now has credentials this session did not start with. Start it from New session to pick Host again.")
}

// hostAckRefusal is the refusal of a host spawn that has not confirmed what the
// host run changes: the bindings it keeps as its default credentials (guard,
// config.HostGuardrail) and what it drops (config.HostDrops). With no guardrail
// it is the drops wording from before #360.
func hostAckRefusal(agent string, guard, drops []string) error {
	const confirm = "; confirm to start it there (host_drops_bindings: true)"
	if len(guard) == 0 {
		return profileRefusal(agent, "on the host this profile runs without its "+config.JoinKinds(drops)+confirm)
	}
	kinds := make([]string, len(guard))
	for i, g := range guard {
		kinds[i] = strings.TrimSuffix(g, " binding")
	}
	msg := fmt.Sprintf("profile %q runs on Host with %s as the default credentials, not a limit", agent, config.BindingPhrase(kinds))
	if len(drops) > 0 {
		msg += ", and without its " + config.JoinKinds(drops)
	}
	return refusal(msg + confirm)
}

// bindingPrechecks runs what a bound spawn checks before its credential files
// are written, on either tier: a GitHub binding's Apps are usable, an
// sso_direct connection passes the read-only gate, and the base roles are
// probed (a warning, never a gate). It returns the base-role results and the
// gate's per-key info; *watched is set once a key is watched for a re-probe,
// which a spawn that fails afterwards must Forget.
func bindingPrechecks(brk BrokerHooks, bs config.Bindings, id, agent string, host bool, watched *bool) (map[string]awsprobe.Result, map[string]ssoSpawnInfo, error) {
	if bs.GitHub != nil {
		// Doctor-style and secret-free, so its message can be shown as is.
		if err := brk.CheckGitHub(*bs.GitHub); err != nil {
			if errors.Is(err, credref.ErrLocked) {
				// A key in the locked store: say so (423), not a containment failure.
				return nil, nil, fmt.Errorf("%w (GitHub App key, profile %q)", launcher.ErrStoreLocked, agent)
			}
			var ue *secretstore.UnavailableError
			if errors.As(err, &ue) {
				// The Keychain did not give the key: 503 with the fix, not a containment failure.
				return nil, nil, fmt.Errorf("%w: %w (GitHub App key, profile %q)", launcher.ErrStoreUnavailable, ue, agent)
			}
			if host {
				return nil, nil, hostBindRefusal(fmt.Sprintf("profile %q: %v", agent, err), err)
			}
			return nil, nil, fmt.Errorf("%w: profile %q: %w", box.ErrBoxUnavailable, agent, err)
		}
	}
	if bs.AWS == nil && len(bs.AWSConns) == 0 {
		return nil, nil, nil
	}
	// An sso_direct binding hands the agent the human's own permission-set
	// credentials, so unlike an assumed role it is refused unless the read-only
	// gate says so. A passed gate is a definite base result for its key.
	gated, ssoInfo, err := gateSSODirect(brk, bs, agent, host)
	if err != nil {
		return nil, nil, err
	}
	// Warn, never block: the probe has no error, only results.
	baseAccess := brk.ProbeBase(id, agent, bs)
	if baseAccess == nil {
		baseAccess = map[string]awsprobe.Result{}
	}
	maps.Copy(baseAccess, gated)
	if keys := awsprobe.NeedsRecheck(baseAccess, awsKeysOf(bs)); len(keys) > 0 {
		brk.WatchBase(id, keys)
		*watched = true
	}
	return baseAccess, ssoInfo, nil
}

// envValue is the value exec would give name from env (the last entry wins),
// "" when it is not set.
func envValue(env []string, name string) string {
	v := ""
	for _, kv := range env {
		if rest, ok := strings.CutPrefix(kv, name+"="); ok {
			v = rest
		}
	}
	return v
}

// bindingKind names a binding set for a refusal: "an AWS binding", "a GitHub
// binding", "a token binding", or for several "AWS and GitHub bindings" /
// "AWS, GitHub and token bindings". The wording lives in config, which also
// words the host-tier refusal for a profile.
func bindingKind(bs config.Bindings) string {
	return config.BindingPhrase(bindingKinds(bs))
}

// bindingNames is bindingKind without the article, for "preparing X access".
func bindingNames(bs config.Bindings) string {
	if k := bindingKinds(bs); len(k) > 0 {
		return config.JoinKinds(k)
	}
	return "AWS"
}

// brokerForget drops the broker state of a session that needed the broker
// (cached credentials, stats, its open MCP streams) once it has left the
// registry. Called after the delete, so the broker's lookup already refuses
// the id.
func (m *Manager) brokerForget(s *Session) {
	if !needsBroker(s.Bindings(), s.Library) {
		return
	}
	m.mu.Lock()
	brk := m.broker
	m.mu.Unlock()
	if brk != nil {
		brk.Forget(s.ID)
	}
}

// brokerRevoke revokes a session's GitHub tokens at GitHub the moment its agent
// has exited, rather than when retention prunes it: nothing is left to use
// them, and they would otherwise live on for up to the retention window. It
// returns at once (the broker revokes in the background) and is a no-op for a
// session without a GitHub binding.
func (m *Manager) brokerRevoke(s *Session) {
	if s.GitHub == nil {
		return
	}
	m.mu.Lock()
	brk := m.broker
	m.mu.Unlock()
	if brk != nil {
		brk.RevokeGitHub(s.ID)
	}
}

// egressForget drops a session's proxy state (counters, open tunnels).
// Like brokerForget it runs after the registry delete, so the proxy's session
// lookup already reports the id as not live: a CONNECT that races the end is
// refused, not re-admitted after the forget.
func (m *Manager) egressForget(s *Session) {
	if s.EgressNonce == "" {
		return
	}
	m.mu.Lock()
	eg := m.egress
	m.mu.Unlock()
	if eg != nil {
		eg.Forget(s.ID)
	}
	// The box lost a member: its meet may widen back to the others' (#95).
	m.refreshEgressBox(s)
}

// withoutEnv drops every "NAME=..." entry whose NAME is listed.
func withoutEnv(env, names []string) []string {
	drop := make(map[string]bool, len(names))
	for _, n := range names {
		drop[n] = true
	}
	out := env[:0:0]
	for _, kv := range env {
		if i := strings.IndexByte(kv, '='); i > 0 && drop[kv[:i]] {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// releaseBoxNamed tells the box layer one session for this box is gone. Safe
// with an empty name (host tier) or no box layer.
func (m *Manager) releaseBoxNamed(name string) {
	if name == "" {
		return
	}
	m.mu.Lock()
	boxes := m.boxes
	m.mu.Unlock()
	if boxes != nil {
		boxes.ReleaseBox(name)
	}
}

// LiveBoxCounts is the registry's view, per box, of sessions that have not
// exited, for the box sweep. A detached session counts: its agent still runs.
func (m *Manager) LiveBoxCounts() map[string]int {
	m.mu.Lock()
	ss := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		ss = append(ss, s)
	}
	m.mu.Unlock()
	out := map[string]int{}
	for _, s := range ss {
		if s.Runtime != config.RuntimeBox || s.Box == "" || s.Exited() {
			continue
		}
		out[s.Box]++
	}
	return out
}

// LiveSessionBoxes maps every session that has not exited to the name of the
// box it runs in ("" for a host session), for the resource sampler. Nested
// shells are included. Names come from the registry, so no docker call.
func (m *Manager) LiveSessionBoxes() map[string]string {
	m.mu.Lock()
	ss := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		ss = append(ss, s)
	}
	m.mu.Unlock()
	out := make(map[string]string, len(ss))
	for _, s := range ss {
		if s.Exited() {
			continue
		}
		out[s.ID] = s.Box
	}
	return out
}

// SurvivingSessions is every session whose agent Reconcile found running, also
// one it could not reattach: that agent runs on, and is no session here. known is
// false when Reconcile has not looked or could not tell. It is for a clean-up at
// startup that must leave a running agent's files alone.
func (m *Manager) SurvivingSessions() (ids map[string]bool, known bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.survived), m.survivedKnown
}

// releaseSessionBox releases a session's box exactly once, however the session
// ended. Both the retention goroutine and Kill call this.
func (m *Manager) releaseSessionBox(s *Session) {
	if s.Runtime != config.RuntimeBox {
		return
	}
	s.releaseOnce.Do(func() {
		// Announce the exit scan before the release (a box stop may follow at once).
		s.setHandbackEnd(m.handbackBegin(s))
		m.sessionEndedInBox(s)
		m.releaseBoxNamed(s.Box)
		m.brokerReleaseBox(s)
		m.endLibrary(s.Box, s.ID)
		m.releaseToolFolders(s.ID)
	})
	// Not once: a Kill calls this after it removed the session's record, and the
	// call of the retention goroutine can come just before, when the record still
	// keeps the tool versions (KeepsTool).
	if h := m.StoreTools(); h != nil {
		h.SessionEnded()
	}
}

// releaseSessionHost removes a Host session's Library folder, and gives back a
// HostBroker session's own broker socket and removes its dir in CuliBox's data dir, exactly once, however the session
// ended. Called next to releaseSessionBox, and like it never for a session that
// merely detached: its agent still runs and gets another client.
// The id is never issued twice (nextIDLocked), so no later spawn can own this
// dir while it is removed.
func (m *Manager) releaseSessionHost(s *Session) {
	if s.Runtime != config.RuntimeBox {
		s.hostLibraryOnce.Do(func() { m.endHostLibrary(s.ID) })
	}
	if !s.HostBroker {
		return
	}
	s.hostReleaseOnce.Do(func() {
		m.mu.Lock()
		brk := m.broker
		m.mu.Unlock()
		if brk != nil {
			brk.ReleaseHost(s.ID, true)
		}
	})
}

// sessionEndedInBox tells a box layer that tracks it (the macOS guard locks'
// display) which session ended in the box. Before releaseBoxNamed, which may
// remove the box.
func (m *Manager) sessionEndedInBox(s *Session) {
	if s.Box == "" {
		return
	}
	m.mu.Lock()
	boxes := m.boxes
	m.mu.Unlock()
	if se, ok := boxes.(interface{ SessionEnded(box, sessionID string) }); ok {
		se.SessionEnded(s.Box, s.ID)
	}
}

// brokerReleaseBox gives back the reference on the box's broker socket that the
// session holds, if it holds one. Called once, from releaseSessionBox.
func (m *Manager) brokerReleaseBox(s *Session) {
	if s.brokerBox == "" {
		return
	}
	m.mu.Lock()
	brk := m.broker
	m.mu.Unlock()
	if brk != nil {
		brk.ReleaseBox(s.brokerBox)
	}
}

// startProcess creates the OS process + PTY for a session and returns where its
// output is read from. With a backend the agent runs under abduco (survives
// restart) and the daemon holds an abduco client's PTY; without one the daemon
// owns the agent PTY directly (ephemeral). Either way the PTY is read from before
// its process starts, so a fast exit cannot lose its output on macOS (ptyrun, #415).
//
// A shell is created attached (AttachedCreator): the page types a saved command
// only into a shell that turned bracketed paste on, and a shell does that with its
// first prompt, at once. Everything else keeps Create, then Attach.
func (m *Manager) startProcess(id string, spec launcher.SpawnSpec, argv, env []string, shell bool) (*exec.Cmd, *os.File, io.Reader, error) {
	if ac, ok := m.backend.(AttachedCreator); ok && shell {
		return ac.CreateAttached(id, spec.Cwd, argv, env, 24, 80) // never Kill(id) here: a refused id can be a live session's
	}
	if m.backend != nil {
		if err := m.backend.Create(id, spec.Cwd, argv, env); err != nil {
			// Create may fail after abduco created the session (e.g. an agent that
			// exits within the readiness poll). Tear down so we never leak it.
			_ = m.backend.Kill(id)
			return nil, nil, nil, err
		}
		cmd, ptmx, out, err := m.backend.Attach(id, 24, 80)
		if err != nil {
			_ = m.backend.Kill(id) // tear down a session the user never saw start
			return nil, nil, nil, err
		}
		return cmd, ptmx, out, nil
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	if spec.Cwd != "" {
		cmd.Dir = spec.Cwd
	}
	cmd.Env = env
	ptmx, out, err := ptyrun.Start(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("session: start pty: %w", err)
	}
	return cmd, ptmx, out, nil
}

// watchRetention gets a session that loses its client another one (reconnect),
// until it ends. It then retains the exited session (so the user can read why it
// died) and prunes it. An explicit Kill closes `removed` to skip the wait.
// `Done()` fires on finalize (agent exit OR kill), detached or not.
func (m *Manager) watchRetention(id string, sess *Session) {
	go func() {
		m.watchClient(sess)
		// Finalized (agent exited or killed) → retain then prune.
		// Release only on finalize. A DETACHED session's agent is still
		// alive inside its box, so releasing there would arm the idle timer
		// and stop the box under a session we intend to recover.
		m.releaseSessionBox(sess) // announces the exit scan first (handbackBegin), whichever path releases
		m.releaseSessionHost(sess)
		m.releaseAppOpen(sess)
		m.brokerRevoke(sess)
		m.touchPast(sess)
		// The box's meet no longer counts this session (#95): a widening
		// it held back applies now, not after the retention.
		go m.refreshEgressBox(sess)
		go m.returnWork(sess, ReturnOnExit)
		go m.endAgentAtExit(sess)
		go func() {
			defer sess.takeHandbackEnd()()
			m.handbackWork(sess)
		}()
		// An exit that stands for endedSettle is recorded as the end, so a
		// reboot can tell it from a session the machine took down. After
		// the shutdown signal nothing is recorded: the reboot killed it.
		sess.mu.Lock()
		exitAt := sess.exitAt
		sess.mu.Unlock()
		time.AfterFunc(m.endedSettle, func() {
			select {
			case <-sess.removed:
				return
			default:
			}
			if m.shuttingDown.Load() {
				return
			}
			m.mu.Lock()
			sc := m.sidecar
			m.mu.Unlock()
			if sc != nil {
				sc.setEndedAt(id, exitAt)
			}
		})
		select {
		case <-time.After(m.retention):
		case <-sess.removed:
			return
		}
		m.pruneExited(id, sess)
	}()
}

// pruneExited drops an exited session for good: removeSession's teardown (its
// finalize and releases are no-ops here, the exit already ran them), then any
// lingering abduco server or socket. Closing s.removed makes the settle timer
// and a MarkSeen timer bail out. It is the tail of the retention wait and the
// timer of a restored ended row.
func (m *Manager) pruneExited(id string, s *Session) {
	m.removeSession(id, s)
	m.mu.Lock()
	backend := m.backend
	m.mu.Unlock()
	if backend != nil {
		_ = backend.Kill(id) // idempotent: remove the pidfile + any lingering server/socket
	}
}

// MarkSeen starts the retention clock of every ended row Reconcile restored.
// The web layer calls it when a signed-in browser loads the session list: the
// service starts at boot and the user may come back much later, so a clock
// from the start could expire a row unseen. Only the first call does anything;
// stopped rows have no retention. A row the user removed before its timer
// fires is left alone.
func (m *Manager) MarkSeen() {
	m.seenOnce.Do(func() {
		m.mu.Lock()
		var rows []*Session
		for _, s := range m.sessions {
			s.mu.Lock()
			ended := s.restoredEnded
			s.mu.Unlock()
			if ended {
				rows = append(rows, s)
			}
		}
		m.mu.Unlock()
		for _, s := range rows {
			time.AfterFunc(m.retention, func() {
				select {
				case <-s.removed:
					return
				default:
				}
				m.pruneExited(s.ID, s)
			})
		}
	})
}

// BeginShutdown records that the daemon received its shutdown signal. From then
// on an agent exit is not marked ended: a reboot kills boxed agents while the
// daemon is still draining, and those sessions are stopped, not ended.
//
// The terminal modes are recorded here too: what follows can take a minute, and may
// be cut short.
func (m *Manager) BeginShutdown() {
	m.shuttingDown.Store(true)
	m.recordTermModes()
}

// BoxedCwds returns the working directory of every boxed session, retained and
// exited ones included (the tree a box wrote stays untrusted after it exits),
// without List's per-session transcript peek. It is the fs API's containment
// feed and runs on every /api/fs request, so it only reads fields under m.mu:
// no I/O. Empty cwds are dropped; duplicates are the caller's to drop.
func (m *Manager) BoxedCwds() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, s := range m.sessions {
		if s.Runtime == config.RuntimeBox && s.Cwd != "" {
			out = append(out, s.Cwd)
		}
	}
	return out
}

// List returns all sessions, oldest first.
func (m *Manager) List() []Info {
	brk := func() BrokerHooks {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.broker
	}()
	storeLocked := func() func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.storeLocked
	}()
	costSrc := func() CostSource {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.costSrc
	}()
	sampled := time.Now() // no reading below is older than this (stampState)
	// The critical section is a closure so the unlock is a defer again: it used
	// to be an explicit Unlock (so PeekFor, which takes the same non-reentrant
	// mutex, could run after it), which meant a panic inside s.Info() would
	// leave m.mu held forever and wedge every spawn, kill, get and list for the
	// process lifetime. The closure keeps BOTH properties, and makes "no early
	// return between Lock and Unlock" structural rather than a rule to remember.
	// Conversation histories are copied inside the critical section (s.mu under
	// m.mu is the order Info() already takes) and priced after it: CostOf takes
	// the analytics lock, which is never held together with a session lock.
	type history struct {
		ids      []string
		complete bool
	}
	histories := map[string]history{}
	type ptyQuiet struct {
		act    string        // the silent-PTY activity
		silent time.Duration // how long the PTY has been silent
	}
	quiet := map[string]ptyQuiet{} // per session, for regActivity
	var repliesOn bool
	sessOf := map[string]*Session{} // for stampState, after m.mu is released
	boxOf := map[string]string{}    // per live boxed session, for the guard check
	out := func() []Info {
		m.mu.Lock()
		defer m.mu.Unlock()
		repliesOn = m.repliesOn
		o := make([]Info, 0, len(m.sessions))
		for _, s := range m.sessions {
			i := s.Info()
			// Bin is written under m.mu (ResolveBins), so this is the one place
			// it can be read without racing.
			i.Claude = isClaudeBin(s.Bin)
			i.RestartBlocked = m.restartBlockedLocked(s)
			i.AgentPrompt = launcher.AcceptsPrompt(s.Bin)
			i.ShellPrompt = launcher.AcceptsCommand(s.Bin)
			i.Resumable = i.Exited && m.restartResume(s.Agent, s.Bin, s.lastConversation()) != ""
			if s.appOpen != nil { // G3: no Restart, no resume (restartCounted refuses it)
				i.RestartBlocked, i.Resumable = ErrNotRestartable.Error(), false
			}
			if costSrc != nil && i.Claude {
				ids, complete := s.conversations()
				histories[i.ID] = history{ids, complete}
			}
			q, silent := s.quietActivity()
			quiet[i.ID] = ptyQuiet{q, silent}
			sessOf[i.ID] = s
			if s.Runtime == config.RuntimeBox && s.Box != "" && !i.Exited {
				boxOf[i.ID] = s.Box
			}
			o = append(o, i)
		}
		return o
	}()
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	// Summaries and needs are filled AFTER m.mu is released. PeekFor takes the
	// same non-reentrant mutex, so filling them inside the loop above deadlocks
	// the daemon on the first poll.
	var storeIsLocked *bool
	// The box layer's DroppedGuards and EgressProblem take the box layer's own
	// lock, so they are called here, after m.mu is released, and never inside the
	// critical section.
	var droppedIn func(string) []string
	var noNetwork func(string) string
	if len(boxOf) > 0 {
		m.mu.Lock()
		boxes := m.boxes
		m.mu.Unlock()
		if dg, ok := boxes.(interface{ DroppedGuards(box string) []string }); ok {
			droppedIn = dg.DroppedGuards
		}
		if ep, ok := boxes.(interface{ EgressProblem(box string) string }); ok {
			noNetwork = ep.EgressProblem
		}
	}
	droppedByBox := map[string][]string{}
	for i := range out {
		if b := boxOf[out[i].ID]; b != "" && noNetwork != nil {
			out[i].BoxNetwork = noNetwork(b)
		}
		if b := boxOf[out[i].ID]; b != "" && droppedIn != nil {
			paths, seen := droppedByBox[b]
			if !seen {
				paths = droppedIn(b)
				droppedByBox[b] = paths
			}
			out[i].GuardDropped = guardDroppedFor(paths, out[i].Cwd, out[i].CwdResolved)
		}
		// A cost is shown only for a history known to be whole: a partial sum
		// would understate it. A known conversation with no cost ingested yet is
		// a real $0.00 (ingest lags the transcript), so it is present. A whole
		// history with no conversation at all is absent: we never saw one (the
		// registry may never validate), so $0.00 would be a guess.
		if h, ok := histories[out[i].ID]; ok && h.complete && len(h.ids) > 0 {
			c := costSrc.CostOf(h.ids)
			out[i].CostUSD = &c
		}
		p, ok, reg := m.peekAndReg(out[i].ID)
		out[i].AgentUpdate = m.agentUpdate(sessOf[out[i].ID], m.versions.get)
		blocked := reg == regStatusWaiting
		if ok {
			out[i].Summary = summaryLine(p.Text)
		}
		q := quiet[out[i].ID]
		// SendMessage's own verdict, judged on the PTY activity BEFORE the
		// registry folds into it. A non-agent session has no transcript, so
		// replyGate refuses it as SendMessage's agent check does.
		ready := repliesOn
		if ready {
			ready, _ = replyGate(out[i].Replyable, out[i].Activity, reg, q.silent, p, ok)
		}
		out[i].ReplyReady = &ready
		out[i].Activity, out[i].ActivitySource = regActivity(out[i].Activity, q.act, reg, q.silent)
		out[i].Activity, out[i].Need, out[i].Ask = needOf(out[i].Activity, out[i].Claude, p, ok, blocked)
		if out[i].Need == "turn" && out[i].Runtime == config.RuntimeBox {
			out[i].Page, out[i].PageWritten = p.page, p.pageWritten
		}
		if out[i].Need == "ask" && out[i].Replyable && blocked && ok && out[i].Box == "" { // boxed: ErrBoxedYes
			out[i].AskFull = p.AskFull
		}
		if brk != nil && (out[i].AWS != nil || len(out[i].AWSConnections) > 0) {
			st := awsState{}
			st.until, st.conn, st.sso = brk.AWSState(out[i].ID)
			if len(out[i].AWSConnections) > 0 {
				st.conns = brk.AWSConnState(out[i].ID)
			}
			applyAWSState(&out[i], st)
		}
		// Read the store only for a session the broker actually refused, and
		// at most once per list.
		if brk != nil && storeLocked != nil && !out[i].Exited && out[i].Need != "ask" && brk.StoreLockedFor(out[i].ID) {
			if storeIsLocked == nil {
				v := storeLocked()
				storeIsLocked = &v
			}
			if *storeIsLocked {
				applyStoreNeed(&out[i])
			}
		}
		if s := sessOf[out[i].ID]; ok && s.hostSignIn != "" && !out[i].Exited {
			if was := m.noteRefusedSignIn(s, p.LoginRefused != ""); p.LoginRefused != "" {
				applyLoginNeed(&out[i], p.LoginRefused, m.loginCardOf(s.hostSignIn, was))
			}
		}
		// After the sign-in and store raises above: Need is final here, so Background
		// can never accompany an "sso", "store_locked" or "login" need.
		out[i].Background = backgroundTurn(reg, out[i].Need)
		out[i].Attention = attentionOf(out[i])
		since := sessOf[out[i].ID].stampState(stateWord(out[i]), voidsDone(out[i]), sampled, time.Now())
		if !since.IsZero() {
			out[i].StateSince = &since
		}
	}
	listed := time.Now()
	m.listedAt.Store(&listed)
	return out
}

// guardDroppedFor writes each dropped guard path relative to the first base it
// is inside (the session's cwd, then its resolved form: the box layer reports
// real paths), else as it is. Nil for none.
func guardDroppedFor(paths []string, bases ...string) []string {
	if len(paths) == 0 {
		return nil
	}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		shown := p
		for _, b := range bases {
			if b == "" {
				continue
			}
			if rel, err := filepath.Rel(b, p); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				shown = rel
				break
			}
		}
		out = append(out, shown)
	}
	return out
}

// applyStoreNeed marks a session that waits on the operator to unlock the
// encrypted store. Lower than "sso" and never over "ask", whose card has a
// prompt to answer. Activity is left alone: the row keeps saying what the agent
// is doing. An exited session needs nothing.
func applyStoreNeed(in *Info) {
	if in.Exited || in.Need == "ask" || in.Need == "sso" {
		return
	}
	in.Need = "store_locked"
}

// awsState is the broker's state for one listed session (BrokerHooks.AWSState
// and, for a session with connections, AWSConnState).
type awsState struct {
	until     time.Time         // end of the live write window; zero = none
	conn, sso string            // the window's connection ("" = legacy); the sign-in key awaited
	conns     map[string]string // named connection -> the sign-in key it awaits
}

// applyAWSState folds the broker's state into a listed bound session. A
// pending sign-in makes Need "sso" — over "" and "turn", never over "ask",
// whose card has a prompt to answer — for any bound session, claude or not.
// Activity is left alone: the row keeps saying what the agent is doing. An
// exited session shows no write window: nothing can mint with it any more.
// A session with connections shows the window on the connection it is for
// and each expired sign-in on its own connection.
func applyAWSState(in *Info, st awsState) {
	window := !st.until.IsZero() && !in.Exited
	needSSO := false
	switch {
	case in.AWS != nil:
		if window {
			u := st.until
			in.AWS.ElevatedUntil = &u
		}
		in.AWS.SSOExpired = st.sso
		needSSO = st.sso != ""
	case len(in.AWSConnections) > 0:
		for i := range in.AWSConnections {
			c := &in.AWSConnections[i]
			if window && c.Name == st.conn {
				u := st.until
				c.ElevatedUntil = &u
			}
			c.SSOExpired = st.conns[c.Name]
			needSSO = needSSO || c.SSOExpired != ""
		}
	default:
		return
	}
	if needSSO && in.Need != "ask" {
		in.Need = "sso"
	}
}

// Get returns a live session by id.
func (m *Manager) Get(id string) (*Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	return s, ok
}

// DetachAll releases every attach client the daemon owns, leaving the agents
// running under the backend. It returns how many it released.
//
// This exists because the daemon must not rely on the kernel to clean up after
// it. When the daemon exits, the PTY masters it holds close, and SIGHUP goes
// only to each terminal's FOREGROUND process group. An attach client that is not
// the foreground group at that instant gets no signal, keeps its now-hung-up
// slave as stdin, and abduco's select/read loop then spins at 100% CPU forever —
// observed in the wild as four orphans burning a core each for 11.5 hours.
//
// Without a backend there is nothing to detach FROM: cmd is the agent itself,
// and killing it here would destroy the very thing a restart is meant to
// preserve. So this is a no-op in that mode, by design.
func (m *Manager) DetachAll() int {
	if m.backend == nil {
		return 0
	}
	// No lost client is replaced from here on, and an attempt that is starting one
	// right now has recorded it once the lock is ours (startClient).
	m.detaching.Store(true)
	m.attachMu.Lock()
	m.attachMu.Unlock() //nolint:staticcheck // taken only to wait
	m.recordTermModes()
	m.mu.Lock()
	sessions := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.mu.Unlock()

	n := 0
	for _, s := range sessions {
		s.mu.Lock()
		clients := [2]*client{s.client, s.trying}
		s.mu.Unlock()
		for _, c := range clients {
			// SIGKILL, not SIGTERM: this runs on the way out with no time to wait,
			// and an attach client has no state worth flushing — the agent's state
			// lives in the backend, on the other side of the socket.
			if c != nil && c.signal(syscall.SIGKILL) == nil {
				n++
			}
		}
	}
	return n
}

// Kill terminates the session and removes it immediately (a user-initiated kill
// needs no retention). With a backend, abduco.Kill tears down the agent group +
// server (TERM→KILL inside the adapter) and we finalize DIRECTLY — never waiting
// on `done`, so a `detached` session (which has no live reaper) cannot hang the
// call. Without one, we signal the process group and wait as before.
func (m *Manager) Kill(id string) error { return m.KillAs(id, "culibox") }

// KillAs is Kill for a caller that has a name: actor goes on the
// session_end_not_home row (#427) when the session is a clone's and work is not
// home. The counts are read before anything is touched; the row is written
// best-effort in a goroutine, so ending never waits on the store or fails on it.
func (m *Manager) KillAs(id, actor string) error {
	m.mu.Lock()
	s, ok := m.sessions[id]
	if ok {
		s.markEnded() // in this critical section: see endedMeanwhile
	}
	m.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	s.noMoreClients()
	m.auditEndNotHome(s, actor)
	// Signals do not cross `docker exec`: killing the host-side client leaves the
	// agent running inside a box that other sessions keep alive. Reach the real
	// process first, then tear down the host side.
	if s.Runtime == config.RuntimeBox {
		m.endAgent(s, true)
	}
	// A restored session takes this path too: a record comes back stopped
	// whenever abduco has no live session (abduco killed without a reboot, an
	// in-box process outliving its docker exec client), so an agent may still
	// run. KillSession and abduco's Kill are safe on a gone pid or container
	// (abduco Kill with no pidfile returns ErrNotFound and touches nothing).
	switch {
	case m.backend != nil:
		_ = m.backend.Kill(id)
	default:
		_ = s.signal(syscall.SIGTERM)
		select {
		case <-s.done:
		case <-time.After(3 * time.Second):
			_ = s.signal(syscall.SIGKILL)
			<-s.done
		}
	}
	m.removeSession(id, s)
	return nil
}

// removeSession drops a session that is already stopped (killed, or exited and
// being replaced by Restart) from everything the daemon tracks. Shared so the
// teardown list cannot drift between Kill and Restart.
func (m *Manager) removeSession(id string, s *Session) {
	s.noMoreClients()
	if ptmx := s.tty(); ptmx != nil { // a restored or detached session has none
		_ = ptmx.Close()
	}
	m.mu.Lock()
	delete(m.sessions, id)
	left := m.keepLeftLocked(s)
	sc := m.sidecar
	m.mu.Unlock()
	m.peekForget(id) // the cached transcript parse dies with the session
	m.timelineForget(id)
	m.brokerForget(s)
	m.egressForget(s)
	switch {
	case sc != nil && left:
		sc.recordLeft(s)
	case sc != nil:
		sc.remove(id)
	}
	s.finalize()                                  // close done uniformly (live/exited/detached)
	s.removedOnce.Do(func() { close(s.removed) }) // let the retention goroutine exit now
	// Release here too, not only from the retention goroutine, which can still be
	// busy with an attempt to attach again: an ended session holds nothing once
	// this returns. releaseSessionBox is once-guarded, so both still count exactly
	// one release.
	m.releaseSessionBox(s)
	m.releaseSessionHost(s)
	m.releaseAppOpen(s)
}

// Reconcile rebuilds the registry from surviving abduco sessions after a daemon
// restart: it re-attaches every live session, keeps each sidecar entry whose agent
// died while the daemon was down as an exited row (stopped, or ended when the
// record has ended_at; restoreDead), adopts sockets with no sidecar (agent from
// the id), and seeds the per-agent counters so a fresh spawn cannot collide with
// a recovered id (ids are never reissued: nextIDLocked, session-ids.json). Last
// it sweeps the Host session dirs no live session owns. Without a backend no
// session survived a restart, so that sweep is all it does.
func (m *Manager) Reconcile() error {
	if m.backend == nil {
		m.mu.Lock()
		m.survivedKnown = true
		m.mu.Unlock()
		m.sweepHostDirs(nil)
		m.toolsKnown()
		return nil
	}
	live, err := m.backend.List()
	if err != nil {
		return err
	}
	// abduco keeps a session's socket after the inner agent exits (until a client
	// consumes the exit status), so "listed" != "alive". Partition on InnerAlive:
	// genuinely-alive sockets are re-attached; exited-but-lingering ones are torn
	// down (unlink the socket + server) so they don't resurrect as live→exited.
	aliveSet := make(map[string]bool, len(live))
	var aliveIDs []string
	for _, id := range live {
		if m.backend.InnerAlive(id) {
			aliveSet[id] = true
			aliveIDs = append(aliveIDs, id)
		} else {
			_ = m.backend.Kill(id)
		}
	}

	m.mu.Lock()
	m.survived, m.survivedKnown = maps.Clone(aliveSet), true
	sc := m.sidecar
	m.mu.Unlock()

	var meta map[string]sessionMeta
	if sc != nil {
		// A record with no genuinely-alive session behind it is NOT dropped: it
		// comes back below as a stopped or ended row (a reboot killed its agent).
		meta = sc.all()
		m.restoreLeft(sc, meta, aliveSet, time.Now())
	}
	aliveIDs = m.endAppOpenRecords(sc, meta, aliveSet, aliveIDs) // G5: an app's Open session never comes back

	// Before any session is attached: what one does as it comes back (its work
	// returns) must see the folders of all. A session whose attach fails keeps
	// them too, since its agent still runs.
	for _, id := range aliveIDs {
		m.holdToolFolders(id, meta[id].ToolFolders)
	}

	// Adopt every surviving box BEFORE attaching anything. Attaching can fail,
	// and Reconcile deliberately leaves such an abduco session running for a
	// later restart — so its container must survive too. Adoption keyed on
	// abduco liveness (the real source of truth for "the agent is alive"), never
	// on whether re-attaching happened to work.
	m.adoptSurvivingBoxes(aliveIDs, meta)

	for _, id := range aliveIDs {
		md, ok := meta[id]
		if !ok { // orphan-adopt: recover the agent name from the id
			agent, _, parsed := parseID(id)
			if !parsed {
				agent = "unknown"
			}
			md = sessionMeta{Agent: agent, Created: time.Now(), createdGuessed: true, ToolsUnknown: true}
			if sc != nil {
				sc.put(id, md)
			}
		}
		md = m.dropOrphanParent(sc, id, md, meta, aliveSet)
		if md.WorkspaceRoot == "" {
			// A record from before workspace_root: computed here, once per load.
			md.WorkspaceRoot = workspaceRootOfMeta(md, meta)
		}
		if err := m.reattach(id, md); err != nil {
			// Leave the abduco session running; it can be recovered on a later
			// restart. Don't fail the whole reconcile for one bad re-attach.
			continue
		}
	}

	// Every record with no live agent behind it comes back as an exited row: a
	// stopped one (no ended_at: the machine took the agent down), or an ended
	// one (it exited on its own and was still listed). Neither holds a box, a
	// broker socket, a Host dir or a write hold, and none is re-attached.
	now := time.Now()
	for id, md := range meta {
		if aliveSet[id] {
			continue
		}
		md = m.dropOrphanParent(sc, id, md, meta, aliveSet)
		if md.WorkspaceRoot == "" {
			md.WorkspaceRoot = workspaceRootOfMeta(md, meta)
		}
		if md.EndedAt == nil && md.StoppedAt == nil {
			md.StoppedAt = &now
			if sc != nil {
				sc.setStoppedAt(id, now)
			}
		}
		m.restoreDead(id, md, now)
	}

	// Seed counters from EVERY id we saw (alive or lingering) so a fresh spawn
	// cannot collide with any recovered id.
	m.mu.Lock()
	for _, id := range live {
		if agent, n, ok := parseID(id); ok && n > m.counters[agent] {
			m.counters[agent] = n
		}
	}
	m.mu.Unlock()

	// After every reattach (each one re-took its socket) and before the daemon
	// serves a spawn: what a crash or an ended session left goes. An alive Host
	// session whose reattach failed keeps its dir, for a later restart.
	var keep []string
	for _, id := range aliveIDs {
		if md, ok := meta[id]; ok && md.HostBroker {
			keep = append(keep, id)
		}
	}
	m.sweepHostDirs(keep)
	m.toolsKnown()
	return nil
}

// dropOrphanParent clears a record's ParentID when the parent has no record at all,
// alive or dead, or another session has its id: a stranger must never adopt the shell
// or end it with itself. A parent that is only stopped keeps its children, and the
// session that is on its seat now takes them: a shell's record can be written just
// after its session was replaced, and name the old one. A changed link is persisted.
func (m *Manager) dropOrphanParent(sc *sidecar, id string, md sessionMeta, meta map[string]sessionMeta, aliveSet map[string]bool) sessionMeta {
	if md.ParentID == "" {
		return md
	}
	pm, ok := meta[md.ParentID]
	named := ok && (md.ParentSeat == "" || md.ParentSeat == metaSeat(pm, md.ParentID))
	if named && !pm.Left {
		return md
	}
	for pid, pm := range meta {
		if md.ParentSeat != "" && pid != id && !pm.Left && metaSeat(pm, pid) == md.ParentSeat {
			md.ParentID = pid
			if sc != nil {
				sc.put(id, md)
			}
			return md
		}
	}
	if named {
		return md
	}
	if !ok && aliveSet[md.ParentID] {
		// An alive parent with no record (orphan-adopted, put in the sidecar after
		// meta was read) still counts, but nothing says which seat it was on.
		md.ParentSeat = ""
		return md
	}
	md.ParentID, md.ParentSeat = "", ""
	if sc != nil {
		sc.put(id, md)
	}
	return md
}

// restoreDead publishes an exited Session built from a record whose agent is
// gone: stopped (no ended_at) or restored ended. It has no PTY, no process and
// no goroutines (no pump, reap, watchRetention or auto-return), and it holds
// nothing: its box and Host-dir release guards are already fired, and its
// broker socket, Host dir and nonces are empty, so removeSession releases
// nothing it never took and no token of its minting is honoured. exitAt is the
// recorded end, else when it was found stopped. activityOf reads it as done,
// never crashed, because no exit code is known.
func (m *Manager) restoreDead(id string, md sessionMeta, now time.Time) *Session {
	created, _ := metaCreated(md)
	var cwdForms []string
	if md.Cwd != "" {
		cwdForms = cwdFormsOf(md.Cwd)
	}
	md.StateAccount = m.recordedStateAccount(id, md)
	bin := m.binForMeta(md)
	sess := &Session{
		ID: id, Agent: md.Agent, Cwd: md.Cwd, Created: created,
		rb:      newRing(m.ringCap),
		done:    make(chan struct{}),
		removed: make(chan struct{}),
		rows:    24, cols: 80,
		status:         statusExited,
		exited:         true,
		pumpFinished:   true, // nothing will ever write the ring: a viewer's stream ends at once
		name:           metaName(md, id),
		lastActivityAt: created,
	}
	sess.cond = sync.NewCond(&sess.mu)
	switch {
	case md.EndedAt != nil:
		sess.exitAt, sess.restoredEnded = *md.EndedAt, true
	case md.StoppedAt != nil:
		sess.exitAt, sess.stopped, sess.stoppedAt = *md.StoppedAt, true, *md.StoppedAt
		sess.exitGuessed = true // when a boot found it stopped, not when it stopped
	default:
		sess.exitAt, sess.stopped, sess.stoppedAt = now, true, now
		sess.exitGuessed = true
	}
	sess.finalize()
	sess.releaseOnce.Do(func() {})
	sess.hostReleaseOnce.Do(func() {})
	m.mu.Lock()
	m.applyMetaLocked(sess, id, md, bin, cwdForms)
	// Nothing of a live run is held: the record keeps the binding for a later
	// restart, which mints its own.
	sess.HostBroker, sess.HostDir = false, ""
	sess.BrokerNonce, sess.EgressNonce = "", ""
	sess.egress = egressLive{}
	m.sessions[id] = sess
	m.mu.Unlock()
	return sess
}

// sweepHostDirs asks the broker, when it runs, to remove every Host session dir
// but keep's.
func (m *Manager) sweepHostDirs(keep []string) {
	m.mu.Lock()
	brk := m.broker
	m.mu.Unlock()
	if brk != nil {
		brk.SweepHostDirs(keep)
	}
}

// adoptSurvivingBoxes re-registers the box of every alive boxed session, so the
// box reaper cannot destroy a container whose agent is still running. It uses
// the stored box name, so a workspace directory that has since been moved or
// deleted cannot cost a live session its container.
func (m *Manager) adoptSurvivingBoxes(aliveIDs []string, meta map[string]sessionMeta) {
	m.mu.Lock()
	boxes := m.boxes
	m.mu.Unlock()
	if boxes == nil {
		return
	}
	for _, id := range aliveIDs {
		md, ok := meta[id]
		if !ok || md.Runtime != config.RuntimeBox || md.Box == "" {
			continue
		}
		boxes.AdoptBox(md.Box)
		if md.Exclusive {
			// The sidecar is the only memory of which boxes are exclusive: an
			// adopted box is otherwise shared, so it would idle for the TTL
			// instead of being removed with its session. The session id is who
			// the box layer asks about write windows before sharing the folder.
			if mx, ok := boxes.(interface{ AdoptExclusive(box, sessionID string) }); ok {
				mx.AdoptExclusive(md.Box, id)
			}
		}
	}
}

// metaRuntime is a record's tier; one from before containment existed is Host.
func metaRuntime(md sessionMeta) string {
	if md.Runtime == "" {
		return config.RuntimeHost
	}
	return md.Runtime
}

// metaCreated is a record's start time and whether it is a guess (a record with
// no start time reads as now).
func metaCreated(md sessionMeta) (time.Time, bool) {
	if md.Created.IsZero() {
		return time.Now(), true
	}
	return md.Created, md.createdGuessed
}

// metaName is a record's display label; a pre-Name record derives one.
func metaName(md sessionMeta, id string) string {
	if md.Name == "" {
		return deriveName("", md.Cwd, id)
	}
	return md.Name
}

// binForMeta is the program a recorded session was started with: a project
// edited since does not change what a running session is. A record from before
// the program was stored has it looked up from the project as it is now; "" while
// the profile is not registered yet, which ResolveBins fills in later. Call it
// before m.mu is taken, as the launcher may be slow.
func (m *Manager) binForMeta(md sessionMeta) string {
	if md.Bin != "" {
		return md.Bin
	}
	if br, ok := m.launcher.(BinResolver); ok {
		if b, err := br.BinFor(launcher.SpawnSpec{Agent: md.Agent}); err == nil {
			return b
		}
	}
	return ""
}

// applyMetaLocked copies a sidecar record onto a Session built from it (with
// metaCreated and metaName), for a re-attached survivor (reattach) and a
// restored dead record (restoreDead) alike, so the two cannot drift. sess is
// not yet published; the caller holds m.mu and sets what only a live session
// holds (its broker box reference, its Host dir). cwdForms are the record's cwd
// forms, resolved before the lock (cwdFormsOf).
func (m *Manager) applyMetaLocked(sess *Session, id string, md sessionMeta, bin string, cwdForms []string) {
	_, guessed := metaCreated(md)
	runtime := metaRuntime(md)
	sess.Runtime = runtime
	sess.createdGuessed = guessed
	sess.restored = true
	sess.cwdFormsCache = cwdForms
	sess.workspace = md.Workspace
	if sess.workspace == "" && runtime == config.RuntimeBox && md.Box != "" {
		// A record from before the workspace was kept: the best there is is the
		// path as it resolves now (the scan still checks it is stable).
		if real, err := filepath.EvalSymlinks(md.Cwd); err == nil {
			sess.workspace = real
		}
	}
	sess.Box = md.Box
	if box.ValidConversationsKey(md.TranscriptKey) { // joined into a path: never a malformed one
		sess.transcriptKey = md.TranscriptKey
	} else if md.TranscriptKey == "" && runtime == config.RuntimeBox && md.Box != "" {
		// A record from before #330: the key its profile's folder has (m.mu is
		// held: m.boxes is read under it, as everywhere).
		sess.transcriptKey = derivedTranscriptKey(m.boxes, sess.workspace, stateAccountOf(md.StateAccount, md.Account), md.Agent)
	}
	sess.Bin = bin
	sess.Account, sess.stateAccount, sess.canonAccount = md.Account, md.StateAccount, m.canonicalAccount
	sess.accountToken = md.AccountToken
	sess.ConfigDir = md.ConfigDir
	sess.AWS = md.AWS
	sess.AWSConns = md.AWSConns
	sess.GitHub = md.GitHub
	sess.Tokens, sess.PATs = md.Tokens, md.PATs
	sess.EgressAllow, sess.EgressOpen = md.EgressAllow, md.EgressOpen
	// A live change survives the restart, so a narrowed session is never
	// briefly wider; the first profile-set apply then re-reads the profiles.
	sess.egress = newEgressLive(egressPolicy{Allow: md.EgressAllow, Open: md.EgressOpen}, md.EgressLive)
	sess.BrokerNonce = md.BrokerNonce
	sess.Library = md.Library
	sess.EgressNonce = md.EgressNonce
	if sess.EgressNonce == "" && md.BrokerNonce != "" {
		// A bound session from before A1 minted its proxy token over BrokerNonce.
		sess.EgressNonce = md.BrokerNonce
	}
	sess.BundleDrops = md.BundleDrops
	sess.LibrarySkills = md.LibrarySkills
	sess.HostDropped = slices.Clone(md.HostDropped)
	if runtime == config.RuntimeHost {
		sess.HostOwnLogin = slices.Clone(md.HostOwnLogin)
		sess.hostOwnActor = md.HostOwnActor
		sess.hostSignIn = md.HostSignIn
		if md.RefusedSignIn != nil {
			sess.refused = &refusedSignIn{in: *md.RefusedSignIn, at: time.Now()}
		}
		sess.hostOwnDefaulted = md.HostOwnLoginDefaulted && len(md.HostOwnLogin) > 0
		sess.hostAckSaved = md.HostAckSaved
		sess.hostAckKinds = slices.Clone(md.HostAckKinds)
		sess.Login = md.Login
	}
	sess.HostBroker = md.HostBroker && runtime == config.RuntimeHost
	sess.Clone = md.Clone.copy()
	sess.ContextPaths = slices.Clone(md.ContextPaths)
	sess.CloneOf = md.CloneOf
	sess.WorkspaceRoot = md.WorkspaceRoot // filled in by Reconcile when the record predates it
	sess.LockedFiles = slices.Clone(md.LockedFiles)
	sess.Exclusive = md.Exclusive
	// nil for a record from before the probe: every key reads "not checked"
	// and is watched below, never a clean result.
	sess.base = maps.Clone(md.BaseAccess)
	sess.sso = maps.Clone(md.SSODirect)
	// Restored from the sidecar as-is: a pre-feature record decodes Replyable
	// to false (its zero value), so a session can never become repliable by
	// merely surviving a restart. With the kill-switch off the persisted value
	// is dropped in memory only; the sidecar keeps it, so turning replies back
	// on restores the operator's opt-ins.
	sess.replyable = md.Replyable && m.repliesOn
	sess.options = md.Options
	sess.launch, sess.nameGiven = md.Launch, nameWasGiven(md, id)
	if sessionIDRe.MatchString(md.GivenSessionID) {
		sess.givenID = md.GivenSessionID
	}
	sess.ParentID, sess.parentSeat, sess.seat = md.ParentID, md.ParentSeat, metaSeat(md, id)
	sess.costComplete = md.CostComplete
	if sessionIDRe.MatchString(md.ClaudeSessionID) { // never trust a path-ish id, even our own file's
		sess.claudeSessionID = md.ClaudeSessionID
	} else if md.ClaudeSessionID != "" {
		sess.costComplete = false // dropped: the history cannot vouch for its own current conversation
	}
	// The history is trusted only whole: one entry that is not a plain id (a
	// hand-edited or corrupt file) drops them all and the cost reads partial.
	// A record from before the list holds just the singular id and can never
	// be complete, since earlier conversations were not kept.
	if slices.ContainsFunc(md.ClaudeSessionIDs, func(sid string) bool { return !sessionIDRe.MatchString(sid) }) {
		sess.costComplete = false
	} else {
		sess.claudeSessionIDs = slices.Clone(md.ClaudeSessionIDs)
	}
	if len(sess.claudeSessionIDs) > maxConversationIDs {
		sess.claudeSessionIDs, sess.costComplete = sess.claudeSessionIDs[:maxConversationIDs], false
	}
	if sess.claudeSessionID != "" {
		sess.addConversationLocked(sess.claudeSessionID) // not yet published: no lock needed
		if !slices.Contains(md.ClaudeSessionIDs, sess.claudeSessionID) {
			sess.costComplete = false // the list did not know its own current conversation
		}
	}
	// The daemon was down for an unknown stretch: until the first registry read
	// the current conversation is only what the sidecar last saw.
	sess.restoredUnchecked = true
	// nil = a record written before the flag existed, or an orphan adopted with
	// no sidecar: restore as submitted (a stale amber beats a hidden waiter).
	sess.submitted = md.Submitted == nil || *md.Submitted
	sess.onSubmitted = m.submittedHook(id)
	sess.agentKind = isAgentBin(bin) // before publication: no reader can see sess yet
}

// reattach connects a fresh attach PTY to a surviving abduco session and rebuilds
// its Session, nudging a repaint (best-effort, no cross-restart scrollback).
func (m *Manager) reattach(id string, md sessionMeta) error {
	cmd, ptmx, out, err := m.backend.Attach(id, 24, 80)
	if err != nil {
		return err
	}
	runtime := metaRuntime(md)
	created, _ := metaCreated(md)
	// Without its program a session that survived a daemon restart would have an
	// empty Bin, which disables claude-only features (usage) for every reconciled
	// session, i.e. almost all of them under abduco persistence.
	bin := m.binForMeta(md)
	// A restored bound session's box gets its broker socket back, BEFORE the
	// session is published: the socket returns in the directory the running box
	// already mounts. The reference is held for the session's life. If the adopt
	// fails the session holds nothing (so its end releases nothing, which would
	// close a socket another session in the box relies on) and its credential
	// requests are refused until it is respawned. Nothing between here and
	// publication can fail, so a held reference always reaches a session.
	heldBox := ""
	if runtime == config.RuntimeBox && md.Box != "" &&
		needsBroker(config.Bindings{AWS: md.AWS, AWSConns: md.AWSConns, GitHub: md.GitHub, Tokens: md.Tokens}, md.Library) {
		m.mu.Lock()
		abrk := m.broker
		m.mu.Unlock()
		if abrk != nil {
			if err := abrk.AdoptBox(md.Box); err != nil {
				log.Printf("session %s: broker socket for box %s: %v (its credential requests are refused until it is respawned)", id, md.Box, err)
			} else {
				heldBox = md.Box
			}
		}
	}
	// A restored bound Host session gets its own socket back the same way, in
	// the same dir (the dir is named for the id) and with the same files, so
	// its running tools reach the broker again; its stored nonce keeps their
	// token valid. HostFor, not only the socket: it records the binding on the
	// socket, so a base-role re-probe refreshes this session's aws.json too. If
	// it fails, the session still owns its dir (its end removes it) and its
	// credential requests fail until it is respawned. The real gh is not looked
	// up again: it lives only in the env the running session already has.
	hostDir := ""
	if md.HostBroker && runtime == config.RuntimeHost {
		m.mu.Lock()
		hbrk := m.broker
		m.mu.Unlock()
		if hbrk != nil {
			bs := config.Bindings{AWS: md.AWS, AWSConns: md.AWSConns, GitHub: md.GitHub, Tokens: md.Tokens, PATs: md.PATs}
			if _, dir, err := hbrk.HostFor(id, bs, md.BaseAccess, ""); err != nil {
				log.Printf("session %s: its Host broker socket: %v (its credential requests are refused until it is respawned)", id, err)
			} else {
				hostDir = dir
			}
		}
	}
	// Resolved before m.mu, as at spawn: Info's cwd_resolved after a restart (cwdFormsOf: the recorded cwd is host-chosen).
	var cwdForms []string
	if md.Cwd != "" {
		cwdForms = cwdFormsOf(md.Cwd)
	}
	md.StateAccount = m.recordedStateAccount(id, md)
	m.mu.Lock()
	sess := newSessionFrom(id, md.Agent, metaName(md, id), md.Cwd, created, cmd, ptmx, out, m.ringCap, m.backend)
	m.applyMetaLocked(sess, id, md, bin, cwdForms)
	sess.mu.Lock()
	sess.rb.startsWith(md.TermModes)
	sess.mu.Unlock()
	// What only a re-attached session holds: its box's broker socket reference
	// and its own Host dir.
	sess.brokerBox = heldBox
	sess.HostDir = hostDir
	sess.settleUntil = time.Now().Add(stateSettle)
	m.sessions[id] = sess
	brk := m.broker
	m.mu.Unlock()
	// Not re-probed now (a restart must not mint for every session): an
	// unverified or unchecked key waits for the session's next base mint.
	if brk != nil {
		if keys := awsprobe.NeedsRecheck(md.BaseAccess, sess.awsKeys()); len(keys) > 0 {
			brk.WatchBase(id, keys)
		}
	}
	// The box was already adopted by Reconcile, before this attach was even
	// tried — see adoptSurvivingBoxes.
	sess.ForceRedraw()
	m.watchRetention(id, sess)
	m.startAutoReturn(sess)
	return nil
}

// ErrInvalidName is returned by Rename for an empty name (safe to show the user).
var ErrInvalidName = errors.New("session: name must not be empty")

const maxNameLen = 64

// nextIDLocked returns the next free stable id "<agent>-<n>" (caller holds mu).
// The id is the immutable technical key (abduco session, pidfile, WS route); the
// user-facing name is a separate mutable label (see deriveName / Rename).
// It counts on from the highest number ever issued for the agent, not just from
// the live sessions, so an id is never reissued (see idfloor.go).
func (m *Manager) nextIDLocked(agent string) string {
	if m.idMark[agent] > m.counters[agent] {
		m.counters[agent] = m.idMark[agent]
	}
	for {
		m.counters[agent]++
		id := fmt.Sprintf("%s-%d", agent, m.counters[agent])
		if _, exists := m.sessions[id]; exists {
			continue
		}
		if slices.ContainsFunc(m.left, func(s *Session) bool { return s.ID == id }) {
			continue // its agent is still to be ended, by this id
		}
		if m.backend != nil && m.backend.Alive(id) {
			continue
		}
		m.idMark[agent] = m.counters[agent]
		m.persistIDMarksLocked()
		return id
	}
}

// deriveName picks the initial display label: an explicit custom name, else the
// working dir's basename, else the id.
func deriveName(custom, cwd, id string) string {
	if n := strings.TrimSpace(custom); n != "" {
		return capName(n)
	}
	if cwd != "" {
		if b := filepath.Base(cwd); b != "" && b != "/" && b != "." && b != ".." {
			return capName(b)
		}
	}
	return id
}

// capName trims and caps to maxNameLen RUNES (not bytes) so a multibyte label
// (e.g. Vietnamese) is never sliced mid-rune into invalid UTF-8.
func capName(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > maxNameLen {
		s = string(r[:maxNameLen])
	}
	return s
}

// uniqueName returns base unchanged if taken(base) is false, else the first
// of base+"-2", base+"-3", ... for which taken returns false. base is
// trimmed rune-safe (like capName) so the suffixed candidate still fits
// within maxNameLen runes — never bytes, so a multibyte base is never sliced
// mid-rune. Any space or hyphen left dangling right where the cut landed is
// also trimmed, so the suffix never reads as "foo -2" or "foo--2" — cosmetic,
// but the candidate is still compared against taken() unchanged from the
// caller's perspective (only the rendered name is tidied). Pure: taken is
// the caller's own "is this name in use" check.
func uniqueName(base string, taken func(string) bool) string {
	if !taken(base) {
		return base
	}
	for n := 2; ; n++ {
		if candidate := numberedName(base, n); !taken(candidate) {
			return candidate
		}
	}
}

// numberedName is the name uniqueName gives the n-th session called base.
func numberedName(base string, n int) string {
	suffix := fmt.Sprintf("-%d", n)
	trimmed := []rune(base)
	if limit := max(maxNameLen-len(suffix), 0); len(trimmed) > limit {
		trimmed = trimmed[:limit]
	}
	return strings.TrimRight(string(trimmed), " -") + suffix
}

// nameWasGiven reports whether a person named the session of record md. Records
// from before 0.78.0 do not say so: there, a name CuliBox would not have made up
// itself was given. A made-up name that was taken gets a number, and one more when
// that was taken too.
func nameWasGiven(md sessionMeta, id string) bool {
	if md.NameGiven || md.Name == "" {
		return md.NameGiven
	}
	made := deriveName("", md.Cwd, id)
	for rest := md.Name; rest != made; {
		i := strings.LastIndex(rest, "-")
		n, err := strconv.Atoi(rest[i+1:])
		if i < 0 || err != nil || n < 2 || n > 99 { // a year or a date is a person's
			return true
		}
		if rest == numberedName(made, n) {
			break
		}
		rest = rest[:i]
	}
	return false
}

// Rename updates a session's display label (not its id). Persisted to the sidecar
// so it survives a restart. Follows the release-before-act lock pattern: look up
// under m.mu, then touch the leaf locks (Session.mu, sidecar.mu) unlocked.
func (m *Manager) Rename(id, name string) error {
	name = capName(name)
	if name == "" {
		return ErrInvalidName
	}
	m.mu.Lock()
	s, ok := m.sessions[id]
	sc := m.sidecar
	m.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	s.mu.Lock()
	s.name, s.nameGiven = name, true
	s.mu.Unlock()
	if sc != nil {
		sc.rename(id, name)
	}
	m.namePast(s, name)
	return nil
}

// parseID splits "<agent>-<n>" on the LAST dash (agent names may contain dashes,
// e.g. "claude-code-3"); ok is false unless the suffix is a positive integer.
func parseID(id string) (agent string, n int, ok bool) {
	i := strings.LastIndex(id, "-")
	if i <= 0 || i == len(id)-1 {
		return "", 0, false
	}
	n, err := strconv.Atoi(id[i+1:])
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return id[:i], n, true
}

// settingsLimitedToUser reports whether args make Claude Code load user settings
// only (--setting-sources user), so a workspace's own .claude/settings.json, its
// hooks included, never loads. That is what makes pre-accepting the workspace
// trust dialog safe (box.BoxKey.PreTrust).
func settingsLimitedToUser(args []string) bool {
	for i, a := range args {
		if a == "--setting-sources=user" || (a == "--setting-sources" && i+1 < len(args) && args[i+1] == "user") {
			return true
		}
	}
	return false
}

// hostReturnWithin runs the Host-spawn return for the clones of cwd and waits for
// it at most the budget plus a grace, so a hung docker (a killed run waits out
// its own cleanup) cannot hold the spawn. Past that the spawn proceeds with no
// summary; the return keeps running in its goroutine, whose own background
// continuation still applies, and its result is dropped.
func (m *Manager) hostReturnWithin(ch CloneHooks, id, cwd string) []ReturnSummary {
	budget, grace := m.hostBudget, m.hostGrace
	if budget <= 0 {
		budget = hostReturnBudget
	}
	if grace <= 0 {
		grace = hostReturnGrace
	}
	rctx, cancel := context.WithTimeout(context.Background(), budget)
	done := make(chan []ReturnSummary, 1)
	go func() {
		defer cancel()
		done <- ch.ReturnForRepo(rctx, cwd)
	}()
	t := time.NewTimer(budget + grace)
	defer t.Stop()
	select {
	case sums := <-done:
		return sums
	case <-t.C:
		log.Printf("session %s: the host return of %s did not finish within %s; starting without it", id, cwd, budget+grace)
		return nil
	}
}
