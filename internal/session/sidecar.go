package session

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
)

// sessionMeta is the metadata abduco cannot recover on its own. The agent name
// is derivable from the id (<agent>-<n>), but cwd and the original created time
// are not — so they live in the sidecar.
type sessionMeta struct {
	Agent   string    `json:"agent"`
	Name    string    `json:"name,omitempty"` // mutable display label
	Cwd     string    `json:"cwd,omitempty"`
	Created time.Time `json:"created"`
	// Bin is the program the session was started with. Its project may name
	// another one since. Records from before lack it (binForMeta).
	Bin string `json:"bin,omitempty"`
	// Workspace is the boxed workspace's real path when the box was made (see
	// Session.workspace); "" for a host session or a record from before it.
	Workspace string `json:"workspace,omitempty"`
	// TranscriptKey is the key of the conversations folder the session's box
	// mounted (Session.transcriptKey); "" for a host session or a record from
	// before #330, whose transcripts are in the box home.
	TranscriptKey string `json:"transcript_key,omitempty"`
	// createdGuessed marks an orphan adopted with no record: Created is the
	// adoption time, not the start. In memory only, between reconcile and
	// reattach.
	createdGuessed bool
	// ToolsUnknown marks the same orphan for good: its box may have any version of
	// the tool store mounted, and no later record can say which (KeepsTool).
	ToolsUnknown bool `json:"tools_unknown,omitempty"`
	// Runtime is the tier the session was spawned under (box|host). It must
	// survive a restart: without it, reconcile cannot tell which reattached
	// sessions still own a box, and the orphan reaper would stop boxes out from
	// under live sessions. An empty value means a pre-containment entry, which
	// is host by definition.
	Runtime string `json:"runtime,omitempty"`
	// Box is the container name for a boxed session. Stored rather than
	// recomputed: the workspace directory can be moved or deleted while the
	// agent is still running, and a name that cannot be recomputed means a box
	// that leaks or gets reaped out from under a live session.
	Box string `json:"box,omitempty"`
	// Replyable is the operator's opt-in to accepting messages from the peek
	// panel. It is agent-box's own permission, not a flag passed to the agent,
	// and it defaults to false — including for a record written before this
	// field existed. A session must never become repliable by surviving a
	// restart.
	Replyable bool `json:"replyable,omitempty"`
	// Submitted records that the session has had at least one Enter-submitted
	// input — the gate that lets a silent agent read as "needs you" rather than
	// "idle". A pointer so a record written before this field existed decodes
	// to nil ("unknown"), which reconcile restores as TRUE for agents: showing a
	// stale amber once beats hiding an agent that is waiting on you.
	Submitted *bool `json:"submitted,omitempty"`
	// Options are the per-spawn option overrides the launcher accepted
	// (bools and enum choices, never secrets): what Restart re-applies.
	Options map[string]any `json:"options,omitempty"`
	// ClaudeSessionID is Claude Code's own conversation id, as last validated
	// through its live registry (follows /clear). Restart resumes it.
	ClaudeSessionID string `json:"claude_session_id,omitempty"`
	// ClaudeSessionIDs is every Claude conversation this session has had since
	// spawn, oldest first (a /clear starts a new one), capped at
	// maxConversationIDs. Per-session cost is the sum over these.
	ClaudeSessionIDs []string `json:"claude_session_ids,omitempty"`
	// CostComplete says ClaudeSessionIDs is the whole history: true only for a
	// claude session created by a spawn that has recorded every conversation
	// since. A record from before this field, a dropped bad entry or a hit cap
	// leaves it false, so a cost summed from the list is shown as partial.
	CostComplete bool `json:"cost_complete,omitempty"`
	// Account is the agent account the session runs under; empty = default.
	// Restart re-spawns under it, so its credentials and transcripts match.
	Account string `json:"account,omitempty"`
	// StateAccount is the account name the session's box and its kept state are
	// keyed with when it is not Account (Session.stateAccount). Records from
	// before lack it: theirs is Account.
	StateAccount string `json:"state_account,omitempty"`
	// AccountToken says the box runs on that account's token, so the quota it
	// reports is the token's. Records from before lack it and read false.
	AccountToken bool `json:"account_token,omitempty"`
	// HostSignIn is Session.hostSignIn. Records from before lack it: a refused
	// sign-in of theirs shows in the terminal only.
	HostSignIn string `json:"host_sign_in,omitempty"`
	// RefusedSignIn is Session.refused's answer while there is one: digests and
	// names only.
	RefusedSignIn *launcher.SignIn `json:"refused_sign_in,omitempty"`
	// ConfigDir is that account's config dir, recorded only for a host-tier
	// session under a non-default account (usage and peek read transcripts
	// from it). Stored rather than recomputed so it survives the account
	// being edited or removed while the session still runs.
	ConfigDir string `json:"config_dir,omitempty"`
	// AWS and GitHub are the bindings the session was spawned with, so a profile
	// edit never changes a running session's scope, and BrokerNonce is that
	// spawn's token nonce: without it the box's token stops verifying after a
	// restart. The JSON key stays "aws_nonce": records written before GitHub
	// bindings existed must still restore.
	AWS    *config.AWSBinding    `json:"aws,omitempty"`
	GitHub *config.GitHubBinding `json:"github,omitempty"`
	// AWSConns are the named AWS connections the session was spawned with, as
	// the launcher cloned them (sorted by name; the sidecar keeps them, not the
	// host config, so a removed connection keeps working for a running session).
	// Records from before aws_connections existed lack the key and read as none.
	AWSConns []config.AWSConnection `json:"aws_connections,omitempty"`
	// Tokens and PATs are the static-token entries the session was spawned
	// with, as the launcher cloned them (the value reference, never the value).
	// Records from before N3 lack both and read as none.
	Tokens []config.StaticToken `json:"tokens,omitempty"`
	PATs   []config.StaticToken `json:"pats,omitempty"`
	// EgressAllow and EgressOpen are the profile's network policy as spawned;
	// a record from before them restores with none.
	EgressAllow []string `json:"egress_allow,omitempty"`
	EgressOpen  bool     `json:"egress_open,omitempty"`
	// EgressLive is the policy a live change applied (#95); absent until one
	// does. The spawn-time pair above stays: it is in the binding hash.
	EgressLive  *egressLiveMeta `json:"egress_live,omitempty"`
	BrokerNonce string          `json:"aws_nonce,omitempty"`
	// Library is Session.Library, the grants of the Library entries that need
	// a token and loaded. Records from before lack it and read as none.
	Library []config.LibraryGrant `json:"library_remote,omitempty"`
	// EgressNonce is the spawn's egress-token nonce (any boxed session with
	// egress). Records from before A1 lack it; restore backfills BrokerNonce.
	EgressNonce string `json:"egress_nonce,omitempty"`
	// BundleDrops is what the config bundle left out for this boxed session,
	// kept so the UI still says so after a daemon restart. Records from before
	// A3 lack it and read as none.
	BundleDrops []bundle.Drop `json:"bundle_drops,omitempty"`
	// LibrarySkills is Info.LibrarySkills. Records from before lack it and read as
	// none.
	LibrarySkills []LibrarySkill `json:"library_skills,omitempty"`
	// HostDropped is what a host session runs without (Info.HostDropped), kept
	// so the card still says so after a daemon restart. Records from before
	// lack it and read as none.
	HostDropped []string `json:"host_dropped,omitempty"`
	// HostOwnLogin and HostOwnActor are Session.HostOwnLogin and who chose it
	// (#375), so the card still says so after a daemon restart and a Restart
	// carries both. Records from before lack them and read as none.
	HostOwnLogin []string `json:"host_own_login,omitempty"`
	HostOwnActor string   `json:"host_own_login_actor,omitempty"`
	// HostOwnLoginDefaulted: HostOwnLogin is the server default of a start that
	// sent no host_own_login (D8, #414), not the caller's pick. Records from
	// before lack it and read false.
	HostOwnLoginDefaulted bool `json:"host_own_login_defaulted,omitempty"`
	// HostAckSaved is Session.hostAckSaved. Records from before lack it and read
	// false: every one of their Host starts was acknowledged at the start.
	HostAckSaved bool `json:"host_ack_saved,omitempty"`
	// HostAckKinds is Session.hostAckKinds, the kinds covered by the
	// acknowledgement. omitzero: an empty list is kept, and only a record that
	// does not know has none.
	HostAckKinds []string `json:"host_ack_kinds,omitzero"`
	// Login marks a session that only signs an account in (#384), so a Restart
	// and a reattach keep it one. Records from before lack it and read false.
	Login bool `json:"login,omitempty"`
	// HostBroker marks a host session whose bindings reach it through its own
	// broker socket (#360), so a daemon restart reopens that socket (with the
	// stored nonce) and the start-up sweep keeps its dir. Records from before
	// lack it and read as none.
	HostBroker bool `json:"host_broker,omitempty"`
	// Clone is the clone refresh result of a clone-mode session, kept so the UI
	// still shows it after a daemon restart. Records from before the refresh
	// lack it and read as none.
	Clone *CloneInfo `json:"clone,omitempty"`
	// ContextPaths and CloneOf are the profile's context_paths and clone source
	// as of the spawn, so the UI still shows what the box could read after a
	// restart or a profile edit. Records from before lack both and read as none.
	ContextPaths []string `json:"context_paths,omitempty"`
	CloneOf      string   `json:"clone_of,omitempty"`
	// ToolFolders are the program folders of the Library the session's box has
	// mounted, by host path. They stay protected while the session lives, also
	// after a restart and once they are out of the Library (holdToolFolders).
	// Records from before lack them and read as none.
	ToolFolders []string `json:"tool_folders,omitempty"`
	// Tools are the tool versions the session's box has mounted
	// (library.ToolVersion.String), fixed at spawn: the tool store keeps them for
	// as long as the session runs (KeepsTool). Records from before lack them and
	// read as none.
	Tools []string `json:"tools,omitempty"`
	// WorkspaceRoot is Info.WorkspaceRoot as computed at spawn. Records from
	// before it lack it and have it computed once at load.
	WorkspaceRoot string `json:"workspace_root,omitempty"`
	// LockedFiles are the files the box layer locked on the host for this
	// session's box at spawn (macOS, Info.LockedFiles).
	LockedFiles []string `json:"locked_files,omitempty"`
	// Exclusive: the session's box is its own (an elevate binding). Records
	// written before M3b have no key and read as false.
	Exclusive bool `json:"exclusive,omitempty"`
	// BaseAccess is the base-role probe result per AWS binding key ("" = the
	// legacy binding, else the connection name), updated by a re-probe.
	// Records from before the probe lack it: every key reads "not checked".
	BaseAccess map[string]awsprobe.Result `json:"base_access,omitempty"`
	// SSODirect is what the sso_direct gate left per AWS binding key at spawn
	// (hours of validity, account). Absent for assume_role-only sessions.
	SSODirect map[string]ssoSpawnInfo `json:"sso_direct,omitempty"`
	// ParentID is the session this one is a companion shell of; empty for a
	// top-level session. Written once at spawn, restored by Reconcile.
	ParentID string `json:"parent_id,omitempty"`
	// Seat is Session.seat, and ParentSeat the seat ParentID was on. Records from
	// before lack both: metaSeat, and a link that is the id alone.
	Seat       string `json:"seat,omitempty"`
	ParentSeat string `json:"parent_seat,omitempty"`
	// EndedAt is when the agent exited, written once the exit has settled
	// (Manager.endedSettle) and never after the daemon's shutdown signal: a
	// reboot kills boxed agents while the daemon drains, and those did not end.
	EndedAt *time.Time `json:"ended_at,omitempty"`
	// StoppedAt is when the session was found stopped (its agent gone with the
	// machine, not ended by the user or by itself). Set by Reconcile, so it says
	// when that was noticed, never when the agent really stopped.
	StoppedAt *time.Time `json:"stopped_at,omitempty"`
	// Launch is Session.launch: what is recorded after a daemon restart, a lost
	// entry or a Host /clear, is recorded with it. Records from before lack it.
	Launch *LaunchFacts `json:"launch,omitempty"`
	// GivenSessionID is the agent conversation the host itself started the session
	// on (Session.givenID): the only one of a box that Launch speaks for.
	GivenSessionID string `json:"given_session_id,omitempty"`
	// TermModes are the modes the session's program had set in the terminal
	// (recordTermModes). Records from before lack it: a page then learns them
	// when the program says them next.
	TermModes *termModes `json:"term_modes,omitempty"`
	// NameGiven says a person typed Name. Records from before 0.78.0 lack it (nameWasGiven).
	NameGiven bool `json:"name_given,omitempty"`
	// Left marks a boxed session whose row is gone while its agent may still run
	// (Manager.left): it comes back without a row. EndAsked: the user ended it.
	Left     bool `json:"left,omitempty"`
	EndAsked bool `json:"end_asked,omitempty"`
	// AppOpen marks an app's Open session (appopen.go). Such a record is never
	// restartable: Reconcile ends the session and drops the record.
	AppOpen *AppOpenRecord `json:"app_open,omitempty"`
}

// sidecar is a tiny JSON store (id -> sessionMeta) written atomically. It carries
// only enough to rebuild a Session on reconcile; the abduco socket list is the
// source of truth for which sessions are actually alive.
type sidecar struct {
	path string
	mu   sync.Mutex
	m    map[string]sessionMeta
}

// openSidecar loads the sidecar (a missing/empty path yields an empty store).
func openSidecar(path string) (*sidecar, error) {
	sc := &sidecar{path: path, m: map[string]sessionMeta{}}
	if path == "" {
		return sc, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return sc, nil
		}
		return nil, err
	}
	if len(b) == 0 {
		return sc, nil
	}
	if err := json.Unmarshal(b, &sc.m); err != nil {
		return nil, fmt.Errorf("sidecar: parse %s: %w", path, err)
	}
	return sc, nil
}

// put records/overwrites an entry (best-effort persist: a write failure only
// costs restart recovery, never the running session).
func (sc *sidecar) put(id string, md sessionMeta) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.m[id] = md
	_ = sc.flushLocked()
}

// remove drops an entry (best-effort persist).
func (sc *sidecar) remove(id string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if _, ok := sc.m[id]; !ok {
		return
	}
	delete(sc.m, id)
	_ = sc.flushLocked()
}

// rename updates an entry's label with one a person gave. No-op if the id is absent, so a concurrent
// retention-prune can never be resurrected into a stale entry (TOCTOU-safe).
func (sc *sidecar) rename(id, name string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	md, ok := sc.m[id]
	if !ok {
		return
	}
	md.Name, md.NameGiven = name, true
	sc.m[id] = md
	_ = sc.flushLocked()
}

// setReplyable updates an entry's opt-in. No-op if the id is absent.
func (sc *sidecar) setReplyable(id string, v bool) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	md, ok := sc.m[id]
	if !ok {
		return
	}
	md.Replyable = v
	sc.m[id] = md
	_ = sc.flushLocked()
}

// setEgressLive records the policy a live change applied (#95). No-op if the
// id is absent.
func (sc *sidecar) setEgressLive(id string, v *egressLiveMeta) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	md, ok := sc.m[id]
	if !ok {
		return
	}
	md.EgressLive = v
	sc.m[id] = md
	_ = sc.flushLocked()
}

// setSubmitted records the session's first submitted input. No-op if the id is
// absent, so a concurrent retention-prune can never be resurrected.
func (sc *sidecar) setSubmitted(id string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	md, ok := sc.m[id]
	if !ok {
		return
	}
	md.Submitted = boolPtr(true)
	sc.m[id] = md
	_ = sc.flushLocked()
}

// setTermModes records the terminal modes of the sessions in now, in one write and
// only when one of them changed; it reports whether it wrote. An id with no record
// is left out, so a session that is gone cannot come back.
func (sc *sidecar) setTermModes(now map[string]termModes) bool {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	changed := false
	for id, modes := range now {
		md, ok := sc.m[id]
		if !ok {
			continue
		}
		var was termModes
		if md.TermModes != nil {
			was = *md.TermModes
		}
		if was == modes {
			continue
		}
		md.TermModes = &modes
		sc.m[id] = md
		changed = true
	}
	if changed {
		_ = sc.flushLocked()
	}
	return changed
}

// setEndedAt records when the agent exited. No-op if the id is absent, so a
// concurrent retention-prune or Kill can never be resurrected.
func (sc *sidecar) setEndedAt(id string, t time.Time) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	md, ok := sc.m[id]
	if !ok {
		return
	}
	md.EndedAt = &t
	sc.m[id] = md
	_ = sc.flushLocked()
}

// setLeft keeps the entry of a session whose row is gone. No-op if the id is absent.
func (sc *sidecar) setLeft(id string, asked bool) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	md, ok := sc.m[id]
	if !ok {
		return
	}
	md.Left, md.EndAsked = true, asked
	sc.m[id] = md
	_ = sc.flushLocked()
}

// setStoppedAt records when the session was found stopped. No-op if the id is
// absent.
func (sc *sidecar) setStoppedAt(id string, t time.Time) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	md, ok := sc.m[id]
	if !ok {
		return
	}
	md.StoppedAt = &t
	sc.m[id] = md
	_ = sc.flushLocked()
}

// setTranscriptKey records the conversations folder an ended session's chat went
// to. No-op if the id is absent.
func (sc *sidecar) setTranscriptKey(id, key string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	md, ok := sc.m[id]
	if !ok {
		return
	}
	md.TranscriptKey = key
	sc.m[id] = md
	_ = sc.flushLocked()
}

// setRefusedSignIn records which sign-in the session was refused with, nil once that
// is over. No-op if the id is absent.
func (sc *sidecar) setRefusedSignIn(id string, in *launcher.SignIn) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	md, ok := sc.m[id]
	if !ok {
		return
	}
	md.RefusedSignIn = in
	sc.m[id] = md
	_ = sc.flushLocked()
}

// setConfigDir records the config dir an ended session's chat is in now ("" =
// the default one). No-op if the id is absent.
func (sc *sidecar) setConfigDir(id, dir string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	md, ok := sc.m[id]
	if !ok {
		return
	}
	md.ConfigDir = dir
	sc.m[id] = md
	_ = sc.flushLocked()
}

// handOver is put for a session that took the place of gone, with their shells. One
// write: a CuliBox that stops in between must not find a session beside the one it
// replaced (opening that would run a second agent on the conversation), nor a shell
// without its session.
func (sc *sidecar) handOver(id string, md sessionMeta, gone []replaced, shells []string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.m[id] = md
	for _, r := range gone {
		old, ok := sc.m[r.id]
		switch {
		case ok && r.left:
			old.Left, old.EndAsked = true, r.asked
			sc.m[r.id] = old
		case ok:
			delete(sc.m, r.id)
		}
	}
	for _, s := range shells {
		if c, ok := sc.m[s]; ok {
			c.ParentID, c.ParentSeat = id, md.Seat
			sc.m[s] = c
		}
	}
	_ = sc.flushLocked()
}

// maxConversationIDs bounds a session's conversation history so a hostile or
// runaway /clear loop cannot grow the sidecar without limit.
const maxConversationIDs = 256

// setClaudeSessionID records the current conversation id together with the
// whole history and its completeness. No-op if the id is absent, so a
// concurrent retention-prune can never be resurrected, and if nothing changed.
//
// The write is monotonic: ids already stored are never dropped (a stale
// snapshot arriving late keeps them, after the snapshot's own, in order), and
// the result is complete only if both the stored record and the snapshot are.
// A union past maxConversationIDs is cut there and marked incomplete.
func (sc *sidecar) setClaudeSessionID(id, sid string, ids []string, complete bool) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	md, ok := sc.m[id]
	if !ok {
		return
	}
	merged := slices.Clone(ids)
	for _, old := range md.ClaudeSessionIDs {
		if !slices.Contains(merged, old) {
			merged = append(merged, old)
		}
	}
	complete = complete && md.CostComplete
	if len(merged) > maxConversationIDs {
		merged, complete = merged[:maxConversationIDs], false
	}
	if md.ClaudeSessionID == sid && md.CostComplete == complete && slices.Equal(md.ClaudeSessionIDs, merged) {
		return
	}
	md.ClaudeSessionID, md.ClaudeSessionIDs, md.CostComplete = sid, merged, complete
	sc.m[id] = md
	_ = sc.flushLocked()
}

// setBaseAccess records the session's base-role results after a re-probe.
// No-op if the id is absent, so a concurrent retention-prune can never be
// resurrected.
func (sc *sidecar) setBaseAccess(id string, base map[string]awsprobe.Result) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	md, ok := sc.m[id]
	if !ok {
		return
	}
	md.BaseAccess = maps.Clone(base)
	sc.m[id] = md
	_ = sc.flushLocked()
}

func boolPtr(b bool) *bool { return &b }

// all returns a copy of the current map.
func (sc *sidecar) all() map[string]sessionMeta {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	out := make(map[string]sessionMeta, len(sc.m))
	for k, v := range sc.m {
		out[k] = v
	}
	return out
}

func (sc *sidecar) flushLocked() error {
	if sc.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(sc.m, "", "  ")
	if err != nil {
		return err
	}
	return writeSidecarFile(sc.path, b)
}

// writeSidecarFile replaces path with b atomically (temp file, fsync, rename,
// mode 0600) and makes the rename durable.
func writeSidecarFile(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// RewriteSidecarPrefix rewrites every session's config_dir in the sidecar at
// path that is oldRoot or lies below it (a whole path component: <oldRoot>-prod
// is not touched) to the same place under newRoot. A data root move (#255)
// calls it before the daemon reads the file. Every other key, including ones
// this build does not know, is kept as written. A missing file is a no-op, and
// so is a second run. The write is atomic (temp file and rename, mode 0600).
func RewriteSidecarPrefix(path, oldRoot, newRoot string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if len(b) == 0 {
		return nil
	}
	var m map[string]map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("sidecar: parse %s: %w", path, err)
	}
	changed := false
	for _, md := range m {
		raw, ok := md["config_dir"]
		if !ok {
			continue
		}
		var dir string
		if json.Unmarshal(raw, &dir) != nil {
			continue
		}
		if dir != oldRoot && !strings.HasPrefix(dir, oldRoot+"/") {
			continue
		}
		nb, err := json.Marshal(newRoot + dir[len(oldRoot):])
		if err != nil {
			return err
		}
		md["config_dir"] = nb
		changed = true
	}
	if !changed {
		return nil
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writeSidecarFile(path, out)
}
