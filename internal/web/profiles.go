package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/credfile"
	"github.com/culiops/culibox/internal/desk"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/secretchain"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/store"
)

// ProfileOption is one option a profile exposes, for the spawn-form UI. It
// carries no secret names/values or flag/env mapping.
type ProfileOption struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	Type    string   `json:"type"`
	Choices []string `json:"choices,omitempty"`
	// AllowCustom marks an enum that also takes a typed value (OptionDef.AllowCustom): the picker ends its list with
	// "Other..." and a text field. GET /api/options sends the definition itself, where the key is allow_custom.
	AllowCustom bool `json:"allowCustom,omitempty"`
	// Suggest names where the picker gets suggested values (OptionDef.Suggest): "models" = GET /api/models.
	Suggest string `json:"suggest,omitempty"`
	Value   any    `json:"value"`
	// Tier is the lowest tier the option runs on ("box" = only in a box); ""
	// means every tier. The UI dims a box-only row when the Host card is picked.
	Tier string `json:"tier,omitempty"`
	// Bypass marks a bool that is the older form of Permission mode: Bypass (its
	// flag turns the permission checks off). The UI counts it by this mark, never
	// by its key name, when the enum does not own it and it shows as a checkbox.
	Bypass bool `json:"bypass,omitempty"`
}

// Where a profile came from (ProfileView.Source). Provider-neutral: it says
// who made the profile, never what it runs.
const (
	// ProfileSourceBuiltin: CuliBox added it itself (the zero-config default
	// agents and the detected-shell seed), so the user has made nothing yet.
	ProfileSourceBuiltin = "builtin"
	// ProfileSourceConfig: an agents entry of the user's config.json.
	ProfileSourceConfig = "config"
	// ProfileSourceRuntime: saved from the UI (the profile store); it wins over
	// a same-named config entry.
	ProfileSourceRuntime = "runtime"
)

// ProfileView is a profile for GET /api/profiles. Editable = came from the
// runtime store (config seeds are read-only). Source says where the profile
// came from; it is derived on every read and never written to a file, and
// Editable is Source == ProfileSourceRuntime, or a locked built-in (Desk). Runtime is the EFFECTIVE
// tier the spawn form should open on — already resolved against the instance
// default, so the client never has to re-derive containment policy.
type ProfileView struct {
	Name     string `json:"name"`
	Account  string `json:"account,omitempty"` // ShownAccount
	Editable bool   `json:"editable"`
	Source   string `json:"source"`
	// Reverts: a stored project over one of the same name from config.json (or a
	// built-in one). Deleting it brings that one back; the project stays, with
	// everything that belongs to it.
	Reverts    bool            `json:"reverts,omitempty"`
	Runtime    string          `json:"runtime"`
	DefaultCwd string          `json:"default_cwd,omitempty"`
	Options    []ProfileOption `json:"options,omitempty"`
	// RuntimeAsked is the tier a session of this profile asks for: its own
	// runtime, else the instance's default_runtime as configured, else "" (it
	// asks for nothing). Runtime above ends in box when nobody named a tier, so
	// it cannot tell the two apart, and with no box layer they differ: a session
	// that asks for box is refused, one that asks for nothing runs on this machine
	// (session.runtimeFor, launcher.RequestedRuntime).
	RuntimeAsked string `json:"runtime_asked,omitempty"`
	// AcceptsPrompt: the spawn form may offer a first message (launcher.AcceptsPrompt).
	AcceptsPrompt bool `json:"accepts_prompt,omitempty"`
	// Claude: replies (and their default) apply to this profile at all.
	Claude bool `json:"claude,omitempty"`
	// Replyable is the profile's reply default — only ever true for claude.
	Replyable bool `json:"replyable,omitempty"`
	// BypassArgs: the profile's own args already bypass permission checks, so
	// the spawn form must warn when replies are on even with the option off.
	BypassArgs bool `json:"bypass_args,omitempty"`
	// ModeArgs: the profile's own args pick a permission mode (any, Bypass
	// included), so CuliBox adds no Manual for an unset mode (#472) and the
	// page must not say it does.
	ModeArgs bool `json:"mode_args,omitempty"`
	// LegacyBypassKey is the key of the older bypass bool the profile sets
	// ("" when none), so the UI can show it as the Permission mode's source.
	LegacyBypassKey string `json:"legacy_bypass_key,omitempty"`
	// Bin is the profile's agent binary. The rest say what a session of it can
	// reach, for the spawn dialog's "touches" line: names only, never a role
	// ARN, a token reference or a value. Tokens are the static_tokens entry
	// names, GitHubOwners the owners (not their App or PAT references).
	Bin            string   `json:"bin,omitempty"`
	AWSConnections []string `json:"aws_connections,omitempty"`
	// AWSInline is the legacy inline AWS binding, named like a connection.
	AWSInline    *ProfileAWSInline `json:"aws_inline,omitempty"`
	GitHubOwners []string          `json:"github_owners,omitempty"`
	// GitHubWrite: the binding can push (a PAT owner, or an App granted
	// contents write). GitHubPAT: some owner takes a static token.
	GitHubWrite bool     `json:"github_write,omitempty"`
	GitHubPAT   bool     `json:"github_pat,omitempty"`
	Tokens      []string `json:"tokens,omitempty"`
	// Library is the Library entries the project turns on; never nil, so the
	// wire says [] for a project with none.
	Library []config.LibraryPick `json:"library"`
	// Secrets are the names of the profile's own secrets (never a value or a
	// source), and EgressOpen its egress_open switch: with the bindings above
	// they say a session can reach more than its folder, which the one-click
	// button never starts without the dialog's reach preview.
	Secrets    []string `json:"secrets,omitempty"`
	EgressOpen bool     `json:"egress_open,omitempty"`
	// Network is the posture a session of this profile reports ("allowlist",
	// "open" or "": session.EgressMode applied to the profile's bindings).
	Network string `json:"network,omitempty"`
	// ContextPaths are the host paths its box can read; CloneOf the repo a
	// clone-mode profile clones.
	ContextPaths []string `json:"context_paths,omitempty"`
	CloneOf      string   `json:"clone_of,omitempty"`
	// ImportsOff: a boxed claude of this profile does not get the files the
	// bundled CLAUDE.md imports.
	ImportsOff bool `json:"imports_off,omitempty"`
	// BoxOnly is the profile's own lock to the box tier (config.AgentConfig.BoxOnly).
	// HostBlock is why a session of it may not run on the host ("" when it may):
	// config.HostBlock of the merged profile (the box_only lock), the one rule
	// the spawn also applies, so a page reads this and never re-derives the rule.
	BoxOnly   bool   `json:"box_only,omitempty"`
	HostBlock string `json:"host_block,omitempty"`
	// HostDrops lists what a host run of it would drop (context paths and
	// box-only settings and options, config.HostDrops); empty when it drops
	// nothing (#359). Not a block: the host run goes ahead once the caller
	// acknowledges it.
	HostDrops []string `json:"host_drops,omitempty"`
	// HostGuardrail lists the bindings a host run of it keeps as the session's
	// default credentials, not a limit (config.HostGuardrail: "AWS binding"...);
	// empty for an unbound profile (#360). The page words them as such. The spawn
	// asks for an acknowledgement of them only when the profile is not saved as
	// Host.
	HostGuardrail []string `json:"host_guardrail,omitempty"`
	// SavedTierUnknown: config.json has the project on Host and profiles.json
	// could not be read, so it is not known what the project is saved as: New
	// session does not preselect Host for it.
	SavedTierUnknown bool `json:"saved_tier_unknown,omitempty"`
	// HostKeeps names the profile's own secrets and env a host run still
	// passes to the agent (config.HostKeeps), so the Host warning does not
	// claim the agent has only this machine's logins.
	HostKeeps []string `json:"host_keeps,omitempty"`
	// BoxClaudeCredential says whether a boxed claude of this profile has a login:
	// "yes", "no", or "locked" (a token exists but the store cannot be read now, so
	// never "no"). "" (absent) on a profile that is not claude, or with no source
	// wired. Read-only; computed from presence, never from a decrypted secret.
	BoxClaudeCredential string `json:"box_claude_credential,omitempty"`
	// AutoReturn: a clone profile whose work comes home on its own (the switch
	// is on). NotHome is what the clone's last return left behind, if anything.
	AutoReturn bool `json:"auto_return,omitempty"`
	// MergeHome: a clone profile whose returned work is also fast-forwarded into
	// the host's checked-out branch (clone_merge_home, #370).
	MergeHome bool                  `json:"merge_home"`
	NotHome   *session.NotHomeState `json:"not_home,omitempty"`
	// Flagged counts the files its box handed back that are still waiting for
	// the user's review (#346): the clone's returned branches, or the folder an
	// in-place box wrote into. A count of flags; absent when none.
	Flagged int `json:"flagged,omitempty"`
	// What the read view lists beyond the touch line (names, repos, paths and
	// hosts only, like the fields above). GitHubRepos is each owner's repo list;
	// GitHubPermissions the EFFECTIVE permission set (the defaults when the
	// profile sets none), present only with a GitHub binding. EgressAllow are
	// the profile's extra domains and CloneShare the clone's read-only shared
	// paths, relative to the repo it clones.
	GitHubRepos       []ProfileGitHubRepos `json:"github_repos,omitempty"`
	GitHubPermissions map[string]string    `json:"github_permissions,omitempty"`
	EgressAllow       []string             `json:"egress_allow,omitempty"`
	CloneShare        []string             `json:"clone_share,omitempty"`
	// BindingHosts are the hosts a box of this profile reaches through its
	// bindings beyond the built-in list (and the GitHub hosts of any GitHub
	// binding): the legacy AWS binding's and each named connection's
	// egress_allow, the GitHub binding's egress_allow and each bound token
	// entry's hosts, each once (bindingHosts). The set is the proxy's; the
	// order is the profile's (a live session sorts connections and tokens by
	// name). Names only. New session's Websites row lists them (#414 L1).
	BindingHosts []string `json:"binding_hosts,omitempty"`
	// Locked names the fields (by their json names) the profile's maker fixes:
	// the user cannot change them, and the editor shows them read-only. Desk
	// marks the built-in Desk profile, which is Source builtin and still
	// Editable: its other fields are saved as an override.
	Locked []string `json:"locked,omitempty"`
	Desk   bool     `json:"desk,omitempty"`
}

// ProfileGitHubRepos is one owner of a profile's GitHub binding and the repos it
// reaches there. Never the App or token entry that backs the owner.
type ProfileGitHubRepos struct {
	Owner string   `json:"owner"`
	Repos []string `json:"repos"`
}

// ProfileAWSInline names a profile's legacy inline AWS binding for the spawn
// dialog: its label ("aws" when it has none, as the Access view names it), the
// prod flag and the elevate window. No source profile, ARN, region or bucket.
type ProfileAWSInline struct {
	Name              string `json:"name"`
	Prod              bool   `json:"prod,omitempty"`
	ElevateMaxMinutes int    `json:"elevate_max_minutes,omitempty"`
	// Mode is the binding's mode ("" = assume_role, "sso_direct").
	Mode string `json:"mode,omitempty"`
}

// profileStore is the subset of *store.Store the manager needs (injectable).
type profileStore interface {
	List() []config.AgentConfig
	Get(name string) (config.AgentConfig, bool)
	Save(config.AgentConfig) error
	Delete(name string) error
	Unreadable() error
	// Writable is why Save and Delete would refuse now.
	Writable() error
}

// ProfileManager merges read-only config seeds with the editable runtime store,
// validates saves, and pushes the merged set to the launcher on every change.
type ProfileManager struct {
	mu        sync.Mutex
	seeds     map[string]config.AgentConfig
	seedOrder []string
	options   []config.OptionDef
	optDefs   map[string]config.OptionDef
	store     profileStore
	apply     func([]config.AgentConfig) // e.g. launcher.SetAgents
	// defaultRuntime is the instance-level tier for profiles that name none. It
	// is a constructor argument rather than a setter so that no construction
	// site can leave the containment default implicit.
	defaultRuntime string
	home           string // for save-time boxability checks on default_cwd
	// protected are the directories a boxed default_cwd must not overlap (data
	// root, config and profiles directories; box.ProtectedOverlap). nil only in
	// tests.
	protected []box.ProtectedDir
	// liveProtected lists the ones that come and go (the Library's program
	// folders, #437), read at every save; nil = none.
	liveProtected func() []box.ProtectedDir
	// libraryFolders is the path of a program folder of the Library by its entry
	// name; nil = the Library is off.
	libraryFolders func(name string) (path string, ok bool)
	// shares is the box VM's live folder list (macOS), nil without a VM.
	shares box.SharesFunc
	// accounts validates a profile's agent account on save; nil = only the
	// default account exists. Spawn-time checkAccount stays the authority.
	accounts launcher.AccountResolver
	// deleteGuard refuses a delete (any error) before anything is written; the
	// apps service sets it so a project that still has apps is not deleted
	// (apps.ErrProjectHasApps). A func, so this package's store layer imports
	// nothing of apps. nil = no guard.
	deleteGuard func(name string) error
	// afterDelete runs once a project is gone (SetAfterDelete); nil = nothing.
	afterDelete func(name, actor string) error
	// cloneCheck is the disk-side check of a clone profile's repo (clone.CheckOf,
	// wired at boot); nil = pure validation only. Spawn re-checks.
	cloneCheck func(config.Clone) error
	// inPlaceHistory reports that the record of boxed workspaces holds this
	// clone_of folder with no in-place flag (boxed before the flag existed): a
	// box may have written a .git there. Wired at boot; nil = never asked.
	inPlaceHistory func(of string) bool
	// notHome reports what a clone's last return left behind (cloneHooks.NotHome,
	// wired at boot); nil = nothing to show.
	notHome func(config.Clone) *session.NotHomeState
	// flagged counts the pending hand-back flags of a clone's repo (of) or of an
	// in-place workspace (its real path); exactly one of the two is non-empty.
	// Wired at boot; nil = none shown.
	flagged func(of, workspace string) int
	// boxCred reports whether a boxed claude of a profile has a login (wired at
	// boot, by presence only); nil = the view carries no answer.
	boxCred func(config.AgentConfig) secretchain.Presence
	// contextCheck is the disk-side check of one context_paths entry
	// (box.CheckContextPath plus the box-owned refusal, wired at boot); nil =
	// pure validation only. Spawn re-checks.
	contextCheck func(path string) error
	// ghApps are the instance's github_apps connections (config.GitHubApps),
	// wired at boot, so a profile cannot be saved naming an App that does not
	// exist. nil = none defined.
	ghApps []config.GitHubApp
	// tokens are the instance's static_tokens entries (config.StaticTokens),
	// wired at boot, so a profile cannot be saved naming an entry that does
	// not exist. nil = none defined.
	tokens []config.StaticToken
	// libraryKnown reports whether the Library holds an entry of a kind and
	// name, so a profile cannot be saved turning on an entry that does not
	// exist. nil = the Library is not wired (tests): Save checks the list's
	// shape only.
	libraryKnown func(kind, name string) bool
	// awsConns are the instance's aws_connections (config.AWSConnections),
	// wired at boot, so a profile cannot be saved naming a connection that does
	// not exist. nil = none defined.
	awsConns []config.AWSConnection
	// egressAll: every boxed spawn goes through the egress proxy, bound or not
	// (both OSes; Manager.SetEgressAll). It decides whether an unbound boxed profile
	// previews as "open" or as no egress control.
	egressAll bool
	// rec records one row per profile change (created, updated, deleted)
	// before the store write, like a credential change (#330); nil = not
	// recorded (tests). A row that cannot be written stops the change.
	rec CredRecorder
	// builtin names the seeds CuliBox added itself (see SetBuiltin); nil = none.
	builtin map[string]bool
	// locked maps a built-in profile name to the function that forces its locked
	// fields (SetLocked); nil = none is locked. beforeSave maps a name to a hook
	// run before that profile is first stored (SetBeforeSave).
	locked     map[string]func(config.AgentConfig) config.AgentConfig
	beforeSave map[string]func() error
	// deskPath is the Desk folder (nil = no Desk): no profile may have its
	// default_cwd in Desk's guides folder (checkGuidesCwd).
	deskPath func() string
}

// ErrDeskBuiltin: the built-in Desk profile, which has no override to drop, was
// asked to be deleted.
var ErrDeskBuiltin = errors.New("Desk is built in and cannot be deleted; use Reset to drop your changes.")

// errDeskFixed: a save of a locked profile changed a locked field.
var errDeskFixed = errors.New("Desk's folder and credentials are fixed; the other changes are kept.")

// SetLocked makes name a locked built-in profile (Desk): lock forces the fixed
// fields of whatever profile has that name, at read (merged) as well as at save,
// so an override stored by another build cannot lift them. A save that changes
// a fixed field is refused, and deleting the built-in itself is refused; an
// override can be removed, which resets the profile. Call at boot.
func (m *ProfileManager) SetLocked(name string, lock func(config.AgentConfig) config.AgentConfig) {
	m.mu.Lock()
	if m.locked == nil {
		m.locked = map[string]func(config.AgentConfig) config.AgentConfig{}
	}
	m.locked[name] = lock
	m.apply(m.merged())
	m.mu.Unlock()
}

// Reapply hands the launcher the merged profiles again. A locked profile's
// fixed fields are read from live state at that moment (Desk's folder follows
// desk.json), so a caller that changed that state calls this afterwards. It
// takes the manager's mutex: never call it while holding Desk's lock, whose
// save hook takes the two in the other order.
func (m *ProfileManager) Reapply() {
	m.mu.Lock()
	m.apply(m.merged())
	m.mu.Unlock()
}

// CheckLocked is nil unless p is a locked built-in profile (Desk) that changes
// a fixed field. The API calls it before the general validation, so the user
// is told the field is fixed rather than an error of the value they put there.
func (m *ProfileManager) CheckLocked(p config.AgentConfig) error {
	m.mu.Lock()
	lock, locked := m.locked[p.Name]
	m.mu.Unlock()
	if locked && desk.LockedDiffers(p, lock(p)) {
		return errDeskFixed
	}
	return nil
}

// SetGuidesDir tells the manager where Desk is (a func, as the path can change
// when Desk is created elsewhere), so a save whose default_cwd is Desk's guides
// folder or inside it is refused (checkGuidesCwd). Call at boot.
func (m *ProfileManager) SetGuidesDir(deskPath func() string) {
	m.mu.Lock()
	m.deskPath = deskPath
	m.mu.Unlock()
}

// checkGuidesCwd refuses any profile, Desk's or not, whose default_cwd is
// Desk's guides folder or inside it. CuliBox replaces that folder on every
// guides sync and removes what the shipped set does not have, so a workspace or
// clone made there would be deleted. This is what keeps a clone dir out of the
// RemoveAll sites in internal/desk/guides.go (pinned in clonedir_guard_test.go).
func (m *ProfileManager) checkGuidesCwd(p config.AgentConfig) error {
	m.mu.Lock()
	f := m.deskPath
	m.mu.Unlock()
	if f == nil || p.DefaultCwd == "" || !desk.InsideGuides(f(), p.DefaultCwd) {
		return nil
	}
	return config.WithField("default_cwd", fmt.Errorf("%s is inside Desk's guides folder, which CuliBox replaces; choose another folder.", p.DefaultCwd))
}

// SetBeforeSave installs a hook that runs, under the manager's lock, before
// the profile name is stored for the first time (when it has no override). An
// error from it stops the save. Desk uses it to record its profile name before
// an override exists. Call at boot.
func (m *ProfileManager) SetBeforeSave(name string, f func() error) {
	m.mu.Lock()
	if m.beforeSave == nil {
		m.beforeSave = map[string]func() error{}
	}
	m.beforeSave[name] = f
	m.mu.Unlock()
}

// SetBuiltin names the seeds that are built in: profiles CuliBox put there
// itself, not ones the user wrote, so Views reports them as ProfileSourceBuiltin
// instead of ProfileSourceConfig. Call at boot; nil = no profile is built in.
// A profile saved from the UI is runtime whatever its name.
func (m *ProfileManager) SetBuiltin(names []string) {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	m.mu.Lock()
	m.builtin = set
	m.mu.Unlock()
}

// SetEgressAll records whether egress is mandatory for every boxed spawn, so a
// profile's network preview matches what its session will report. Call at boot,
// with Manager.SetEgressAll.
func (m *ProfileManager) SetEgressAll(all bool) {
	m.mu.Lock()
	m.egressAll = all
	m.mu.Unlock()
}

// SetAWSConnections installs the instance's named AWS connections, which Save
// checks a profile's aws_connections against. Safe to call again on a credential save.
func (m *ProfileManager) SetAWSConnections(list []config.AWSConnection) {
	cp := make([]config.AWSConnection, len(list))
	for i, c := range list {
		cp[i] = c.Clone()
	}
	m.mu.Lock()
	m.awsConns = cp
	m.mu.Unlock()
}

// AWSBindings is every AWS access the instance's projects can be given: the
// named connections, and with an empty name what a project holds itself.
func (m *ProfileManager) AWSBindings() []config.AWSConnection {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]config.AWSConnection, 0, len(m.awsConns))
	for _, c := range m.awsConns {
		out = append(out, c.Clone())
	}
	for _, p := range m.merged() {
		if p.AWS != nil {
			out = append(out, config.AWSConnection{AWSBinding: *p.AWS}.Clone())
		}
	}
	return out
}

// SetStaticTokens installs the instance's static token entries, which Save
// checks a profile's tokens and GitHub PAT owners against. Safe to call again on a credential save.
func (m *ProfileManager) SetStaticTokens(entries []config.StaticToken) {
	cp := make([]config.StaticToken, len(entries))
	for i, e := range entries {
		cp[i] = e.Clone()
	}
	m.mu.Lock()
	m.tokens = cp
	m.mu.Unlock()
}

// SetLibraryKnown installs the Library's existence check, which Save runs on a
// profile's library list. Not wired = no existence check.
func (m *ProfileManager) SetLibraryKnown(known func(kind, name string) bool) {
	m.mu.Lock()
	m.libraryKnown = known
	m.mu.Unlock()
}

// SetLiveProtected installs the list of directories a boxed default_cwd must not
// overlap that come and go, which Save reads each time. Not wired = none.
func (m *ProfileManager) SetLiveProtected(dirs func() []box.ProtectedDir) {
	m.mu.Lock()
	m.liveProtected = dirs
	m.mu.Unlock()
}

// SetLibraryFolders installs the look-up of a program folder's path by its entry
// name in the Library.
func (m *ProfileManager) SetLibraryFolders(folders func(name string) (path string, ok bool)) {
	m.mu.Lock()
	m.libraryFolders = folders
	m.mu.Unlock()
}

// libraryPicks copies a library list for a view; a profile without one gets an
// empty list, never nil.
func libraryPicks(l []config.LibraryPick) []config.LibraryPick {
	if len(l) == 0 {
		return []config.LibraryPick{}
	}
	return slices.Clone(l)
}

// SetGitHubApps installs the instance's GitHub App connections, which Save
// checks a profile's github binding against. Safe to call again on a credential save.
func (m *ProfileManager) SetGitHubApps(apps []config.GitHubApp) {
	m.mu.Lock()
	m.ghApps = slices.Clone(apps)
	m.mu.Unlock()
}

// GitHubAppNames are the names of the instance's github_apps connections, for
// the profile editor's App picker. Names only: the client id and the key path
// stay on the host. Never nil, so it encodes as [].
func (m *ProfileManager) GitHubAppNames() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	names := make([]string, len(m.ghApps))
	for i, a := range m.ghApps {
		names[i] = a.Name
	}
	return names
}

// GitHubAppClientIDs are the client ids of the instance's github_apps
// connections by name, for the apps engine. They stay on the host.
func (m *ProfileManager) GitHubAppClientIDs() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make(map[string]string, len(m.ghApps))
	for _, a := range m.ghApps {
		ids[a.Name] = a.ClientID
	}
	return ids
}

// TokenHostMeta is one destination of a token entry, as the picker shows it.
type TokenHostMeta struct {
	Host    string `json:"host"`
	Port    int    `json:"port"` // the TLS port: 443 when the entry declares none
	Private bool   `json:"private,omitempty"`
}

// TokenMeta is what the profile editor may know of a static_tokens entry: its
// name, how it is shown, where it may go and which env names it fills. Never
// the value, the reference it is read from, or a config_env value.
type TokenMeta struct {
	Name          string          `json:"name"`
	Provider      string          `json:"provider,omitempty"`
	Label         string          `json:"label,omitempty"`
	Prod          bool            `json:"prod,omitempty"`
	Description   string          `json:"description,omitempty"`
	Kind          string          `json:"kind,omitempty"` // the recipe kind it was made as (#460); empty for the first
	Env           []string        `json:"env"`
	ConfigEnvKeys []string        `json:"config_env_keys"`
	Hosts         []TokenHostMeta `json:"hosts"`
	MCPServer     string          `json:"mcp_server,omitempty"`
}

// StaticTokenMeta lists the instance's static_tokens entries for the profile
// editor's Tokens picker, in config order. Never nil, so it encodes as [].
func (m *ProfileManager) StaticTokenMeta() []TokenMeta {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]TokenMeta, 0, len(m.tokens))
	for _, e := range m.tokens {
		tm := TokenMeta{Name: e.Name, Provider: e.Provider, Label: e.Label, Prod: e.Prod, Description: e.Description, Kind: e.Kind,
			Env: slices.Clone(e.Env), ConfigEnvKeys: slices.Sorted(maps.Keys(e.ConfigEnv)), Hosts: []TokenHostMeta{}}
		if tm.Env == nil {
			tm.Env = []string{}
		}
		if tm.ConfigEnvKeys == nil {
			tm.ConfigEnvKeys = []string{}
		}
		for _, h := range e.Egress {
			tm.Hosts = append(tm.Hosts, TokenHostMeta{Host: h.Host, Port: h.EffectivePort(), Private: h.Private})
		}
		if e.MCP != nil {
			tm.MCPServer = e.MCP.Server
		}
		out = append(out, tm)
	}
	return out
}

// AWSConnectionMeta is what the profile editor may know of an aws_connections
// entry: its name, how it is shown, the account and region it reaches and
// whether it can be widened to write. Never the source profile or a role ARN.
type AWSConnectionMeta struct {
	Name         string `json:"name"`
	Label        string `json:"label"`
	AccountID    string `json:"account_id"`
	Region       string `json:"region"`
	Description  string `json:"description"`
	Prod         bool   `json:"prod"`
	WriteCapable bool   `json:"write_capable"`
	Mode         string `json:"mode,omitempty"` // "" = assume_role; "sso_direct"
	// FullAccess: an sso_direct connection with a full-access acknowledgement.
	FullAccess bool `json:"full_access,omitempty"`
}

// AWSConnectionMetaList lists the instance's aws_connections for the profile
// editor's picker, in config order. Never nil, so it encodes as [].
func (m *ProfileManager) AWSConnectionMetaList() []AWSConnectionMeta {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]AWSConnectionMeta, 0, len(m.awsConns))
	for _, c := range m.awsConns {
		out = append(out, AWSConnectionMeta{Name: c.Name, Label: c.Label, AccountID: awsscope.AccountOf(c.RoleARN),
			Region: c.Region, Description: c.Description, Prod: c.Prod, WriteCapable: c.Elevate != nil, Mode: c.Mode, FullAccess: c.FullAccess()})
	}
	return out
}

// DraftBindings is the credential bindings a draft profile would give a box, as
// the egress proxy reads them: the inline AWS and GitHub bindings, the named AWS
// connections and token entries (and the GitHub owners' PATs) as the instance
// defines them, and the draft's egress_allow and egress_open. A name no entry
// defines is skipped, so a draft that is not savable yet still answers. It reads
// the draft and the instance's entries only and writes nothing.
func (m *ProfileManager) DraftBindings(p config.AgentConfig) config.Bindings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.draftBindingsLocked(p)
}

// resolveAccount resolves an agent account by name, by the rule of
// AgentLauncher.AccountFor: "" and "default" are the default account, and
// without a resolver only the default account exists. The caller turns "" into
// the project's own account first.
func (m *ProfileManager) resolveAccount(name string) (account.Resolved, error) {
	m.mu.Lock()
	r := m.accounts
	m.mu.Unlock()
	if r == nil {
		if name == "" || name == account.Default {
			return account.DefaultResolved(""), nil
		}
		return account.Resolved{}, fmt.Errorf("%w %q (accounts not configured)", account.ErrUnknown, name)
	}
	return r.Resolve(name)
}

// ShownAccount is the account to show for a stored name: a name that means the
// default account now (account.Store.Canonical) is shown as default. Only for
// showing: the stored string stays, since an older build and the apps' needs
// hash read it.
func (m *ProfileManager) ShownAccount(name string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.shownAccountLocked(name)
}

func (m *ProfileManager) shownAccountLocked(name string) string {
	if c, ok := m.accounts.(interface{ Canonical(string) string }); ok && name != "" {
		return c.Canonical(name)
	}
	return name
}

// keepAccountLocked is p with the account string the project is stored with
// when p, read from a page that shows the default account, still means it.
func (m *ProfileManager) keepAccountLocked(p, stored config.AgentConfig) config.AgentConfig {
	if (p.Account == "" || p.Account == account.Default) &&
		stored.Account != "" && stored.Account != account.Default && m.shownAccountLocked(stored.Account) == account.Default {
		p.Account = stored.Account
	}
	return p
}

// bindingHosts is what egress.Effective allows for bs beyond the built-in
// list, the GitHub hosts of a GitHub binding (the row names them with the
// binding) and the profile's own egress_allow (a field of its own): the hosts
// its bindings add, each once. The set is the proxy's; the order is the
// profile's. Without a GitHub binding, a token or connection that lists a
// GitHub host keeps it. nil when they add none.
func bindingHosts(bs config.Bindings) []string {
	bs.EgressAllow, bs.EgressOpen = nil, false
	skip := egress.DefaultAllow()
	if bs.GitHub != nil {
		skip = append(skip, egress.GitHubAllow()...)
	}
	var out []string
	for _, h := range egress.Effective(bs) {
		if !slices.Contains(skip, h) && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// draftBindingsLocked is DraftBindings with m.mu held.
func (m *ProfileManager) draftBindingsLocked(p config.AgentConfig) config.Bindings {
	bs := config.Bindings{AWS: p.AWS, GitHub: p.GitHub, EgressAllow: p.EgressAllow, EgressOpen: p.EgressOpen}
	for _, n := range p.AWSConnections {
		if c, ok := config.AWSConnByName(m.awsConns, n); ok {
			bs.AWSConns = append(bs.AWSConns, c)
		}
	}
	for _, n := range p.Tokens {
		if e, ok := config.TokenByName(m.tokens, n); ok {
			bs.Tokens = append(bs.Tokens, e)
		}
	}
	if p.GitHub != nil {
		seen := map[string]bool{}
		for _, o := range p.GitHub.Owners {
			if o.Token == "" || seen[o.Token] {
				continue
			}
			seen[o.Token] = true
			if e, ok := config.TokenByName(m.tokens, o.Token); ok {
				bs.PATs = append(bs.PATs, e)
			}
		}
	}
	return bs
}

// SetAccounts installs the account resolver used by Save. Call at boot.
func (m *ProfileManager) SetAccounts(r launcher.AccountResolver) {
	m.mu.Lock()
	m.accounts = r
	m.mu.Unlock()
}

// SetCloneCheck installs the save-time check of a clone profile's repo. Call
// at boot; nil leaves only the pure validation.
func (m *ProfileManager) SetCloneCheck(f func(config.Clone) error) {
	m.mu.Lock()
	m.cloneCheck = f
	m.mu.Unlock()
}

// SetInPlaceHistoryCheck installs the save-time lookup that says a clone_of
// folder was boxed in place before the record kept a flag (boxedws
// StatusUnknown). Only a clone_of that is new or changed is looked up, and the
// save then needs the user's ack (SaveOpts.AckInPlaceHistory). Call at boot; nil
// asks nothing.
func (m *ProfileManager) SetInPlaceHistoryCheck(f func(of string) bool) {
	m.mu.Lock()
	m.inPlaceHistory = f
	m.mu.Unlock()
}

// SetNotHome installs the source of a clone profile's not-home state for the
// profile views. Call at boot; nil shows none.
func (m *ProfileManager) SetNotHome(f func(config.Clone) *session.NotHomeState) {
	m.mu.Lock()
	m.notHome = f
	m.mu.Unlock()
}

// SetFlagged installs the source of ProfileView.Flagged: the pending flag count
// of a clone's repo (of set, workspace empty) or of an in-place workspace
// (workspace set, of empty). Call at boot; nil shows none.
func (m *ProfileManager) SetFlagged(f func(of, workspace string) int) {
	m.mu.Lock()
	m.flagged = f
	m.mu.Unlock()
}

// SetBoxClaudeCredential installs the source of ProfileView.BoxClaudeCredential.
// Call at boot; nil shows none.
func (m *ProfileManager) SetBoxClaudeCredential(f func(config.AgentConfig) secretchain.Presence) {
	m.mu.Lock()
	m.boxCred = f
	m.mu.Unlock()
}

// boxCredWord is the wire word of a presence: a stored token the store cannot
// show right now reads "locked", never "no".
func boxCredWord(p secretchain.Presence) string {
	switch p {
	case secretchain.Present:
		return "yes"
	case secretchain.StoredLocked, secretchain.StoredUnavailable:
		return "locked"
	}
	return "no"
}

// SetAudit installs the recorder of profile changes (the credential audit:
// cred_audit, kind "profile"). Call at boot, before the API serves; nil turns
// recording off.
func (m *ProfileManager) SetAudit(rec CredRecorder) {
	m.mu.Lock()
	m.rec = rec
	m.mu.Unlock()
}

// profileKind is the cred_audit kind of a profile change.
const profileKind = "profile"

// recordLocked writes the audit row of a profile change, before the store write
// it describes. Its error, a *storeFailure, means nothing may be written.
// Caller holds m.mu.
func (m *ProfileManager) recordLocked(action, name, detail string) error {
	if m.rec == nil {
		return nil
	}
	if err := m.rec.RecordCred(broker.CredEvent{Action: action, Kind: profileKind, Name: name, Actor: storeActor, Detail: detail}); err != nil {
		return &storeFailure{cause: fmt.Errorf("profile %q: audit: %w", name, err)}
	}
	return nil
}

// changedFields names the top-level fields (their JSON names, sorted) whose
// values differ between a and b, joined by ", "; "no field changed" when none
// does. Only names: a value (env, secrets) can hold a secret.
func changedFields(a, b config.AgentConfig) string {
	var ma, mb map[string]json.RawMessage
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	if errA != nil || errB != nil || json.Unmarshal(ja, &ma) != nil || json.Unmarshal(jb, &mb) != nil {
		return "fields not compared"
	}
	var names []string
	for k, v := range ma {
		if w, ok := mb[k]; !ok || !bytes.Equal(v, w) {
			names = append(names, k)
		}
	}
	for k := range mb {
		if _, ok := ma[k]; !ok {
			names = append(names, k)
		}
	}
	if len(names) == 0 {
		return "no field changed"
	}
	sort.Strings(names)
	return fieldList(names)
}

// maxProfileDetail is the audit's bound on a detail (broker's maxCredDetail):
// past it the row is cut mid-text, so fieldList stays within it.
const maxProfileDetail = 200

// fieldList joins names with ", " in at most maxProfileDetail bytes. When they do
// not all fit it stops at a whole name and ends with ", and N more" (or reads
// "N fields" when not even one fits with that tail).
func fieldList(names []string) string {
	return boundedList(names, maxProfileDetail, "fields")
}

// boundedList joins names with ", " in at most max bytes. When they do not all
// fit it stops at a whole name and ends with ", and N more" (or reads "N
// <noun>" when not even one fits with that tail).
func boundedList(names []string, max int, noun string) string {
	if all := strings.Join(names, ", "); len(all) <= max {
		return all
	}
	for k := len(names) - 1; k > 0; k-- {
		s := strings.Join(names[:k], ", ") + fmt.Sprintf(", and %d more", len(names)-k)
		if len(s) <= max {
			return s
		}
	}
	return fmt.Sprintf("%d %s", len(names), noun)
}

// libraryAuditAction is the cred_audit action of a change to the Library list
// of a project (kind "profile"). Its detail is the list after the change.
const libraryAuditAction = "library"

// libraryAuditDetail is "on: <kind>/<name>, ..." for the entries a project
// turns on after a change, sorted, bounded like fieldList; "on: nothing" for
// none. An entry with a token choice lists the token names after it, "mcp/sentry
// (sentry-prod, sentry-staging)": entry names only, never a value.
func libraryAuditDetail(l []config.LibraryPick) string {
	if len(l) == 0 {
		return "on: nothing"
	}
	names := make([]string, len(l))
	for i, p := range l {
		names[i] = p.Kind + "/" + p.Name
		if len(p.Tokens) > 0 {
			names[i] += " (" + strings.Join(p.Tokens, ", ") + ")"
		}
	}
	sort.Strings(names)
	const lead = "on: "
	return lead + boundedList(names, maxProfileDetail-len(lead), "entries")
}

// SetContextCheck installs the save-time check of one context_paths entry. Call
// at boot; nil leaves only the pure validation.
func (m *ProfileManager) SetContextCheck(f func(path string) error) {
	m.mu.Lock()
	m.contextCheck = f
	m.mu.Unlock()
}

// NewProfileManager wires seeds + store + launcher-apply and does the initial
// refresh. defaultRuntime is the instance tier (config.DefaultRuntime); "" means
// box, matching config.AgentConfig.RuntimePolicy. protected are the directories
// a boxed default_cwd must not overlap (the same set the box manager refuses).
func NewProfileManager(seeds []config.AgentConfig, options []config.OptionDef, defaultRuntime string, protected []box.ProtectedDir, st profileStore, apply func([]config.AgentConfig)) *ProfileManager {
	m := &ProfileManager{
		seeds:          map[string]config.AgentConfig{},
		options:        options,
		optDefs:        map[string]config.OptionDef{},
		store:          st,
		apply:          apply,
		defaultRuntime: defaultRuntime,
		protected:      protected,
	}
	m.setSeeds(seeds, options)
	m.home, _ = os.UserHomeDir()
	m.logLegacyBoxImages()
	m.apply(m.merged())
	return m
}

// logLegacyBoxImages names every profile that still carries the retired
// per-profile box.image (merged ignores it). Once per profile per call: a
// stored profile, and a seed it does not shadow.
func (m *ProfileManager) logLegacyBoxImages() {
	logIgnored := func(a config.AgentConfig) {
		if img := a.Box.Image; strings.TrimSpace(img) != "" {
			log.Printf("profile %q: ignoring box.image %q; boxes run the instance-wide box_image", a.Name, img)
		}
	}
	stored := map[string]bool{}
	for _, p := range m.store.List() {
		stored[p.Name] = true
		logIgnored(p)
	}
	for _, name := range m.seedOrder {
		if !stored[name] {
			logIgnored(m.seeds[name])
		}
	}
}

// scopeOptions returns a copy of a with any KNOWN option not applicable to its
// bin removed, so a legacy stored profile can never emit an inapplicable flag/env
// at spawn. Unknown keys are left as-is (the launcher already ignores them).
// It also drops the retired per-profile Box, so no caller ever sees one.
func (m *ProfileManager) scopeOptions(a config.AgentConfig) config.AgentConfig {
	a.Box = config.BoxConfig{}
	if len(a.Options) == 0 {
		return a
	}
	scoped := make(map[string]any, len(a.Options))
	for k, v := range a.Options {
		if def, ok := m.optDefs[k]; ok && !def.AppliesTo(a.Bin) {
			continue // drop inapplicable option (self-heal)
		}
		scoped[k] = v
	}
	a.Options = scoped
	return a
}

// setSeeds loads the read-only config seeds and the option definitions.
func (m *ProfileManager) setSeeds(seeds []config.AgentConfig, options []config.OptionDef) {
	for _, s := range seeds {
		if _, dup := m.seeds[s.Name]; !dup {
			m.seedOrder = append(m.seedOrder, s.Name)
		}
		m.seeds[s.Name] = s
	}
	for _, o := range options {
		m.optDefs[o.Key] = o
	}
}

// staticStore is a profileStore over a fixed list (MergeProfiles).
type staticStore []config.AgentConfig

func (s staticStore) List() []config.AgentConfig { return s }
func (s staticStore) Get(name string) (config.AgentConfig, bool) {
	for _, p := range s {
		if p.Name == name {
			return p, true
		}
	}
	return config.AgentConfig{}, false
}
func (staticStore) Save(config.AgentConfig) error { return errors.New("read-only profile list") }
func (staticStore) Delete(string) error           { return errors.New("read-only profile list") }
func (staticStore) Unreadable() error             { return nil }
func (staticStore) Writable() error               { return errors.New("read-only profile list") }

// MergeProfiles is the effective profile set for config seeds and stored
// profiles without a running manager (the CLI): the same merge and option
// scoping as ProfileManager.All.
func MergeProfiles(seeds, stored []config.AgentConfig, options []config.OptionDef) []config.AgentConfig {
	m := &ProfileManager{seeds: map[string]config.AgentConfig{}, optDefs: map[string]config.OptionDef{}, store: staticStore(stored)}
	m.setSeeds(seeds, options)
	return m.merged()
}

// merged is the effective set: a stored profile overrides a same-named seed;
// order = config seeds first, then store-only profiles (sorted). Every
// returned profile's Options is scoped to its bin (see scopeOptions) so
// callers (launcher apply, Views, Get) never see an inapplicable option even
// for a legacy stored profile created before bin-scoping was enforced.
func (m *ProfileManager) merged() []config.AgentConfig {
	stored := map[string]config.AgentConfig{}
	for _, p := range m.store.List() {
		stored[p.Name] = p
	}
	var out []config.AgentConfig
	seen := map[string]bool{}
	for _, name := range m.seedOrder {
		seen[name] = true
		if p, ok := stored[name]; ok {
			out = append(out, m.lockOf(m.scopeOptions(p)))
		} else {
			out = append(out, m.lockOf(m.scopeOptions(m.seeds[name])))
		}
	}
	var extra []config.AgentConfig
	for name, p := range stored {
		if !seen[name] {
			extra = append(extra, m.lockOf(m.scopeOptions(p)))
		}
	}
	sort.Slice(extra, func(i, j int) bool { return extra[i].Name < extra[j].Name })
	return append(out, extra...)
}

// lockOf is p with its fixed fields forced when its name is a locked built-in
// profile, else p.
func (m *ProfileManager) lockOf(p config.AgentConfig) config.AgentConfig {
	if lock, ok := m.locked[p.Name]; ok {
		return lock(p)
	}
	return p
}

// Views returns the merged profiles + their options for the UI.
func (m *ProfileManager) Views() []ProfileView {
	m.mu.Lock()
	out, boxCred, pending := m.viewsLocked()
	m.mu.Unlock()
	// The credential probe may start a process (the macOS keychain), so it runs
	// after the lock is released: a slow answer must not stall Get, a spawn or a save.
	for _, w := range pending {
		out[w.idx].BoxClaudeCredential = boxCredWord(boxCred(w.cfg))
	}
	return out
}

// pendingBoxCred is a claude profile view whose box_claude_credential is still
// to be asked, outside the lock.
type pendingBoxCred struct {
	idx int
	cfg config.AgentConfig
}

// viewsLocked builds the views with m.mu held. It also returns the credential
// hook and the claude views waiting for it (none when no hook is set).
func (m *ProfileManager) viewsLocked() ([]ProfileView, func(config.AgentConfig) secretchain.Presence, []pendingBoxCred) {
	var pending []pendingBoxCred
	editable := map[string]bool{}
	for _, p := range m.store.List() {
		editable[p.Name] = true
	}
	merged := m.merged()
	out := make([]ProfileView, 0, len(merged))
	for _, a := range merged {
		rt := config.Config{DefaultRuntime: m.defaultRuntime}.RuntimeFor(a)
		asked := a.Runtime
		if asked == "" {
			asked = m.defaultRuntime
		}
		bound := a.AWS != nil || len(a.AWSConnections) > 0 || a.GitHub != nil || len(a.Tokens) > 0
		source := ProfileSourceConfig
		switch {
		case editable[a.Name]:
			source = ProfileSourceRuntime
		case m.builtin[a.Name]:
			source = ProfileSourceBuiltin
		}
		_, isLocked := m.locked[a.Name]
		if isLocked {
			// A locked built-in stays builtin with an override stored, and its
			// unfixed fields are editable.
			source = ProfileSourceBuiltin
		}
		_, isSeed := m.seeds[a.Name]
		pv := ProfileView{
			Name:            a.Name,
			Reverts:         isSeed && editable[a.Name],
			Account:         m.shownAccountLocked(a.Account),
			Editable:        source == ProfileSourceRuntime || isLocked,
			Source:          source,
			Runtime:         rt,
			RuntimeAsked:    asked,
			DefaultCwd:      a.DefaultCwd,
			AcceptsPrompt:   launcher.AcceptsPrompt(a.Bin),
			Claude:          launcher.IsClaudeBin(a.Bin),
			Replyable:       a.Replyable && launcher.IsClaudeBin(a.Bin),
			BypassArgs:      argsBypassPermissions(a.Args),
			ModeArgs:        config.ArgsPickMode(a.Args),
			LegacyBypassKey: config.LegacyBypassKey(m.optDefs, a),
			Bin:             a.Bin,
			Tokens:          slices.Clone(a.Tokens),
			Library:         libraryPicks(a.Library),
			Secrets:         slices.Clone(a.Secrets),
			EgressOpen:      a.EgressOpen,
			// A boxed spawn has egress when it is bound or egress is mandatory
			// (the needEgress rule of Manager.Spawn); the host tier never has it.
			Network:        session.EgressMode(rt == config.RuntimeBox && (bound || m.egressAll), bound && !a.EgressOpen),
			AWSConnections: slices.Clone(a.AWSConnections),
			ContextPaths:   slices.Clone(a.ContextPaths),
			CloneOf:        a.CloneOf,
			ImportsOff:     a.ImportsOff,
			BoxOnly:        a.BoxOnly,
			HostBlock:      config.HostBlock(a),
			HostDrops:      config.HostDrops(a, m.optDefs),
			HostGuardrail:  config.HostGuardrail(a),
			// The stored word, as SavedOnHost reads it.
			SavedTierUnknown: a.Runtime == config.RuntimeHost && m.store.Unreadable() != nil,
			HostKeeps:        config.HostKeeps(a),
			EgressAllow:      slices.Clone(a.EgressAllow),
			CloneShare:       slices.Clone(a.CloneShare),
			BindingHosts:     bindingHosts(m.draftBindingsLocked(a)),
		}
		if isLocked {
			pv.Desk = true
			pv.Locked = desk.LockedFields()
		}
		if pv.Claude && m.boxCred != nil {
			pending = append(pending, pendingBoxCred{idx: len(out), cfg: a})
		}
		if c, err := a.Clone(); err == nil && c != nil {
			pv.AutoReturn = !c.NoAutoReturn
			pv.MergeHome = c.MergeHome
			if m.notHome != nil {
				pv.NotHome = m.notHome(*c)
			}
			if m.flagged != nil {
				pv.Flagged = m.flagged(c.Of, "")
			}
		} else if m.flagged != nil && rt == config.RuntimeBox && a.CloneOf == "" && a.DefaultCwd != "" {
			// An in-place box profile: the folder it was made over, as the box layer
			// resolves it (the scan records the real path).
			if ws, err := filepath.EvalSymlinks(a.DefaultCwd); err == nil {
				pv.Flagged = m.flagged("", ws)
			}
		}
		if a.AWS != nil {
			in := &ProfileAWSInline{Name: a.AWS.Label, Prod: a.AWS.Prod, Mode: a.AWS.Mode}
			if in.Name == "" {
				in.Name = "aws"
			}
			if a.AWS.Elevate != nil {
				in.ElevateMaxMinutes = a.AWS.Elevate.Max()
			}
			pv.AWSInline = in
		}
		if a.GitHub != nil {
			for _, o := range a.GitHub.Owners {
				pv.GitHubOwners = append(pv.GitHubOwners, o.Owner)
				pv.GitHubRepos = append(pv.GitHubRepos, ProfileGitHubRepos{Owner: o.Owner, Repos: append([]string{}, o.Repos...)})
			}
			pv.GitHubPermissions = a.GitHub.EffectivePermissions()
			pv.GitHubWrite = a.GitHub.PushRoute()
			pv.GitHubPAT = a.GitHub.HasPAT()
		}
		// An unset enum is offered with a blank value (the agent's own default),
		// so a profile made in the editor can still pick Model/Effort at spawn.
		for _, def := range m.options {
			if !def.AppliesTo(a.Bin) || !config.OptionOffered(def, a, m.optDefs) {
				continue
			}
			v, ok := a.Options[def.Key]
			if !ok {
				v = ""
			}
			pv.Options = append(pv.Options, ProfileOption{
				Key: def.Key, Label: def.Label, Type: def.Type, Choices: def.Choices, AllowCustom: def.AllowCustom, Suggest: def.Suggest, Value: v, Tier: def.Tier,
				Bypass: config.IsLegacyBypassDef(def),
			})
		}
		out = append(out, pv)
	}
	return out, m.boxCred, pending
}

// OptionDefs returns the configured option definitions (for the profile editor).
func (m *ProfileManager) OptionDefs() []config.OptionDef { return m.options }

// Get returns the full merged profile config by name (for the profile editor).
func (m *ProfileManager) Get(name string) (config.AgentConfig, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.getLocked(name)
}

// getLocked is Get for a caller that already holds m.mu.
func (m *ProfileManager) getLocked(name string) (config.AgentConfig, bool) {
	for _, p := range m.merged() {
		if p.Name == name {
			return p, true
		}
	}
	return config.AgentConfig{}, false
}

// All is the merged profile set: config seeds and runtime profiles, a runtime
// profile overriding a same-named seed.
func (m *ProfileManager) All() []config.AgentConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.merged()
}

// LibraryOn maps each Library entry ("<kind>/<name>") to the sorted names of
// the projects that turn it on, the config.json ones included.
func (m *ProfileManager) LibraryOn() map[string][]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string][]string{}
	for _, p := range m.merged() {
		for _, pick := range p.Library {
			k := pick.Kind + "/" + pick.Name
			out[k] = append(out[k], p.Name)
		}
	}
	for _, names := range out {
		sort.Strings(names)
	}
	return out
}

// ErrLibraryInConfig: TurnOffLibrary found config.json projects that name the
// entry; only the file can change them.
var ErrLibraryInConfig = errors.New("a config.json project turns this library entry on")

// LibraryProjectError: TurnOffLibrary could not save a project without the
// entry because the project fails a check of its own (the user can open it and
// fix what it shows). Cause is save's own error, for the log only (it can name
// a path). A store or audit failure is not this: it comes back as it is.
type LibraryProjectError struct {
	Project string
	Cause   error
}

func (e *LibraryProjectError) Error() string {
	return fmt.Sprintf("library: could not save project %s without the entry: %v", e.Project, e.Cause)
}

func (e *LibraryProjectError) Unwrap() error { return e.Cause }

// LibraryProjectChanged: a project kept changing while TurnOffLibrary tried to
// save it without the entry (it was read again once). Trying again may work.
type LibraryProjectChanged struct{ Project string }

func (e *LibraryProjectChanged) Error() string {
	return fmt.Sprintf("library: project %s changed while the entry was being turned off", e.Project)
}

// errLibraryProjectMoved: the project changed between the snapshot TurnOffLibrary
// saved from and the write.
var errLibraryProjectMoved = errors.New("the project changed while it was being saved")

// TurnOffLibrary prepares the removal of a Library entry: it saves every
// stored project that turns the entry on without it (the normal save path, so
// each change is audited and a failed row stops it). A config.json project
// with no stored override that names the entry cannot be changed here: nothing
// is saved, and its names come back (sorted) with ErrLibraryInConfig. A project
// that cannot be saved stops the loop, and the projects already saved stay off:
// a failed check of its own is a *LibraryProjectError, a concurrent edit that
// stays in the way after one retry a *LibraryProjectChanged, and a store or
// audit failure (*storeFailure) comes back as it is.
func (m *ProfileManager) TurnOffLibrary(kind, name string) (inConfig []string, err error) {
	has := func(l []config.LibraryPick) bool {
		return slices.ContainsFunc(l, func(p config.LibraryPick) bool { return p.Kind == kind && p.Name == name })
	}
	m.mu.Lock()
	for _, seed := range m.seedOrder {
		if _, over := m.store.Get(seed); !over && has(m.seeds[seed].Library) {
			inConfig = append(inConfig, seed)
		}
	}
	var stored []string
	for _, p := range m.store.List() {
		if has(p.Library) {
			stored = append(stored, p.Name)
		}
	}
	m.mu.Unlock()
	if len(inConfig) > 0 {
		sort.Strings(inConfig)
		return inConfig, ErrLibraryInConfig
	}
	sort.Strings(stored)
	for _, project := range stored {
		err := m.turnOffIn(project, kind, name, has)
		switch {
		case err == nil:
		case errors.Is(err, errLibraryProjectMoved):
			return nil, &LibraryProjectChanged{Project: project}
		case isStoreFailure(err):
			return nil, fmt.Errorf("library: turning %s/%s off in %s: %w", kind, name, project, err)
		default:
			return nil, &LibraryProjectError{Project: project, Cause: err}
		}
	}
	return nil, nil
}

// turnOffIn saves one stored project without the entry. The save carries a
// guard that the project is still what was read, so an edit made meanwhile is
// not overwritten; on a mismatch it reads again and tries once more.
func (m *ProfileManager) turnOffIn(project, kind, name string, has func([]config.LibraryPick) bool) error {
	var err error
	for range 2 {
		m.mu.Lock()
		p, ok := m.store.Get(project)
		cur, _ := m.getLocked(project)
		m.mu.Unlock()
		if !ok || !has(p.Library) {
			return nil // gone or already off: nothing to do
		}
		rev := profileRev(cur)
		var keep []config.LibraryPick
		for _, pick := range p.Library {
			if pick.Kind != kind || pick.Name != name {
				keep = append(keep, pick)
			}
		}
		p.Library = keep
		guard := func() error {
			if now, ok := m.getLocked(project); !ok || profileRev(now) != rev {
				return errLibraryProjectMoved
			}
			return nil
		}
		if _, err = m.save(p, SaveOpts{}, guard); !errors.Is(err, errLibraryProjectMoved) {
			return err
		}
	}
	return err
}

// RefsTo returns, sorted, the names of the profiles (seed or runtime) that bind
// the credential entry kind/name. Kinds are the credfile ones: an AWS
// connection by aws_connections; a GitHub App by a github owner's app; a static
// token by tokens or a github owner's token (a PAT).
func (m *ProfileManager) RefsTo(kind, name string) []string {
	var out []string
	for _, p := range m.All() {
		if profileBinds(p, kind, name) {
			out = append(out, p.Name)
		}
	}
	sort.Strings(out)
	return out
}

func profileBinds(p config.AgentConfig, kind, name string) bool {
	switch kind {
	case credfile.KindAWS:
		return slices.Contains(p.AWSConnections, name)
	case credfile.KindToken:
		if slices.Contains(p.Tokens, name) {
			return true
		}
	}
	if p.GitHub == nil {
		return false
	}
	for _, o := range p.GitHub.Owners {
		if (kind == credfile.KindGitHubApp && o.App == name) || (kind == credfile.KindToken && o.Token == name) {
			return true
		}
	}
	return false
}

// Create saves a new runtime profile and returns its revision. It refuses a name
// a config seed or a stored profile already holds (ErrProfileExists): a create
// must never replace a profile it did not see.
func (m *ProfileManager) Create(p config.AgentConfig) (string, error) {
	return m.CreateWith(p, SaveOpts{})
}

// SaveOpts are what a save request carries besides the profile.
type SaveOpts struct {
	// AckInPlaceHistory is the user's say-so for a clone_of folder that has an
	// in-place history of unknown content. Never stored on the profile.
	AckInPlaceHistory bool
	// AckMergeHome is the user's say-so for turning clone_merge_home on (or
	// pointing a profile that has it on at another repo). Never stored.
	AckMergeHome bool
	// AuditDetail, when set, is the detail of the "updated" row in place of the
	// names of the changed fields.
	AuditDetail string
}

// CreateWith is Create with the request's SaveOpts.
func (m *ProfileManager) CreateWith(p config.AgentConfig, o SaveOpts) (string, error) {
	return m.save(p, o, func() error {
		if _, taken := m.getLocked(p.Name); taken {
			return ErrProfileExists
		}
		return nil
	})
}

// Update saves a runtime profile only if it is still the one the caller opened:
// rev, taken from Get's value by profileRev, must equal the revision of the
// current merged profile of that name. A profile that changed since gives
// ErrProfileChanged and one that was deleted gives ErrProfileGone; either way
// nothing is saved and nothing of the caller's edit is merged in. A config seed
// has a revision too, so saving one creates its override. The profile is
// validated first, so an invalid one is reported as such, not as stale. It
// returns the revision of the profile it stored.
func (m *ProfileManager) Update(p config.AgentConfig, rev string) (string, error) {
	return m.UpdateWith(p, rev, SaveOpts{})
}

// UpdateWith is Update with the request's SaveOpts.
func (m *ProfileManager) UpdateWith(p config.AgentConfig, rev string, o SaveOpts) (string, error) {
	return m.save(p, o, func() error {
		cur, ok := m.getLocked(p.Name)
		if !ok {
			return ErrProfileGone
		}
		if rev == "" || profileRev(cur) != rev {
			return ErrProfileChanged
		}
		return nil
	})
}

// ChangeGitHub changes the GitHub binding of the profile name, and nothing else of
// it, if the profile is still at rev. change edits the binding it is given (a copy;
// nil for none), knowing all profiles, and answers the detail of the audit row; ""
// is nothing to do, and nothing is written. It returns the profile's revision after.
//
// A profile that the pages do not change is not changed here either: its stored copy
// would hide what config.json says of it from then on.
//
// change runs under m.mu, so it must not call m: once to learn what to save, and
// once more right before the row and the write, which happen only when it says the
// same again.
func (m *ProfileManager) ChangeGitHub(name, rev string, change func(b *config.GitHubBinding, all []config.AgentConfig) (detail string, err error)) (string, error) {
	look := func() (p config.AgentConfig, detail string, err error) {
		all := m.merged()
		at := slices.IndexFunc(all, func(p config.AgentConfig) bool { return p.Name == name })
		if at < 0 {
			return p, "", ErrProfileGone
		}
		if m.readOnlyLocked(name) {
			return p, "", errProfileReadOnly
		}
		if p = all[at]; rev == "" || profileRev(p) != rev {
			return p, "", ErrProfileChanged
		}
		if p.GitHub != nil {
			p.GitHub = p.GitHub.Clone()
		}
		detail, err = change(p.GitHub, all)
		return p, detail, err
	}
	m.mu.Lock()
	p, detail, err := look()
	m.mu.Unlock()
	if err != nil || detail == "" {
		return rev, err
	}
	return m.save(p, SaveOpts{AuditDetail: detail}, func() error {
		again, d, err := look()
		if err == nil && (d != detail || !reflect.DeepEqual(again.GitHub, p.GitHub)) {
			err = ErrProfileChanged
		}
		return err
	})
}

// ReadOnly says whether the pages do not change the profile name: it was never saved
// from them, and it is no locked built-in (ProfileView.Editable).
func (m *ProfileManager) ReadOnly(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.readOnlyLocked(name)
}

func (m *ProfileManager) readOnlyLocked(name string) bool {
	_, stored := m.store.Get(name)
	_, locked := m.locked[name]
	return !stored && !locked
}

// Save validates and persists a runtime profile, then refreshes the launcher.
// It checks no revision and no existing name: the API goes through Create and
// Update, so Save is for tests and for callers that really mean "overwrite".
func (m *ProfileManager) Save(p config.AgentConfig) error {
	_, err := m.save(p, SaveOpts{}, nil)
	return err
}

// save is the body of Save, Create and Update. guard, when not nil, runs under
// m.mu right before the store write, after every validation, so what it checks
// cannot change before the write; an error from it is returned as it is. A
// failed store write comes back as a *storeFailure. On success it returns the
// revision of the stored profile as Get shows it.
func (m *ProfileManager) save(p config.AgentConfig, o SaveOpts, guard func() error) (string, error) {
	// First, so that a fixed field changed is reported as that, not as a
	// follow-on error of the changed value (host tier with box_only, ...).
	if err := m.CheckLocked(p); err != nil {
		return "", err
	}
	// A save that only turns picks off skips the checks it cannot make worse.
	m.mu.Lock()
	was, found := m.getLocked(p.Name)
	p = m.keepAccountLocked(p, was)
	turnsOff := found && turnsPicksOffOnly(was, m.lockOf(m.scopeOptions(p)))
	m.mu.Unlock()
	if !turnsOff {
		if err := m.checkGuidesCwd(p); err != nil {
			return "", err
		}
	}
	if err := config.ValidateProfile(p, m.optDefs); err != nil {
		return "", err
	}
	// ValidateProfile lets a whitespace-only box.image through; it is no image,
	// so drop it rather than store a blank the config layer would ignore.
	p.Box = config.BoxConfig{}
	if p.DefaultCwd != "" && !turnsOff {
		rt := config.Config{DefaultRuntime: m.defaultRuntime}.RuntimeFor(p)
		if rt == config.RuntimeBox {
			m.mu.Lock()
			shares, live := m.shares, m.liveProtected
			m.mu.Unlock()
			check := func(protected []box.ProtectedDir, shares box.SharesFunc) error {
				if reason, bad := UnboxableDefaultCwd(p.DefaultCwd, m.home, protected, shares); bad {
					return config.WithField("default_cwd", fmt.Errorf("default working dir cannot be contained: %s", reason))
				}
				return nil
			}
			// What no box may work in, whatever the Library holds, comes first:
			// the refusal over the folder would send the user to copy the programs,
			// to be refused again. The VM's share list waits for the last check:
			// sharing the folder would not lift that refusal.
			if err := check(m.protected, nil); err != nil {
				return "", err
			}
			// Before the Library's folders are refused in words about the working
			// dir: for a pick just turned on, the pick is what to take back.
			if err := m.checkNewFolderPicks(p); err != nil {
				return "", err
			}
			if err := check(protectedNow(m.protected, live), shares); err != nil {
				return "", err
			}
		}
	}
	if err := m.checkClone(p); err != nil {
		return "", err
	}
	if err := m.checkContextPaths(p); err != nil {
		return "", err
	}
	if !turnsOff {
		m.mu.Lock()
		folders := m.libraryFolders
		m.mu.Unlock()
		if err := checkFoldersReadable(p, folders); err != nil {
			return "", err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := config.CheckGitHubApps(p, m.ghApps); err != nil {
		return "", fmt.Errorf("profile %q: %w", p.Name, err)
	}
	if err := config.CheckTokens(p, m.tokens, m.optDefs); err != nil {
		return "", fmt.Errorf("profile %q: %w", p.Name, err)
	}
	// The stored version of this project, read once under the lock: its picks
	// pass the Library check even when the Library cannot confirm them now, so
	// only a pick this save adds must be known.
	cur, existed := m.getLocked(p.Name)
	if m.libraryKnown != nil {
		if err := config.CheckLibrary(p, cur.Library, m.libraryKnown); err != nil {
			return "", fmt.Errorf("profile %q: %w", p.Name, err)
		}
	}
	if err := config.CheckAWSConnections(p, m.awsConns); err != nil {
		return "", fmt.Errorf("profile %q: %w", p.Name, err)
	}
	if err := m.checkAccount(p); err != nil {
		return "", err
	}
	if guard != nil {
		if err := guard(); err != nil {
			return "", err
		}
	}
	// guard compares with what the caller read, and the checks were skipped for
	// what was read above: the write must be over that very project.
	if turnsOff && (!existed || profileRev(cur) != profileRev(was)) {
		return "", ErrProfileChanged
	}
	// Before the first row, which would say that something was saved.
	if err := m.store.Writable(); err != nil {
		return "", profileStoreErr(err)
	}
	action, detail := "created", ""
	if existed {
		action, detail = "updated", changedFields(cur, m.scopeOptions(p))
		if o.AuditDetail != "" {
			detail = o.AuditDetail
		}
	}
	if err := m.checkInPlaceHistoryLocked(p, cur.CloneOf, o); err != nil {
		return "", err
	}
	if err := m.checkMergeHomeAckLocked(p, cur.CloneMergeHome, cur.CloneOf, o); err != nil {
		return "", err
	}
	if hook, ok := m.beforeSave[p.Name]; ok {
		if _, stored := m.store.Get(p.Name); !stored {
			if err := hook(); err != nil {
				return "", err
			}
		}
	}
	if err := m.recordLocked(action, p.Name, detail); err != nil {
		return "", err
	}
	if !slices.EqualFunc(cur.Library, p.Library, func(a, b config.LibraryPick) bool {
		return a.Kind == b.Kind && a.Name == b.Name && slices.Equal(a.Tokens, b.Tokens)
	}) {
		if err := m.recordLocked(libraryAuditAction, p.Name, libraryAuditDetail(p.Library)); err != nil {
			return "", err
		}
	}
	if err := m.store.Save(p); err != nil {
		return "", profileStoreErr(err)
	}
	m.apply(m.merged())
	// The revision of what was just stored, taken under the lock that wrote it:
	// a client that keeps it can save again without a read in between.
	saved, _ := m.getLocked(p.Name)
	return profileRev(saved), nil
}

// InPlaceHistoryError is a save refused because its clone_of folder was boxed
// in place before the record kept a flag: a box may have written a .git there,
// which host git (clone, fetch) would then run against. The user's ack
// (SaveOpts.AckInPlaceHistory) saves it.
type InPlaceHistoryError struct{ Of string }

func (e *InPlaceHistoryError) Error() string {
	return fmt.Sprintf("clone_of %s was used by a box running in place, before CuliBox recorded whether it was a git repo; "+
		"a box could have written a .git there, and the host's git would then run against it. "+
		"Save again and confirm only if you trust that folder's .git", e.Of)
}

// checkInPlaceHistoryLocked asks for the user's ack when clone_of is new or
// changed and its folder has an in-place history of unknown content (an entry
// recorded before the flag existed). An unchanged clone_of is not asked: that
// profile was accepted under the older rules and keeps working. An ack that was
// needed is audited, before the write it allows, like every profile row; one
// that was not needed leaves no row. Caller holds m.mu. prevOf is the stored
// profile's clone_of ("" when there is none).
func (m *ProfileManager) checkInPlaceHistoryLocked(p config.AgentConfig, prevOf string, o SaveOpts) error {
	if p.CloneOf == "" || p.CloneOf == prevOf || m.inPlaceHistory == nil || !m.inPlaceHistory(p.CloneOf) {
		return nil
	}
	if !o.AckInPlaceHistory {
		return &InPlaceHistoryError{Of: p.CloneOf}
	}
	return m.recordLocked("clone_ack_inplace_history", p.Name, "clone_of "+p.CloneOf)
}

// MergeHomeAckError is a save refused because it turns clone_merge_home on: the
// profile's returned work would then be merged into the checked-out branch of Of
// on this machine, which only the user may allow. The user's ack
// (SaveOpts.AckMergeHome) saves it.
type MergeHomeAckError struct{ Of string }

func (e *MergeHomeAckError) Error() string {
	return fmt.Sprintf("clone_merge_home lets this profile's box change the branch you have checked out in %s on this machine "+
		"(only by fast-forward, never over uncommitted work). Save again and confirm to turn it on", e.Of)
}

// checkMergeHomeAckLocked asks for the user's ack when a save turns
// clone_merge_home on, or changes clone_of while it is on. A profile that
// already had it on at the same clone_of, and any save that leaves it off, asks
// nothing. An ack that was needed is audited, before the write it allows, like
// every profile row; one that was not needed leaves no row. Caller holds m.mu.
// prevOn and prevOf are the stored profile's values (false and "" when there is
// none).
func (m *ProfileManager) checkMergeHomeAckLocked(p config.AgentConfig, prevOn bool, prevOf string, o SaveOpts) error {
	if !p.CloneMergeHome || (prevOn && p.CloneOf == prevOf) {
		return nil
	}
	if !o.AckMergeHome {
		return &MergeHomeAckError{Of: p.CloneOf}
	}
	return m.recordLocked("clone_ack_merge_home", p.Name, "clone_of "+p.CloneOf)
}

// checkClone is the save-time form of the clone checks: a clone profile must
// run boxed, and its repo must pass the installed disk check. Spawn re-checks.
func (m *ProfileManager) checkClone(p config.AgentConfig) error {
	c, err := p.Clone()
	if err != nil || c == nil {
		return err
	}
	if rt := (config.Config{DefaultRuntime: m.defaultRuntime}).RuntimeFor(p); rt != config.RuntimeBox {
		return config.WithField("clone_of", errors.New(`clone mode needs runtime "box" (this instance defaults to host)`))
	}
	m.mu.Lock()
	check := m.cloneCheck
	m.mu.Unlock()
	if check == nil {
		return nil
	}
	return config.WithField("clone_of", check(*c))
}

// checkContextPaths is the save-time form of the context_paths checks: the
// profile must run boxed (ValidateProfile sees only an explicit runtime, so the
// instance default is resolved here), and every path must pass the installed
// disk check. Spawn re-checks.
func (m *ProfileManager) checkContextPaths(p config.AgentConfig) error {
	if len(p.ContextPaths) == 0 {
		return nil
	}
	if rt := (config.Config{DefaultRuntime: m.defaultRuntime}).RuntimeFor(p); rt != config.RuntimeBox {
		return config.WithField("context_paths", config.ErrContextNeedsBox)
	}
	m.mu.Lock()
	check := m.contextCheck
	m.mu.Unlock()
	if check == nil {
		return nil
	}
	for i, path := range p.ContextPaths {
		if err := check(path); err != nil {
			return config.WithField(fmt.Sprintf("context_paths[%d]", i), err)
		}
	}
	return nil
}

// maxSecretNames is how many file names a context warning lists.
const maxSecretNames = 5

// ContextWarnings are the saved profile's context_paths the user should know
// about: secret-looking names, secret-looking files inside a directory, and a
// boxed profile whose workspace a context path overlaps. Warnings, not
// refusals: what the box may read is the user's call.
func (m *ProfileManager) ContextWarnings(p config.AgentConfig) []string {
	if len(p.ContextPaths) == 0 {
		return nil
	}
	out := config.ContextNameWarnings(p.ContextPaths)
	for _, path := range p.ContextPaths {
		if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
			continue
		}
		names := box.SecretFiles(path)
		if len(names) == 0 {
			continue
		}
		list := strings.Join(names[:min(len(names), maxSecretNames)], ", ")
		if len(names) > maxSecretNames {
			list += ", …"
		}
		out = append(out, fmt.Sprintf("context_paths %q contains files that look like secrets (%s); the box will be able to read and send them", path, list))
	}
	rt := config.Config{DefaultRuntime: m.defaultRuntime}
	var names, cwds []string
	for _, o := range m.All() {
		// An in-place boxed profile writes its default_cwd; a clone profile
		// writes its clone, not default_cwd's source.
		if o.Name == p.Name || o.CloneOf != "" || strings.TrimSpace(o.DefaultCwd) == "" || rt.RuntimeFor(o) != config.RuntimeBox {
			continue
		}
		names, cwds = append(names, o.Name), append(cwds, filepath.Clean(strings.TrimSpace(o.DefaultCwd)))
	}
	for _, path := range p.ContextPaths {
		for i, hit := range box.OverlapsEach(path, cwds) { // together: a disk that is away costs one time limit
			if hit {
				out = append(out, fmt.Sprintf("context_paths %q overlaps the workspace of boxed profile %q; that box can write what this box reads", path, names[i]))
			}
		}
	}
	return out
}

// checkAccount is the early, friendly form of launcher.checkAccount: it rejects
// a profile whose account cannot work with it. Spawn time re-checks. Caller
// holds m.mu.
func (m *ProfileManager) checkAccount(p config.AgentConfig) error {
	// The account owns the config dir whichever account the profile names.
	for k := range p.Env {
		if k == "CLAUDE_CONFIG_DIR" || k == "CODEX_HOME" {
			return config.WithField("env", fmt.Errorf("profile %q: %s is set by the agent account, not the profile", p.Name, k))
		}
	}
	if name := m.shownAccountLocked(p.Account); name == "" || name == account.Default {
		return nil
	}
	if m.accounts == nil {
		return config.WithField("account", fmt.Errorf("profile %q: agent accounts are not configured", p.Name))
	}
	acct, err := m.accounts.Resolve(p.Account)
	if err != nil {
		return config.WithField("account", fmt.Errorf("profile %q: %w", p.Name, err))
	}
	switch acct.Provider {
	case account.ProviderClaude:
		if !launcher.IsClaudeBin(p.Bin) {
			return config.WithField("account", fmt.Errorf("profile %q: bin %s cannot use claude account %q", p.Name, p.Bin, p.Account))
		}
	case account.ProviderCodex:
		if p.Bin == "" || filepath.Base(p.Bin) != "codex" {
			return config.WithField("account", fmt.Errorf("profile %q: bin %s cannot use codex account %q", p.Name, p.Bin, p.Account))
		}
	}
	for i, n := range p.Secrets {
		if account.IsAuthEnv(n) {
			return config.WithField(fmt.Sprintf("secrets[%d]", i), fmt.Errorf("profile %q: secret %s conflicts with account %q; set the token on the account", p.Name, n, p.Account))
		}
	}
	for k := range p.Env {
		if account.IsAuthEnv(k) {
			return config.WithField("env", fmt.Errorf("profile %q: env %s conflicts with account %q", p.Name, k, p.Account))
		}
	}
	return nil
}

// SetDeleteGuard installs the check Remove and Delete run before deleting a
// project: a non-nil error refuses the delete and nothing is written. Wired at
// boot with the apps service's CheckProjectDelete.
func (m *ProfileManager) SetDeleteGuard(f func(name string) error) {
	m.mu.Lock()
	m.deleteGuard = f
	m.mu.Unlock()
}

// SetAfterDelete installs what follows the delete of a project: f gets its name
// and who deleted it, under m.mu, so nothing can be added to the project in
// between (WithProject). A project from config.json is only reverted, and f is
// not called. The delete stands whatever f answers; RemoveBy hands on f's error, a
// sentence for the person. f must not call the manager. Wired at boot.
func (m *ProfileManager) SetAfterDelete(f func(name, actor string) error) {
	m.mu.Lock()
	m.afterDelete = f
	m.mu.Unlock()
}

// ErrNoProject: WithProject was given the name of no project.
var ErrNoProject = errors.New("no such project")

// WithProject runs f while the project name exists and cannot be deleted. f
// must not call the manager.
func (m *ProfileManager) WithProject(name string, f func() error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.getLocked(name); !ok {
		return ErrNoProject
	}
	return f()
}

// Delete removes a runtime profile (config seeds are not deletable → ErrNotFound)
// with no revision check, like Save: for tests and callers that really mean
// "whatever is there". The API goes through Remove.
func (m *ProfileManager) Delete(name string) error {
	_, err := m.remove(name, nil, storeActor)
	return err
}

// Remove deletes a runtime profile only if it is still the one the caller
// opened: rev, from Get's value by profileRev, must equal the revision of the
// current merged profile. A profile edited since gives ErrProfileChanged and
// nothing is removed; that matters most for a stored override of a config seed,
// where the delete reverts the profile to its seed. A name with no stored
// profile is ErrNotFound, as for Delete; an empty rev for one that is stored
// is refused (errDeleteRevRequired).
func (m *ProfileManager) Remove(name, rev string) error {
	_, err := m.RemoveBy(name, rev, storeActor)
	return err
}

// RemoveBy is Remove for an actor (spawnActor), which SetAfterDelete's func gets.
// left is that func's error: the project is deleted, and something of it is not.
func (m *ProfileManager) RemoveBy(name, rev, actor string) (left, err error) {
	return m.remove(name, &rev, actor)
}

func (m *ProfileManager) remove(name string, rev *string, actor string) (left, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.store.Get(name); !ok {
		if _, locked := m.locked[name]; locked {
			return nil, ErrDeskBuiltin
		}
		return nil, store.ErrNotFound
	}
	if rev != nil {
		if *rev == "" {
			return nil, errDeleteRevRequired
		}
		if cur, ok := m.getLocked(name); !ok || profileRev(cur) != *rev {
			return nil, ErrProfileChanged
		}
	}
	// A config seed is not deleted: removing its stored override reverts it to
	// the seed, and the project (with its apps) stays. Only a runtime project
	// that really goes away is guarded.
	_, isSeed := m.seeds[name]
	if !isSeed && m.deleteGuard != nil {
		if err := m.deleteGuard(name); err != nil {
			return nil, err
		}
	}
	if err := m.store.Writable(); err != nil {
		return nil, profileStoreErr(err)
	}
	if err := m.recordLocked("deleted", name, ""); err != nil {
		return nil, err
	}
	if err := m.store.Delete(name); err != nil {
		return nil, profileStoreErr(err)
	}
	m.apply(m.merged())
	if !isSeed && m.afterDelete != nil {
		left = m.afterDelete(name, actor)
	}
	return left, nil
}

// argsBypassPermissions reports whether a profile's static args already turn
// Claude Code's permission checks off. Best-effort match for a UI warning, not
// a security control: it only recognises the exact spellings a profile's own
// editor produces (a bare flag, `--permission-mode bypassPermissions` as two
// args, or `--permission-mode=bypassPermissions` as one). A variant it does
// not special-case here — e.g. `--dangerously-skip-permissions=true` — is not
// detected and silently reads as "not bypassing", so the warning can under-
// but never over-report.
func argsBypassPermissions(args []string) bool {
	return launcher.ArgsBypassPermissions(args) // one spelling list, shared with the box's bypass pre-accept
}

// SetShares installs the box VM's live folder list, which the default_cwd save
// check reads. Call at boot; nil (no VM) leaves every directory visible.
func (m *ProfileManager) SetShares(f box.SharesFunc) {
	m.mu.Lock()
	m.shares = f
	m.mu.Unlock()
}

// Unreadable is why the stored profiles could not be read at start, nil when they
// were. A name that is not there may then be a stored profile all the same, and
// one of config.json lacks what the person saved over it.
func (m *ProfileManager) Unreadable() error { return m.store.Unreadable() }

// GetWithBindings is Get and DraftBindings in one hold of the lock: the
// project and its bindings are of the same version (the apps engine's
// project read).
func (m *ProfileManager) GetWithBindings(name string) (config.AgentConfig, config.Bindings, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.getLocked(name)
	if !ok {
		return config.AgentConfig{}, config.Bindings{}, false
	}
	return p, m.draftBindingsLocked(p), true
}
