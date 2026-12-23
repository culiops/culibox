package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/box"
)

// LibraryNamePattern is the rule for a Library entry name. internal/library
// owns the rule (library.NamePattern) but config sits below it in the import
// graph and cannot import it, so the pattern is repeated here and
// TestNamePatternsAgree in internal/library pins the two together.
const LibraryNamePattern = "^[a-z0-9][a-z0-9_-]{0,62}$"

// MaxLibraryPicks caps how many Library entries one profile may turn on.
const MaxLibraryPicks = 64

// Library entry kinds a pick may name.
const (
	LibraryKindMCP    = "mcp"
	LibraryKindSkill  = "skill"
	LibraryKindPlugin = "plugin"
	// LibraryKindApp names an app of the catalog. It is a Library kind but never
	// a pick: a project turns an app on from its Apps block.
	LibraryKindApp = "app"
	// LibraryKindFolder names a folder of the user's own programs.
	LibraryKindFolder = "folder"
	// LibraryKindTool names a program CuliBox installs into its own store.
	LibraryKindTool = "tool"
)

// LibraryPickKinds is the kinds a pick may name. internal/library keeps the
// list of every Library kind; TestKindListsAgree there pins the two together:
// each Library kind is one of these or is LibraryKindApp.
var LibraryPickKinds = []string{LibraryKindMCP, LibraryKindSkill, LibraryKindPlugin, LibraryKindFolder, LibraryKindTool}

// MaxLibraryFolders caps how many folders of programs one profile may turn on:
// each is one more bind mount and one more entry on the box's PATH.
const MaxLibraryFolders = 8

// libraryFoldersText is the refusal of more than MaxLibraryFolders.
var libraryFoldersText = fmt.Sprintf("A project can turn on at most %d %ss.", MaxLibraryFolders, box.ToolFolderKind)

// LibraryAppPickText is the words of the refusal of a pick of kind app.
const LibraryAppPickText = "apps are turned on from the project's Apps block"

var libraryNameRe = regexp.MustCompile(LibraryNamePattern)

// MaxPickTokens caps how many token entries one Library pick may name.
const MaxPickTokens = 8

// LibraryPick is one Library entry a profile turns on. Tokens, only for an MCP
// server, names the static_tokens entries the entry uses, one server each, when
// the profile binds more than one token of its provider; empty = CuliBox
// decides, or leaves the entry out with a reason. The pick carries no secret
// and no agent name. A config written before several tokens were possible has
// "token": "<name>"; it reads as one name in Tokens and is written back as
// "tokens".
type LibraryPick struct {
	Kind   string   `json:"kind"`
	Name   string   `json:"name"`
	Tokens []string `json:"tokens,omitempty"`
}

// libraryPickWire is LibraryPick as it appears in JSON, with the old key too.
type libraryPickWire struct {
	Kind   string   `json:"kind"`
	Name   string   `json:"name"`
	Token  string   `json:"token,omitempty"`
	Tokens []string `json:"tokens,omitempty"`
}

// UnmarshalJSON reads "tokens", or the old single "token" as a list of one.
// Both keys in one pick is refused: neither is the user's choice.
func (p *LibraryPick) UnmarshalJSON(b []byte) error {
	var w libraryPickWire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	if w.Token != "" && len(w.Tokens) > 0 {
		return fmt.Errorf("library pick %s/%s has both token and tokens: use tokens", w.Kind, w.Name)
	}
	p.Kind, p.Name, p.Tokens = w.Kind, w.Name, w.Tokens
	if w.Token != "" {
		p.Tokens = []string{w.Token}
	}
	return nil
}

// LibraryGrant is the spawn-time snapshot of one loaded Library server that
// CuliBox reaches with a token (a bearer entry). Sessions, the sidecar and the
// broker carry it. Name is the server's name in the agent's MCP list; Entry is
// the Library entry it came from ("" in a grant written before an entry could
// have several servers: Name is then the entry). Token is the NAME of the token
// entry, never a value; Chosen is true when the project chose that token
// rather than CuliBox taking the only candidate. The grant names no agent.
type LibraryGrant struct {
	Name   string    `json:"name"`
	Entry  string    `json:"entry,omitempty"`
	URL    string    `json:"url"`
	Host   string    `json:"host"`
	Token  string    `json:"token"`
	Chosen bool      `json:"chosen,omitempty"`
	Added  time.Time `json:"added"`
}

// validateLibrary checks a profile's library list on its own: boxed only (the
// same rule validateTokens applies), a bounded count, a known kind, a
// well-formed and unique name, and a token only on an MCP server. Whether the
// entries exist is CheckLibrary's question.
func validateLibrary(a AgentConfig) error {
	if len(a.Library) == 0 {
		return nil
	}
	if a.Runtime != RuntimeBox {
		return WithField("library", errors.New("library requires runtime: box (set it explicitly)"))
	}
	if len(a.Library) > MaxLibraryPicks {
		return WithField("library", fmt.Errorf("library: at most %d entries, got %d", MaxLibraryPicks, len(a.Library)))
	}
	type key struct{ kind, name string }
	seen := make(map[key]bool, len(a.Library))
	folders := 0
	for i, p := range a.Library {
		field := fmt.Sprintf("library[%d]", i)
		switch {
		case p.Kind == LibraryKindApp:
			return WithField(field, fmt.Errorf("library[%d] %s/%s: %s", i, p.Kind, p.Name, LibraryAppPickText))
		case !slices.Contains(LibraryPickKinds, p.Kind):
			return WithField(field, fmt.Errorf("library[%d] has kind %q (want %s)", i, p.Kind, strings.Join(LibraryPickKinds, "|")))
		}
		if !libraryNameRe.MatchString(p.Name) {
			return WithField(field, fmt.Errorf("library[%d] name %q is not an entry name", i, p.Name))
		}
		k := key{p.Kind, p.Name}
		if seen[k] {
			return WithField(field, fmt.Errorf("library[%d] %s/%s is listed twice", i, p.Kind, p.Name))
		}
		seen[k] = true
		if p.Kind == LibraryKindFolder {
			if folders++; folders > MaxLibraryFolders {
				return WithField("library", errors.New(libraryFoldersText))
			}
		}
		if len(p.Tokens) > 0 {
			if p.Kind != LibraryKindMCP {
				return WithField(field, fmt.Errorf("library[%d] %s/%s: a token applies only to an mcp entry", i, p.Kind, p.Name))
			}
			if len(p.Tokens) > MaxPickTokens {
				return WithField(field, fmt.Errorf("library[%d] %s/%s: at most %d tokens, got %d", i, p.Kind, p.Name, MaxPickTokens, len(p.Tokens)))
			}
			for j, t := range p.Tokens {
				if !tokenNameRe.MatchString(t) {
					return WithField(field, fmt.Errorf("library[%d] token %q is not a token entry name", i, t))
				}
				if slices.Contains(p.Tokens[:j], t) {
					return WithField(field, fmt.Errorf("library[%d] token %q is listed twice", i, t))
				}
			}
		}
	}
	return nil
}

// CheckLibrary refuses a save that adds an entry the Library does not hold.
// known reports whether the Library has an entry of that kind and name. prev
// is the project's picks as stored now (nil for a new project): a pick of the
// same kind and name passes even when known cannot confirm it, so a Library
// that is newer, damaged or has left the entry out does not block a save that
// changes something else. A session start still leaves such a pick out.
// The refusal is an UndefinedRefError (Kind RefLibrary, Name "kind/name").
func CheckLibrary(a AgentConfig, prev []LibraryPick, known func(kind, name string) bool) error {
	for i, p := range a.Library {
		if known(p.Kind, p.Name) || slices.ContainsFunc(prev, func(q LibraryPick) bool { return q.Kind == p.Kind && q.Name == p.Name }) {
			continue
		}
		return WithField(fmt.Sprintf("library[%d]", i),
			undefinedRef(RefLibrary, p.Kind+"/"+p.Name, "library[%d] %s/%s is not in the library", i, p.Kind, p.Name))
	}
	return nil
}
