package library

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/toolstore"
)

// Texts of a refusal the service makes. Each is one constant so the founder
// can change it in one place. The two name texts are [Q5] (design 23); the
// others are proposals in the same style.
const (
	// NameReservedFormat is [Q5]; it takes the name.
	NameReservedFormat = "%s is a name CuliBox uses. Choose another."
	// NameTakenFormat is [Q5]; it takes the name.
	NameTakenFormat = "The library already has an entry named %s."
	// BadNameText is for a name that does not match NamePattern (code bad_name).
	BadNameText = "A name can use lowercase letters, digits, - and _, must start with a letter or digit, and can be up to 63 characters long."
	// TooManyFormat takes the most added entries one kind holds and the kind's
	// plural ("skills", "MCP servers"). It is true whether the library is
	// full or this add would pass the limit.
	TooManyFormat = "The library can keep at most %d added %s. Remove some and try again."
	// ListNotReadText is ErrListNotRead's. Draft words.
	ListNotReadText = "CuliBox found a library list on disk that it has not read. Restart CuliBox, then try again."
	// NothingPickedText is for an add that names no skill.
	NothingPickedText = "Tick at least one skill to add."
	// NotInCheckText is for a pick that is not in the check.
	NotInCheckText = "That skill is not in this check. Check the address again."
	// BusyText is for a check refused because maxChecksInFlight checks are
	// already running (code busy). Founder-approved wording.
	BusyText = "CuliBox is already checking other addresses. Try again in a minute."
)

const (
	// checkTTL is how long a check result lives (plan, Global Constraints).
	checkTTL = 15 * time.Minute
	// maxChecks is how many checks are staged at once; the oldest goes first.
	maxChecks = 8
	// maxChecksInFlight is how many checks may run at once, each probing and,
	// for a repository, fetching and staging up to tens of MiB on the data
	// disk. One browser runs one check at a time; 2 leaves room for a second
	// tab or device. maxChecks bounds only the staged results, after the work.
	maxChecksInFlight = 2
	// MaxViewBytes is the most a viewed file may hold.
	MaxViewBytes = 256 << 10
	// probeClientTimeout bounds one probe request when the service builds the
	// client itself.
	probeClientTimeout = 30 * time.Second
	// stagingDir is the folder under <data>/library the checks are staged in.
	stagingDir = "staging"
)

var (
	// ErrCheckExpired: the check is gone (older than 15 minutes, dropped for a
	// newer one, already added, or its staged files changed).
	ErrCheckExpired = errors.New("library: that check has expired")
	// ErrBadPath: a path that is empty, absolute, holds "..", or leaves the folder.
	ErrBadPath = errors.New("library: that path is not allowed")
	// ErrFileTooLarge: the file is over MaxViewBytes.
	ErrFileTooLarge = errors.New("library: that file is too large to show")
)

// CheckResult is the JSON of POST /api/library/check.
type CheckResult struct {
	Check   string       `json:"check"`
	Kind    Kind         `json:"kind"`
	Where   string       `json:"where,omitempty"`
	Commit  string       `json:"commit,omitempty"`
	Tag     string       `json:"tag,omitempty"`
	Follows *Follows     `json:"follows,omitempty"`
	Skills  []CheckSkill `json:"skills,omitempty"`
	URL     string       `json:"url,omitempty"`
	Host    string       `json:"host,omitempty"`
	Name    string       `json:"name,omitempty"` // MCP and folder only; see MarshalJSON
	// Marketplace is a marketplace answer: its name, its plugins and how many
	// skill folders the repository holds (sent as "skills", see MarshalJSON).
	// Plugin is a plugin check's view of its one plugin.
	Marketplace string       `json:"marketplace,omitempty"`
	Plugins     []MarketRow  `json:"plugins,omitempty"`
	SkillCount  int          `json:"-"`
	Plugin      *CheckPlugin `json:"plugin,omitempty"`
	// Auth is "bearer" for an MCP server that asks for a token; Tokens are the
	// token entries that may be sent to its host (see MarshalJSON).
	Auth   string        `json:"auth,omitempty"`
	Tokens []TokenChoice `json:"tokens,omitempty"`
	// Source is "host" for a skill or plugin copied from this machine (the
	// Updates row is then left out), else absent. Then Commit is the content
	// digest, Path the item's "~/..." display path, Where the first line
	// ("this machine · <path> · <digest7>") and Secrets step 2's facts, if
	// any: each link leading out of the skill (D10), and
	// bundle.ImportWarnings over the copied files (hostSecrets).
	Source  string   `json:"source,omitempty"`
	Path    string   `json:"path,omitempty"`
	Secrets []string `json:"secrets,omitempty"`
	// Tool is the check of a download (service_tool_check.go).
	Tool *CheckTool `json:"tool,omitempty"`
	// Folder is a folder check's view of its folder.
	Folder *FolderCheck `json:"folder,omitempty"`
}

// MarshalJSON sends "name" for an MCP server and a folder even when it is empty
// (no usable prefill), and never for a skill result. It sends "tokens" (possibly []) when
// Auth is "bearer", and never otherwise. A marketplace answer sends its
// skill-folder count as "skills" (a number, 0 included) and its "marketplace"
// and "plugins" always; the tag "skills" is the skill list's, so the count
// has no tag of its own.
func (r CheckResult) MarshalJSON() ([]byte, error) {
	type plain CheckResult
	if r.Kind == kindMarketplace {
		plugins := r.Plugins
		if plugins == nil {
			plugins = []MarketRow{}
		}
		return json.Marshal(struct {
			plain
			Skills      int         `json:"skills"`
			Marketplace string      `json:"marketplace"`
			Plugins     []MarketRow `json:"plugins"`
		}{plain(r), r.SkillCount, r.Marketplace, plugins})
	}
	w := struct {
		plain
		Name   *string        `json:"name,omitempty"`
		Tokens *[]TokenChoice `json:"tokens,omitempty"`
	}{plain: plain(r)}
	if r.Kind == KindMCP || r.Kind == KindFolder {
		w.Name = &r.Name
	}
	if r.Auth == AuthBearer {
		ts := r.Tokens
		if ts == nil {
			ts = []TokenChoice{}
		}
		w.Tokens = &ts
	}
	return json.Marshal(w)
}

// CheckSkill is one skill of a check result.
type CheckSkill struct {
	Name         string   `json:"name"`
	Path         string   `json:"path"`
	Files        int      `json:"files"`
	Lines        int      `json:"lines"`
	Instructions []string `json:"instructions"`
	Scripts      []string `json:"scripts"`
	Extra        []string `json:"extra"`
	Taken        bool     `json:"taken"`
}

// AddPick is what the user ticked: the skills of a repository, or the name of
// an MCP server or a folder.
type AddPick struct {
	Skills []string
	Name   string
	// Plugin is the name of the plugin of a plugin check.
	Plugin string
	// Token is the name of the token entry to send, for a check that asks for
	// a token (Auth "bearer"); empty otherwise.
	Token string
	// Version and Programs, by name, are of a download that becomes a tool.
	Version  string
	Programs []string
}

// stagedSkill is one skill of a staged check; its files are in
// staging/<id>/<name>.
type stagedSkill struct {
	name, path string
	inv        Inventory
}

// check is a staged result waiting for Add.
type check struct {
	id           string
	kind         Kind
	at           time.Time
	repo, commit string
	tag          string
	follows      Follows
	skills       []stagedSkill
	plugin       *stagedPlugin
	url, host    string
	name         string
	// auth is AuthBearer for an MCP check whose server asked for a token.
	auth string
	// from is set for a check made from this machine's setup (service_host.go).
	from *hostFrom
	// tool is set for the check of a download (service_tool_check.go).
	tool *toolCheck
	// folder is set for a folder check (service_folder.go). It is never changed.
	folder *stagedFolder
}

// Service runs a check of an address (address rules, probe, hardened fetch,
// staged for 15 minutes) and adds the ticked result to the store.
//
// probe, skills, market and plugin are the network steps. They are fields only
// so a test can replace them with fakes; NewService sets them to Probe,
// f.Skills, f.Marketplace and f.Plugin.
type Service struct {
	st      *Store
	f       Fetcher
	client  func(host string) *http.Client
	libDir  string
	tmpRoot string // absolute; "" when unset
	now     func() time.Time
	probe   func(ctx context.Context, a Address, c *http.Client) (Kind, error)
	skills  func(ctx context.Context, a Address) (Found, error)
	market  func(ctx context.Context, a Address) (MarketResult, error)
	plugin  func(ctx context.Context, a Address, name string) (Found, error)
	mu      sync.Mutex
	checks  map[string]*check
	// running is how many checks are between ParseAddress and their return,
	// guarded by mu.
	running int
	// tokens and resolveToken are the live token entries and the reader of a
	// value (SetTokens), guarded by mu; nil until set.
	tokens       func() []config.StaticToken
	resolveToken func(config.KeyRef) ([]byte, error)
	randSrc      io.Reader
	// host is this machine's setup (SetHost), guarded by mu; nil until set.
	host func() bundle.HostSetup
	// testBeforeHostCopy, when set, runs just before a host check copies.
	testBeforeHostCopy func()

	// The tool store (SetTools; service_tool.go) and what is known of it, guarded
	// by mu. fileProbe is probeFile, a field for the tests.
	tools       *Tools
	toolClaims  map[string]bool // the tools being changed
	toolArch    toolstore.Arch  // the box image's processor, asked at toolArchAt
	toolArchAt  time.Time
	toolArchAsk chan struct{} // closed when the question that runs is answered
	toolFault   string        // why state.json cannot be read, as last logged
	toolHas     chan struct{} // holds one entry while the image is asked for programs (boxHas)
	toolOrphans []string      // what the last sweep of the tools logged
	fileProbe   func(ctx context.Context, a Address, c *http.Client) bool

	// folders is what the checks of a folder need (SetFolderEnv), guarded by mu;
	// nil until set.
	folders *folderHooks
	// folderReads has a lock of its own.
	folderReads folderReads
}

// NewService makes the service. client builds the probe's HTTP client for a
// host (egress.PinnedClient in production); nil builds one from f.Dialer.
// dataDir is the data root: checks are staged under <dataDir>/library/staging
// and f.TmpRoot must be a folder inside <dataDir>/library, so that moving a
// fetched folder into staging is a rename inside one filesystem. now may be nil.
func NewService(st *Store, f Fetcher, client func(host string) *http.Client, dataDir string, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	lib, err := filepath.Abs(filepath.Join(dataDir, DirName))
	if err != nil {
		lib = filepath.Join(dataDir, DirName)
	}
	s := &Service{st: st, f: f, client: client, libDir: lib, now: now,
		checks: map[string]*check{}, randSrc: rand.Reader}
	if f.TmpRoot != "" {
		if abs, err := filepath.Abs(f.TmpRoot); err == nil {
			s.tmpRoot = abs
		}
	}
	if s.client == nil {
		d := f.Dialer
		s.client = func(host string) *http.Client { return egress.PinnedClient(host, d, probeClientTimeout) }
	}
	s.probe = Probe
	s.fileProbe = probeFile
	s.skills = f.Skills
	s.market = f.Marketplace
	s.plugin = f.Plugin
	return s
}

func newID(r io.Reader) (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// failure is the error Check returns for a failed step: a refusal as it is, the
// caller's own cancelled or expired ctx as it is, and anything else (a moved
// ref, a git transport failure, a timeout of the fetch's own) as the one
// generic not_found refusal. A raw error string, git's stderr included, never
// reaches a refusal text.
func failure(ctx context.Context, err error) error {
	var ref *Refusal
	if errors.As(err, &ref) {
		return ref
	}
	if errors.Is(err, ErrFetchOff) {
		return err // not "no repository answered": the web layer's generic line, the cause in the log
	}
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	return errNotFound()
}

// Check runs the address through the address rules, the probe and (for a git
// repository) the hardened fetch, and stages the result for 15 minutes. A git
// repository that holds a plugin gives a plugin check, one that holds a
// marketplace gives the answer that lists its plugins (nothing staged, no
// check id) unless r names a plugin or asks for skills. Every refusal is a
// *Refusal; a ctx the caller ended gives its own error, and a host with the
// fetch off gives ErrFetchOff.
//
// An address that starts with "/" is a folder on this machine: it is checked
// here and never reaches the probe or a fetch (service_folder.go). A path that
// is not a full one is told to give the full one.
func (s *Service) Check(ctx context.Context, r CheckRequest) (CheckResult, error) {
	s.Sweep()
	p := strings.TrimSpace(r.Address)
	if h := s.folderHooks(); h != nil {
		if strings.HasPrefix(p, "/") {
			return s.checkFolder(ctx, h, p)
		}
		if relativeFolder(p) {
			return CheckResult{}, &Refusal{Code: "folder_path", Text: FolderPathText}
		}
	}
	a, err := ParseAddress(r.Address)
	if err != nil {
		return CheckResult{}, err
	}
	if !s.takeSlot() {
		return CheckResult{}, errBusy()
	}
	defer s.freeSlot()
	hc := s.client(a.Host)
	kind, err := s.probe(ctx, a, hc)
	bearer := false
	if hc != nil {
		// The client is this check's own: its keep-alive connections end with the probe, not after their idle timeout.
		hc.CloseIdleConnections()
	}
	if err != nil {
		var ref *Refusal
		if t := s.toolset(); t != nil && errors.As(err, &ref) && ref.Code == "not_found" {
			if d, ok := s.asDownload(ctx, a); ok {
				return s.checkDownload(ctx, t, a, d, r)
			}
		}
		if !errors.As(err, &ref) || ref.Code != "needs_sign_in" {
			return CheckResult{}, failure(ctx, err)
		}
		// A server that asks for a Bearer token: stage a check that carries the
		// token step; the verify is made at Add.
		kind, bearer = KindMCP, true
	}
	id, err := newID(s.randSrc)
	if err != nil {
		return CheckResult{}, err
	}
	c := &check{id: id, kind: kind, at: s.now()}
	switch kind {
	case KindMCP:
		c.url, c.host, c.name = a.Raw, a.Host, MCPNameFromHost(a.Host)
		if bearer {
			c.auth = AuthBearer
		}
	case KindSkill:
		answer, err := s.stageGit(ctx, a, c, r)
		if err != nil {
			return CheckResult{}, err
		}
		if answer != nil {
			return *answer, nil
		}
	default:
		return CheckResult{}, errNotFound()
	}
	s.stage(c)
	return s.result(a, c), nil
}

// relativeFolder says whether p is written as a path from the home or the
// current folder. No address is written like that: one that is accepted starts
// with its scheme.
func relativeFolder(p string) bool {
	return p == "~" || p == ".." || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../")
}

// stage keeps c for its Add; the oldest check goes when there are too many.
func (s *Service) stage(c *check) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checks[c.id] = c
	s.dropExtraLocked()
}

// takeSlot reserves one of the maxChecksInFlight places, or reports none free.
func (s *Service) takeSlot() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running >= maxChecksInFlight {
		return false
	}
	s.running++
	return true
}

func (s *Service) freeSlot() {
	s.mu.Lock()
	s.running--
	s.mu.Unlock()
}

func errBusy() *Refusal { return &Refusal{Code: "busy", Text: BusyText} }

// dropOldestLocked removes the oldest check that is not busy, and its staged files.
// With only busy ones it does nothing, so no caller may loop until it did: use
// dropExtraLocked.
func (s *Service) dropOldestLocked() {
	var old *check
	for _, c := range s.checks {
		if !c.busy() && (old == nil || c.at.Before(old.at)) {
			old = c
		}
	}
	if old != nil {
		s.dropLocked(old)
	}
}

func (s *Service) dropLocked(c *check) {
	delete(s.checks, c.id)
	if c.tool != nil && s.tools != nil {
		s.tools.dropTool(c.tool.job)
	}
	if c.kind == KindSkill || c.kind == KindPlugin {
		s.removeRel(path.Join(stagingDir, c.id))
	}
}

// stageSkills fetches the repository, lists each skill, and moves the fetched
// folder to staging/<id>. Nothing is left behind on a failure.
func (s *Service) stageSkills(ctx context.Context, a Address, c *check) error {
	found, err := s.skills(ctx, a)
	if err != nil {
		return failure(ctx, err)
	}
	rel, ok := s.relInLibrary(found.Dir)
	if !ok {
		// Not ours to touch: the fetch put its folder somewhere unexpected.
		return errNotFound()
	}
	for _, sk := range found.Skills {
		inv, err := BuildInventory(filepath.Join(found.Dir, sk.Name))
		if err != nil {
			s.removeRel(rel)
			return skillInventoryRefusal(err)
		}
		c.skills = append(c.skills, stagedSkill{name: sk.Name, path: sk.Path, inv: inv})
	}
	if err := s.moveToStaging(rel, c.id); err != nil {
		s.removeRel(rel)
		return errNotFound()
	}
	c.repo, c.commit, c.tag, c.follows = found.Repo, found.Commit, found.Tag, found.Follows
	return nil
}

// skillInventoryRefusal is the refusal for a staged skill folder
// BuildInventory could not list.
func skillInventoryRefusal(err error) *Refusal {
	if errors.Is(err, errHeaderUnreadable) {
		return refuseUnsafe(reasonSkillHeader)
	}
	return refuseUnsafe(reasonOddFile)
}

// relInLibrary is dir as a slash path under <data>/library, for a folder the
// fetch made: it must be a direct child of the fetch's TmpRoot, and TmpRoot a
// folder inside the library that is not versions/, staging/ or library.json
// (so the rename into staging stays inside one filesystem and never touches
// the store).
func (s *Service) relInLibrary(dir string) (string, bool) {
	if s.tmpRoot == "" {
		return "", false
	}
	abs, err := filepath.Abs(dir)
	if err != nil || filepath.Dir(abs) != s.tmpRoot {
		return "", false
	}
	rel, err := filepath.Rel(s.libDir, s.tmpRoot)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	// Compared without case: a case-insensitive volume (macOS) would alias
	// "Versions" to "versions".
	top, _, _ := strings.Cut(rel, "/")
	for _, blocked := range []string{"versions", stagingDir, FileName} {
		if strings.EqualFold(top, blocked) {
			return "", false
		}
	}
	return path.Join(rel, filepath.Base(abs)), true
}

func (s *Service) moveToStaging(rel, id string) error {
	root, err := os.OpenRoot(s.libDir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(stagingDir, 0o700); err != nil {
		return err
	}
	return root.Rename(rel, path.Join(stagingDir, id))
}

// removeRel removes rel (a slash path under <data>/library) and everything in
// it, through an os.Root on <data>/library. It is the one deletion of this
// file; every caller passes a path made from a generated id or a folder the
// fetch made.
func (s *Service) removeRel(rel string) {
	root, err := os.OpenRoot(s.libDir)
	if err != nil {
		return
	}
	defer root.Close()
	_ = root.RemoveAll(rel)
}

func (s *Service) result(a Address, c *check) CheckResult {
	r := CheckResult{Check: c.id, Kind: c.kind}
	if c.kind == KindMCP {
		r.URL, r.Host, r.Name = c.url, c.host, c.name
		if c.auth == AuthBearer {
			r.Auth, r.Tokens = AuthBearer, TokenCandidates(s.liveTokens(), c.host)
		}
		return r
	}
	r.Commit, r.Tag = c.commit, c.tag
	if c.follows.Kind != "" {
		f := c.follows
		r.Follows = &f
	}
	if c.from != nil {
		r.Source, r.Path, r.Secrets = SourceHost, c.from.path, slices.Clone(c.from.secrets)
		r.Where = HostWhere + " · " + c.from.path + " · " + c.commit[:min(len(c.commit), 7)]
		r.Commit = c.commit
	}
	folder := a.Path
	switch {
	case c.plugin != nil && c.plugin.path != "":
		folder = c.plugin.path
	case folder == "" && len(c.skills) == 1:
		folder = c.skills[0].path
	}
	if c.from == nil {
		parts := []string{strings.TrimPrefix(c.repo, "https://")}
		if folder != "" {
			parts = append(parts, folder)
		}
		if len(c.commit) >= 7 {
			parts = append(parts, c.commit[:7])
		}
		r.Where = strings.Join(parts, " · ")
	}
	if c.plugin != nil {
		r.Plugin = s.pluginView(c.plugin)
		return r
	}
	r.Skills = []CheckSkill{}
	for _, sk := range c.skills {
		cs := CheckSkill{Name: sk.name, Path: sk.path, Files: len(sk.inv.Files), Lines: sk.inv.Lines,
			Instructions: []string{}, Scripts: slices.Clone(sk.inv.Scripts), Extra: slices.Clone(sk.inv.Extra)}
		for _, f := range sk.inv.Files {
			if strings.EqualFold(path.Ext(f.Path), ".md") {
				cs.Instructions = append(cs.Instructions, f.Path)
			}
		}
		_, cs.Taken = s.st.Get(KindSkill, sk.name)
		r.Skills = append(r.Skills, cs)
	}
	return r
}

// MCPNameFromHost is the name an MCP server is offered under: the host
// lowercased, a first label of mcp, api or www dropped, the next label taken,
// every character outside [a-z0-9_-] replaced by "-", at most 63 characters
// (mcp.example-kb.com gives example-kb). It is "" when the result is not a
// valid name.
func MCPNameFromHost(host string) string {
	labels := strings.Split(strings.ToLower(host), ".")
	if len(labels) > 1 {
		switch labels[0] {
		case "mcp", "api", "www":
			labels = labels[1:]
		}
	}
	name := nameCharsRE.ReplaceAllString(labels[0], "-")
	if len(name) > 63 {
		name = name[:63]
	}
	if !ValidName(name) {
		return ""
	}
	return name
}

var nameCharsRE = regexp.MustCompile(`[^a-z0-9_-]`)

func refuseReserved(name string) *Refusal {
	return &Refusal{Code: "name_reserved", Text: fmt.Sprintf(NameReservedFormat, name)}
}

func refuseTaken(name string) *Refusal {
	return &Refusal{Code: "name_taken", Text: fmt.Sprintf(NameTakenFormat, name)}
}

func refuseBadPick(code, text string) *Refusal { return &Refusal{Code: code, Text: text} }

func refuseTooMany(k Kind) *Refusal {
	word := "skills"
	switch k {
	case KindMCP:
		word = "MCP servers"
	case KindPlugin:
		word = "plugins"
	case KindApp:
		word = "apps"
	case KindTool:
		word = "tools"
	case KindFolder:
		word = "folders"
	case KindSkill:
	}
	return &Refusal{Code: "too_many", Text: fmt.Sprintf(TooManyFormat, maxPerKind(k), word)}
}

// storeErr turns a store refusal into the refusal the API sends.
func storeErr(kind Kind, name string, err error) error {
	switch {
	case errors.Is(err, ErrReserved):
		return refuseReserved(name)
	case errors.Is(err, ErrNameTaken):
		return refuseTaken(name)
	case errors.Is(err, ErrTooMany):
		return refuseTooMany(kind)
	}
	return err
}

// Add adds what the user ticked from a check and deletes the check. Every
// skill pick becomes an entry (the staged files move into the store), an MCP
// pick one entry named p.Name. For an MCP check that asks for a token (Auth
// "bearer"), p.Token names the token entry to send: the server is asked once
// with it before the entry is stored (token_choice, store_locked,
// token_refused, token_check_failed, busy). A refusal is a *Refusal
// (name_reserved, name_taken, too_many, bad_name, no_skill and those); a check
// that is gone is ErrCheckExpired. When a refusal comes before anything was
// added, the check stays so the user can choose again. ctx bounds the verify. A
// folder is checked again before it is added (addFolder).
func (s *Service) Add(ctx context.Context, checkID string, p AddPick, actor string) ([]Entry, error) {
	s.mu.Lock()
	c, ok := s.checks[checkID]
	if !ok {
		s.mu.Unlock()
		return nil, ErrCheckExpired
	}
	if s.expiredLocked(c) {
		s.dropLocked(c)
		s.mu.Unlock()
		return nil, ErrCheckExpired
	}
	if c.tool != nil {
		s.mu.Unlock()
		return s.addTool(ctx, checkID, p, actor)
	}
	if c.kind == KindMCP && c.auth == AuthBearer {
		// The server is asked without s.mu held; addBearer works on a copy and
		// finds the check again by id.
		cp := *c
		s.mu.Unlock()
		return s.addBearer(ctx, &cp, p, actor)
	}
	if c.kind == KindFolder {
		cp := *c
		s.mu.Unlock()
		return s.addFolder(ctx, &cp, p, actor)
	}
	defer s.mu.Unlock()
	switch c.kind {
	case KindMCP:
		return s.addMCP(c, p, actor)
	case KindPlugin:
		return s.addPlugin(c, p, actor)
	case KindApp, KindTool:
		// No check is staged for an app, and a tool's has left above; refuse
		// rather than add skills.
		return nil, errNotFound()
	}
	return s.addSkills(c, p, actor)
}

// mcpNameErr is the refusal for a name an MCP entry cannot take, or nil.
func (s *Service) mcpNameErr(name string) error {
	if !ValidName(name) {
		return refuseBadPick("bad_name", BadNameText)
	}
	if slices.Contains(s.st.Reserved(), name) {
		return refuseReserved(name)
	}
	if _, ok := s.st.Get(KindMCP, name); ok {
		return refuseTaken(name)
	}
	return nil
}

func (s *Service) addMCP(c *check, p AddPick, actor string) ([]Entry, error) {
	if err := s.mcpNameErr(p.Name); err != nil {
		return nil, err
	}
	e := Entry{Name: p.Name, Kind: KindMCP, Origin: OriginAdded, FromHost: c.from != nil,
		Source: Source{Type: "url", URL: c.url}, Needs: Needs{Hosts: []string{c.host}}}
	if err := s.st.Add(e, "", actor); err != nil {
		return nil, storeErr(KindMCP, p.Name, err)
	}
	delete(s.checks, c.id)
	added, _ := s.st.Get(KindMCP, p.Name)
	return []Entry{added}, nil
}

func (s *Service) addSkills(c *check, p AddPick, actor string) ([]Entry, error) {
	var picks []*stagedSkill
	for _, n := range p.Skills {
		i := slices.IndexFunc(c.skills, func(sk stagedSkill) bool { return sk.name == n })
		if i < 0 {
			return nil, refuseBadPick("no_skill", NotInCheckText)
		}
		if !slices.Contains(picks, &c.skills[i]) {
			picks = append(picks, &c.skills[i])
		}
	}
	if len(picks) == 0 {
		return nil, refuseBadPick("no_skill", NothingPickedText)
	}
	have := 0
	for _, e := range s.st.List() {
		if e.Kind == KindSkill && e.Origin == OriginAdded {
			have++
		}
	}
	for _, sk := range picks {
		if _, ok := s.st.Get(KindSkill, sk.name); ok {
			return nil, refuseTaken(sk.name)
		}
	}
	if have+len(picks) > maxPerKind(KindSkill) {
		return nil, refuseTooMany(KindSkill)
	}
	// What moves into the store is what the user was shown: a staged folder
	// whose listing changed since the check is refused.
	for _, sk := range picks {
		inv, err := BuildInventory(filepath.Join(s.libDir, stagingDir, c.id, sk.name))
		if err != nil || !reflect.DeepEqual(inv, sk.inv) {
			s.dropLocked(c)
			return nil, ErrCheckExpired
		}
	}
	var added []Entry
	for _, sk := range picks {
		e := Entry{Name: sk.name, Kind: KindSkill, Origin: OriginAdded,
			Source:  Source{Type: "git", Repo: c.repo, Path: sk.path},
			Version: Version{Commit: c.commit, Tag: c.tag, Inventory: &sk.inv}}
		if c.follows.Kind != "" {
			f := c.follows
			e.Source.Follows = &f
		}
		if c.from != nil {
			// A copy from this machine: pinned by what was inventoried, which
			// the re-inventory above found unchanged.
			e.Source = Source{Type: SourceHost, Path: sk.path}
			e.Version = Version{Commit: HostDigest(sk.inv), Inventory: &sk.inv}
		}
		err := s.st.Add(e, filepath.Join(s.libDir, stagingDir, c.id, sk.name), actor)
		if err != nil {
			if len(added) > 0 {
				// Some are in the store and their staged folders are gone:
				// the check cannot be used again.
				s.dropLocked(c)
			}
			return added, storeErr(KindSkill, sk.name, err)
		}
		got, _ := s.st.Get(KindSkill, sk.name)
		added = append(added, got)
	}
	s.dropLocked(c)
	return added, nil
}

// StagedFile is a file of a staged check, for viewing: rel is
// "<skill name>/<path within the skill>". At most 256 KiB; the path must be a
// regular file reached without a link, "..", or an absolute path. For a folder
// check rel is the text of a file it listed, and ctx bounds the read
// (folderFile).
func (s *Service) StagedFile(ctx context.Context, checkID, rel string) ([]byte, error) {
	s.mu.Lock()
	c, ok := s.checks[checkID]
	var live bool
	if ok {
		if s.expiredLocked(c) {
			s.dropLocked(c)
		} else {
			live = true
		}
	}
	s.mu.Unlock()
	if live && c.folder != nil {
		return s.folderFile(ctx, c.folder, rel)
	}
	if err := validRel(rel); err != nil {
		return nil, err
	}
	if !live {
		return nil, ErrCheckExpired
	}
	skill, _, _ := strings.Cut(rel, "/")
	if !slices.ContainsFunc(c.skills, func(sk stagedSkill) bool { return sk.name == skill }) &&
		(c.plugin == nil || c.plugin.name != skill) {
		return nil, ErrNotFound
	}
	return readUnder(s.libDir, path.Join(stagingDir, c.id), rel)
}

// File is a file of an added skill or plugin, for viewing: rel is the path
// within its folder. Same limits as StagedFile.
func (s *Service) File(k Kind, name, rel string) ([]byte, error) {
	if err := validRel(rel); err != nil {
		return nil, err
	}
	if k != KindSkill && k != KindPlugin {
		return nil, fmt.Errorf("%w: a %s has no files", ErrNotFound, k)
	}
	e, ok := s.st.Get(k, name)
	if !ok || e.Origin != OriginAdded {
		return nil, fmt.Errorf("%w: %s %s", ErrNotFound, k, name)
	}
	dir, err := s.st.VersionDir(k, name, e.Version.Commit)
	if err != nil {
		return nil, err
	}
	return readUnder(dir, "", rel)
}

// FileAt is a file of one stored version of an added skill or plugin, for viewing: the
// current version, the kept previous one or the ready one (the update on
// offer); any other commit is ErrNotFound. rel is as for File.
func (s *Service) FileAt(k Kind, name, commit, rel string) ([]byte, error) {
	if err := validRel(rel); err != nil {
		return nil, err
	}
	if !hasVersions(k) {
		return nil, fmt.Errorf("%w: a %s has no files", ErrNotFound, k)
	}
	e, ok := s.st.Get(k, name)
	if !ok || e.Origin != OriginAdded {
		return nil, fmt.Errorf("%w: %s %s", ErrNotFound, k, name)
	}
	kept := commit == e.Version.Commit ||
		(e.Previous != nil && commit == e.Previous.Commit) ||
		(e.Update != nil && e.Update.Ready != nil && commit == e.Update.Ready.Commit)
	if commit == "" || !kept {
		return nil, fmt.Errorf("%w: %s %s has no such version", ErrNotFound, k, name)
	}
	dir, err := s.st.VersionDir(k, name, commit)
	if err != nil {
		return nil, err
	}
	return readUnder(dir, "", rel)
}

// validRel refuses a path that is empty, absolute, holds an empty, "." or ".."
// component, a backslash or a NUL.
func validRel(rel string) error {
	if rel == "" || len(rel) > 1024 || strings.ContainsAny(rel, "\\\x00") {
		return ErrBadPath
	}
	for _, part := range strings.Split(rel, "/") {
		if part == "" || part == "." || part == ".." {
			return ErrBadPath
		}
	}
	return nil
}

// readUnder reads the regular file rel below base/sub, through an os.Root on
// it. Every component is checked with Lstat to be a real folder (and the last
// a regular file) before the file is opened without following a link, and the
// opened file is checked to be regular again.
func readUnder(base, sub, rel string) ([]byte, error) {
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if sub != "" {
		sr, err := root.OpenRoot(sub)
		if err != nil {
			return nil, notFound(err)
		}
		defer sr.Close()
		root = sr
	}
	parts := strings.Split(rel, "/")
	cur := ""
	for i, part := range parts {
		cur = path.Join(cur, part)
		st, err := root.Lstat(cur)
		if err != nil {
			return nil, notFound(err)
		}
		last := i == len(parts)-1
		switch {
		case st.Mode()&fs.ModeSymlink != 0:
			return nil, ErrBadPath
		case !last && !st.IsDir():
			return nil, ErrBadPath
		case last && !st.Mode().IsRegular():
			return nil, ErrBadPath
		}
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, notFound(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, ErrBadPath
	}
	return readView(f)
}

// readView reads a file for viewing: MaxViewBytes at most.
func readView(f io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(f, MaxViewBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxViewBytes {
		return nil, ErrFileTooLarge
	}
	return b, nil
}

func notFound(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// Sweep removes the checks older than 15 minutes with their staged files, and
// any staging folder no live check owns that is older than that (left by a
// run that ended before its checks did).
func (s *Service) Sweep() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for _, c := range s.checks {
		if s.expiredLocked(c) {
			s.dropLocked(c)
		}
	}
	root, err := os.OpenRoot(s.libDir)
	if err != nil {
		return
	}
	d, err := root.Open(stagingDir)
	if err != nil {
		root.Close()
		return
	}
	ents, _ := d.ReadDir(-1)
	d.Close()
	root.Close()
	for _, ent := range ents {
		if _, live := s.checks[ent.Name()]; live {
			continue
		}
		info, err := ent.Info()
		if err != nil || now.Sub(info.ModTime()) > checkTTL {
			s.removeRel(path.Join(stagingDir, ent.Name()))
		}
	}
}
