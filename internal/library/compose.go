package library

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
)

// The words of a Library drop. The drop line reads "<name> - <reason>". Each is
// one constant so the founder can change it in one place ([Q3], [Q7], [Q8]).
const (
	// ReasonNotInLibrary is a pick the Library has no entry for [Q8].
	ReasonNotInLibrary = "is not in the library"
	// ReasonHostSkill is a Library skill whose name the host's own setup carries [Q7].
	ReasonHostSkill = "your own Claude setup has a skill with this name"
	// ReasonTokenChoiceFmt names the provider's label [Q3].
	ReasonTokenChoiceFmt = "choose which %s token it uses"
)

// SkillCopy is one skill the session gets: its name, the read-only folder of
// the stored version, and that version's inventory, which the copy into the
// session's folder is checked against file by file (Sessions.Write).
type SkillCopy struct {
	Name, Dir string
	Inventory *Inventory
}

// SessionSet is what a project's Library picks give one session.
type SessionSet struct {
	MCP    []bundle.LibServer
	Skills []SkillCopy
	Drops  []bundle.Drop
}

// Empty reports that the picks gave nothing and left nothing out, so a session
// has no Library part at all.
func (s SessionSet) Empty() bool {
	return len(s.MCP) == 0 && len(s.Skills) == 0 && len(s.Drops) == 0
}

// HostSkillClash is the drop for a Library skill whose name the host bundle
// also carries (an account that inherits personal config): the host copy wins,
// because the agent lists both and which one a name picks is not known.
func HostSkillClash(name string) bundle.Drop {
	return bundle.Drop{Kind: string(KindSkill), Name: name, Code: bundle.CodeHostSkill, Reason: ReasonHostSkill}
}

// varNameRe is what a name in a shipped mapping must match to enter the launch
// script. The table is compiled in, but the script is shell, so it is checked.
var varNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Resolve turns a project's picks into what a session gets. entries is the whole
// Library; bound is the project's own tokens, the only candidates for an entry's
// credential: a pick that names an unbound token is left out, and CuliBox never
// picks one silently. launcher is the command a stdio server runs through (it
// fetches the token's value and runs the server). The result holds no value:
// a server is the launcher, a token name and a command.
//
// A pick the Library lacks, a missing token, an ambiguous token, a version that
// is gone: each is one coded drop, in pick order. A shipped entry that lives in
// the image and has no command (playwright) adds no server: the image declares it.
func Resolve(entries []Entry, picks []config.LibraryPick, bound []config.StaticToken, versionDir func(Kind, string, string) (string, error), launcher string) SessionSet {
	var set SessionSet
	for _, p := range picks {
		kind := Kind(p.Kind)
		i := slices.IndexFunc(entries, func(e Entry) bool { return e.Kind == kind && e.Name == p.Name })
		if i < 0 {
			set.Drops = append(set.Drops, bundle.Drop{Kind: p.Kind, Name: p.Name, Code: bundle.CodeNotInLibrary, Reason: ReasonNotInLibrary})
			continue
		}
		e := entries[i]
		if kind == KindSkill {
			set.resolveSkill(e, versionDir)
		} else {
			set.resolveMCP(e, p, bound, launcher)
		}
	}
	return set
}

func (s *SessionSet) resolveSkill(e Entry, versionDir func(Kind, string, string) (string, error)) {
	if versionDir != nil {
		if dir, err := versionDir(KindSkill, e.Name, e.Version.Commit); err == nil {
			s.Skills = append(s.Skills, SkillCopy{Name: e.Name, Dir: dir, Inventory: e.Version.Inventory})
			return
		}
	}
	s.Drops = append(s.Drops, NotInBox(KindSkill, e.Name))
}

// NotInBox is the drop for an entry a session cannot get in its box: the
// image lacks the program, the skill's copy is gone or fails its check, or the
// box cannot show the session's Library folder.
func NotInBox(k Kind, name string) bundle.Drop {
	return bundle.Drop{Kind: string(k), Name: name, Code: bundle.CodeImage, Reason: bundle.ReasonNotInBox}
}

func (s *SessionSet) resolveMCP(e Entry, p config.LibraryPick, bound []config.StaticToken, launcher string) {
	if e.Source.Type == "url" {
		s.MCP = append(s.MCP, bundle.LibServer{Name: e.Name, Entry: e.Name,
			Server: map[string]any{"type": "http", "url": e.Source.URL}})
		return
	}
	if e.Source.Command == "" {
		return // lives in the image and is declared there (playwright)
	}
	if e.Needs.Provider == "" {
		// A stdio server with no credential has no token to start through; the
		// table holds none, and a launch without a token is not built here.
		s.Drops = append(s.Drops, NotInBox(KindMCP, e.Name))
		return
	}
	label := e.Needs.ProviderLabel
	if label == "" {
		label = e.Needs.Provider
	}
	var candidates []string
	byName := map[string]config.StaticToken{}
	for _, t := range bound {
		if t.Provider == e.Needs.Provider && !slices.Contains(candidates, t.Name) {
			candidates = append(candidates, t.Name)
			byName[t.Name] = t
		}
	}
	choose := bundle.Drop{Kind: string(KindMCP), Name: e.Name, Code: bundle.CodeTokenChoice,
		Provider: label, Reason: fmt.Sprintf(ReasonTokenChoiceFmt, label)}
	var token string
	switch {
	case p.Token != "":
		if !slices.Contains(candidates, p.Token) {
			// A saved choice that no longer matches: with a token of the provider
			// bound the user must choose again; CuliBox never picks one for them.
			if len(candidates) > 0 {
				s.Drops = append(s.Drops, choose)
			} else {
				s.Drops = append(s.Drops, credentialDrop(e.Name, label))
			}
			return
		}
		token = p.Token
	case len(candidates) == 1:
		token = candidates[0]
	case len(candidates) == 0:
		s.Drops = append(s.Drops, credentialDrop(e.Name, label))
		return
	default:
		s.Drops = append(s.Drops, choose)
		return
	}
	if !tokenProvides(byName[token], e.Needs.Vars) {
		// The token has none of the variables the server reads for some name:
		// starting it would hand the server an empty value.
		s.Drops = append(s.Drops, credentialDrop(e.Name, label))
		return
	}
	args, ok := launchArgs(e, token)
	if !ok {
		s.Drops = append(s.Drops, NotInBox(KindMCP, e.Name))
		return
	}
	s.MCP = append(s.MCP, bundle.LibServer{Name: e.Name, Entry: e.Name, Probe: e.Source.Command,
		Server: map[string]any{"type": "stdio", "command": launcher, "args": args}})
}

// tokenProvides reports whether, for every mapping, the token declares at least
// one of the variables the mapping can read: the name the server wants itself
// (the launch script keeps it when set) or one of From (secret env names or
// config_env names; never values).
func tokenProvides(t config.StaticToken, vars []VarMap) bool {
	for _, m := range vars {
		ok := false
		for _, f := range append([]string{m.Want}, m.From...) {
			if f == "" {
				continue // an empty Want names nothing the token could hold
			}
			if _, has := t.ConfigEnv[f]; has || slices.Contains(t.Env, f) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func credentialDrop(name, label string) bundle.Drop {
	article := "a"
	if strings.ContainsRune("AEIOUaeiou", rune(label[0])) {
		article = "an"
	}
	return bundle.Drop{Kind: string(KindMCP), Name: name, Code: bundle.CodeCredential,
		Provider: label, Reason: "needs " + article + " " + label + " token"}
}

// launchArgs is the launcher's argv: the token entry, "--", then the server. With
// no variable mapping it is the server's own command; with one, a /bin/sh script
// maps the token's variables to the names the server reads, then runs the server
// with the entry's own arguments ("$@"). ok is false for a mapping whose names
// are not plain variable names.
func launchArgs(e Entry, token string) ([]string, bool) {
	if len(e.Needs.Vars) == 0 {
		return append([]string{token, "--", e.Source.Command}, e.Source.Args...), true
	}
	var b strings.Builder
	for _, m := range e.Needs.Vars {
		if !varNameRe.MatchString(m.Want) || len(m.From) == 0 {
			return nil, false
		}
		chain := ""
		for i := len(m.From) - 1; i >= 0; i-- {
			if !varNameRe.MatchString(m.From[i]) {
				return nil, false
			}
			if chain == "" {
				chain = "${" + m.From[i] + "}"
			} else {
				chain = "${" + m.From[i] + ":-" + chain + "}"
			}
		}
		if m.HostOf {
			b.WriteString(`_h="` + chain + `"; _h="${_h#https://}"; : "${` + m.Want + `:=${_h%%/*}}"; `)
		} else {
			b.WriteString(`: "${` + m.Want + `:=` + chain + `}"; `)
		}
		b.WriteString("export " + m.Want + "; ")
	}
	b.WriteString("exec " + shellQuote(e.Source.Command) + ` "$@"`)
	args := []string{token, "--", "/bin/sh", "-c", b.String(), "sh"}
	return append(args, e.Source.Args...), true
}

// shellQuote single-quotes s for /bin/sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
