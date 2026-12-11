// Package library is the CuliBox Library: the host's list of MCP servers and
// skills a project can turn on. It is host-side only. Nothing in this package
// is ever mounted writable into a box; a box sees Library content read-only.
package library

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"time"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/hostmatch"
)

// Kind is what an entry is. Later slices add "plugin" and "tool".
type Kind string

const (
	KindMCP   Kind = "mcp"
	KindSkill Kind = "skill"
)

// Known reports whether k is a kind this build handles.
func (k Kind) Known() bool { return k == KindMCP || k == KindSkill }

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
}

// Source says where an entry's content comes from. Type is "image" (inside
// the box image), "git" or "url".
type Source struct {
	Type    string   `json:"type"`
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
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

// Version pins what was fetched.
type Version struct {
	Label     string     `json:"label,omitempty"`
	Commit    string     `json:"commit,omitempty"`
	Tag       string     `json:"tag,omitempty"`
	Inventory *Inventory `json:"inventory,omitempty"`
}

// Inventory lists a skill's files, sorted by path, so two versions compare
// field by field.
type Inventory struct {
	Files   []FileRec `json:"files"`
	Scripts []string  `json:"scripts"`
	Extra   []string  `json:"extra"`
	Lines   int       `json:"lines"`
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

// Update is the update bookkeeping of slice 1c (unused in 1a).
type Update struct {
	Candidate     string    `json:"candidate,omitempty"`
	CandidateTag  string    `json:"candidate_tag,omitempty"`
	FirstSeen     time.Time `json:"first_seen,omitzero"`
	SourceChanged bool      `json:"source_changed,omitempty"`
	CheckedAt     time.Time `json:"checked_at,omitzero"`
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
		if e.Source.Type != "git" && e.Source.Type != "image" {
			return fmt.Errorf("library: a skill cannot have a %q source", e.Source.Type)
		}
	case KindMCP:
		if e.Source.Type != "image" && e.Source.Type != "url" {
			return fmt.Errorf("library: an mcp entry cannot have a %q source", e.Source.Type)
		}
	}
	switch e.Source.Type {
	case "url":
		u, err := url.Parse(e.Source.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return errors.New("library: a url source must be an https:// address with no user name or password")
		}
	case "git":
		if !commitRE.MatchString(e.Version.Commit) {
			return errors.New("library: a git source needs a full 40- or 64-hex commit")
		}
	}
	return e.validateAuth()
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
