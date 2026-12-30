// Package web serves the REST API, the static dashboard, and the terminal
// WebSocket route.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/abduco"
	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/bugreport"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/desk"
	"github.com/culiops/culibox/internal/health"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/session"
)

// SessionService is the subset of session.Manager the API needs (Info-based so
// handlers never touch a live *Session).
type SessionService interface {
	List() []session.Info
	// MarkSeen: a signed-in browser loaded the list (starts the retention clock
	// of ended rows restored at start; see session.Manager.MarkSeen).
	MarkSeen()
	Spawn(launcher.SpawnSpec) (session.Info, error)
	Kill(id, actor string) error
	Rename(id, name string) error
	Get(id string) (session.Info, bool)
	UsageFor(id string) (session.Usage, bool)
	AttributionFor(id string) (session.Attribution, bool)
	PeekFor(id string) (session.Peek, bool)
	// TimelineFor is a page of the session's transcript timeline (see
	// session.Manager.TimelineFor); ok is false for an unknown session.
	TimelineFor(id string, beforeMS int64, limit int) (session.Timeline, bool)
	// BoxOutputDir is the host dir a boxed session's Playwright output is
	// mounted from; ok only for a known boxed session.
	BoxOutputDir(id string) (string, bool)
	SetReplyable(id string, v bool) error
	SendMessage(id, text string) error
	Interrupt(id string) error
	// Reattach asks for one more attempt to attach to a detached session and
	// waits for it (see session.Manager.Reattach).
	Reattach(id string) error
	Answer(id, choice, askSHA256 string) error
	Restart(id, actor string) (session.Info, error)
	// UseSavedToken restarts a live Host session whose sign-in was refused on the
	// default account's saved token (see session.Manager.UseSavedToken).
	UseSavedToken(id, actor string) (session.Info, error)
	// UpdateAgent restarts an idle Host session on the installed version of its
	// agent (see session.Manager.UpdateAgent).
	UpdateAgent(id, actor string) (session.Info, error)
	// ReopenStopped queues every stopped session for a restart and returns how
	// many; ReopenState is the progress of that run (see session.Manager).
	ReopenStopped(actor string) (int, error)
	ReopenState() session.ReopenStatus
	// BringHome starts a "now" return of a clone session's work; it returns at
	// once (see session.Manager.BringHome). overwrite is the branches whose
	// box/<branch> the user confirmed overwriting; actor is who asked
	// (spawnActor), in whose name each overwrite is audited before it happens.
	BringHome(id string, overwrite []string, actor string) error
	// SessionsInBox is the live (not exited) sessions running in the named box,
	// oldest first, at most maxBoxSessions. A refused start names the box that
	// refused; the page offers to end these (#425).
	SessionsInBox(box string) []BoxSession
}

// BoxSession names a live session of a box in a refusal's next step.
type BoxSession struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// maxBoxSessions bounds the sessions a refusal lists.
const maxBoxSessions = 20

// sessionsInBox filters a session list to the live ones of box, oldest start
// first (ties by id), at most maxBoxSessions. An empty box name matches none.
func sessionsInBox(list []session.Info, box string) []BoxSession {
	if box == "" {
		return nil
	}
	var in []session.Info
	for _, s := range list {
		if s.Box == box && !s.Exited {
			in = append(in, s)
		}
	}
	slices.SortStableFunc(in, func(a, b session.Info) int {
		if c := a.Created.Compare(b.Created); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(in) > maxBoxSessions {
		in = in[:maxBoxSessions]
	}
	out := make([]BoxSession, len(in))
	for i, s := range in {
		out[i] = BoxSession{ID: s.ID, Name: s.Name}
	}
	return out
}

// API holds the HTTP handlers for sessions.
type API struct {
	Sessions   SessionService
	Past       PastService // GET /api/past-sessions, .../item and POST .../resume; nil = 404
	DefaultCwd string      // used when a spawn request omits cwd (e.g. $HOME)
	// Home is the user's home directory; the default place of a private copy
	// (<Home>/box-clones/<name>) in a needs_copy spawn refusal is under it.
	Home string
	// ProfileCwd returns the named profile's default_cwd ("" = none); a spawn
	// that omits cwd uses it before DefaultCwd. nil = no profile defaults.
	ProfileCwd func(agent string) string
	// VMState reports the macOS box VM for GET /api/vm-state: "running",
	// "stopped" (only when confirmed) or "" (unknown, no VM). nil = no box layer. It
	// may take 30 s (colima status), so the endpoint caches it and runs one
	// call at a time.
	VMState func(ctx context.Context) string
	vmCache vmStateCache
	// Health serves GET /api/health and /api/health/disk (#256). nil = 404.
	Health *health.Service
	// LibraryUpdates is the Library's numbers for GET /api/health (slice 1c):
	// whether updates are checked, the skills with an update on offer, those
	// that need a look (the source changed, or not reached for a week) and the
	// skills checked. nil (no Library) leaves "library" out.
	LibraryUpdates func() (on bool, offers, look, entries int)
	// Handback serves GET /api/handback and POST /api/handback/{id}/reviewed:
	// what a boxed session handed back that the user has not reviewed (#346).
	// nil = none wired; the list is then empty.
	Handback HandbackStore
	// QuickShell returns the verified quick-shell profile name ("" = none); a
	// companion shell (POST /api/sessions/{id}/shell) runs it. nil = none.
	QuickShell func() string
	// OptionsDropped reports the spawn option overrides the profile refused,
	// for the 201 body only (never persisted). nil = nothing is reported.
	OptionsDropped func(launcher.SpawnSpec) []launcher.OptionDrop
	// Roots is the audited workspace-root list. A browser Start with add_root
	// adds the session's folder to it (#343); nil = no roots service, and the
	// spawn is unchanged.
	Roots WorkspaceRoots
	AWS   AWSStatusService // nil = the credential broker is not running; /aws is a 404
	// Elevation serves the write-window and AWS sign-in endpoints; nil = the
	// credential broker is not running, and they are 404.
	Elevation ElevationService
	// Egress serves GET /api/sessions/{id}/egress, the rail's egress line for a
	// box that has no AWS binding; nil = egress control is not running, and the
	// route is a 404.
	Egress EgressStatusService
	// Activity supplies the credential and approval rows of GET
	// /api/sessions/{id}/activity; nil = the broker is not running, and the
	// timeline has transcript rows only.
	Activity ActivityAuditService
}

// EgressStatusService reports a boxed session's egress mode and proxy counters.
// ok is false for a session that is unknown or has no egress control (a host
// session). It carries the mode and two counts, never the session's token.
type EgressStatusService interface {
	EgressStatus(sessionID string) (status any, ok bool)
}

// AWSStatusService reports a session's AWS binding, broker counters and recent
// audit rows. ok is false for a session that is unknown or has no binding.
type AWSStatusService interface {
	AWSStatus(sessionID string) (status any, ok bool)
}

// credAwareAWSStatus is an AWSStatusService that can tell a signed-in browser
// session from any other caller. The device sign-in code and URL are returned
// only to the cookie session (a bearer token must not read them), so the
// status of the /aws route goes through this when the service has it.
type credAwareAWSStatus interface {
	AWSStatusFor(sessionID string, cookie bool) (status any, ok bool)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// writeErrCode is writeErr plus a stable machine-readable code the UI can act on.
func writeErrCode(w http.ResponseWriter, status int, msg, code string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

// sha256HexRe is the only ask_sha256 shape /answer accepts (what the web
// client's sha256Hex produces).
var sha256HexRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// writeSpawnErr maps a Spawn or Restart failure. A refusal that names only
// what the caller just sent (a workspace that cannot be contained, a directory
// that belongs to a clone-mode box, a first message that was refused, an
// account that cannot run the profile) or a containment remedy
// (ErrBoxUnavailable: a command or path, never an env value) is shown. Four
// more classes whose reason is safe to show get a fixed sentence that names no
// path, binary, account or profile (an unknown profile, a program that is not
// installed, an account with no token, a session socket path that is too long).
// Anything else is the generic failure: 400, code spawn_failed, next "report", and
// the error's own reason after "could not start the session: ", folded to one line,
// run through bugreport.Scrub and cut to 300 runes (spawnReason). The full error
// goes to the server log first; only a listing row keeps the fixed sentence
// spawnFailedMsg. None of these messages carries the prompt text.
// The refusals that name the user's own input (box_owned, unboxable_workspace,
// account_no_token, bin_not_found) also carry a code, so the New session dialog
// can keep them on its own line. unboxable_workspace covers every refusal
// wrapped in box.ErrUnboxableWorkspace, profile settings and Host bindings included.
func writeSpawnErr(w http.ResponseWriter, r *http.Request, svc SessionService, agent, home string, err error) {
	log.Printf("spawn agent=%q: %v", agent, err)
	status, msg, code := classifySpawnErr(err)
	var body map[string]any
	switch code {
	case "not_shared":
		var ns *box.NotSharedError
		errors.As(err, &ns)
		body = map[string]any{"error": msg, "code": code,
			"path": vmDisplay(ns.Dir, ns.Home), "pending": ns.Pending, "read_only": ns.ReadOnly, "need_write": ns.NeedWrite}
	case "needs_copy":
		// A git repo boxes as a private copy (#371): the page opens its conversion
		// dialog from this.
		var nc *box.NeedsCopyError
		errors.As(err, &nc)
		body = map[string]any{"error": msg, "code": code,
			"repo": nc.Repo, "suggested": suggestCopyDir(home, agent, nc.Repo),
			"worktree": nc.Worktree, "inside": nc.Inside, "lfs": nc.LFS, "git_home": gitIsHome(home, nc.Repo)}
		if nc.Worktree && credKindOf(r) == credCookie { // the signed-in browser only: a token's answer names no folder it was not given
			if m := mainRepoOf(home, nc.Repo); m != "" {
				body["main_repo"] = m // the page offers it as the folder (#425)
			}
		}
	case "conversation_open", "agent_left":
		body = map[string]any{"error": msg, "code": code}
		var open *session.OpenError
		if errors.As(err, &open) && open.SessionID != "" {
			body["session_id"] = open.SessionID // the session to go to, or to end
		}
	case "workspace_held":
		body = map[string]any{"error": msg, "code": code}
		var waits *session.ReopenWaitError
		if errors.As(err, &waits) {
			body["reopen_at"] = waits.At // the page says it in the reader's own time
		}
	case spawnFailedCode:
		// The one class whose text is not fixed: the error's own reason, after the full error went to the log
		// above. Scrubbed, on one line, bounded; the page shows it as text and offers a bug report.
		body = map[string]any{"error": spawnFailedPrefix + spawnReason(err), "code": code}
	case "":
		body = map[string]any{"error": msg}
	default:
		body = map[string]any{"error": msg, "code": code}
	}
	if next := nextOf(svc, err); next != nil {
		body["next"] = next // a tagged refusal's own step beats report
	} else if code == spawnFailedCode {
		body["next"] = map[string]any{"kind": "report"}
	}
	writeJSON(w, status, body)
}

// nextOf is the "next" object of a refusal the box layer tagged (#425), whatever code the refusal classifies
// to; nil for an untagged one. end_sessions lists the live sessions of the box that refused, and becomes
// retry when none are left (they ended since the refusal): the page then offers Try again, never an empty End.
func nextOf(svc SessionService, err error) map[string]any {
	kind, cmd, ok := box.NextOf(err)
	if !ok {
		return nil
	}
	next := map[string]any{"kind": string(kind)}
	switch kind {
	case box.NextCopy:
		next["command"] = cmd
	case box.NextEndSessions:
		var sessions []BoxSession
		var le *box.LiveSessionsError
		if svc != nil && errors.As(err, &le) {
			sessions = svc.SessionsInBox(le.Box)
		}
		if len(sessions) == 0 {
			next["kind"] = string(box.NextRetry)
		} else {
			next["sessions"] = sessions
		}
	}
	return next
}

// spawnReason is the reason of a start that failed for a cause nothing classifies: the error text through
// every run of whitespace folded to one space so it is one line, then bugreport.Scrub (tokens, bearer headers,
// AWS keys, secret= pairs, URL userinfo, account ids), cut to maxSpawnReason runes. Folding comes first: Scrub
// matches an AWS secret key only on a line that mentions aws or a secret, so a key on the next line would
// survive it, and the fold would then join the two.
func spawnReason(err error) string {
	r := []rune(bugreport.Scrub(strings.Join(strings.Fields(err.Error()), " ")))
	if len(r) > maxSpawnReason {
		r = r[:maxSpawnReason]
	}
	return string(r)
}

// withReopenText fills the row's reopen_error with the display-safe sentence for
// the spawn error its failed reopen kept, and names the session to go to when
// that one has the conversation. The error itself is never encoded.
func withReopenText(in session.Info) session.Info {
	if in.ReopenErr != nil {
		in.ReopenError = spawnErrText(in.ReopenErr)
		var open *session.OpenError
		if errors.As(in.ReopenErr, &open) && !open.Left { // that one has ended
			in.ReopenSessionID = open.SessionID
		}
	}
	return in
}

// spawnErrText is the display-safe sentence for a Spawn or Restart failure: the
// message writeSpawnErr answers with, from the same mapping. A row that shows a
// failed reopen uses it, so no class that stays in the log is ever listed.
func spawnErrText(err error) string {
	_, msg, _ := classifySpawnErr(err)
	return msg
}

// classifySpawnErr is writeSpawnErr's one mapping: the HTTP status, the text
// that is safe to show and the machine-readable code ("" for none). The order
// of the cases matters: several sentinels wrap others.
func classifySpawnErr(err error) (status int, msg, code string) {
	var open *session.OpenError
	switch {
	case errors.As(err, &open):
		// An agent is on the conversation this start would continue, or was and may
		// still be: there is nothing to go to then, only a session to end.
		code := "conversation_open"
		if open.Left {
			code = "agent_left"
		}
		return http.StatusConflict, open.Error(), code
	case errors.Is(err, session.ErrConversationBusy):
		return http.StatusConflict, session.ErrConversationBusy.Error(), "conversation_busy"
	case errors.Is(err, session.ErrEndedMeanwhile):
		return http.StatusConflict, session.ErrEndedMeanwhile.Error(), ""
	case errors.As(err, new(*session.ReopenWaitError)):
		// Before box.ErrWorkspaceHeld, which it wraps: this session opens by itself.
		return http.StatusConflict, err.Error(), "workspace_held"
	case errors.As(err, new(*session.NeedsFormError)):
		// The error is the reason of the row, in CuliBox's own words. New session opens, filled in.
		return http.StatusConflict, err.Error(), "needs_form"
	case errors.Is(err, session.ErrResumeChanged):
		return http.StatusConflict, session.ErrResumeChanged.Error(), "project_changed"
	case errors.As(err, new(*session.PastOffError)):
		return http.StatusGone, err.Error(), "resume_gone"
	case errors.Is(err, session.ErrResumeGone):
		// The folder it was looked for in stays in the log.
		return http.StatusGone, session.ErrResumeGone.Error(), "resume_gone"
	case errors.Is(err, session.ErrPastNotListed):
		return http.StatusNotFound, session.ErrPastNotListed.Error(), "not_listed"
	case errors.Is(err, session.ErrPastSlow):
		return http.StatusServiceUnavailable, session.ErrPastSlow.Error(), "past_slow"
	case errors.Is(err, session.ErrPastProject):
		return http.StatusBadRequest, session.ErrPastProject.Error(), ""
	case errors.Is(err, launcher.ErrStoreLocked):
		// The fixed text only: the wrapped error names the secret, which stays in the log.
		return http.StatusLocked, launcher.ErrStoreLocked.Error(), "store_locked"
	case errors.Is(err, launcher.ErrStoreUnavailable):
		// 503, never 423: no unlock form for a Keychain failure. The message is the
		// UnavailableError's own (reason + fix); the wrapped secret name stays in the log.
		var ue *secretstore.UnavailableError
		if errors.As(err, &ue) {
			return http.StatusServiceUnavailable, ue.Error(), "store_unavailable"
		}
		return http.StatusServiceUnavailable, launcher.ErrStoreUnavailable.Error(), "store_unavailable"
	case errors.As(err, new(*box.NotSharedError)):
		return http.StatusBadRequest, err.Error(), "not_shared"
	case errors.As(err, new(*box.NeedsCopyError)):
		// Before the generic ErrUnboxableWorkspace case.
		return http.StatusBadRequest, err.Error(), "needs_copy"
	case errors.Is(err, desk.ErrNotReady):
		// A spawn in Desk's folder while Desk is not CuliBox's (#397). The error's own sentence
		// (the reason Desk is not ready) is shown; the page answers the code with its create
		// or repair notice.
		return http.StatusConflict, err.Error(), "desk_not_ready"
	case errors.Is(err, desk.ErrGuides):
		// The one failure of a ready Desk: its guides folder cannot be made a real folder.
		return http.StatusInternalServerError, err.Error(), "desk_guides"
	case errors.Is(err, desk.ErrGitInDesk):
		// Desk's folder holds a .git or the files of a git directory CuliBox did not make; the user removes it.
		return http.StatusConflict, err.Error(), "desk_git"
	case errors.Is(err, desk.ErrDeskBusy):
		// A boxed and a Host session on overlapping folders of Desk at once (#404): the sentence names the
		// live session and the step.
		return http.StatusConflict, err.Error(), "desk_busy"
	case errors.Is(err, desk.ErrGuidesWorkspace):
		// The workspace the caller sent is Desk's guides folder or inside it.
		return http.StatusBadRequest, err.Error(), "desk_guides_workspace"
	case errors.Is(err, launcher.ErrProfilesNewer):
		// A fixed text: the wrapped error names the host path of profiles.json,
		// which stays in the log (as writeSaveErr does for a save).
		return http.StatusBadRequest, profilesNewerSpawnMsg, ""
	case errors.Is(err, session.ErrSpawnEnvAudit):
		// Nothing was started: the spawn_env row of a start that passes a secret could not be written (#414 D6).
		// Before ErrSpawnAudit, which it wraps: its own words, the same status and code.
		return http.StatusServiceUnavailable, session.ErrSpawnEnvAudit.Error(), "audit_unavailable"
	case errors.Is(err, session.ErrHostAckAudit):
		// Nothing was started: the row that records the Host start's confirmation could not be written (#427).
		return http.StatusServiceUnavailable, session.ErrHostAckAudit.Error(), "audit_unavailable"
	case errors.Is(err, session.ErrHostLoginAudit):
		// Nothing was started: the row that records a login on this machine could not be written (#427).
		return http.StatusServiceUnavailable, session.ErrHostLoginAudit.Error(), "audit_unavailable"
	case errors.Is(err, session.ErrLoginAsideAudit):
		// Nothing was changed: the row that says this machine's login is set aside could not be written.
		return http.StatusServiceUnavailable, session.ErrLoginAsideAudit.Error(), "audit_unavailable"
	case errors.Is(err, session.ErrResumeAudit):
		// Nothing was started: the row that says a past conversation goes on could not be written.
		return http.StatusServiceUnavailable, session.ErrResumeAudit.Error(), "audit_unavailable"
	case errors.Is(err, session.ErrSpawnAudit):
		// Nothing was started: the audit row of a Host session on this machine's login could not be written.
		return http.StatusServiceUnavailable, session.ErrSpawnAudit.Error(), "audit_unavailable"
	case errors.Is(err, box.ErrVMRestarting):
		return http.StatusServiceUnavailable, err.Error(), "vm_restarting"
	case errors.Is(err, box.ErrBoxUnavailable):
		// The containment refusal: its sentence names the remedy and is shown as it is. The code is what lets
		// the New session dialog keep it on its own error line (#142); the text and the 400 are unchanged.
		// After vm_restarting and not_shared, which wrap this error and have a code of their own.
		return http.StatusBadRequest, err.Error(), "box_unavailable"
	case errors.Is(err, box.ErrUnboxableWorkspace):
		// Covers every refusal wrapped in this sentinel: an unboxable folder, a profile setting, a Host binding
		// or a context path. All name the user's own input, so the code lets the dialog keep them (message and 400 unchanged).
		return http.StatusBadRequest, err.Error(), "unboxable_workspace"
	case errors.Is(err, box.ErrBoxOwned):
		return http.StatusBadRequest, err.Error(), "box_owned"
	case errors.Is(err, box.ErrWorkspaceHeld),
		errors.Is(err, launcher.ErrBadPrompt),
		errors.Is(err, launcher.ErrPromptUnsupported),
		errors.Is(err, launcher.ErrCodexAccount), errors.Is(err, account.ErrUnknown),
		errors.Is(err, launcher.ErrSecretUnresolved),
		errors.Is(err, launcher.ErrAccountConflict):
		return http.StatusBadRequest, err.Error(), ""
	case errors.Is(err, launcher.ErrUnknownAgent):
		// Fixed: the wrapped error names the profile, which stays in the log.
		return http.StatusBadRequest, unknownAgentMsg, ""
	case errors.Is(err, launcher.ErrBinNotFound):
		// Fixed: the wrapped error names the profile and the binary, which stay in the log.
		return http.StatusBadRequest, launcher.ErrBinNotFound.Error(), "bin_not_found"
	case errors.Is(err, launcher.ErrAccountNoToken):
		return http.StatusBadRequest, launcher.ErrAccountNoToken.Error(), "account_no_token"
	case errors.Is(err, abduco.ErrSocketPathTooLong):
		// Fixed: the wrapped error holds the session id and the byte counts.
		return http.StatusBadRequest, abduco.ErrSocketPathTooLong.Error(), ""
	}
	return http.StatusBadRequest, spawnFailedMsg, spawnFailedCode
}

// spawnFailedCode marks the generic spawn failure. writeSpawnErr answers it with the scrubbed reason
// (spawnFailedPrefix + the reason, at most maxSpawnReason runes); spawnFailedMsg is what a listing row keeps,
// so a reason that stays in the log is never listed.
const (
	spawnFailedCode   = "spawn_failed"
	spawnFailedPrefix = "could not start the session: "
	maxSpawnReason    = 300
)

// spawnFailedMsg is the generic spawn refusal as a listing row shows it: the reason is in the server log.
const spawnFailedMsg = "could not start session; the reason is in CuliBox's log (the terminal running culibox serve, or service.log in the data root)"

// unknownAgentMsg is the spawn refusal for a profile that is gone, for example
// one deleted in another tab after this page loaded.
const unknownAgentMsg = "this profile no longer exists: reload the page and pick another"

// profilesNewerSpawnMsg is the spawn refusal shown while profiles.json was
// written by a newer CuliBox (#291); `culibox doctor` shows the versions.
const profilesNewerSpawnMsg = "no session can start: profiles.json was written by a newer CuliBox. Run that CuliBox again, or restore the pre-upgrade backup (docs/UPGRADING.md); culibox doctor shows the versions"

// spawnActor is who the audit names for a spawn: "bearer" for a bearer token,
// else the signed-in browser's "web".
func spawnActor(r *http.Request) string {
	if credKindOf(r) == credBearer {
		return broker.CredBearer
	}
	return storeActor
}

// handleSessions serves GET (list) and POST (spawn) on /api/sessions.
func (a *API) handleSessions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if credKindOf(r) == credCookie {
			a.Sessions.MarkSeen()
		}
		list := a.Sessions.List()
		for i := range list {
			list[i] = withReopenText(list[i])
		}
		writeJSON(w, http.StatusOK, list)
	case http.MethodPost:
		var req struct {
			Agent     string         `json:"agent"`
			Name      string         `json:"name"`
			Cwd       string         `json:"cwd"`
			Options   map[string]any `json:"options"`
			Runtime   string         `json:"runtime"`   // "" = the agent's default (box)
			Prompt    string         `json:"prompt"`    // first message (claude only; the launcher validates)
			Replyable *bool          `json:"replyable"` // nil = the profile's default
			Account   string         `json:"account"`   // "" = the profile's own account, else default
			Login     bool           `json:"login"`     // sign-in session for a named claude account (host tier)
			Clone     *bool          `json:"clone"`     // nil = the profile decides; false = in place; true = its clone (box only)
			AddRoot   bool           `json:"add_root"`  // the New session form only: make the folder a workspace root (#343)
			// HostDropsAck: the caller knows a host run of a profile with bindings has
			// them as its default credentials, not a limit (#360), and drops what a box
			// setup carries (#359). The spawn refuses a host run without it when
			// something is dropped, or when there are bindings and the project is not
			// saved as Host.
			HostDropsAck bool `json:"host_drops_bindings"`
			// HostOwnLogin: kinds ("github", "aws") a host run takes from this
			// machine's own login instead of the binding (#375). Shape is checked
			// here; whether the profile binds the kind, and the Box tier ignoring
			// it, are the session layer's. A pointer, because absent (or null)
			// and [] differ (D8, #414): absent lets the session layer pick the
			// default for a Host run; a list, [] included, is used as given.
			// Absent from the signed-in browser reads as [] (S3a, below).
			HostOwnLogin *[]string `json:"host_own_login"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || req.Agent == "" {
			writeErr(w, http.StatusBadRequest, "agent required")
			return
		}
		// Reject anything but the two known tiers. An unrecognised value must not
		// fall through to a default — dropping to the host tier by typo is exactly
		// the silent de-containment this design exists to prevent.
		switch req.Runtime {
		case "", config.RuntimeBox, config.RuntimeHost:
		default:
			writeErr(w, http.StatusBadRequest, "runtime must be box or host")
			return
		}
		// A clone is a box's own copy of the repo: the host tier never gets one.
		if req.Clone != nil && *req.Clone && req.Runtime == config.RuntimeHost {
			writeErr(w, http.StatusBadRequest, "a clone runs only in a box")
			return
		}
		var ownIn []string
		if req.HostOwnLogin != nil {
			ownIn = *req.HostOwnLogin
		}
		own, err := launcher.NormalizeHostOwnLogin(ownIn)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		// D8's server default is for API callers (a bearer token). The signed-in
		// browser's page sends the list its Host lines show whenever Host is
		// picked (R30), so an absent field from a browser session is a page
		// loaded before that, whose screen showed the binding: it gets the
		// bindings ([]), the safe side, never this machine's login (S3a).
		ownDefault := req.HostOwnLogin == nil && credKindOf(r) != credCookie
		cwd := strings.TrimSpace(req.Cwd)
		if req.Login {
			// A login session runs in its account's own folder, which the session
			// layer picks: the caller sends no folder, and none is filled in here.
			if cwd != "" || req.AddRoot {
				writeErr(w, http.StatusBadRequest, "a login session runs in its account's own folder: send no cwd or add_root")
				return
			}
		} else {
			// An omitted cwd means "the profile's own": the UI pre-fills it, but an API
			// client (or a clone profile whose default_cwd is the clone) would otherwise
			// land in DefaultCwd. No existence check — a clone's first spawn creates it.
			if cwd == "" && a.ProfileCwd != nil {
				cwd = strings.TrimSpace(a.ProfileCwd(req.Agent))
			}
			if cwd == "" {
				cwd = a.DefaultCwd // default working dir ($HOME unless configured)
			}
		}
		// Name is a free-form display label (blank → working-dir default), so a
		// spawn no longer fails on the name.
		// A refusal that is actionable and names only what the caller just supplied
		// (an unboxable workspace, a rejected first message) is shown as it is; any
		// other failure answers its scrubbed reason with code spawn_failed — see writeSpawnErr.
		spec := launcher.SpawnSpec{
			Agent: req.Agent, Name: req.Name, Cwd: cwd, Options: req.Options, Runtime: req.Runtime,
			Prompt: req.Prompt, Replyable: req.Replyable, Account: req.Account, Login: req.Login, Clone: req.Clone,
			HostDropsAck: req.HostDropsAck, HostOwnLogin: own, HostOwnLoginDefault: ownDefault, Actor: spawnActor(r),
		}
		info, err := a.Sessions.Spawn(spec)
		if err != nil {
			writeSpawnErr(w, r, a.Sessions, req.Agent, a.Home, err)
			return
		}
		// A rejected override must not look accepted: say which were dropped.
		// Response only; session.Info and the sidecar do not carry it.
		resp := struct {
			session.Info
			OptionsDropped []launcher.OptionDrop `json:"options_dropped,omitempty"`
			Root           *rootAdd              `json:"root,omitempty"`
		}{Info: info}
		if a.OptionsDropped != nil {
			resp.OptionsDropped = a.OptionsDropped(spec)
		}
		// The root add comes last and never fails the spawn: the session is
		// already running, and a refusal is only reported.
		resp.Root = a.rootAfterSpawn(r, info, req.AddRoot, req.Clone != nil && *req.Clone)
		writeJSON(w, http.StatusCreated, resp)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// appOpenNoShellMsg refuses "+ Shell" on an app's Open session (or a row under
// one): it runs in its own box with no folder of the user's, so a shell
// "beside" it would be a box over no folder, listed as if it were in the open box.
const appOpenNoShellMsg = "an Open session from an app run has no shell: it runs in its own box, with no folder of yours"

// handleSpawnShell serves POST /api/sessions/{id}/shell: a quick shell in the
// parent's working directory and tier, recorded as the parent's companion. The
// body is ignored, so cwd, tier and parent can only come from the server's own
// session list. This is the only place a request names a session's parent
// (Restart and a stopped parent's reopen take it from the server's own records);
// it is reachable from the signed-in browser only (never a bearer token, never
// an agent, which has no cookie), so an agent cannot hide a session under
// another or have one ended with a parent it chose. Nesting is one level: a shell's
// target is replaced by its own parent, but only by the one on the seat the shell
// was linked to (session.Info.Seat; for a link from before seats, by one created
// no later than the shell): any other reused a freed id. When nothing alive
// is left to belong to (the parent exited or is gone), the shell opens
// unlinked in the target's own cwd and tier, as "+ Shell" always did.
func (a *API) handleSpawnShell(w http.ResponseWriter, r *http.Request, targetID string) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if credKindOf(r) != credCookie || !strictSameOrigin(r) {
		writeErr(w, http.StatusForbidden, "shells are started from the web UI")
		return
	}
	byID := make(map[string]session.Info)
	for _, in := range a.Sessions.List() {
		byID[in.ID] = in
	}
	target, ok := byID[targetID]
	if !ok {
		writeErr(w, http.StatusNotFound, "no such session")
		return
	}
	if target.AppOpen || byID[target.ParentID].AppOpen { // the only writer of ParentID: no shell under an Open session
		writeErrCode(w, http.StatusConflict, appOpenNoShellMsg, "app_open")
		return
	}
	parent, linked := target, true
	if target.ParentID != "" {
		p, ok := byID[target.ParentID]
		// The client's nesting rule, server-side (shellnest.js): a parent must be
		// top-level and the shell's own, or the shell is listed as top-level.
		own := p.Seat == target.ParentSeat
		if target.ParentSeat == "" {
			own = !p.Created.After(target.Created)
		}
		if ok && p.ParentID == "" && own {
			parent = p
		} else {
			linked = false
		}
	}
	if parent.Exited {
		linked = false
	}
	spec := launcher.SpawnSpec{Cwd: target.Cwd, Runtime: target.Runtime}
	if linked {
		spec = launcher.SpawnSpec{Cwd: parent.Cwd, Runtime: parent.Runtime, ParentID: parent.ID, ParentSeat: parent.Seat}
	}
	shell := ""
	if a.QuickShell != nil {
		shell = a.QuickShell()
	}
	if shell == "" {
		writeErr(w, http.StatusConflict, "no shell profile")
		return
	}
	spec.Agent, spec.Name = shell, "sh:"+filepath.Base(spec.Cwd)
	// Named like every other spawn's caller, though only a browser reaches here
	// (a bearer token is refused above).
	spec.Actor = spawnActor(r)
	info, err := a.Sessions.Spawn(spec)
	if err != nil {
		writeSpawnErr(w, r, a.Sessions, shell, a.Home, err)
		return
	}
	writeJSON(w, http.StatusCreated, info)
}

// handleReopenStopped serves "Reopen all": POST queues every stopped session
// (202 {"queued": n}; 409 reopen_running while a run is going; 423 store_locked)
// and GET answers the run's progress. The request itself writes no audit row;
// each session it restarts audits like any start, naming the caller (spawnActor).
func (a *API) handleReopenStopped(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, a.Sessions.ReopenState())
	case http.MethodPost:
		if !checkMutationGuard(w, r) {
			return
		}
		n, err := a.Sessions.ReopenStopped(spawnActor(r))
		switch {
		case err == nil:
			writeJSON(w, http.StatusAccepted, map[string]int{"queued": n})
		case errors.Is(err, session.ErrReopenRunning):
			writeErrCode(w, http.StatusConflict, err.Error(), "reopen_running")
		default:
			writeSpawnErr(w, r, a.Sessions, "(reopen stopped)", a.Home, err)
		}
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleSession serves DELETE (kill) on /api/sessions/{id}.
func (a *API) handleSession(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/sessions/")
	// POST|GET /api/sessions/reopen-stopped: first of all, before any id-based
	// route. Session ids are <agent>-<n>, so none is this exact word.
	if id == "reopen-stopped" {
		a.handleReopenStopped(w, r)
		return
	}
	// GET /api/sessions/{id}/procs — a session's live process list (#130).
	if sid, ok := strings.CutSuffix(id, "/procs"); ok {
		a.handleSessionProcs(w, r, sid)
		return
	}
	// GET /api/sessions/{id}/usage — per-window context/model/effort. 204 when the
	// session isn't claude or has no locatable transcript (a normal, quiet miss).
	if strings.HasSuffix(id, "/usage") {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		sid := strings.TrimSuffix(id, "/usage")
		if u, ok := a.Sessions.UsageFor(sid); ok {
			writeJSON(w, http.StatusOK, u)
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	// POST|DELETE /api/sessions/{id}/aws/elevate and POST .../aws/sso-login:
	// before the /aws suffix check below, which would not match them anyway.
	if sid, ok := strings.CutSuffix(id, elevateSuffix); ok {
		a.handleElevate(w, r, sid)
		return
	}
	if sid, ok := strings.CutSuffix(id, ssoLoginSuffix); ok {
		a.handleSSOLogin(w, r, sid)
		return
	}
	// GET /api/sessions/{id}/aws — the session's AWS (inline or named
	// connections), GitHub and/or token binding, broker counters and recent
	// audit rows. 204 when the session is unknown or has no binding; 404
	// when the broker is not running.
	if strings.HasSuffix(id, "/aws") {
		if a.AWS == nil {
			writeErr(w, http.StatusNotFound, "credential broker not enabled")
			return
		}
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		sid := strings.TrimSuffix(id, "/aws")
		var st any
		var ok bool
		if cs, isCS := a.AWS.(credAwareAWSStatus); isCS {
			st, ok = cs.AWSStatusFor(sid, credKindOf(r) == credCookie)
		} else {
			st, ok = a.AWS.AWSStatus(sid)
		}
		if ok {
			writeJSON(w, http.StatusOK, st)
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	// GET /api/sessions/{id}/egress — the egress line for a box without AWS
	// access (the /aws route is 204 for it). 204 when the session is unknown or
	// has no egress control; 404 when egress control is not running.
	if strings.HasSuffix(id, "/egress") {
		if a.Egress == nil {
			writeErr(w, http.StatusNotFound, "egress control not enabled")
			return
		}
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if st, ok := a.Egress.EgressStatus(strings.TrimSuffix(id, "/egress")); ok {
			writeJSON(w, http.StatusOK, st)
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	// GET /api/sessions/{id}/peek — the agent's last message plus the mid-tool
	// flag. 204 when the session isn't claude or has no readable transcript;
	// the client distinguishes those two using Info.agent.
	if strings.HasSuffix(id, "/peek") {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		sid := strings.TrimSuffix(id, "/peek")
		if p, ok := a.Sessions.PeekFor(sid); ok {
			writeJSON(w, http.StatusOK, p)
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	// GET /api/sessions/{id}/activity[?before=<ms>&limit=<n>] — the transcript
	// timeline merged with the credential and approval audit rows. Cookie
	// session only.
	if sid, ok := strings.CutSuffix(id, "/activity"); ok {
		a.handleActivity(w, r, sid)
		return
	}
	// GET /api/sessions/{id}/boxfile?path=<abs box path>[&download=1] — a file
	// the boxed session's Playwright MCP saved, served read-only. Everything in
	// that directory is written by the box, so the path must sit under the one
	// allowlisted box dir and the open goes through boxread. Nothing about the
	// request or the file is logged.
	if sid, ok := strings.CutSuffix(id, "/boxfile"); ok {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		a.handleBoxFile(w, r, sid)
		return
	}
	// GET /api/sessions/{id}/attribution — context-by-tool breakdown (full-transcript
	// scan, on demand). 204 for non-claude / no transcript.
	if strings.HasSuffix(id, "/attribution") {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		sid := strings.TrimSuffix(id, "/attribution")
		if at, ok := a.Sessions.AttributionFor(sid); ok {
			writeJSON(w, http.StatusOK, at)
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	// POST /api/sessions/{id}/replyable — operator opt-in for accepting messages.
	if strings.HasSuffix(id, "/replyable") {
		if !checkMutationGuard(w, r) {
			return
		}
		var body struct {
			Replyable bool `json:"replyable"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<10)
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "bad body")
			return
		}
		sid := strings.TrimSuffix(id, "/replyable")
		// The claude-only scope is enforced in the session layer, not here —
		// this just names which refusal happened. 403, not 404: the session
		// exists, it simply cannot be granted this.
		switch err := a.Sessions.SetReplyable(sid, body.Replyable); {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, session.ErrNoSession):
			writeErr(w, http.StatusNotFound, "no such session")
		default:
			// ErrNotClaude and anything a future revision adds: a refusal to
			// grant, on a session that exists. 403 fails closed for a reason
			// this handler does not recognise.
			writeErr(w, http.StatusForbidden, err.Error())
		}
		return
	}
	// POST /api/sessions/{id}/message — type one line into a waiting session.
	// Every guard is re-checked in the session layer; the client's disabled
	// button is UX, not the control.
	if strings.HasSuffix(id, "/message") {
		if !checkMutationGuard(w, r) {
			return
		}
		var body struct {
			Text string `json:"text"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "bad body")
			return
		}
		sid := strings.TrimSuffix(id, "/message")
		err := a.Sessions.SendMessage(sid, body.Text)
		switch {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, session.ErrBadText):
			writeErr(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, session.ErrNoSession):
			writeErr(w, http.StatusNotFound, err.Error())
		case errors.Is(err, session.ErrNotReplyable), errors.Is(err, session.ErrNotClaude),
			errors.Is(err, session.ErrRepliesDisabled):
			writeErr(w, http.StatusForbidden, err.Error())
		// ErrNoTranscript joins the two "not right now" reasons rather than the
		// "never" ones: the transcript may well become readable on the next poll.
		case errors.Is(err, session.ErrNotWaiting), errors.Is(err, session.ErrPending),
			errors.Is(err, session.ErrNoTranscript), errors.Is(err, session.ErrAnswerBusy):
			writeErr(w, http.StatusConflict, err.Error())
		default:
			// The session died between the guard and the write.
			writeErr(w, http.StatusGone, "session is gone")
		}
		return
	}
	// POST /api/sessions/{id}/interrupt — stop what the session is doing: Esc
	// for an agent (its turn ends, it keeps running), Ctrl+C for a shell. The
	// key is chosen in the session layer. No body and no reply opt-in: it can
	// only stop work, never start it.
	if strings.HasSuffix(id, "/interrupt") {
		if !checkMutationGuard(w, r) {
			return
		}
		switch err := a.Sessions.Interrupt(strings.TrimSuffix(id, "/interrupt")); {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, session.ErrNoSession):
			writeErr(w, http.StatusNotFound, "no such session")
		case errors.Is(err, session.ErrNotLive):
			writeErr(w, http.StatusConflict, err.Error())
		case errors.Is(err, session.ErrBinUnresolved):
			writeErr(w, http.StatusConflict, err.Error())
		case errors.Is(err, session.ErrTooSoon):
			writeErr(w, http.StatusTooManyRequests, err.Error())
		default:
			writeErr(w, http.StatusGone, "session is gone")
		}
		return
	}
	// POST /api/sessions/{id}/reattach — one attempt to attach to a detached
	// session (#484), answered when it is done. No body: it only gives the page
	// back the terminal of an agent that runs already.
	if sid, ok := strings.CutSuffix(id, "/reattach"); ok {
		if !checkMutationGuard(w, r) {
			return
		}
		switch err := a.Sessions.Reattach(sid); {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, session.ErrNoSession):
			writeErr(w, http.StatusNotFound, "no such session")
		case errors.Is(err, session.ErrNotLive):
			writeErrCode(w, http.StatusConflict, "the session has ended", "ended")
		default:
			writeErrCode(w, http.StatusServiceUnavailable, session.ErrReattachFailed.Error(), "reattach_failed")
		}
		return
	}
	// POST /api/sessions/{id}/answer — one key into a permission dialog, only
	// for the exact command the operator reviewed (ask_sha256). Every gate is
	// in the session layer; this validates the shape and names the refusal.
	if strings.HasSuffix(id, "/answer") {
		if !checkMutationGuard(w, r) {
			return
		}
		var body struct {
			Choice    string `json:"choice"`
			AskSHA256 string `json:"ask_sha256"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<10)
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !sha256HexRe.MatchString(body.AskSHA256) {
			writeErr(w, http.StatusBadRequest, "bad body")
			return
		}
		switch err := a.Sessions.Answer(strings.TrimSuffix(id, "/answer"), body.Choice, body.AskSHA256); {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, session.ErrBadChoice):
			writeErr(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, session.ErrNoSession):
			writeErr(w, http.StatusNotFound, "no such session")
		case errors.Is(err, session.ErrNotClaude), errors.Is(err, session.ErrNotReplyable),
			errors.Is(err, session.ErrRepliesDisabled):
			writeErr(w, http.StatusForbidden, err.Error())
		case errors.Is(err, session.ErrNotLive):
			// Mirrors /interrupt: a died-between-the-guard-and-the-write race is
			// a 410 (below), but a session that simply isn't live right now
			// (exited/detached) is a normal, retryable conflict, not "gone".
			writeErr(w, http.StatusConflict, err.Error())
		case errors.Is(err, session.ErrAnswerBusy):
			writeErr(w, http.StatusConflict, err.Error())
		case errors.Is(err, session.ErrBoxedYes):
			writeErr(w, http.StatusConflict, "Open the terminal to allow this: the prompt of a boxed session can be changed by another session of the project.")
		case errors.Is(err, session.ErrNotBlocked), errors.Is(err, session.ErrPromptChanged):
			// ErrPromptChanged also covers a repeat answer on an unchanged
			// prompt (control.go's lastAnswered memo) — the session layer
			// cannot and does not distinguish the two, so the body stays the
			// sentinel's own text ("the prompt changed"); the web client (Task
			// 11/12's answerErrorText) is what turns a 409 here into "Already
			// answered — if the dialog is still open, answer in the terminal."
			writeErr(w, http.StatusConflict, err.Error())
		case errors.Is(err, session.ErrTooSoon):
			writeErr(w, http.StatusTooManyRequests, err.Error())
		default:
			writeErr(w, http.StatusGone, "session is gone")
		}
		return
	}
	// POST /api/sessions/{id}/shell — start a companion shell nested under the
	// session; the only writer of ParentID.
	if sid, ok := strings.CutSuffix(id, "/shell"); ok {
		a.handleSpawnShell(w, r, sid)
		return
	}
	// POST /api/sessions/{id}/restart — replace an exited session (still in
	// retention) with a new one from the same spec; 201 + the new session.
	// POST /api/sessions/{id}/use-saved-token — the same for a live Host session
	// whose sign-in was refused: it goes on with its conversation on the saved token.
	// POST /api/sessions/{id}/update-agent — the same for an idle live Host session
	// whose agent is older than the installed one.
	asRestart := func(sid string, run func(id, actor string) (session.Info, error)) {
		if !checkMutationGuard(w, r) {
			return
		}
		info, err := run(sid, spawnActor(r))
		switch {
		case err == nil:
			writeJSON(w, http.StatusCreated, info)
		case errors.Is(err, session.ErrNoSession):
			writeErr(w, http.StatusNotFound, "no such session")
		case errors.Is(err, session.ErrNotExited), errors.Is(err, session.ErrRestarting),
			errors.Is(err, session.ErrNotLive), errors.Is(err, session.ErrLoginNotRefused), errors.Is(err, session.ErrNotEnded),
			errors.Is(err, session.ErrNoAgentUpdate), errors.Is(err, session.ErrAgentBusy), errors.Is(err, session.ErrAgentNotEnded),
			errors.Is(err, launcher.ErrOtherSignIn):
			writeErr(w, http.StatusConflict, err.Error())
		case errors.Is(err, launcher.ErrLoginUnknown), errors.Is(err, session.ErrSavedTokenSlow):
			writeErr(w, http.StatusServiceUnavailable, err.Error())
		case errors.Is(err, session.ErrParentStopped):
			writeErrCode(w, http.StatusConflict, err.Error(), "parent_stopped")
		case errors.Is(err, session.ErrNotRestartable):
			writeErrCode(w, http.StatusConflict, err.Error(), "not_restartable")
		default:
			// The restarted session's profile name, so a needs_copy suggestion is
			// <home>/box-clones/<profile>; the label is the fallback.
			agent := "(restart " + sid + ")"
			if info, ok := a.Sessions.Get(sid); ok && info.Agent != "" {
				agent = info.Agent
			}
			writeSpawnErr(w, r, a.Sessions, agent, a.Home, err)
		}
	}
	if sid, ok := strings.CutSuffix(id, "/restart"); ok {
		asRestart(sid, a.Sessions.Restart)
		return
	}
	if sid, ok := strings.CutSuffix(id, "/use-saved-token"); ok {
		asRestart(sid, a.Sessions.UseSavedToken)
		return
	}
	if sid, ok := strings.CutSuffix(id, "/update-agent"); ok {
		asRestart(sid, a.Sessions.UpdateAgent)
		return
	}
	// POST /api/sessions/{id}/bring-home — "Bring work home now": start the
	// return and answer 202 at once; the result lands on the session's return state.
	// The optional body {"overwrite": [branch, ...]} names the branches whose
	// box/<branch> the user confirmed overwriting; every other branch only
	// fast-forwards. Each overwrite is audited (clone_override, in the name of
	// who asked) before the ref moves, and refused when it cannot be.
	if sid, ok := strings.CutSuffix(id, "/bring-home"); ok {
		if !checkMutationGuard(w, r) {
			return
		}
		overwrite, ok := bringHomeOverwrite(w, r)
		if !ok {
			return
		}
		switch err := a.Sessions.BringHome(sid, overwrite, spawnActor(r)); {
		case err == nil:
			writeJSON(w, http.StatusAccepted, map[string]bool{"started": true})
		case errors.Is(err, session.ErrNoSession):
			writeErr(w, http.StatusNotFound, "no such session")
		case errors.Is(err, session.ErrNotClone), errors.Is(err, session.ErrReturning):
			writeErr(w, http.StatusConflict, err.Error())
		default:
			writeErr(w, http.StatusInternalServerError, "bring home failed")
		}
		return
	}
	if id == "" {
		writeErr(w, http.StatusBadRequest, "id required")
		return
	}
	switch r.Method {
	case http.MethodDelete:
		if _, ok := a.Sessions.Get(id); !ok {
			writeErr(w, http.StatusNotFound, "no such session")
			return
		}
		if err := a.Sessions.Kill(id, spawnActor(r)); err != nil {
			if errors.Is(err, session.ErrNotFound) { // pruned between Get and Kill
				writeErr(w, http.StatusNotFound, "no such session")
				return
			}
			writeErr(w, http.StatusInternalServerError, "kill failed")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPatch:
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "bad request")
			return
		}
		if err := a.Sessions.Rename(id, req.Name); err != nil {
			switch {
			case errors.Is(err, session.ErrNotFound):
				writeErr(w, http.StatusNotFound, "no such session")
			case errors.Is(err, session.ErrInvalidName):
				writeErr(w, http.StatusBadRequest, err.Error())
			default:
				writeErr(w, http.StatusInternalServerError, "rename failed")
			}
			return
		}
		if info, ok := a.Sessions.Get(id); ok {
			writeJSON(w, http.StatusOK, withReopenText(info))
		} else { // pruned between Rename and Get — renamed, but already gone
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// bringHomeOverwrite reads the optional body of POST .../bring-home: no body,
// {} or an empty list overwrites nothing. A body of another shape, over 8 KiB,
// or with an empty branch name is answered 400 here and reported false. The
// names are only compared with the clone's own branch names, never run.
func bringHomeOverwrite(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	var req struct {
		Overwrite []string `json:"overwrite"`
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req)
	if errors.Is(err, io.EOF) {
		return nil, true
	}
	if err != nil || slices.Contains(req.Overwrite, "") {
		writeErr(w, http.StatusBadRequest, "bad request")
		return nil, false
	}
	if len(req.Overwrite) == 0 {
		return nil, true
	}
	return req.Overwrite, true
}
