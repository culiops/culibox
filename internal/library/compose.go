package library

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/hostmatch"
)

// The words of a Library drop. The drop line reads "<name> - <reason>". Each is
// one constant so the founder can change it in one place ([Q3], [Q7], [Q8]).
const (
	// ReasonNotInLibrary is a pick the Library has no entry for [Q8].
	ReasonNotInLibrary = "is not in the library"
	// ReasonTokenChoiceFmt names the provider's label [Q3] (draft words, #448).
	ReasonTokenChoiceFmt = "choose which %s tokens it uses"
	// ReasonTokenStaleFmt is one chosen token that is no longer in the project:
	// the provider's label, then the token's name (draft words, #448).
	ReasonTokenStaleFmt = "the chosen %s token %s is no longer in this project"
	// ReasonNameClash is a server whose name another Library server of the
	// session already has (draft words, #448).
	ReasonNameClash = "another library server has this name"
	// ReasonNameTooLongFmt is a derived server name over MaxServerName
	// characters; the argument is that name (draft words, #448).
	ReasonNameTooLongFmt = "%s: name too long, rename the token"
	// ReasonBearerTokenChoiceFmt is a remote entry whose chosen tokens may all no
	// longer be sent to its host while another token may: the argument is the
	// host (draft words, #448).
	ReasonBearerTokenChoiceFmt = "choose which tokens for %s it uses"
	// ReasonTokenForHostFmt is a server that needs a token when no token entry
	// of its name may be sent to its host (draft words).
	ReasonTokenForHostFmt = "needs a token for %s"
	// ReasonStoreLocked is a server whose token's value is in the locked
	// credential store (the New session store row's words).
	ReasonStoreLocked = "credential store locked"
	// ReasonPipeCapFmt is a remote server past the streams the broker keeps
	// open for one session; the argument is that number (draft words, #448).
	ReasonPipeCapFmt = "more than %d remote servers in one session"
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
//
// PluginsAt is the in-box folder that holds the session's plugin copies, one
// folder per plugin (PluginRoot): a plugin's server is composed with the path of
// its own folder in place of ${CLAUDE_PLUGIN_ROOT}.
//
// MCPTools is SessionTools.MCP of the check that names the session's box: a server
// that runs from a tool runs from the version that box mounts, and from no other.
type ResolveEnv struct {
	Tokens      func() []config.StaticToken
	StoreLocked func() bool
	Broker      bool
	PluginsAt   string
	MCPTools    map[string]MCPTool
}

// MaxServerName is the longest server name CuliBox derives from an entry and a
// token; a longer one is left out, never truncated (two cut names could meet).
const MaxServerName = 63

// ServerName is the name of the server that runs token for entry when saved is
// the project's chosen tokens. One saved token (or none: the single-candidate
// default) keeps the entry's name. Two or more give each its own: the token's
// name when it already starts with "<entry>-", else "<entry>-<token>". The name
// is decided by how many are saved, not how many are still valid. ok is false
// when the name is over MaxServerName characters (the name is still returned).
func ServerName(entry string, saved []string, token string) (string, bool) {
	name := entry
	if len(saved) > 1 {
		if strings.HasPrefix(token, entry+"-") {
			name = token
		} else {
			name = entry + "-" + token
		}
	}
	return name, len(name) <= MaxServerName
}

// SkillCopy is one skill the session gets: its name, the read-only folder of
// the stored version, and that version's inventory, which the copy into the
// session's folder is checked against file by file (Sessions.Write).
type SkillCopy struct {
	Name, Dir string
	Inventory *Inventory
}

// PluginCopy is one plugin the session gets: its name, the read-only folder of
// the stored version, and that version's inventory, which the copy into the
// session's folder is checked against file by file. Its MCP servers are in
// SessionSet.MCP, composed under the Library's rules. Servers names those that
// are in the set (not the ones left out or that lost a name clash): whoever
// leaves the plugin out takes them out too, so nothing of a plugin that is not
// in the session's folder is left in its MCP config.
type PluginCopy struct {
	Name, Dir string
	Inventory *Inventory
	Servers   []string
}

// SessionSet is what a project's Library picks give one session. Grants has
// one row per server that is the pipe: what the broker may forward for it,
// with the token entry's name, never a value.
type SessionSet struct {
	MCP     []bundle.LibServer
	Skills  []SkillCopy
	Plugins []PluginCopy
	Drops   []bundle.Drop
	Grants  []config.LibraryGrant
}

// Empty reports that the picks gave nothing and left nothing out, so a session
// has no Library part at all.
func (s SessionSet) Empty() bool {
	return len(s.MCP) == 0 && len(s.Skills) == 0 && len(s.Plugins) == 0 && len(s.Drops) == 0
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
// env decides a remote server that needs a token (resolveBearer). Past
// broker.MCPStreamsPerSession of those, the rest are left out (capPipes).
func Resolve(entries []Entry, picks []config.LibraryPick, bound []config.StaticToken, versionDir func(Kind, string, string) (string, error), launcher string, env ResolveEnv) SessionSet {
	var set SessionSet
	seen := map[string]bool{} // the server names taken so far, in pick order
	for _, p := range picks {
		kind := Kind(p.Kind)
		if kind == KindApp {
			// An app is turned on from the project's Apps block and is never
			// composed into a session (config refuses such a pick; this is the
			// second line). It adds no server, skill or plugin.
			set.Drops = append(set.Drops, bundle.Drop{Kind: p.Kind, Name: p.Name, Code: bundle.CodeNotInLibrary, Entry: p.Name, Reason: ReasonNotInLibrary})
			continue
		}
		if kind == KindFolder {
			// A folder adds no server, skill or plugin. The session's tool path
			// part composes it, and says so when its entry is gone.
			continue
		}
		if kind == KindTool {
			// A tool adds no server, skill or plugin either: ResolveTools gives
			// its mount or its line. It must never reach resolveMCP.
			continue
		}
		i := slices.IndexFunc(entries, func(e Entry) bool { return e.Kind == kind && e.Name == p.Name })
		if i < 0 {
			set.Drops = append(set.Drops, bundle.Drop{Kind: p.Kind, Name: p.Name, Code: bundle.CodeNotInLibrary, Entry: p.Name, Reason: ReasonNotInLibrary})
			continue
		}
		e := entries[i]
		if kind == KindSkill {
			set.resolveSkill(e, versionDir)
			continue
		}
		if kind == KindPlugin {
			from, copies := len(set.MCP), len(set.Plugins)
			set.resolvePlugin(e, versionDir, env)
			set.claimPluginNames(seen, from, e.Name)
			if len(set.Plugins) > copies {
				pc := &set.Plugins[len(set.Plugins)-1]
				for _, srv := range set.MCP[from:] {
					pc.Servers = append(pc.Servers, srv.Name)
				}
			}
			continue
		}
		mcpFrom, grantsFrom, dropsFrom := len(set.MCP), len(set.Grants), len(set.Drops)
		set.resolveMCP(e, p, bound, launcher, env)
		// The first server to take a name keeps it; a later one with the same
		// name is left out with its grant, so nothing of it stays reachable under
		// the winner's name. The order is the pick order, then the saved token
		// order: never a map's.
		kept := slices.Clone(set.MCP[:mcpFrom])
		for _, srv := range set.MCP[mcpFrom:] {
			if seen[srv.Name] {
				set.Drops = append(set.Drops, bundle.Drop{Kind: string(KindMCP), Name: srv.Name, Code: bundle.CodeNameClash,
					Entry: srv.Entry, Reason: ReasonNameClash})
				set.dropGrantFrom(grantsFrom, srv)
				continue
			}
			seen[srv.Name] = true
			kept = append(kept, srv)
		}
		set.MCP = kept
		// A server left out as stale, too long or of a kind the entry cannot use still holds its name. If a later
		// entry took it, the name would change meaning between sessions: this
		// entry's server would lose it back once its token is bound again. A
		// server of this pick's own is checked before, so the two never clash here.
		for _, d := range set.Drops[dropsFrom:] {
			if d.Code == bundle.CodeTokenStale || d.Code == bundle.CodeNameTooLong || d.Code == bundle.CodeTokenKind {
				seen[d.Name] = true
			}
		}
	}
	set.capPipes(broker.MCPStreamsPerSession)
	return set
}

// capPipes leaves out every pipe server past the first limit, with its grant.
// Each pipe the agent starts holds one stream to the broker for as long as it
// runs, and the broker refuses a session's stream past MCPStreamsPerSession as
// busy: a pipe past it would be listed as loaded and never answer. The order is
// the servers' (the pick order, then the saved token order), after the name
// clashes, so a server that lost its name never takes a place. A pipe is a
// server with a grant of its name; a stdio or url server holds no stream.
func (s *SessionSet) capPipes(limit int) {
	n := 0
	kept := s.MCP[:0:0]
	for _, srv := range s.MCP {
		if !slices.ContainsFunc(s.Grants, func(g config.LibraryGrant) bool { return g.Name == srv.Name }) {
			kept = append(kept, srv)
			continue
		}
		if n < limit {
			n++
			kept = append(kept, srv)
			continue
		}
		s.Drops = append(s.Drops, bundle.Drop{Kind: string(KindMCP), Name: srv.Name, Code: bundle.CodePipeCap,
			Entry: srv.Entry, Reason: fmt.Sprintf(ReasonPipeCapFmt, limit)})
		s.dropGrantFrom(0, srv)
	}
	s.MCP = kept
}

// dropGrantFrom removes the grant of the left-out server srv, from those
// appended from index from on (the ones of the pick being resolved, never an
// earlier winner's). It matches the server's name, entry and token: one pick can
// give two tokens one server name, and the winner's grant, the same name for
// another token, must stay. A grant with no Entry (written before an entry
// could have several servers) is of the entry its name is.
func (s *SessionSet) dropGrantFrom(from int, srv bundle.LibServer) {
	out := s.Grants[:from:from]
	for _, g := range s.Grants[from:] {
		entry := g.Entry
		if entry == "" {
			entry = g.Name
		}
		if g.Name == srv.Name && entry == srv.Entry && g.Token == srv.Token {
			continue
		}
		out = append(out, g)
	}
	s.Grants = out
}

func (s *SessionSet) resolveSkill(e Entry, versionDir func(Kind, string, string) (string, error)) {
	if versionDir != nil {
		if dir, err := versionDir(KindSkill, e.Name, e.Version.Commit); err == nil {
			s.Skills = append(s.Skills, SkillCopy{Name: e.Name, Dir: dir, Inventory: e.Version.Inventory})
			return
		}
	}
	s.Drops = append(s.Drops, NotInBox(KindSkill, e.Name, e.Name))
}

// NotInBox is the drop for something a session cannot get in its box: the
// image lacks the program, the skill's copy is gone or fails its check, or the
// box cannot show the session's Library folder. name is the server's or the
// skill's; entry is the Library entry it comes from, which is not name for one
// of several servers an entry gives (sentry-prod is the entry sentry's).
func NotInBox(k Kind, name, entry string) bundle.Drop {
	return bundle.Drop{Kind: string(k), Name: name, Code: bundle.CodeImage, Entry: entry, Reason: bundle.ReasonNotInBox}
}

// NotShared is the drop for an entry whose session folder the box VM cannot see
// yet (macOS, a VM set up before the Library folder was shared): the same entry
// as NotInBox, with the fix in its words.
func NotShared(k Kind, name, entry string) bundle.Drop {
	return bundle.Drop{Kind: string(k), Name: name, Code: bundle.CodeVMNotShared, Entry: entry, Reason: bundle.ReasonVMNotShared}
}

func (s *SessionSet) resolveMCP(e Entry, p config.LibraryPick, bound []config.StaticToken, launcher string, env ResolveEnv) {
	if e.Needs.Auth != "" {
		s.resolveBearer(e, p, env)
		return
	}
	if e.Source.Type == "url" {
		s.MCP = append(s.MCP, bundle.LibServer{Name: e.Name, Entry: e.Name,
			Server: map[string]any{"type": "http", "url": e.Source.URL}})
		return
	}
	if e.Source.Type == SourceTool {
		command, drop := env.MCPTools[e.Source.Tool].command(e)
		if drop.Code != "" {
			s.Drops = append(s.Drops, drop)
			return
		}
		if e.Needs.Provider == "" {
			s.MCP = append(s.MCP, bundle.LibServer{Name: e.Name, Entry: e.Name,
				Server: map[string]any{"type": "stdio", "command": command, "args": append([]string{}, e.Source.Args...)}})
			return
		}
		e.Source.Command = command // the token's launcher runs it, as a shipped server's
	}
	if e.Source.Command == "" {
		return // lives in the image and is declared there (playwright)
	}
	if e.Needs.Provider == "" {
		// A stdio server with no credential has no token to start through; the
		// table holds none, and a launch without a token is not built here.
		s.Drops = append(s.Drops, NotInBox(KindMCP, e.Name, e.Name))
		return
	}
	label := e.Needs.ProviderLabel
	if label == "" {
		label = e.Needs.Provider
	}
	var candidates []string
	byName := map[string]config.StaticToken{}
	// leftOut: the bound tokens of the provider whose kind the entry does not
	// work with (#460), by name, each with the entry's own words. They are not
	// candidates, whatever the pick says. Only an exact match of a recorded kind
	// leaves one out: "" (the first kind) and an unknown kind never match.
	leftOut := map[string]string{}
	var leftOutFirst string // the first left-out token in bound order
	for _, t := range bound {
		if t.Provider != e.Needs.Provider || slices.Contains(candidates, t.Name) {
			continue
		}
		if reason, ok := e.Needs.leaveOutReason(t.Kind); ok {
			if len(leftOut) == 0 {
				leftOutFirst = reason
			}
			leftOut[t.Name] = reason
			continue
		}
		candidates = append(candidates, t.Name)
		byName[t.Name] = t
	}
	// noToken: no token of the provider can start the server. When every bound
	// one was left out by its kind the entry's reason says so; none bound at all
	// needs a token.
	noToken := func(name string) bundle.Drop {
		if len(leftOut) > 0 {
			return kindDrop(e, name, "", label, leftOutFirst)
		}
		return credentialDrop(e.Name, name, label)
	}
	choose := bundle.Drop{Kind: string(KindMCP), Name: e.Name, Code: bundle.CodeTokenChoice, Entry: e.Name,
		Provider: label, Reason: fmt.Sprintf(ReasonTokenChoiceFmt, label)}
	// saved is read, never sorted or filtered: the launcher's and the web's
	// copies of a pick share its slice.
	saved := p.Tokens
	if len(saved) == 0 {
		// No choice: the one bound token of the provider, named after the entry.
		switch len(candidates) {
		case 0:
			s.Drops = append(s.Drops, noToken(e.Name))
		case 1:
			s.addStdio(e, e.Name, candidates[0], byName, label, launcher)
		default:
			s.Drops = append(s.Drops, choose)
		}
		return
	}
	// A choice that names no token still bound to the project: with a token of
	// the provider bound the user must choose again; CuliBox never picks one for
	// them. This is decided before any server, as one drop for the entry.
	if !slices.ContainsFunc(saved, func(t string) bool { return slices.Contains(candidates, t) }) {
		if len(candidates) > 0 {
			s.Drops = append(s.Drops, choose)
		} else {
			s.Drops = append(s.Drops, noToken(e.Name))
		}
		return
	}
	// Each chosen token is one server, in the saved order. A stale one is left
	// out by its own server's name and the others start.
	for _, t := range saved {
		name, ok := ServerName(e.Name, saved, t)
		switch {
		case leftOut[t] != "":
			s.Drops = append(s.Drops, kindDrop(e, name, t, label, leftOut[t]))
		case !slices.Contains(candidates, t):
			s.Drops = append(s.Drops, bundle.Drop{Kind: string(KindMCP), Name: name, Code: bundle.CodeTokenStale,
				Entry: e.Name, Token: t, Reason: fmt.Sprintf(ReasonTokenStaleFmt, label, t)})
		case !ok:
			s.Drops = append(s.Drops, bundle.Drop{Kind: string(KindMCP), Name: name, Code: bundle.CodeNameTooLong,
				Entry: e.Name, Token: t, Reason: fmt.Sprintf(ReasonNameTooLongFmt, name)})
		default:
			s.addStdio(e, name, t, byName, label, launcher)
		}
	}
}

// addStdio adds the server called name that runs entry e through token, or the
// drop for why it cannot: the token holds none of the variables the server
// reads (it would get an empty value), or the entry's mapping is not valid.
func (s *SessionSet) addStdio(e Entry, name, token string, byName map[string]config.StaticToken, label, launcher string) {
	if !tokenProvides(byName[token], e.Needs.Vars) {
		s.Drops = append(s.Drops, credentialDrop(e.Name, name, label))
		return
	}
	args, ok := launchArgs(e, token)
	if !ok {
		s.Drops = append(s.Drops, NotInBox(KindMCP, name, e.Name))
		return
	}
	probe := e.Source.Command
	if e.Source.Type == SourceTool {
		probe = "" // not a program of the image, and the store has checked it
	}
	s.MCP = append(s.MCP, bundle.LibServer{Name: name, Entry: e.Name, Probe: probe,
		Token: token, Prod: byName[token].Prod,
		Server: map[string]any{"type": "stdio", "command": launcher, "args": args}})
}

// resolveBearer is a remote server that needs a token. The box never connects
// to it: the session gets the in-box pipe, a command server, and a grant that
// lets the broker forward for it with a token entry. With no saved choice that
// token is the entry's own (Needs.Token), one server named after the entry.
// With a saved choice each chosen token is one server and one grant, in the
// saved order, named by ServerName; CuliBox never adds a token to a choice, and
// an empty choice is no choice. Each token is checked on its own, and the
// others start when one cannot: no token entry of its name that may be sent to
// the entry's host (config.StaticToken.SendsBearerTo) is left out as needing a
// token for the host; a token whose value is in the locked store as store
// locked; a name over MaxServerName as too long. No broker leaves the entry out
// as not in the box. The candidates are all token entries, not the project's
// bound ones, and a token is not added to them. An entry that is not a valid
// bearer entry is never composed, nor is one whose address the broker could not
// forward to (pipeReachable).
func (s *SessionSet) resolveBearer(e Entry, p config.LibraryPick, env ResolveEnv) {
	g, ok := BearerGrant(e) // the one shape check, before anything is appended
	if !ok || !pipeReachable(g) || !env.Broker {
		s.Drops = append(s.Drops, NotInBox(KindMCP, e.Name, e.Name))
		return
	}
	var tokens []config.StaticToken
	if env.Tokens != nil {
		tokens = env.Tokens()
	}
	// saved is read, never sorted or filtered: the launcher's and the web's
	// copies of a pick share its slice.
	saved := p.Tokens
	if len(saved) == 0 {
		s.addPipe(e, g, e.Name, tokens, env)
		return
	}
	// A choice none of whose tokens may be sent to the host is left out once,
	// by the entry's name, as a stdio entry is: with a token that may be sent,
	// the user must choose again (CuliBox never picks one); with none, they need
	// a token. Decided before any server.
	candidate := func(t string) bool {
		i := slices.IndexFunc(tokens, func(x config.StaticToken) bool { return x.Name == t })
		return i >= 0 && tokens[i].SendsBearerTo(g.Host)
	}
	if !slices.ContainsFunc(saved, candidate) {
		if slices.ContainsFunc(tokens, func(x config.StaticToken) bool { return x.SendsBearerTo(g.Host) }) {
			s.Drops = append(s.Drops, bundle.Drop{Kind: string(KindMCP), Name: e.Name, Code: bundle.CodeTokenChoice,
				Entry: e.Name, Host: g.Host, Reason: fmt.Sprintf(ReasonBearerTokenChoiceFmt, g.Host)})
		} else {
			s.Drops = append(s.Drops, bundle.Drop{Kind: string(KindMCP), Name: e.Name, Code: bundle.CodeCredential,
				Entry: e.Name, Host: g.Host, Reason: fmt.Sprintf(ReasonTokenForHostFmt, g.Host)})
		}
		return
	}
	// Each chosen token is one server, in the saved order. A stale one is left
	// out by its own server's name and the others start.
	for _, t := range saved {
		name, ok := ServerName(e.Name, saved, t)
		switch {
		case !candidate(t):
			s.Drops = append(s.Drops, bundle.Drop{Kind: string(KindMCP), Name: name, Code: bundle.CodeTokenStale,
				Entry: e.Name, Token: t, Host: g.Host, Reason: fmt.Sprintf(ReasonTokenForHostFmt, g.Host)})
		case !ok:
			s.Drops = append(s.Drops, bundle.Drop{Kind: string(KindMCP), Name: name, Code: bundle.CodeNameTooLong,
				Entry: e.Name, Token: t, Reason: fmt.Sprintf(ReasonNameTooLongFmt, name)})
		default:
			c := g
			c.Name, c.Entry, c.Token, c.Chosen = name, e.Name, t, true
			s.addPipe(e, c, name, tokens, env)
		}
	}
}

// addPipe adds the pipe server called name for grant g, or the drop for why the
// grant's token cannot be used.
func (s *SessionSet) addPipe(e Entry, g config.LibraryGrant, name string, tokens []config.StaticToken, env ResolveEnv) {
	i := slices.IndexFunc(tokens, func(t config.StaticToken) bool { return t.Name == g.Token })
	if i < 0 || !tokens[i].SendsBearerTo(g.Host) {
		s.Drops = append(s.Drops, bundle.Drop{Kind: string(KindMCP), Name: name, Code: bundle.CodeCredential,
			Entry: e.Name, Host: g.Host, Reason: fmt.Sprintf(ReasonTokenForHostFmt, g.Host)})
		return
	}
	if tokens[i].Value.Type == "store" && env.StoreLocked != nil && env.StoreLocked() {
		s.Drops = append(s.Drops, bundle.Drop{Kind: string(KindMCP), Name: name, Code: bundle.CodeStoreLocked,
			Entry: e.Name, Reason: ReasonStoreLocked})
		return
	}
	s.MCP = append(s.MCP, bundle.LibServer{Name: name, Entry: e.Name, Token: g.Token, Prod: tokens[i].Prod,
		Server: map[string]any{"type": "stdio", "command": PipeCommand, "args": PipeArgs(name)}})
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

// kindDrop is the server left out because its token is of a kind the entry does
// not work with: the entry's own words say why and what to do instead. token is
// set for a server named after a chosen token, "" for the entry's one server.
func kindDrop(e Entry, name, token, label, reason string) bundle.Drop {
	return bundle.Drop{Kind: string(KindMCP), Name: name, Code: bundle.CodeTokenKind, Entry: e.Name,
		Provider: label, Token: token, Reason: reason}
}

func credentialDrop(entry, name, label string) bundle.Drop {
	article := "a"
	if strings.ContainsRune("AEIOUaeiou", rune(label[0])) {
		article = "an"
	}
	return bundle.Drop{Kind: string(KindMCP), Name: name, Code: bundle.CodeCredential, Entry: entry,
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
