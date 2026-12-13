package library

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/hostmatch"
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
	// ReasonTokenForHostFmt is a server that needs a token when no token entry
	// of its name may be sent to its host (draft words).
	ReasonTokenForHostFmt = "needs a token for %s"
	// ReasonStoreLocked is a server whose token's value is in the locked
	// credential store (the New session store row's words).
	ReasonStoreLocked = "credential store locked"
)

// The in-box pipe a Library server that needs a token runs as: a plain command
// server, node and the script's path in the Library mount, then the entry's
// name. It holds no secret and no address; the broker forwards for the entry.
const (
	// PipeScriptName is the script's file name in each box's Library folder.
	PipeScriptName = "culibox-mcp.js"
	// PipeCommand runs it; the box image has node.
	PipeCommand = "node"
)

// PipeArgs is the pipe's argv after PipeCommand for one entry.
func PipeArgs(entry string) []string {
	return []string{bundle.BoxLibraryDir + "/" + PipeScriptName, entry}
}

// ResolveEnv is what Resolve reads beyond the picks for a server that needs a
// token. Tokens is every token entry (not only the project's bound ones: the
// entry names its own); StoreLocked says the credential store is locked. Either
// may be nil: no tokens, and a store not known to be locked (the broker checks
// it again at every exchange). Broker is false when no broker runs, so nothing
// can forward for the entry.
type ResolveEnv struct {
	Tokens      func() []config.StaticToken
	StoreLocked func() bool
	Broker      bool
}

// SkillCopy is one skill the session gets: its name, the read-only folder of
// the stored version, and that version's inventory, which the copy into the
// session's folder is checked against file by file (Sessions.Write).
type SkillCopy struct {
	Name, Dir string
	Inventory *Inventory
}

// SessionSet is what a project's Library picks give one session. Grants has
// one row per server that is the pipe: what the broker may forward for it,
// with the token entry's name, never a value.
type SessionSet struct {
	MCP    []bundle.LibServer
	Skills []SkillCopy
	Drops  []bundle.Drop
	Grants []config.LibraryGrant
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
// a server is the launcher, a token name and a command, or for a remote server
// that needs a token, the pipe (PipeCommand, PipeArgs) and its grant.
//
// A pick the Library lacks, a missing token, an ambiguous token, a version that
// is gone: each is one coded drop, in pick order. A shipped entry that lives in
// the image and has no command (playwright) adds no server: the image declares it.
// env decides a remote server that needs a token (resolveBearer).
func Resolve(entries []Entry, picks []config.LibraryPick, bound []config.StaticToken, versionDir func(Kind, string, string) (string, error), launcher string, env ResolveEnv) SessionSet {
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
			set.resolveMCP(e, p, bound, launcher, env)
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

// NotShared is the drop for an entry whose session folder the box VM cannot see
// yet (macOS, a VM set up before the Library folder was shared): the same entry
// as NotInBox, with the fix in its words.
func NotShared(k Kind, name string) bundle.Drop {
	return bundle.Drop{Kind: string(k), Name: name, Code: bundle.CodeVMNotShared, Reason: bundle.ReasonVMNotShared}
}

func (s *SessionSet) resolveMCP(e Entry, p config.LibraryPick, bound []config.StaticToken, launcher string, env ResolveEnv) {
	if e.Needs.Auth != "" {
		s.resolveBearer(e, env) // the pick's token is not used: the entry names its own
		return
	}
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
	// Until the compose step handles several tokens, a choice of more than one
	// uses the first.
	var chosen string
	if len(p.Tokens) > 0 {
		chosen = p.Tokens[0]
	}
	switch {
	case chosen != "":
		if !slices.Contains(candidates, chosen) {
			// A saved choice that no longer matches: with a token of the provider
			// bound the user must choose again; CuliBox never picks one for them.
			if len(candidates) > 0 {
				s.Drops = append(s.Drops, choose)
			} else {
				s.Drops = append(s.Drops, credentialDrop(e.Name, label))
			}
			return
		}
		token = chosen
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

// resolveBearer is a remote server that needs a token. The box never connects
// to it: the session gets the in-box pipe, a command server, and a grant that
// lets the broker forward for it with the entry's token. In order: no broker
// leaves it out as not in the box; no token entry of the entry's token name
// that may be sent to its host (config.StaticToken.SendsBearerTo) as needing a
// token for the host; a token whose value is in the locked store as store
// locked. The project's bound tokens are not used, and the token is not added
// to them. An entry that is not a valid bearer entry is never composed, nor is
// one whose address the broker could not forward to (pipeReachable).
func (s *SessionSet) resolveBearer(e Entry, env ResolveEnv) {
	g, ok := BearerGrant(e) // the one shape check, before anything is appended
	if !ok || !pipeReachable(g) || !env.Broker {
		s.Drops = append(s.Drops, NotInBox(KindMCP, e.Name))
		return
	}
	host := g.Host
	var tokens []config.StaticToken
	if env.Tokens != nil {
		tokens = env.Tokens()
	}
	i := slices.IndexFunc(tokens, func(t config.StaticToken) bool { return t.Name == e.Needs.Token })
	if i < 0 || !tokens[i].SendsBearerTo(host) {
		s.Drops = append(s.Drops, bundle.Drop{Kind: string(KindMCP), Name: e.Name, Code: bundle.CodeCredential,
			Host: host, Reason: fmt.Sprintf(ReasonTokenForHostFmt, host)})
		return
	}
	if tokens[i].Value.Type == "store" && env.StoreLocked != nil && env.StoreLocked() {
		s.Drops = append(s.Drops, bundle.Drop{Kind: string(KindMCP), Name: e.Name, Code: bundle.CodeStoreLocked,
			Reason: ReasonStoreLocked})
		return
	}
	s.MCP = append(s.MCP, bundle.LibServer{Name: e.Name, Entry: e.Name,
		Server: map[string]any{"type": "stdio", "command": PipeCommand, "args": PipeArgs(e.Name)}})
	s.Grants = append(s.Grants, g)
}

// pipeReachable reports whether the broker can forward to g's address: port
// 443 (written out or not), on the grant's one host. Anything else would give
// the session a pipe whose every exchange fails.
func pipeReachable(g config.LibraryGrant) bool {
	u, err := url.Parse(g.URL)
	if err != nil || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host, ok := hostmatch.Normalize(u.Hostname())
	return ok && host == g.Host
}

// BearerGrant is the spawn-time snapshot of a bearer MCP entry: what a session
// that loaded it carries, and what the broker's route compares with the live
// entry at every exchange. ok is false for anything that is not a valid bearer
// entry (not an MCP url entry, no single host, no token name). One function
// builds both, so the snapshot and the live read cannot drift apart.
func BearerGrant(e Entry) (config.LibraryGrant, bool) {
	if e.Kind != KindMCP || e.Needs.Auth != AuthBearer || e.Source.Type != "url" || len(e.Needs.Hosts) != 1 || e.Needs.Token == "" {
		return config.LibraryGrant{}, false
	}
	g := config.LibraryGrant{Name: e.Name, URL: e.Source.URL, Host: e.Needs.Hosts[0], Token: e.Needs.Token}
	if e.Added != nil {
		g.Added = e.Added.At
	}
	return g, true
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
