// Package library is the CuliBox Library: the host's list of MCP servers and
// skills a project can turn on. It is host-side only. Nothing in this package
// is ever mounted writable into a box; a box sees Library content read-only.
package library

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/hostmatch"
)

// Kind is what an entry is.
type Kind string

const (
	KindMCP   Kind = "mcp"
	KindSkill Kind = "skill"
	// KindPlugin is a plugin: a folder of skills, commands, agents, hooks and
	// servers, stored like a skill version.
	KindPlugin Kind = "plugin"
	// KindApp is an app of the catalog shipped inside CuliBox. It is listed
	// read-only, is never added, removed or picked as a Library entry (a project
	// turns an app on from its Apps block), and is never composed into a session.
	KindApp Kind = "app"
	// KindFolder is a folder of the user's own programs on this machine. Only
	// its path is kept: a box reads the folder itself, read-only and live.
	KindFolder Kind = "folder"
	// KindTool is a program that is not in the box image: CuliBox installs the
	// exact version the entry pins and a box reads it, read-only.
	KindTool Kind = "tool"
)

// Kinds is every kind this build handles. internal/config keeps its own list of
// the kinds a project may pick (config.LibraryPickKinds) and TestKindListsAgree
// pins the two together: every kind here is one of those or is KindApp.
func Kinds() []Kind { return []Kind{KindMCP, KindSkill, KindPlugin, KindApp, KindFolder, KindTool} }

// Known reports whether k is a kind this build handles.
func (k Kind) Known() bool { return slices.Contains(Kinds(), k) }

const (
	// OriginShipped marks an entry compiled into CuliBox.
	OriginShipped = "shipped"
	// OriginAdded marks an entry the user added.
	OriginAdded = "added"
)

// NamePattern is the rule for an entry name.
const NamePattern = "^[a-z0-9][a-z0-9_-]{0,62}$"

var (
	nameRE   = regexp.MustCompile(NamePattern)
	commitRE = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// ValidName reports whether s is an acceptable entry name.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// Entry is one Library entry, shipped or added.
type Entry struct {
	Name        string   `json:"name"`
	Kind        Kind     `json:"kind"`
	Origin      string   `json:"origin"`
	Description string   `json:"description,omitempty"`
	Source      Source   `json:"source"`
	Version     Version  `json:"version,omitzero"`
	Previous    *Version `json:"previous,omitempty"`
	Needs       Needs    `json:"needs,omitzero"`
	EveryBox    bool     `json:"every_box,omitempty"`
	Added       *Added   `json:"added,omitempty"`
	Update      *Update  `json:"update,omitempty"`
	// Facts is only on a folder entry.
	Facts *FolderFacts `json:"facts,omitempty"`
	// Tool is only on a tool entry, and every tool entry has it.
	Tool *ToolSpec `json:"tool,omitempty"`
	// FromHost is set by the service on an entry made from this machine's
	// setup, for the audit row of its Add only: the store clears it before it
	// keeps the entry and it is never written (an MCP server copied from this
	// machine is an ordinary url entry, ruling R2).
	FromHost bool `json:"-"`
}

// Source says where an entry's content comes from. Type is "image" (inside
// the box image), "git", "url", "host", "builtin" (an app of the catalog
// shipped inside CuliBox; no other kind has it), "folder" (a folder of
// programs on this machine, read live; no other kind has it), "release"
// (the files a tool pins, downloaded from their publisher; no other kind has
// it) or "tool" (an MCP server only: Command is a program of the tool entry
// Tool, run with Args from the version the box mounts).
// "host" is a skill or a plugin copied
// from this machine's own setup (slice 2 Part B): Path is then display text
// only, "~/..." under the user's home, and is never used to read again; the
// copy is pinned by Version.Commit, a content digest (see HostDigest). A host
// url MCP server is an ordinary "url" entry, not "host".
type Source struct {
	Type    string   `json:"type"`
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	Tool    string   `json:"tool,omitempty"`
	Repo    string   `json:"repo,omitempty"`
	Path    string   `json:"path,omitempty"`
	URL     string   `json:"url,omitempty"`
	Follows *Follows `json:"follows,omitempty"`
}

// Follows is the ref an address named: Kind is "tag", "branch" or "ref".
type Follows struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Version pins what was fetched. For a "host" source, Commit is a content
// digest (see HostDigest), Label stays empty, and Seen and Since stay zero:
// the time the copy was made is the entry's Added.At (SeenOf reads it).
type Version struct {
	Label     string     `json:"label,omitempty"`
	Commit    string     `json:"commit,omitempty"`
	Tag       string     `json:"tag,omitempty"`
	Inventory *Inventory `json:"inventory,omitempty"`
	// Seen is when this CuliBox first saw this commit (slice 1c); Since is
	// when it became the current version. A 1a row has neither: SeenOf reads
	// the add time instead.
	Seen  time.Time `json:"seen,omitzero"`
	Since time.Time `json:"since,omitzero"`
}

// Inventory lists a skill's files, sorted by path, so two versions compare
// field by field.
type Inventory struct {
	Files   []FileRec `json:"files"`
	Scripts []string  `json:"scripts"`
	Extra   []string  `json:"extra"`
	Lines   int       `json:"lines"`
	// Plugin is what a plugin entry holds. A skill's inventory has none and
	// marshals as it did in slice 1a.
	Plugin *PluginParts `json:"plugin,omitempty"`
}

// FileRec describes one file of a skill.
type FileRec struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Exec   bool   `json:"exec,omitempty"`
	SHA256 string `json:"sha256"`
	Script bool   `json:"script,omitempty"`
}

// AuthBearer is the one sign-in form a remote MCP entry can use: CuliBox sends
// the token as "Authorization: Bearer <token>" and nothing else.
const AuthBearer = "bearer"

// Needs says what an entry needs from a project to work. Token, with Auth
// "bearer", is the NAME of the Credentials token entry whose value CuliBox
// sends for the entry. It is a name, never a value: the Library holds no secret.
type Needs struct {
	Provider      string   `json:"provider,omitempty"`
	ProviderLabel string   `json:"provider_label,omitempty"`
	Hosts         []string `json:"hosts,omitempty"`
	Auth          string   `json:"auth,omitempty"` // "" or AuthBearer
	Token         string   `json:"token,omitempty"`
	Vars          []VarMap `json:"vars,omitempty"`
	// Recipe says how a token for this entry's provider is made (#448). Only an
	// entry with a Provider has one.
	Recipe *config.TokenRecipe `json:"recipe,omitempty"`
	// LeaveOut says which token kinds of the recipe do not serve this entry,
	// so the entry is left out of a session whose token is of such a kind.
	// Shipped entries only.
	LeaveOut []KindLeaveOut `json:"leave_out,omitempty"`
}

// KindLeaveOut names a recipe kind the entry does not work with, and the one
// line that says why (shown where the entry is left out).
type KindLeaveOut struct {
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
}

// leaveOutReason is the entry's reason for leaving out a token of this kind.
// Only an exact match counts: the empty kind (the recipe's first) and a kind
// the entry does not name are never left out.
func (n Needs) leaveOutReason(kind string) (string, bool) {
	if kind == "" {
		return "", false
	}
	for _, lo := range n.LeaveOut {
		if lo.Kind == kind {
			return lo.Reason, true
		}
	}
	return "", false
}

// VarMap maps an environment variable an MCP server wants to the credential
// fields it can come from.
type VarMap struct {
	Want   string   `json:"want"`
	From   []string `json:"from"`
	HostOf bool     `json:"host_of,omitempty"`
}

// Added records who added an entry and when.
type Added struct {
	At time.Time `json:"at"`
	By string    `json:"by"`
}

// Update is the update bookkeeping of slice 1c. Every field is optional: a
// slice 1a row has none, and no Update means "never checked".
type Update struct {
	Candidate     string    `json:"candidate,omitempty"`
	CandidateTag  string    `json:"candidate_tag,omitempty"`
	FirstSeen     time.Time `json:"first_seen,omitzero"`
	SourceChanged bool      `json:"source_changed,omitempty"`
	CheckedAt     time.Time `json:"checked_at,omitzero"`
	// Slice 1c. Candidate, CandidateTag and FirstSeen above mean "the version
	// chosen to offer": the newest sighting whose wait is over.
	LastReached  time.Time  `json:"last_reached,omitzero"` // the last check that got an answer
	Ready        *Version   `json:"ready,omitempty"`       // the fetched, stored and inventoried candidate
	Review       bool       `json:"review,omitempty"`      // the ready candidate gains power
	Blocked      string     `json:"blocked,omitempty"`     // why a candidate that waited cannot be used
	WentBackFrom string     `json:"went_back_from,omitempty"`
	Sightings    []Sighting `json:"sightings,omitempty"`
	// ReadyHead is, for a branch follower, the branch head at which Ready was
	// proven (offered head in its history, pinned commit in the offered
	// head's). A later check that lists another head withdraws Ready, so the
	// proof is made again. "" for a tag follower.
	ReadyHead string `json:"ready_head,omitempty"`
	// GoneSince is when a check last found the source answering that the
	// repository is not there (ReachGone: 401, 403 or 404) with no answer
	// from it at its address since. One such answer can pass (a rate limit,
	// a repository private for a while), so it only marks the entry; a
	// second at a daily check at least a day later marks the source changed.
	// Any answer at the address clears it. Zero: no such answer pending.
	GoneSince time.Time `json:"gone_since,omitzero"`
}

// Sighting is a newer version this CuliBox has seen at the source and still
// sees there, with its own first-seen time (the wait is counted per version).
type Sighting struct {
	Commit    string    `json:"commit"`
	Tag       string    `json:"tag,omitempty"`
	FirstSeen time.Time `json:"first_seen"`
}

// MaxSightings bounds Update.Sightings. A stored list longer than this is
// damage: the whole Update is dropped and the waits start again.
const MaxSightings = 16

// SeenOf is when this CuliBox first saw v: v.Seen, else the add time when v is
// the entry's current commit (a slice 1a row), else zero.
func (e Entry) SeenOf(v Version) time.Time {
	if !v.Seen.IsZero() {
		return v.Seen
	}
	if e.Added != nil && v.Commit == e.Version.Commit {
		return e.Added.At
	}
	return time.Time{}
}

// Validate checks the entry's shape. It does not check uniqueness or reserved
// names; the store does.
func (e Entry) Validate() error {
	if !e.Kind.Known() {
		return fmt.Errorf("library: unknown kind %q", e.Kind)
	}
	if !ValidName(e.Name) {
		return fmt.Errorf("library: invalid name %q", e.Name)
	}
	if e.Origin != OriginShipped && e.Origin != OriginAdded {
		return fmt.Errorf("library: unknown origin %q", e.Origin)
	}
	switch e.Kind {
	case KindSkill:
		if e.Source.Type != "git" && e.Source.Type != "image" && e.Source.Type != SourceHost {
			return fmt.Errorf("library: a skill cannot have a %q source", e.Source.Type)
		}
	case KindPlugin:
		if e.Source.Type != "git" && e.Source.Type != SourceHost {
			return fmt.Errorf("library: a plugin cannot have a %q source", e.Source.Type)
		}
	case KindMCP:
		if e.Source.Type != "image" && e.Source.Type != "url" && e.Source.Type != SourceTool {
			return fmt.Errorf("library: an mcp entry cannot have a %q source", e.Source.Type)
		}
	case KindFolder:
		if e.Source.Type != SourceFolder {
			return fmt.Errorf("library: a folder entry cannot have a %q source", e.Source.Type)
		}
	case KindTool:
		if e.Source.Type != SourceRelease {
			return fmt.Errorf("library: a tool cannot have a %q source", e.Source.Type)
		}
	case KindApp:
		if e.Source.Type != SourceBuiltin {
			return fmt.Errorf("library: an app cannot have a %q source", e.Source.Type)
		}
		if e.Origin != OriginShipped {
			return errors.New("library: an app is shipped with CuliBox, it is never added")
		}
	}
	switch e.Source.Type {
	case SourceBuiltin:
		// Only an app has this source (the switch on the kind above refuses it
		// for every other kind). It names no address.
		if s := e.Source; s.Repo != "" || s.URL != "" || s.Command != "" || len(s.Args) > 0 || s.Path != "" || s.Follows != nil {
			return errors.New("library: a builtin source has no address")
		}
	case "url":
		u, err := url.Parse(e.Source.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return errors.New("library: a url source must be an https:// address with no user name or password")
		}
	case "git":
		if !commitRE.MatchString(e.Version.Commit) {
			return errors.New("library: a git source needs a full 40- or 64-hex commit")
		}
	case SourceHost:
		if err := e.validateHost(); err != nil {
			return err
		}
	case SourceFolder:
		// Only a folder gets here: every other kind refuses this type above.
		if err := e.validateFolder(); err != nil {
			return err
		}
	case SourceRelease:
		// Only a tool gets here: every other kind refuses this type above.
		if err := e.validateTool(); err != nil {
			return err
		}
	}
	if e.Source.Type == SourceTool {
		// Only an MCP server gets here: every other kind refuses this type above.
		if err := e.validateToolMCP(); err != nil {
			return err
		}
	} else if e.Source.Tool != "" {
		return fmt.Errorf("library: a %q source runs from no tool", e.Source.Type)
	}
	if e.Tool != nil && e.Kind != KindTool {
		return fmt.Errorf("library: a %s has no tool spec", e.Kind)
	}
	if e.Facts != nil && e.Kind != KindFolder {
		return fmt.Errorf("library: a %s has no folder facts", e.Kind)
	}
	if err := e.validateInventory(); err != nil {
		return err
	}
	if err := e.validateAuth(); err != nil {
		return err
	}
	return e.validateRecipe()
}

// SourceHost is the Source.Type of a skill or plugin copied from this machine.
const SourceHost = "host"

// SourceBuiltin is the Source.Type of an app of the catalog shipped inside
// CuliBox: valid for kind app only, and for no other kind.
const SourceBuiltin = "builtin"

// SourceFolder is the Source.Type of a folder of programs: Path is the folder
// itself, absolute. It is not SourceHost, which is a pinned copy.
const SourceFolder = "folder"

// MaxHostPath bounds Source.Path of a host source, in bytes.
const MaxHostPath = 512

var digestRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// HostDigest is the content digest that pins a copy made from this machine:
// the sha256 of the canonical JSON of its inventory, as 64 lower-case hex
// characters. It is Version.Commit of a "host" entry. It is a content digest,
// not a git commit: no repository holds it. The files are sorted by path on a
// copy, so the order the caller lists them in does not matter; the caller's
// inventory is left as it was. Any change to a file's path, size, mode bit or
// hash, or to the plugin parts, changes the digest.
func HostDigest(inv Inventory) string {
	inv.Files = slices.Clone(inv.Files)
	slices.SortFunc(inv.Files, func(a, b FileRec) int { return strings.Compare(a.Path, b.Path) })
	// Marshal of this fixed struct tree cannot fail: it holds no channel, func
	// or cyclic value, and a json.RawMessage in it was valid when it was read.
	b, err := json.Marshal(inv)
	if err != nil {
		panic("library: HostDigest: " + err.Error())
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// validateHost checks a host source: the pin is a 64-hex content digest, Path
// is "~/..." display text, and the fields of the other source types are empty.
func (e Entry) validateHost() error {
	if !digestRE.MatchString(e.Version.Commit) {
		return errors.New("library: a host source needs a 64-hex content digest")
	}
	s := e.Source
	if s.Repo != "" || s.URL != "" || s.Command != "" || len(s.Args) > 0 || s.Follows != nil {
		return errors.New("library: a host source has a path only")
	}
	p := s.Path
	switch {
	case p == "" || len(p) > MaxHostPath || !utf8.ValidString(p):
		return errors.New("library: a host source path is empty, too long or not text")
	case !strings.HasPrefix(p, "~/") || len(p) == 2:
		return errors.New("library: a host source path starts with ~/")
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return errors.New("library: a host source path holds a control character")
		}
	}
	if slices.Contains(strings.Split(p, "/"), "..") {
		return errors.New("library: a host source path has no .. part")
	}
	return nil
}

// validateInventory checks that the inventory holds the plugin parts exactly
// when the entry is a plugin: a plugin's inventory, when set, carries them, and
// a skill's never does.
func (e Entry) validateInventory() error {
	vs := []*Version{&e.Version, e.Previous}
	if e.Update != nil {
		vs = append(vs, e.Update.Ready)
	}
	for _, v := range vs {
		if v == nil || v.Inventory == nil {
			continue
		}
		hasPlugin := v.Inventory.Plugin != nil
		switch {
		case e.Kind == KindPlugin && !hasPlugin:
			return errors.New("library: a plugin's inventory carries its plugin parts")
		case e.Kind != KindPlugin && hasPlugin:
			return fmt.Errorf("library: a %s's inventory cannot carry plugin parts", e.Kind)
		}
	}
	return nil
}

// validateRecipe checks Needs.Recipe: the recipe is valid, the entry is an mcp
// entry that names the provider (the recipe holds neither: one source each),
// and every Needs.Vars row passes tokenProvides on the token the recipe always
// makes, so a token made from the recipe always matches the entry.
func (e Entry) validateRecipe() error {
	r := e.Needs.Recipe
	// Kinds, lookups, prefix warnings, hints and leave-outs steer where a
	// secret goes or what is shown about it, so only an entry compiled into
	// CuliBox may carry them (#460). They live in code, not in library.json, so
	// FormatVersion does not change: a row that has them is reported damaged.
	if e.Origin != OriginShipped && (len(e.Needs.LeaveOut) > 0 || r != nil && r.HasShippedOnly()) {
		return errors.New("library: recipe kinds, lookups, warnings, hints and leave-outs are for a shipped entry only")
	}
	if r == nil {
		if len(e.Needs.LeaveOut) > 0 {
			return errors.New("library: a leave-out needs a token recipe with kinds")
		}
		return nil
	}
	if e.Kind != KindMCP {
		return errors.New("library: a token recipe is only for an mcp entry")
	}
	if e.Needs.Provider == "" || e.Needs.ProviderLabel == "" {
		return errors.New("library: an entry with a token recipe names its provider and its label")
	}
	if err := r.Validate(); err != nil {
		return fmt.Errorf("library: %w", err)
	}
	// The token the recipe always makes: the secret variables, and the config
	// variables of the fields that are always asked for. Each Vars row must
	// pass the very test the matcher runs on a token, so there is one rule.
	made := config.StaticToken{Env: slices.Clone(r.Value.Env), ConfigEnv: map[string]string{}}
	for _, f := range r.Fields {
		if r.AlwaysShown(f.Key) {
			for _, c := range f.Config {
				made.ConfigEnv[c.Env] = ""
			}
		}
	}
	for _, m := range e.Needs.Vars {
		if !tokenProvides(made, []VarMap{m}) {
			if m.Want == "" {
				return fmt.Errorf("library: the token recipe makes none of the variables %v", m.From)
			}
			return fmt.Errorf("library: the token recipe makes none of the variables for %q", m.Want)
		}
	}
	return e.validateLeaveOut()
}

// maxLeaveOutReason bounds a leave-out reason, in bytes.
const maxLeaveOutReason = 200

// validateLeaveOut checks Needs.LeaveOut: each row names a kind of the recipe
// other than its first (the default kind is never left out: an entry that
// serves none of the kinds a user can pick would be a dead row), once, with a
// one-line reason of 1 to maxLeaveOutReason bytes and no control character.
func (e Entry) validateLeaveOut() error {
	for i, lo := range e.Needs.LeaveOut {
		k, ok := e.Needs.Recipe.Kind(lo.Kind)
		if lo.Kind == "" || !ok {
			return fmt.Errorf("library: leave-out %q is not a kind of the recipe", lo.Kind)
		}
		if k.ID == e.Needs.Recipe.Kinds[0].ID {
			return fmt.Errorf("library: the default kind %q is never left out", lo.Kind)
		}
		for _, prev := range e.Needs.LeaveOut[:i] {
			if prev.Kind == lo.Kind {
				return fmt.Errorf("library: kind %q is left out twice", lo.Kind)
			}
		}
		if lo.Reason == "" || len(lo.Reason) > maxLeaveOutReason || !utf8.ValidString(lo.Reason) {
			return fmt.Errorf("library: the leave-out reason for %q is 1 to %d characters of text", lo.Kind, maxLeaveOutReason)
		}
		for _, r := range lo.Reason {
			if r < 0x20 || r == 0x7f {
				return fmt.Errorf("library: the leave-out reason for %q holds a control character", lo.Kind)
			}
		}
	}
	return nil
}

// validateAuth checks Needs.Auth and Needs.Token: a bearer entry is a remote
// MCP server, names one token entry, and needs exactly the one host its address
// is on, so the token can be sent nowhere else.
func (e Entry) validateAuth() error {
	switch e.Needs.Auth {
	case "":
		if e.Needs.Token != "" {
			return errors.New("library: a token needs auth \"bearer\"")
		}
		return nil
	case AuthBearer:
	default:
		return fmt.Errorf("library: auth %q is not supported", e.Needs.Auth)
	}
	if e.Kind != KindMCP {
		return errors.New("library: bearer auth is only for an mcp entry")
	}
	if e.Source.Type != "url" {
		return errors.New("library: bearer auth needs a url source")
	}
	if !config.ValidTokenName(e.Needs.Token) {
		return fmt.Errorf("library: token %q is not a token entry name", e.Needs.Token)
	}
	u, err := url.Parse(e.Source.URL)
	if err != nil {
		// Validate has parsed this url source already, so this does not
		// happen there; it stays so validateAuth alone never reads a nil u.
		return errors.New("library: a url source must be an https:// address")
	}
	host, ok := hostmatch.Normalize(u.Hostname())
	if !ok || len(e.Needs.Hosts) != 1 || e.Needs.Hosts[0] != host {
		return errors.New("library: a bearer entry needs exactly one host, the host of its address")
	}
	if e.Needs.Provider != "" {
		return errors.New("library: a bearer entry cannot name a provider")
	}
	return nil
}
