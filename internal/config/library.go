package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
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
	LibraryKindMCP   = "mcp"
	LibraryKindSkill = "skill"
)

var libraryNameRe = regexp.MustCompile(LibraryNamePattern)

// LibraryPick is one Library entry a profile turns on. Token, only for an MCP
// server, names the static_tokens entry the server uses when the profile binds
// more than one token of its provider; empty = CuliBox decides, or leaves the
// entry out with a reason. The pick carries no secret and no agent name.
type LibraryPick struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Token string `json:"token,omitempty"`
}

// LibraryGrant is the spawn-time snapshot of one loaded Library entry that
// CuliBox reaches with a token (a bearer entry). Sessions, the sidecar and the
// broker carry it. Token is the NAME of the token entry, never a value, and the
// grant names no agent.
type LibraryGrant struct {
	Name  string    `json:"name"`
	URL   string    `json:"url"`
	Host  string    `json:"host"`
	Token string    `json:"token"`
	Added time.Time `json:"added"`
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
	for i, p := range a.Library {
		field := fmt.Sprintf("library[%d]", i)
		if p.Kind != LibraryKindMCP && p.Kind != LibraryKindSkill {
			return WithField(field, fmt.Errorf("library[%d] has kind %q (want mcp|skill)", i, p.Kind))
		}
		if !libraryNameRe.MatchString(p.Name) {
			return WithField(field, fmt.Errorf("library[%d] name %q is not an entry name", i, p.Name))
		}
		k := key{p.Kind, p.Name}
		if seen[k] {
			return WithField(field, fmt.Errorf("library[%d] %s/%s is listed twice", i, p.Kind, p.Name))
		}
		seen[k] = true
		if p.Token != "" {
			if p.Kind != LibraryKindMCP {
				return WithField(field, fmt.Errorf("library[%d] %s/%s: a token applies only to an mcp entry", i, p.Kind, p.Name))
			}
			if !tokenNameRe.MatchString(p.Token) {
				return WithField(field, fmt.Errorf("library[%d] token %q is not a token entry name", i, p.Token))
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
