package web

import (
	"context"
	"embed"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/analytics"
	"github.com/culiops/culibox/internal/auth"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/boximagecheck"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/modelcatalog"
	"github.com/culiops/culibox/internal/savedprompts"
	"github.com/culiops/culibox/internal/secretchain"
	"github.com/culiops/culibox/internal/secretstore"
	"github.com/culiops/culibox/internal/servers"
	"github.com/culiops/culibox/internal/session"
	"github.com/culiops/culibox/internal/tokendetect"
	"github.com/culiops/culibox/internal/wsroots"
)

// WorkspaceRoots is the set of folders the file API serves besides $HOME, with
// the audited add/remove the Settings page drives. *wsroots.Service satisfies it.
type WorkspaceRoots interface {
	Paths() []string
	Covering(abs string) string
	List() ([]wsroots.Root, error)
	Add(abs, actor string) (wsroots.Root, error)
	Remove(path, actor string) error
	Touch(abs string)
	// Elsewhere is the project folders found outside home (the "Other places"
	// scan); it never waits long and reads folder names only.
	Elsewhere(ctx context.Context) []wsroots.Place
}

var _ WorkspaceRoots = (*wsroots.Service)(nil)

//go:embed static
var staticFS embed.FS

// Server wires the API, dashboard, and terminal WebSocket.
type Server struct {
	API      *API
	Profiles *ProfileManager
	// Session issues/verifies the browser session cookie; Tokens holds bearer
	// access tokens. Together they back authGuard, which replaces basic-auth.
	Session *auth.Session
	Tokens  *auth.TokenStore
	// StatusKeys holds the keys that let another CuliBox read this one's three
	// counts at /api/server-status, in a file of their own. authGuard never sees
	// this store, so such a key opens nothing else. nil = no routes.
	StatusKeys *auth.TokenStore
	// StatusLinksOff: StatusKeys is nil because its file could not be read. The
	// Servers page then says so.
	StatusLinksOff bool
	// StatusAudit records each status key made or removed; an error means no change.
	StatusAudit CredRecorder
	// statusLinksMu makes "check, audit, save" of one status key atomic.
	statusLinksMu sync.Mutex
	// loginCode is the one-time sign-in a server link carries.
	loginCode loginCode
	// HostName is the machine's own name, sent to another CuliBox while EnvLabel is empty.
	HostName string
	// Servers is the list of the person's other CuliBox machines behind
	// /api/servers. nil = no route.
	Servers *servers.Service
	// Password is the master password checked at /login (single operator; sourced
	// from the env var named by config's password_env). Never logged.
	Password string
	// OwnPassword: Password is one the person set (password_env), not the token in
	// login.token. It only picks the hint under a failed login.
	OwnPassword bool
	Home        string // for the workspace picker ($HOME + subfolders)
	// Protected are the directories a boxed workspace must not overlap (data
	// root, config and profiles directories). The picker marks a directory that
	// overlaps one unboxable, matching the daemon's refusal.
	Protected []box.ProtectedDir
	// LiveProtected lists the directories a boxed workspace must not overlap that
	// come and go (the Library's program folders, #437), read on every request;
	// nil = none.
	LiveProtected func() []box.ProtectedDir
	// Shares reads the box VM's live folder list (macOS); nil = no VM, every
	// directory is visible. The workspace picker marks an unshared one.
	Shares box.SharesFunc
	// VMFolders is the box VM's folder list service (macOS); nil = no VM.
	VMFolders VMFolders
	// Desk is the Desk folder (#397); nil = no /api/desk routes. DeskVM is its part
	// of the box VM (macOS); nil elsewhere.
	Desk     DeskService
	DeskVM   DeskVM
	Terminal http.Handler
	EnvLabel string // shown as the UI env badge; empty → no badge
	EnvColor string // CSS color for the env badge/strip
	// RepliesEnabled mirrors config replies_enabled and is published in
	// /api/meta so the client fails closed (reply UI off until it says true).
	RepliesEnabled bool
	// LoopbackBind: the listener is on a loopback address, so 127.0.0.1 is an
	// allowed Host; published as loopback_bind (#207).
	LoopbackBind bool
	// BoxRuntime is the isolation runtime new boxes get ("runc"/"sysbox-runc");
	// nil when containment is unavailable and every session runs on the host
	// tier (published as ""). Called on every /api/meta, never cached: a runtime
	// a boot with Docker down could not read is detected later (#334). It may
	// wait on docker for about a second at most, and only while that runtime is
	// still unknown.
	BoxRuntime func() string
	// BoxImage answers GET /api/box-image: the running box image against the one
	// for this version. It reads docker (5 s at most) and the check's cache file,
	// never the network. nil → the route answers 404.
	BoxImage func(ctx context.Context) boximagecheck.Report
	// ConfigState answers GET /api/config-state: the config.json keys changed
	// since serve started (they wait for a restart) or the file's error. It
	// stats the file and re-reads it only when it changed. nil → 404.
	ConfigState func() ConfigState
	// BoxSetup runs `culibox box setup` for POST /api/box-image/setup and
	// reports the job on GET. nil (no box layer) → the route does not exist.
	BoxSetup BoxSetupJobs
	// Upgrade runs the in-process upgrade for POST /api/upgrade and reports the
	// daily check and the job on GET. nil (not a release build) → no route.
	Upgrade UpgradeJobs
	// BoxedSessions counts the live boxed sessions (GET /api/upgrade). They keep
	// running through an upgrade, but a box made by the older CuliBox lacks the new
	// guard checks until it is recreated. nil → 0.
	BoxedSessions func() int
	// jobMu makes "is the other job busy? then start" atomic across box setup and
	// the upgrade: a restart must not run under a box setup, nor the reverse.
	jobMu sync.Mutex
	// BoxUnavailableReason is a plain sentence for why BoxRuntime is empty
	// because the containment layer failed to build ("Docker is not installed");
	// empty when it did build. Published in /api/meta as
	// "box_unavailable_reason", only while BoxRuntime is empty. Never raw error
	// text: it reaches the browser.
	BoxUnavailableReason string
	// BoxDaemonReason is why a box layer that exists cannot be used right now
	// (#154): a plain sentence such as "Docker is not running", "" when it can.
	// Called on every /api/meta, so it must answer from a cache: it may wait on
	// docker only behind a stale stored error, for about a second at most (the
	// reload right after the user starts Docker), and never otherwise. Published as "box_daemon_reason" only while BoxRuntime is set; nil
	// on macOS and in every build without a local daemon to ask. Never raw error text.
	BoxDaemonReason func() string
	// BoxNextStep says what to do about BoxUnavailableReason: a fixed sentence
	// (or more) and, when there is an install page, its URL; "" for either when
	// there is none. Called only while BoxRuntime is empty and
	// BoxUnavailableReason is set. It answers from memory or a LookPath, never
	// from docker, and never carries raw error text. Published as
	// "box_next_step" and "box_install_url". nil → neither is published.
	BoxNextStep func() (step, installURL string)
	// CloneUnavailable is why clone mode cannot run on this instance; empty when
	// it can. Published in /api/meta as "clone_unavailable".
	CloneUnavailable string
	// CloneEstimate sizes a private copy of a repo and checks the free space for
	// it (POST /api/clone/estimate). It must refuse a repo a box owns before it
	// runs git there. nil: the route is not registered.
	CloneEstimate func(ctx context.Context, of, dir string) (clone.Estimate, error)
	// CloneTrackedShares says which of a profile's clone_share paths its repo
	// already tracks (GET /api/clone/tracked-shares). Like CloneEstimate it must
	// refuse a repo a box owns before any git runs there.
	CloneTrackedShares func(ctx context.Context, of, dir string, shares []string) ([]clone.TrackedShare, error)
	// ShellProfile is the profile the UI's quick-shell (+sh) button spawns —
	// the auto-detected $SHELL seed, or the user's own profile for that binary.
	// Empty → the UI offers no quick shell.
	ShellProfile string
	// ShellBin is the binary ShellProfile must still resolve to. A runtime-stored
	// profile can take over a same-named seed (ProfileManager.merged), so the name
	// is re-checked against this on every /api/meta rather than trusted from boot.
	ShellBin string

	// AllowedHosts is every Host header value the instance answers to (from
	// config.HostAllowlist). Empty refuses every request: the guard fails closed.
	AllowedHosts []string

	// RateLimitsFile is the account 5h/weekly usage snapshot (produced by a
	// statusLine hook); read fresh on every /api/meta. Empty → no limits in the UI.
	RateLimitsFile string

	// BoxFiles reads a file each boxed session wrote in its box home (the
	// session manager's BoxFiles). Nil → no box-written data. Its content is
	// untrusted and is sanitized before it reaches the quota display.
	BoxFiles func(rel string, max int64) []session.BoxFile

	// Kept is the box manager's kept-folder stores, behind
	// /api/profiles/{name}/kept. Nil (no box layer) → no store is shown and
	// none can be read or forgotten. Never a typed nil.
	Kept KeptService

	// CameHome lists a private copy's box/* branches and brings its work home,
	// behind /api/profiles/{name}/branches and /bring-home. Nil → both answer
	// 404. Never a typed nil.
	CameHome CameHomeService

	// CloneReview lists the files of a box branch that host tools run by
	// themselves and opens each one's diff, behind /api/clone-review and
	// /api/clone-review/file (#405). Nil → both answer 404. Never a typed nil.
	CloneReview CloneReviewService

	// BoxTrees reports, per fs request, the host trees a box can write: denied
	// ones are refused, contained ones (boxed workspaces) are served only through
	// os.Root so a box-planted symlink cannot reach host files. Nil → no boxed
	// trees (host behaviour).
	BoxTrees func() BoxTrees

	// Roots are the workspace folders served besides $HOME. Nil → $HOME only.
	Roots WorkspaceRoots
	// DataDir is CuliBox's data directory; the workspace check refuses it as a root.
	DataDir string
	// LinkTrust is the per-person list of hosts whose agent links open without
	// the confirm dialog (#348). Nil → no /api/link-trust route.
	LinkTrust LinkTrust

	// Saved is the person's saved prompts and commands behind /api/saved; set
	// it with UseSaved. Nil → no route.
	Saved *savedprompts.Store

	// Apps is the apps engine behind /api/apps and /api/projects/{p}/apps
	// (slice F1). The routes always exist: nil, or an engine without its
	// store, answers every apps endpoint with "apps unavailable".
	Apps *AppsEngine

	// Unattended sets up that a connection's apps run without a sign-in, behind
	// /api/unattended/{connection}. The routes exist also while the setting is
	// off: what is on must be visible and can be turned off. Nil → no routes.
	// Never a typed nil.
	Unattended UnattendedService

	// Channels carries what waits for a person to a chat and brings the answer
	// back, behind /api/channels and /api/presence. Nil → they answer 404. Never
	// a typed nil.
	Channels ChannelsService

	// Library is the CuliBox Library behind /api/library. Nil → no library
	// routes. Never a typed nil.
	Library LibraryService
	// LibraryUpdates is the update side of the Library (slice 1c): the update
	// state of each row, GET/POST .../update, POST .../back and the version
	// of the file route. Nil → none of them. Never a typed nil.
	LibraryUpdates LibraryUpdateService
	// LibraryFromHost is "Add from this machine": GET /api/library/host and
	// POST /api/library/host/check. Nil (no config bundle, so no host setup to
	// read) → neither route. Never a typed nil.
	LibraryFromHost LibraryHostService
	// LibraryTools is the tool store's side of the Library: the state of a tool on
	// its row, the check of a download and .../install, /uninstall, /cancel and
	// /log. Nil → none of them. Never a typed nil.
	LibraryTools LibraryToolService
	// LibraryNotCarried counts, for an account named in the Library's record of
	// what boxes no longer get from this machine (library.NotCarriedFile), the
	// recorded skills, MCP servers and plugins still to add, and those that
	// cannot be added (RW1); ok false for any other account. Nil → GET
	// /api/profiles/{name}/library sends no not_carried.
	LibraryNotCarried func(account string) (library.NotCarriedCounts, bool)
	// LibraryPreview answers what a box session of a saved project would do with
	// its Library entries (GET /api/profiles/{name}/library): the wiring calls
	// session.PreviewLibrary with the project's picks and draft bindings. Nil →
	// the route answers empty lists.
	LibraryPreview func(name string, acct account.Resolved, p config.AgentConfig) (session.LibraryPreview, error)
	// LibraryHostPreview answers the same of a Host session (?tier=host):
	// session.PreviewHostLibrary with the project's picks. Nil → empty lists.
	LibraryHostPreview func(acct account.Resolved, p config.AgentConfig) session.LibraryPreview

	// ScratchDirs are candidate Claude Code temp folders (claude-<uid>), from
	// ScratchCandidates. The fs API reads an accepted one read-only.
	ScratchDirs []string

	// Git runs the file tree's git status, diff, base and numstat in throwaway
	// containers. Nil (no box runtime) → every git endpoint answers "unavailable".
	Git GitView

	// Commit is the build's commit, published in /api/meta so the UI and a bug
	// report can name the build.
	Commit string
	// ConfigCwd is the config's top-level default_cwd (the folder `culibox init` asked for), "" when unset; /api/meta
	// publishes it as default_cwd so New session can fall back to it.
	ConfigCwd string
	// Version is the release (git describe of a vX.Y.Z tag), shown in the
	// header and the About tab. Empty when the build was not stamped.
	Version string
	// BugReport builds the redacted diagnostic bundle (markdown plus the
	// prefilled issue link) behind POST /api/bugreport. Nil → that route answers
	// 503. It returns ErrBugReportBusy while an earlier build is still running;
	// the builder, not the handler, owns that in-flight state.
	BugReport func(ctx context.Context) (markdown, issueURL string, err error)
	// Imports resolves the CLAUDE.md imports a box would get, behind
	// GET /api/bundle/imports. Nil → the route is not registered (bundle off, or
	// no box layer).
	Imports func() bundle.ImportSet
	// MCPPreview answers which remote MCP servers a box session would leave out,
	// behind GET /api/profiles/{name}/mcp-left-out (#409). Nil → every reply is
	// []. Never store a nil *bundle.Provider here: a typed nil in the interface
	// is not nil, and session.PreviewMCPLeftOut would call through it.
	MCPPreview session.MCPPreviewer

	// Accounts is the agent-account registry behind /api/accounts. Nil → the
	// feature is off: no routes, and only the default account's quota is shown.
	Accounts *account.Store
	// AccountTokenPresence reports whether an account's token is there, without
	// decrypting it (secretchain.AccountTokenPresence); it only feeds an
	// account's login_state.
	AccountTokenPresence func(a account.Account) (secretchain.Presence, error)
	// AccountTokenSaved is when an account's token was stored, by the same lookup
	// (secretchain.AccountTokenSaved); nil → no time is shown.
	AccountTokenSaved func(a account.Account) (time.Time, bool)
	// HostLogin says whether this machine's own sign-in works, for the default
	// account's row once it has a token. It returns when ctx ends, with the last
	// answer there was and checking true while a check goes on; nil → the row says
	// nothing about it.
	HostLogin func(ctx context.Context) (answer launcher.HostLogin, checking bool)
	// Combiner combines the claude-box account into default; nil → it is never
	// offered. Never a typed nil.
	Combiner Combiner
	// defaultTokenMu keeps one save or removal of default's token at a time: each
	// is a store value and a pointer to it.
	defaultTokenMu sync.Mutex

	// Store is the encrypted store behind /api/store. Nil → the routes are not
	// registered. Never a typed nil: the daemon leaves it unset without a store.
	Store StoreService
	// StoreAudit receives unlock_rate_limited (best effort); the store records
	// its own unlocks and locks.
	StoreAudit secretstore.Recorder
	// StoreInUse: whether a configured reference reads the store, asked per
	// request (a credential save can change it); nil = false. StoreUnlockTTL is how
	// long a web unlock lasts. StorePlaintextCopies are secret NAMES (never
	// values) that are in the store and also set in the daemon's environment.
	StoreInUse           func() bool
	StoreUnlockTTL       time.Duration
	StorePlaintextCopies []string
	storeLimit           unlockLimiter
	// SeccompProbe reports whether Docker's default seccomp profile is on, the
	// same probe the launcher's SeccompGate uses. nil = the host has no docker
	// gate (macOS, or no containment), so store init is not held back.
	SeccompProbe func() (bool, error)

	// Creds owns the web-defined credentials; nil → the /api/credentials
	// routes are not registered. CredAWS is the host's AWS signer behind the
	// roles, check and sign-in routes: nil when no broker is running (those
	// routes answer 409 no_broker), and never a typed nil. CredAudit receives
	// the AWS-setup audit rows. credLimit is the shared budget of the routes
	// that call AWS.
	Creds *CredentialManager
	// SecretCheck says whether a profile's legacy secret NAME resolves, without
	// handing back the value (secretchain.Chain.Check). nil = every name reads
	// "missing".
	SecretCheck func(name string) (secretchain.Presence, error)
	// SecretStoredOutside says the store holds a secret name while no store
	// secret_source is configured (secretchain.Chain.StoredOutsideSources), so the
	// Save warning can name that fix. nil = never.
	SecretStoredOutside func(name string) bool
	// SecretSources is the configured source list (cfg.SecretSources), set once
	// at start. /api/meta summarises it by type and file path only.
	SecretSources []config.SecretSource
	CredAWS       AWSCredService
	CredAudit     CredRecorder
	// TokenDetect finds the kind of a token made from a recipe with kinds
	// (#460). Only its Client is read: the create route sets Record for each
	// request, so every lookup and probe is audited under the token's name.
	// A nil Client answers a create that needs detection with 500.
	TokenDetect tokendetect.Detector
	// linkAnswers bounds the link-answer audit rows (#427); the zero value works.
	linkAnswers linkAnswerWindow
	credLimit   callLimiter
	// CredGitHub lists the repositories a GitHub App's installation reaches
	// (the "Choose from GitHub" route): nil when no broker is running, never
	// a typed nil. ghLimit is its own 10/min budget, apart from AWS's.
	CredGitHub GitHubAppService
	ghLimit    callLimiter

	// Analytics serves the token/prompt analytics endpoints and view. Nil → the
	// feature is disabled: no routes registered, no data shown.
	Analytics *analytics.Service
	// PricesState returns how the daily read of the pricing page stands (a class
	// such as "ok" or "unreachable", "" when it was never read). It reads a value
	// kept in memory and never fetches. Nil → "". Set only with Analytics.
	PricesState func() string
	// ModelList returns the provider's model list the daemon last read (a section
	// with a State class and the models). It reads a value kept in memory and
	// never fetches. Nil → a never-checked section: no models, State "".
	ModelList func() modelcatalog.Models
	// AgentIndex maps an agent conversation id to the culibox session that holds
	// it live, so a top-sessions row can open that session. Nil → no row links.
	AgentIndex AgentSessionIndexer

	// Audit reads audit.db for the Audit page. Nil → the feature is off: no
	// routes registered, "audit": false in /api/meta. AuditRetentionDays is the
	// egress pruning policy (0 = kept forever) the summary reports to the footer.
	Audit              AuditReader
	AuditRetentionDays int

	// KeepHosts reads the websites a project's box sessions reached (the egress
	// audit), for POST /api/profiles/{name}/keep-hosts. Nil (no egress layer) →
	// that route answers an empty reply. The retention cap on its window is
	// AuditRetentionDays above.
	KeepHosts KeepHostsSource

	// Leftovers is what GET /api/profiles/{name}/leftovers asks to find old
	// copies of a Host project's keys. Nil → the route answers 404.
	Leftovers *LeftoverSource

	// OwnLogins lists the credential kinds this machine already has its own
	// login for ("github", "aws"), for /api/meta's own_logins. Nil means none.
	OwnLogins func() []string

	// MaxUploadBytes caps a single uploaded file; MaxArchiveBytes/Files cap a
	// directory download. Zero means the built-in default in every case — unset
	// must never be read as "unlimited".
	MaxUploadBytes  int64
	MaxArchiveBytes int64
	MaxArchiveFiles int

	// idx is the lazily-built file index behind /api/fs/search (see fssearch.go).
	idxMu sync.Mutex
	idx   *fileIndex

	// prefIdx holds file indexes rooted at "preferred" directories (the
	// focused session's cwd, see /api/fs/search?prefer=), least recently used
	// evicted past maxPreferIndexes. prefOrder is oldest first.
	prefMu    sync.Mutex
	prefIdx   map[string]*fileIndex
	prefOrder []string

	// now is the clock the file-name index reads; nil means time.Now. A test seam.
	now func() time.Time
	// nameIdx holds the per-checkout file-name indexes behind the link resolver
	// (fsnames.go).
	nameIdx nameCache
	// wtLists caches each repository's linked worktrees for the resolver and the
	// alternates lookup (fsmention.go).
	wtLists worktreeLists

	// rootIdx holds one file index per added workspace root (never home),
	// keyed by root path and dropped once the root is no longer served.
	rootIdxMu sync.Mutex
	rootIdx   map[string]*fileIndex

	// rootHealth caches whether each added workspace root is still the
	// directory it was, off the request path (roothealth.go).
	rootHealth rootHealth

	// folderCounts counts the programs of the Library's folders for its list.
	folderCounts library.FolderCounts
}

// QuickShell exposes the verified quick-shell name for startup diagnostics.
func (s *Server) QuickShell() string { return s.quickShell() }

// quickShell returns the quick-shell profile name, or "" when it no longer runs
// the detected shell binary — the +sh button must never silently launch something
// else because a stored profile took the name.
//
// The comparison is by BASENAME, matching config.WithDetectedShell: that function
// deliberately treats an agent whose bin is a bare "zsh" as the user's own profile
// for /usr/bin/zsh, so full-path equality here would reject selections it just made.
//
// Fails closed: without the pieces needed to verify, offer no quick shell.
func (s *Server) quickShell() string {
	if s.ShellProfile == "" || s.Profiles == nil || s.ShellBin == "" {
		return ""
	}
	p, ok := s.Profiles.Get(s.ShellProfile)
	if !ok || filepath.Base(p.Bin) != filepath.Base(s.ShellBin) {
		return ""
	}
	return s.ShellProfile
}

// Handler builds the root handler. Every route not named below sits behind
// authGuard, which accepts EITHER a valid session cookie OR a valid bearer
// token. /ws/ uses the same guard (browsers present the cookie; native clients
// present a bearer token). /login and its files are public; /api/server-status
// takes a status key and nothing else.
func (s *Server) Handler() http.Handler {
	protected := http.NewServeMux()
	protected.HandleFunc("/api/sessions", s.API.handleSessions)
	protected.HandleFunc("/api/sessions/", s.API.handleSession)
	protected.HandleFunc("/api/past-sessions", s.API.handlePastSessions)
	protected.HandleFunc("/api/past-sessions/item", s.API.handlePastItem)
	protected.HandleFunc("/api/past-sessions/resume", s.API.handlePastResume)
	protected.HandleFunc("/api/vm-state", s.API.handleVMState)
	protected.HandleFunc("/api/health", s.API.handleHealth)
	protected.HandleFunc("/api/health/disk", s.API.handleHealthDisk)
	protected.HandleFunc("/api/resources", s.API.handleResources)
	protected.HandleFunc("/api/box-image", s.handleBoxImage)
	protected.HandleFunc("/api/config-state", s.handleConfigState)
	if s.BoxSetup != nil {
		protected.HandleFunc("/api/box-image/setup", s.handleBoxSetup)
	}
	if s.Upgrade != nil {
		protected.HandleFunc("/api/upgrade", s.handleUpgrade)
	}
	protected.HandleFunc("/api/handback", s.API.handleHandback)
	protected.HandleFunc("/api/handback/", s.API.handleHandback)
	protected.HandleFunc("/api/clone-review", s.handleCloneReview)
	protected.HandleFunc("/api/clone-review/", s.handleCloneReview)
	protected.HandleFunc("/api/profiles", s.handleProfiles)
	protected.HandleFunc("/api/profiles/", s.handleProfile)
	protected.HandleFunc("/api/came-home", s.handleCameHomeCounts)
	protected.HandleFunc("/api/apps", s.handleAppsCatalog)
	protected.HandleFunc("/api/projects/", s.handleProjectApps)
	if s.Unattended != nil {
		protected.HandleFunc(unattendedPath, s.handleUnattended)
		protected.HandleFunc(unattendedListPath, s.handleUnattendedList)
	}
	protected.HandleFunc(channelsPath, s.handleChannels)
	protected.HandleFunc(channelsSubPath, s.handleChannel)
	protected.HandleFunc(presencePath, s.handlePresence)
	if s.Library != nil {
		protected.HandleFunc("/api/library", s.handleLibrary)
		protected.HandleFunc("/api/library/", s.handleLibrarySub)
	}
	if s.CloneEstimate != nil {
		protected.HandleFunc("/api/clone/estimate", s.handleCloneEstimate)
	}
	if s.CloneTrackedShares != nil {
		protected.HandleFunc("/api/clone/tracked-shares", s.handleCloneTrackedShares)
	}
	if s.Accounts != nil {
		protected.HandleFunc("/api/accounts", s.handleAccounts)
		protected.HandleFunc("/api/accounts/", s.handleAccount)
	}
	if s.Store != nil {
		protected.HandleFunc("/api/store", s.handleStore)
		protected.HandleFunc("/api/store/unlock", s.handleStoreUnlock)
		protected.HandleFunc("/api/store/lock", s.handleStoreLock)
		protected.HandleFunc("/api/store/init", s.handleStoreInit)
	}
	if s.VMFolders != nil {
		protected.HandleFunc("/api/vm-folders", s.handleVMFolders)
		protected.HandleFunc("/api/vm-folders/apply", s.handleVMFoldersApply)
		protected.HandleFunc("/api/vm-folders/check", s.handleVMFolderCheck)
	}
	if s.Desk != nil {
		protected.HandleFunc("/api/desk", s.handleDesk)
		protected.HandleFunc("/api/desk/create", s.handleDeskCreate)
		protected.HandleFunc("/api/desk/repair", s.handleDeskRepair)
		protected.HandleFunc("/api/desk/one-click", s.handleDeskOneClick)
	}
	if s.Creds != nil {
		protected.HandleFunc("/api/credentials", s.handleCredentials)
		protected.HandleFunc("/api/credentials/aws", s.handleCredAWS)
		protected.HandleFunc("/api/credentials/aws/", s.handleCredAWS)
		protected.HandleFunc("/api/credentials/templates", s.handleCredTemplates)
		protected.HandleFunc("/api/credentials/tokens", s.handleCredTokens)
		protected.HandleFunc("/api/credentials/tokens/", s.handleCredTokens)
		protected.HandleFunc("/api/credentials/github-apps", s.handleCredGitHubApps)
		protected.HandleFunc("/api/credentials/github-apps/", s.handleCredGitHubApps)
		protected.HandleFunc("/api/store/values/", s.handleStoreValue)
	}
	protected.HandleFunc("/api/options", s.handleOptions)
	protected.HandleFunc("/api/models", s.handleModels)
	protected.HandleFunc("/api/tokens", s.handleTokens)
	protected.HandleFunc("/api/tokens/", s.handleToken)
	protected.HandleFunc("/api/bugreport", s.handleBugReport)
	if s.Imports != nil {
		protected.HandleFunc("/api/bundle/imports", s.handleBundleImports)
	}
	protected.HandleFunc("/logout", s.handleLogout)
	protected.HandleFunc("/api/meta", func(w http.ResponseWriter, r *http.Request) {
		boxRuntime := ""
		if s.BoxRuntime != nil {
			boxRuntime = s.BoxRuntime()
		}
		meta := map[string]any{
			"env_label":         s.EnvLabel,
			"env_color":         s.EnvColor,
			"shell_profile":     s.quickShell(),
			"box_runtime":       boxRuntime,
			"clone_unavailable": s.CloneUnavailable,
			"analytics":         s.Analytics != nil,
			"audit":             s.Audit != nil,
			"replies":           s.RepliesEnabled,
			"loopback_bind":     s.LoopbackBind,
			"commit":            s.Commit,
			"version":           s.Version,
			// The profile wire format this build knows, for API clients. The page
			// does not pin from here: it gets the same value baked into
			// profileform.js (serveProfileForm), so form and schema cannot come
			// from two builds across a restart.
			"profile_schema": profileSchema(),
		}
		// The config's top-level default_cwd, only when set: New session opens on it
		// when the profile has no folder of its own and was not started before.
		if s.ConfigCwd != "" {
			meta["default_cwd"] = s.ConfigCwd
		}
		// Why there are no boxes (the layer failed to build), so the profile page
		// can say so; absent when boxes work or nothing said why.
		if boxRuntime == "" && s.BoxUnavailableReason != "" {
			meta["box_unavailable_reason"] = s.BoxUnavailableReason
			// What to do about it. Absent for a cause with no next step.
			if s.BoxNextStep != nil {
				step, installURL := s.BoxNextStep()
				if step != "" {
					meta["box_next_step"] = step
				}
				if installURL != "" {
					meta["box_install_url"] = installURL
				}
			}
		}
		// A layer that exists whose daemon cannot be used right now. A sibling of
		// the reason above, not the same field: box_runtime stays set, because
		// "no box layer" flips the page's defaults to the host tier and a daemon
		// that is only stopped must not do that.
		if boxRuntime != "" && s.BoxDaemonReason != nil {
			if r := s.BoxDaemonReason(); r != "" {
				meta["box_daemon_reason"] = r
				// The fix for the two causes that have one; the pointer to
				// `culibox doctor` has none.
				if fix := box.DaemonFixFor(r); fix != "" {
					meta["box_next_step"] = fix
				}
			}
		}
		// Whether /api/bundle/imports exists on this instance, so the page does
		// not request a route that answers 404 on every load.
		meta["bundle_imports"] = s.Imports != nil
		// Desk's profile and the profile its button starts, for the page's button;
		// both "" when there is no Desk or no Desk profile.
		meta["desk_profile"] = ""
		meta["one_click_profile"] = ""
		if s.Desk != nil {
			meta["desk_profile"] = s.Desk.ProfileName()
			meta["one_click_profile"] = s.oneClickProfile()
		}
		// The box VM folder list exists (macOS), and the last apply job while it
		// runs or failed so a reload shows it; null otherwise.
		meta["vm_folders"] = s.VMFolders != nil
		meta["vm_apply"] = nil
		if s.VMFolders != nil {
			if j, ok := s.VMFolders.ApplyStatus(); ok && (j.State == "running" || j.State == "failed") {
				meta["vm_apply"] = j
			}
		}
		// The kinds this machine has its own login for; [] when none, never null.
		meta["own_logins"] = []string{}
		if s.OwnLogins != nil {
			if kinds := s.OwnLogins(); len(kinds) > 0 {
				meta["own_logins"] = kinds
			}
		}
		// The App names the profile editor offers; [] when none are defined.
		meta["github_apps"] = []string{}
		if s.Profiles != nil {
			meta["github_apps"] = s.Profiles.GitHubAppNames()
		}
		// The static_tokens entries the Tokens picker offers (names and shape,
		// never a value or its reference); [] when none are defined.
		meta["static_tokens"] = []TokenMeta{}
		if s.Profiles != nil {
			meta["static_tokens"] = s.Profiles.StaticTokenMeta()
		}
		// The aws_connections the profile editor's picker offers (names and
		// shape, never a source profile or a role); [] when none are defined.
		meta["aws_connections"] = []AWSConnectionMeta{}
		if s.Profiles != nil {
			conns := s.Profiles.AWSConnectionMetaList()
			// No box layer, so no write window opens: none is write capable.
			if boxRuntime == "" && s.BoxUnavailableReason != "" {
				for i := range conns {
					conns[i].WriteCapable = false
				}
			}
			meta["aws_connections"] = conns
		}
		// The configured secret sources, in order: type and file path only, so the
		// profile page can say where a secret name is looked up. Never a name, a
		// value or the store's ids. Omitted when none are configured.
		if len(s.SecretSources) > 0 {
			meta["secret_sources"] = secretSourcesMeta(s.SecretSources)
		}
		// Per-account 5h/weekly usage, read fresh (tiny files). Omitted when no
		// account has data so the client shows nothing rather than an empty widget.
		if m := s.rateLimitsByAccount(); len(m) > 0 {
			meta["rate_limits"] = m
		}
		writeJSON(w, http.StatusOK, meta)
	})
	protected.HandleFunc("/api/workspaces", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, listWorkspaces(s.Home, protectedNow(s.Protected, s.LiveProtected), s.Shares))
	})
	if s.Roots != nil {
		protected.HandleFunc("/api/workspace-roots", s.handleWorkspaceRoots)
		protected.HandleFunc("/api/workspace/check", s.handleWorkspaceCheck)
	}
	if s.LinkTrust != nil {
		protected.HandleFunc("/api/link-trust", s.handleLinkTrust)
	}
	if s.Servers != nil {
		protected.HandleFunc(serversPath, s.handleServers)
	}
	if s.StatusKeys != nil {
		protected.HandleFunc(statusLinksPath, s.handleStatusLinks)
		protected.HandleFunc(statusLinksPath+"/", s.handleStatusLink)
		protected.HandleFunc(loginCodesPath, s.handleLoginCodes)
	} else if s.StatusLinksOff {
		protected.HandleFunc(statusLinksPath, handleStatusLinksOff)
		protected.HandleFunc(statusLinksPath+"/", handleStatusLinksOff)
	}
	if s.Saved != nil {
		protected.HandleFunc("/api/saved", s.handleSaved)
		protected.HandleFunc("/api/saved/", s.handleSaved)
	}
	protected.HandleFunc("/api/link-answer", s.handleLinkAnswer)
	protected.HandleFunc("/api/fs/list", s.handleFsList)
	protected.HandleFunc("/api/fs/read", s.handleFsRead)
	protected.HandleFunc("/api/fs/search", s.handleFsSearch)
	protected.HandleFunc("/api/fs/alternates", s.handleFsAlternates)
	protected.HandleFunc("/api/fs/resolve", s.handleFsResolve)
	protected.HandleFunc("/api/fs/where", s.handleFsWhere)
	protected.HandleFunc("/api/fs/upload", s.handleFsUpload)
	protected.HandleFunc("/api/fs/archive", s.handleFsArchive)
	protected.HandleFunc("/api/fs/mkdir", s.handleFsMkdir)
	protected.HandleFunc("/api/fs/newfile", s.handleFsNewFile)
	protected.HandleFunc("/api/fs/rename", s.handleFsRename)
	protected.HandleFunc("/api/fs/delete", s.handleFsDelete)
	protected.HandleFunc("/api/fs/write", s.handleFsWrite)
	// Git status badges, diffs, the base branch and a file at HEAD: POST because each one starts a container.
	protected.HandleFunc("/api/git/status", s.handleGitStatus)
	protected.HandleFunc("/api/git/diff", s.handleGitDiff)
	protected.HandleFunc("/api/git/base", s.handleGitBase)
	protected.HandleFunc("/api/git/numstat", s.handleGitNumstat)
	protected.HandleFunc("/api/git/show", s.handleGitShow)
	protected.HandleFunc("/api/git/blame", s.handleGitBlame)

	// Analytics routes only exist when the feature is enabled; the POST /ingest
	// inherits csrfGuard's same-origin check like every other state-changing call.
	if s.Audit != nil {
		protected.HandleFunc("/api/audit", s.handleAudit)
		protected.HandleFunc("/api/audit/summary", s.handleAuditSummary)
		protected.HandleFunc("/api/audit.csv", s.handleAuditCSV)
	}
	if s.Analytics != nil {
		protected.HandleFunc("/api/analytics/summary", s.handleAnalyticsSummary)
		protected.HandleFunc("/api/analytics/models", s.handleAnalyticsModels)
		protected.HandleFunc("/api/analytics/pricing", s.handleAnalyticsPricing)
		protected.HandleFunc("/api/analytics/projects", s.handleAnalyticsProjects)
		protected.HandleFunc("/api/analytics/sessions", s.handleAnalyticsSessions)
		protected.HandleFunc("/api/analytics/session-costs", s.handleAnalyticsSessionCosts)
		protected.HandleFunc("/api/analytics/tools", s.handleAnalyticsTools)
		protected.HandleFunc("/api/analytics/workspaces", s.handleAnalyticsWorkspaces)
		protected.HandleFunc("/api/analytics/drivers", s.handleAnalyticsDrivers)
		protected.HandleFunc("/api/analytics/where", s.handleAnalyticsWhere)
		protected.HandleFunc("/api/analytics/ingest", s.handleAnalyticsIngest)
	}

	sub, _ := fs.Sub(staticFS, "static")
	fileServer := http.FileServer(http.FS(sub))
	assets := newStaticAssets(sub)
	protected.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Every file carries a strong ETag (staticassets.go), so whatever the browser
		// keeps it revalidates with a 304 instead of downloading again. App HTML/CSS/JS
		// change on every rebuild → no-cache: always revalidated, never used stale.
		// The unversioned /xterm/* and /vendor/* paths get no Cache-Control and so
		// revalidate too; the page itself loads them from /v/<build id>/, cached for a
		// year (index.html is rewritten to name the current build).
		pth := r.URL.Path
		if pth == "/profileform.js" {
			s.serveProfileForm(w, r)
			return
		}
		if pth == "/" && assets.serveIndex(w, r) {
			return
		}
		if strings.HasPrefix(pth, "/v/") {
			assets.serveVersioned(w, r, strings.TrimPrefix(pth, "/v/"))
			return
		}
		cc := ""
		app := strings.HasSuffix(pth, ".js") || strings.HasSuffix(pth, ".css")
		if pth == "/" || (app &&
			!strings.HasPrefix(pth, "/xterm/") && !strings.HasPrefix(pth, "/vendor/")) {
			cc = "no-cache"
		}
		name := strings.TrimPrefix(pth, "/")
		if pth == "/" {
			name = "index.html"
		}
		// /index.html itself is left to FileServer, which redirects it to "/".
		if pth != "/index.html" && assets.serve(w, r, name, cc) {
			return
		}
		if cc != "" {
			w.Header().Set("Cache-Control", cc)
		}
		fileServer.ServeHTTP(w, r)
	})

	root := http.NewServeMux()
	// Public login surface. GET serves the static form; POST verifies the
	// password. The exact "/login" pattern wins over the "/" subtree for both.
	root.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			http.ServeFileFS(w, r, staticFS, "static/login.html")
			return
		}
		s.handleLogin(w, r)
	})
	// The login page is public, so the stylesheets it links must be too, or the
	// <link> is answered by authGuard's redirect and the page renders unstyled.
	// Only tokens.css, primitives.css, kit.css and desktop.css (plus the one Inter
	// file kit.css's @font-face names) are exposed: a colour palette and type,
	// which the login page's own appearance already reveals. kit.css carries the
	// palette, the type and both @font-face sets; the JetBrains Mono woff2 files
	// it names stay behind the guard (only the dock uses them). app.css stays
	// protected. kit.css and desktop.css carry UI selector names but no data, and
	// the source is public.
	for _, name := range []string{"tokens.css", "primitives.css", "kit.css", "desktop.css", "vendor/inter/InterVariable.woff2"} {
		root.HandleFunc("/"+name, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			if strings.HasSuffix(name, ".woff2") {
				// embed.FS has no ETag, so no-cache would re-download 352 KB on
				// every login view. The font is vendored and versioned by path.
				w.Header().Set("Content-Type", "font/woff2")
				w.Header().Set("Cache-Control", "public, max-age=86400")
			}
			http.ServeFileFS(w, r, staticFS, "static/"+name)
		})
	}
	// The install files are public for the same reason: the browser fetches the
	// manifest and its icons for the install prompt, and from the login page it
	// does so before any cookie exists. They carry a name, a colour and a logo,
	// no data. Exact files, no-cache like kit.css; the content type is set here
	// (http.ServeFileFS would guess it from the extension, and .webmanifest is
	// not reliably in every platform's table).
	for name, ctype := range map[string]string{
		"manifest.webmanifest":  "application/manifest+json",
		"icon-192.png":          "image/png",
		"icon-512.png":          "image/png",
		"icon-maskable-512.png": "image/png",
	} {
		root.HandleFunc("/"+name, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", ctype)
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFileFS(w, r, staticFS, "static/"+name)
		})
	}
	// Outside authGuard: another CuliBox's page asks here with a status key, which
	// is no login and no access token. The handler checks that key itself.
	if s.StatusKeys != nil {
		root.HandleFunc(serverStatusPath, s.handleServerStatus)
	}
	root.Handle("/ws/", s.authGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Terminal.ServeHTTP(w, r)
	})))
	root.Handle("/", s.authGuard(csrfGuard(protected, s.API.auditCSRFRefusal)))
	// Every route, static and /login included, is Host-checked first. Around that,
	// the headers that keep CuliBox out of other pages' frames, on a refusal too.
	return noFraming(newHostGuard(s.AllowedHosts, nil).wrap(root))
}

// csrfGuard rejects cross-site requests that could change state.
//
// A session cookie is auto-attached by the browser on cross-site requests, and
// unlike a token there is no header the attacker must forge — so cookie-auth
// writes need a same-origin check. Bearer-token writes carry no CSRF risk (the
// browser never auto-attaches an Authorization header), so they are exempt;
// this is what lets a native client POST without a matching Origin. Most of the
// JSON API is also incidentally safe because a JSON content type forces a CORS
// preflight, but multipart/form-data (the upload) is safelisted and needs none,
// so the guard belongs on the mux regardless of content type.
//
// Reads are deliberately not blocked: a cross-site GET cannot change state, and
// the response is opaque to the caller anyway.
//
// onRefuse, when set, is told about every request the guard itself turns away
// (before any handler runs), so a refusal the handler would have audited is not
// lost. Behaviour for the request is unchanged by it.
func csrfGuard(next http.Handler, onRefuse func(*http.Request)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if credKindOf(r) == credBearer {
			next.ServeHTTP(w, r)
			return
		}
		if !sameOrigin(r) {
			if onRefuse != nil {
				onRefuse(r)
			}
			writeErr(w, http.StatusForbidden, "forbidden")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// secretSourceMeta is one configured secret source as /api/meta shows it: the
// type and, for a file source, its path. The store takes no path, and no id,
// name or value ever appears here.
type secretSourceMeta struct {
	Type string `json:"type"`
	Path string `json:"path,omitempty"`
}

func secretSourcesMeta(src []config.SecretSource) []secretSourceMeta {
	out := make([]secretSourceMeta, len(src))
	for i, x := range src {
		out[i] = secretSourceMeta{Type: x.Type, Path: x.Path}
	}
	return out
}
