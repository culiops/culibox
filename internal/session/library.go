package session

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
)

// LibraryResolver is implemented by launchers that know a profile's Library
// picks. Optional on the launcher, like RuntimeResolver: without it no session
// has a Library part.
type LibraryResolver interface {
	LibraryFor(agent string) []config.LibraryPick
}

// LibraryHooks is the Library as a boxed spawn uses it.
type LibraryHooks interface {
	// Resolve turns a project's picks into what one session gets. bs.Tokens,
	// the project's own token records, are the only candidates for a server's
	// credential. launcher is the in-box command a stdio server runs through:
	// the one the session's config is composed with (bundle.EntryLauncher).
	// broker is whether a broker runs to forward for a server that needs a
	// token (library.ResolveEnv.Broker); without one such a server is left out.
	// pluginsAt is the in-box folder the session's plugin copies will be in
	// (library.ResolveEnv.PluginsAt): a plugin server's paths name it. tools is
	// what the session's box mounts for the servers that run from a tool of the
	// tool store (library.SessionTools.MCP).
	Resolve(picks []config.LibraryPick, bs config.Bindings, launcher string, broker bool, pluginsAt string, tools map[string]library.MCPTool) library.SessionSet
	// Sessions is where the per-session folders live.
	Sessions() library.Sessions
	// HostSessions is where a Host session's skills live: a folder of their own,
	// which no box mounts.
	HostSessions() library.HostSessions
}

// SetLibrary installs the Library hooks. Call once at boot. Without them (nil,
// the default) no box mounts the Library folder and no session gets Library
// content.
func (m *Manager) SetLibrary(h LibraryHooks) {
	m.mu.Lock()
	m.library = h
	m.mu.Unlock()
}

// libSession is a boxed spawn's Library part, decided before the agent's argv
// is built. The session id is not known then, so args name a pending folder,
// which libraryAtBox swaps for the session's own once the box is named, or
// takes out again with the fallback.
type libSession struct {
	args       []string             // the spawn's extra args with the Library's flags
	pending    string               // the in-box folder args name until the id is known
	skills     []library.SkillCopy  // the skills to copy
	plugins    []library.PluginCopy // the plugins to copy
	folder     library.Folder       // how the layout lays the folder out
	skillAs    func(string) string  // the name the agent lists a skill under; nil: its own
	doc        []byte               // the session's MCP config; nil without a Library server
	mcpDrops   []bundle.Drop        // with doc, its drops, which stand for boxMCP's
	mcpKept    []bundle.LibServer   // with doc, the Library servers it holds as the Library gave them
	plainDrops []bundle.Drop        // boxMCP's drops, for a doc that stands only for the plugins' strict config
	own        []bundle.Drop        // the Library's own lines, true in any box
	fb         libFallback          // what a box that cannot show the folder gets instead

	// grants are the grants of the servers in mcpKept that run the pipe: the
	// entries the session's broker forwards for (Session.Library).
	grants []config.LibraryGrant
	// mcpLines and skillLines are the fallback's lines for the servers and
	// skills the session gets; left, with doc, the composition's lines for the
	// Library servers it left out. Kept so dropBrokered can say them again.
	mcpLines, skillLines, left []bundle.Drop
	pluginLines                []bundle.Drop // the fallback's lines for the plugins the session gets
}

// content reports whether the session gets a folder: a config, a skill or a plugin.
func (l *libSession) content() bool { return l.doc != nil || len(l.skills) > 0 || len(l.plugins) > 0 }

// takesLibraryPicks reports whether a boxed spawn of agent with bin can have a
// Library part at all (libraryPlan).
func (m *Manager) takesLibraryPicks(agent, bin string) bool {
	m.mu.Lock()
	h := m.library
	m.mu.Unlock()
	lr, ok := m.launcher.(LibraryResolver)
	layout, _ := bundle.LayoutFor(bin)
	return h != nil && ok && len(lr.LibraryFor(agent)) > 0 && takesLibrary(bin, layout)
}

// takesLibrary reports whether an agent takes any kind of Library entry.
func takesLibrary(bin string, l bundle.Layout) bool {
	return takesMCPConfig(bin) || l.TakesLibrarySkills() || l.LibraryPluginFlags != nil
}

// libraryPlan is the first half of a boxed spawn's Library part, after boxMCP
// and before the argv is built. plain is boxMCP's plan, kept as it is: it is
// what the fallback goes back to. grantDrops is what boxMCP was given. nil when
// the session has no Library part: no hooks, no picks, or an agent that takes
// neither an MCP config nor Library skills (a shell).
//
// The servers compose as boxMCP composes (the bundle's for an inheriting
// account, the token entries', the image's, a bound box's reach check), with
// the Library's as one more source, into a config of the session's own; never
// into a file shared by binding. The session switches to that config only when
// at least one Library server survives the composition (the probe, the reach
// check, a token entry's or the image's server of its name); else its args stay
// the no-Library ones and only the drops say what was left out.
//
// The skills reach the agent as one plugin of the layout's (#453: claude's
// culibox-library), in the plugins folder with the Library's plugins, under
// the one plugin flag; a skills-only session gets no --strict-mcp-config for it
// (that plugin has no server). No host skill reaches a box since Library slice
// 2 (the bundle carries none), so a Library skill never clashes with one. When
// the bundle failed for an inheriting account, a reused box made before that
// version may still carry an older host skills mount, so no clash can be ruled
// out and every Library skill is left out.
// broker is whether the spawn has a broker (LibraryHooks.Resolve).
func (m *Manager) libraryPlan(h LibraryHooks, agent, bin string, bs config.Bindings, bundles Bundles, grant *bundle.Grant,
	includeUser, bundleFailed bool, grantDrops []bundle.Drop, plain boxMCPPlan, broker bool, tools map[string]library.MCPTool) *libSession {
	if h == nil {
		return nil
	}
	lr, ok := m.launcher.(LibraryResolver)
	if !ok {
		return nil
	}
	picks := lr.LibraryFor(agent)
	takes := takesMCPConfig(bin)
	layout, _ := bundle.LayoutFor(bin)
	if len(picks) == 0 || !takesLibrary(bin, layout) {
		return nil
	}
	// The pending folder is named before Resolve: a plugin server's paths are
	// composed with the plugins folder inside it, and libraryAtBox swaps the
	// folder for the session's own in the config as it does in argv.
	l := &libSession{pending: bundle.BoxLibraryDir + "/.pending-" + strings.ToLower(rand.Text()), folder: libFolder(layout), skillAs: layout.LibrarySkillAs}
	set := h.Resolve(picks, bs, boxEntryLauncher, broker, path.Join(l.pending, layout.LibraryPlugins), tools)
	// own is the Library's own lines, true in any box. mcpLines and skillLines
	// are the fallback's: per entry the session gets, "not available in this
	// box", and for a server the composition left out, its own coded line.
	own := slices.Clone(set.Drops)
	var mcpLines, skillLines []bundle.Drop
	// A plugin that is left out takes its composed servers with it: nothing of
	// a plugin the session does not get is composed. The rule is the skills':
	// no plugin flag, or a bundle that failed for an inheriting account (a
	// reused box may still mount an older host plugin set).
	// An agent that takes no MCP config cannot be told to leave a plugin's own
	// servers out (--strict-mcp-config), so it gets no plugin either. Nor does
	// a plugin with the name the skills plugin takes (Sessions.Write would
	// leave it out; the store never holds one).
	for _, pc := range set.Plugins {
		if layout.LibraryPluginFlags == nil || !takes || includeUser && bundleFailed || bundle.ReservedPluginName(pc.Name) {
			own = append(own, library.NotInBox(library.KindPlugin, pc.Name, pc.Name))
			set.DropServers(pc.Servers)
			continue
		}
		l.plugins = append(l.plugins, pc)
		l.pluginLines = append(l.pluginLines, library.NotInBox(library.KindPlugin, pc.Name, pc.Name))
	}
	for _, sk := range set.Skills {
		switch {
		case !layout.TakesLibrarySkills(), includeUser && bundleFailed:
			own = append(own, library.NotInBox(library.KindSkill, sk.Name, sk.Name))
		default:
			l.skills = append(l.skills, sk)
			skillLines = append(skillLines, library.NotInBox(library.KindSkill, sk.Name, sk.Name))
		}
	}
	if len(set.MCP) > 0 {
		var err error = errNoMCPFlag
		var doc []byte
		var d []bundle.Drop
		var kept map[string]bool
		if takes {
			if doc, d, err = composeLibraryMCP(bundles, !bundleFailed, grant, includeUser, bs, grantDrops, set.MCP); err == nil {
				kept, err = libServersKept(doc, set.MCP)
			}
		}
		if err != nil && takes {
			// err is not printed: a decode error can quote the user's MCP config.
			log.Printf("spawn %s: could not compose the library's MCP servers; they are left out", agent)
		}
		var left []bundle.Drop // the composition's lines for the servers it left out
		var keptServers []bundle.LibServer
		anyKept := false
		for _, s := range set.MCP {
			switch {
			case err != nil:
				own = append(own, library.NotInBox(library.KindMCP, s.Name, s.Entry))
			case kept[s.Name]:
				anyKept = true
				keptServers = append(keptServers, s)
				mcpLines = append(mcpLines, library.NotInBox(library.KindMCP, s.Name, s.Entry))
			default:
				for _, x := range d {
					// Every row for the pick that boxMCP's own drops lack, the
					// uncoded "replaced by token entry" one too: a replaced item
					// is recorded as a drop (design 6.3).
					if x.Kind == string(library.KindMCP) && x.Name == s.Name && !slices.ContainsFunc(plain.drops, func(p bundle.Drop) bool {
						// The plain plan has no Library, so its row has no Entry: one fact is one kind, server and words.
						return p.Kind == x.Kind && p.Name == x.Name && p.Reason == x.Reason
					}) {
						left = append(left, x)
						mcpLines = append(mcpLines, x)
					}
				}
			}
		}
		if anyKept {
			l.doc, l.mcpDrops, l.mcpKept, l.left = doc, d, keptServers, left
			// Only a name whose final server is still the pipe: a token entry's
			// or the image's server of its name replaces it (libServersKept).
			for _, g := range set.Grants {
				if slices.ContainsFunc(keptServers, func(k bundle.LibServer) bool { return k.Name == g.Name }) {
					l.grants = append(l.grants, g)
				}
			}
		} else {
			own, mcpLines = append(own, left...), nil
		}
	}
	l.plainDrops = plain.drops
	if len(l.plugins) > 0 && l.doc == nil && !slices.Contains(plain.args, "--mcp-config") {
		// A plugin's own .mcp.json servers start unless the agent loads only the
		// config it is given (--strict-mcp-config, design 19.1 item 2): with no
		// Library server kept and no config of its own, the session gets an
		// empty one, so libArgs adds both flags. Only what CuliBox composes runs.
		l.doc, l.mcpDrops = emptyMCPDoc(), plain.drops
	}
	// One plugin flag for the skills plugin and the Library's plugins: they
	// share the plugins folder.
	var pluginFlags []string
	if len(l.skills) > 0 || len(l.plugins) > 0 {
		pluginFlags = layout.LibraryPluginFlags(path.Join(l.pending, layout.LibraryPlugins))
	}
	l.args, l.fb = libArgs(plain.args, path.Join(l.pending, library.SessionMCPName), l.doc != nil, pluginFlags, len(l.plugins) > 0)
	l.own, l.mcpLines, l.skillLines = own, mcpLines, skillLines
	l.setLines()
	return l
}

// libFolder is how the layout lays a session's folder out: its plugins folder,
// and for an agent that takes Library skills, the skills plugin in it with its
// manifest.
func libFolder(layout bundle.Layout) library.Folder {
	f := library.Folder{Plugins: layout.LibraryPlugins}
	if layout.TakesLibrarySkills() {
		rel, body := layout.LibrarySkillsManifest()
		f.Skills, f.SkillsPlugin, f.SkillsFiles = layout.LibrarySkillsDir(), layout.LibrarySkillsPlugin, map[string][]byte{rel: body}
	}
	return f
}

// emptyMCPDoc is an MCP config with no server.
func emptyMCPDoc() []byte {
	doc, _ := bundle.MarshalSessionMCP(map[string]any{})
	return doc
}

// setLines sets the fallback's lines from the Library's.
func (l *libSession) setLines() {
	l.fb.lines = slices.Concat(l.own, l.mcpLines, l.skillLines, l.pluginLines)
}

// dropBrokered takes the Library servers that run the pipe out of a spawn
// whose box cannot reach the broker (libraryBroker): each is left out as not
// available in this box, and the session gets no grant, so the agent is never
// handed a pipe with no broker behind it. With other Library servers kept, the
// session keeps its own config without the pipes; with none, argv goes back
// to the MCP config it would have had without the Library, as libraryPlan
// does when no Library server survives. argv is not modified.
func (l *libSession) dropBrokered(argv []string) []string {
	if l == nil || len(l.grants) == 0 {
		return argv
	}
	var names []string
	for _, g := range l.grants {
		names = append(names, g.Name)
	}
	l.grants = nil
	for _, n := range names {
		nb := library.NotInBox(library.KindMCP, n, l.entryOf(n))
		l.own = append(l.own, nb)
		l.mcpLines = slices.DeleteFunc(l.mcpLines, func(d bundle.Drop) bool { return d == nb })
	}
	kept := slices.DeleteFunc(slices.Clone(l.mcpKept), func(k bundle.LibServer) bool { return slices.Contains(names, k.Name) })
	// A session with a plugin keeps a config of its own even with no Library
	// server left: the MCP config it would have had without the Library may
	// carry no --strict-mcp-config, which a plugin needs (libraryPlan).
	if len(kept) > 0 || len(l.plugins) > 0 {
		doc, err := withoutServers(l.doc, names)
		if err == nil {
			l.doc, l.mcpKept = doc, kept
			l.setLines()
			return argv
		}
		// The session's own config did not decode again: none of its Library
		// servers is kept.
		log.Printf("could not take the library's token servers out of a session's MCP config; its library servers are left out")
		for _, k := range kept {
			l.own = append(l.own, library.NotInBox(library.KindMCP, k.Name, k.Entry))
		}
		if len(l.plugins) > 0 {
			// The config stays in argv, empty: the plugins still need it.
			l.own = append(l.own, l.left...)
			l.doc, l.mcpDrops, l.mcpKept, l.mcpLines, l.left = emptyMCPDoc(), l.plainDrops, nil, nil, nil
			l.setLines()
			return argv
		}
	}
	l.own = append(l.own, l.left...)
	l.doc, l.mcpDrops, l.mcpKept, l.mcpLines, l.left = nil, nil, nil, nil, nil
	out := l.fb.applyMCP(argv)
	l.fb.mcpPath, l.fb.plainMCP, l.fb.addedMCP = "", "", false
	l.setLines()
	return out
}

// entryOf is the Library entry the kept server called name comes from.
func (l *libSession) entryOf(name string) string {
	if i := slices.IndexFunc(l.mcpKept, func(k bundle.LibServer) bool { return k.Name == name }); i >= 0 {
		return l.mcpKept[i].Entry
	}
	return name
}

// withoutServers is an MCP config doc without the named servers; every other
// key and server is kept as it was.
func withoutServers(doc []byte, names []string) ([]byte, error) {
	return library.WithoutServers(doc, names)
}

// needsBroker reports whether a session needs the broker: a binding, or a
// Library entry that needs a token (its grants). Bindings.Any is not widened
// for the Library: it also decides the egress mode, the box key and the
// credential note, which a Library entry must not change (design 6.5).
func needsBroker(bs config.Bindings, grants []config.LibraryGrant) bool {
	return bs.Any() || len(grants) > 0
}

// libraryKey is the box key's Library identity for a spawn with grants
// (box.BoxKey.Library): a hash of the grants' server names, addresses, hosts
// and token entry names, in name order. A grant whose Entry names another
// entry than its server (several servers of one entry) adds the entry, and a
// grant whose token the project chose adds a marker; a default grant adds
// neither, so a project's box keeps its name across the upgrade. Two projects
// share a box only when these (and their bindings) are the same, so no session
// in a box can read a broker token that reaches entries its own project did not
// turn on. The time an entry was added is left out: an entry removed and added
// again with the same address and token reaches nothing more, and the broker
// refuses the old grant at every exchange (it compares the time), so a re-add
// must not move the project to a box with a new home. "" without grants.
func libraryKey(grants []config.LibraryGrant) string {
	if len(grants) == 0 {
		return ""
	}
	gs := slices.Clone(grants)
	slices.SortFunc(gs, func(a, b config.LibraryGrant) int { return strings.Compare(a.Name, b.Name) })
	h := sha256.New()
	for _, g := range gs {
		for _, f := range []string{g.Name, g.URL, g.Host, g.Token} {
			fmt.Fprintf(h, "%d:%s\x00", len(f), f)
		}
		// The tags hold a ":" no name holds and start with a letter, so they
		// cannot be read as the next field's "<len>:" prefix.
		if g.Entry != "" && g.Entry != g.Name {
			fmt.Fprintf(h, "entry:%s\x00", g.Entry)
		}
		if g.Chosen {
			fmt.Fprint(h, "chosen\x00")
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// libraryBroker is the box step's broker part for a spawn with no binding
// whose Library servers include the pipe (l.grants): it takes a reference on
// the box's broker socket and returns its mount, marked optional, so that the
// socket alone never refuses a spawn. When the box cannot reach the broker (no
// broker, no box name, the socket refused, or a live box started without the
// socket mount, which would refuse the spawn) the pipe servers are dropped
// instead (dropBrokered) and nothing is held. On macOS AcquireBox gives no
// mount (the box reaches the broker through the relay): nothing to check.
// held reports a reference the caller must give back (ReleaseBox).
func libraryBroker(brk BrokerHooks, boxes Boxes, l *libSession, boxName, agent string, argv []string) (out []string, mounts []box.Mount, held bool) {
	if l == nil || len(l.grants) == 0 {
		return argv, nil, false
	}
	why := ""
	switch {
	case brk == nil:
		why = "no broker runs"
	case boxName == "":
		why = errNoBoxName.Error()
	default:
		sm, err := brk.AcquireBox(boxName)
		if err != nil {
			why = fmt.Sprintf("its box's broker socket: %v", err)
			break
		}
		lc, ok := boxes.(LiveMountChecker)
		if ok && slices.ContainsFunc(sm, func(mt box.Mount) bool { return lc.LiveWithout(boxName, mt.Box) }) {
			brk.ReleaseBox(boxName)
			why = "box " + boxName + " was started without the broker socket mount (it gets it when it is recreated)"
			break
		}
		mounts = slices.Clone(sm) // never write into the hooks' own array
		for i := range mounts {
			mounts[i].Optional = true
		}
		return argv, mounts, true
	}
	log.Printf("spawn %s: %s; its library servers that need a token are left out", agent, why)
	return l.dropBrokered(argv), nil, false
}

// withLibraryBroker is env with the broker's address and the session's token,
// for a session with no binding whose Library servers run the pipe. Only those
// two names are stripped (R15): a profile's own AWS_PROFILE or region is not
// the broker's to take, as it is for a bound session.
func withLibraryBroker(env []string, brk BrokerHooks, id, nonce string) []string {
	benv := brk.BrokerEnv()
	strip := []string{brokerTokenEnv}
	for _, kv := range benv {
		if i := strings.IndexByte(kv, '='); i > 0 {
			strip = append(strip, kv[:i])
		}
	}
	env = withoutEnv(env, strip)
	env = append(env, benv...)
	return append(env, brokerTokenEnv+"="+brk.Token(id, nonce))
}

var errNoMCPFlag = errors.New("the agent takes no MCP config")

// libServersKept reports, per Library server, whether the composed config doc
// holds it as the Library gave it: not left out by the probe or the reach
// check, and not replaced by a token entry's or the image's server of its name.
func libServersKept(doc []byte, lib []bundle.LibServer) (map[string]bool, error) {
	var d struct {
		MCPServers map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		return nil, err
	}
	kept := make(map[string]bool, len(lib))
	for _, n := range bundle.LibraryLoaded(d.MCPServers, lib) {
		kept[n] = true
	}
	return kept, nil
}

// composeLibraryMCP composes a Library session's MCP config the way boxMCP
// composes a token session's: through the bundle when there is one (its
// servers, the image's, its probe of the programs), else from the token entries
// and the Library alone, unprobed. A bound box leaves out what its websites
// refuse. grantDrops is the bundle grant's.
func composeLibraryMCP(bundles Bundles, haveBundle bool, grant *bundle.Grant, includeUser bool, bs config.Bindings,
	grantDrops []bundle.Drop, lib []bundle.LibServer) ([]byte, []bundle.Drop, error) {
	entries, tdrops := tokenServers(bs, grantDrops)
	var reach bundle.Reach
	if bs.Any() {
		reach = mcpReach(bs)
	}
	if bundles != nil && haveBundle {
		sm, err := bundles.SessionMCPLib(grant, includeUser, tdrops, entries, lib, reach)
		return sm.Doc, sm.Drops, err
	}
	servers, drops, _ := bundle.ComposeLibraryReach(nil, nil, nil, tdrops, entries, lib, boxEntryLauncher, reach)
	doc, err := bundle.MarshalSessionMCP(servers)
	return doc, drops, err
}

// libArgs is args with the Library's flags: the config's path as the
// --mcp-config value (or that flag and --strict-mcp-config added when args had
// none) when doc, then the layout's plugin flags (the skills plugin's and the
// Library plugins' folder). With strict (a Library plugin, not only skills),
// --strict-mcp-config is added when args still lack it (a profile's own
// --mcp-config), so a plugin's own servers never start. The fallback undoes
// exactly that. args is not modified.
func libArgs(args []string, mcpPath string, doc bool, pluginFlags []string, strict bool) ([]string, libFallback) {
	out := slices.Clone(args)
	var fb libFallback
	if doc {
		fb.mcpPath = mcpPath
		if i := slices.Index(out, "--mcp-config"); i >= 0 && i+1 < len(out) {
			fb.plainMCP = out[i+1]
			out[i+1] = mcpPath
		} else {
			fb.addedMCP = true
			out = append(out, "--mcp-config", mcpPath, "--strict-mcp-config")
		}
	}
	if len(pluginFlags) > 0 {
		fb.addPlugins = slices.Clone(pluginFlags)
		out = append(out, pluginFlags...)
		if strict && !slices.Contains(out, "--strict-mcp-config") {
			fb.addStrict = true
			out = append(out, "--strict-mcp-config")
		}
	}
	return out, fb
}

// libFallback takes a session's Library flags out again, for a box that cannot
// show its folder (a live box started before the mount existed, or a folder
// that could not be made): the agent gets the args it would have had with no
// Library, and lines (the Library's, after boxMCP's own drops) say that each
// entry it would have had is not available in this box. An entry already left
// out for its own reason keeps that line.
type libFallback struct {
	mcpPath, plainMCP string   // the config's path in argv, and the value it replaced
	addedMCP          bool     // the Library added --mcp-config <mcpPath> --strict-mcp-config
	addPlugins        []string // the layout's plugin flags, as added
	addStrict         bool     // with addPlugins, the Library added --strict-mcp-config alone
	lines             []bundle.Drop
}

// apply returns argv without the Library's flags. argv is not modified.
func (f *libFallback) apply(argv []string) []string {
	return f.applyStrict(deleteRun(f.applyMCP(argv), f.addPlugins))
}

// applyStrict deletes the --strict-mcp-config the Library added alone for its
// plugins, in place.
func (f *libFallback) applyStrict(argv []string) []string {
	if !f.addStrict {
		return argv
	}
	return deleteRun(argv, []string{"--strict-mcp-config"})
}

// applyMCP returns argv without the Library's MCP config flag: the value it
// replaced, or none. argv is not modified.
func (f *libFallback) applyMCP(argv []string) []string {
	out := slices.Clone(argv)
	if f.mcpPath != "" {
		if f.addedMCP {
			out = deleteRun(out, []string{"--mcp-config", f.mcpPath, "--strict-mcp-config"})
		} else if i := slices.Index(out, f.mcpPath); i > 0 && out[i-1] == "--mcp-config" {
			out[i] = f.plainMCP
		}
	}
	return out
}

// deleteRun deletes the first run of elements equal to run from s, in place.
func deleteRun(s, run []string) []string {
	if len(run) == 0 {
		return s
	}
	for i := 0; i+len(run) <= len(s); i++ {
		if slices.Equal(s[i:i+len(run)], run) {
			return slices.Delete(s, i, i+len(run))
		}
	}
	return s
}

// libAtBox is what the box step decided for a spawn.
type libAtBox struct {
	mount *box.Mount    // the box's Library mount; nil when its folder could not be made
	argv  []string      // the agent's argv
	drops []bundle.Drop // the session's drops
	// lines is the Library's part of drops, after the MCP drops: when the MCP
	// config is not the Library's, they follow boxMCP's, whatever #409 C7 makes
	// of those.
	lines   []bundle.Drop
	ownsMCP bool // the session's MCP config is the one in its Library folder
	written bool // the session's folder was written (End removes it)
	// mcp, skills and plugins are the Library entries the session really has: the
	// servers its config holds and the skills and plugins that were copied. Empty with the fallback
	// and when nothing loaded. They name what the start note says (guidance.go),
	// a skill under the name the agent lists it by (skillAs, nil: its own).
	mcp     []libName
	skills  []string
	plugins []string
	skillAs func(string) string
	// grants are the grants of the pipe servers in that config: none with the
	// fallback (Session.Library).
	grants []config.LibraryGrant
}

var errNoBoxName = errors.New("its box has no name")

// libraryAtBox is the second half, once the box is named and the session id is
// known, before Wrap. Every boxed spawn asks for the box's mount, whatever its
// bin and picks: the mounts are the box's and fixed when it starts. Then the
// session's folder is written and argv names it; or, in a box that cannot show
// it (a live box started without the mount, a folder that could not be made or
// written), argv goes back to the no-Library args, nothing is written, and the
// Library's lines are the fallback's. drops is boxMCP's. Never a refusal
// (Review Focus 5): the one error is an argv that does not carry the Library's
// flags as they were given.
func libraryAtBox(h LibraryHooks, l *libSession, boxes Boxes, boxName, id, agent string, argv []string, drops []bundle.Drop) (libAtBox, error) {
	out := libAtBox{argv: argv, drops: drops}
	sessions := h.Sessions()
	mountErr := errNoBoxName
	if boxName != "" {
		var mt box.Mount
		if mt, mountErr = sessions.BoxMount(boxName); mountErr == nil {
			out.mount = &mt
		}
	}
	if mountErr != nil {
		log.Printf("spawn %s: no library folder for its box: %v", agent, mountErr)
	}
	if l == nil {
		return out, nil
	}
	if !l.content() {
		out.lines = l.own
		out.drops = slices.Concat(drops, out.lines)
		return out, nil
	}
	var left []bundle.Drop
	why := ""
	if mountErr != nil {
		why = "its box has no library folder"
	} else if lc, ok := boxes.(LiveMountChecker); ok && lc.LiveWithout(boxName, bundle.BoxLibraryDir) {
		why = "box " + boxName + " was started without the library mount (it gets it when it is recreated)"
	} else {
		doc := l.doc
		if doc != nil {
			// The config names the pending folder; the session's own takes its
			// place before anything is written, as it does in argv below.
			// ReplaceAll leaves no trace of it, so no check follows: one for the
			// generic ".pending-" marker would let a plugin's own words in its
			// server's args refuse the whole spawn (Review Focus 5).
			doc = bytes.ReplaceAll(doc, []byte(l.pending), []byte(path.Join(bundle.BoxLibraryDir, id)))
		}
		var err error
		if left, err = sessions.Write(boxName, id, l.folder, l.skills, l.plugins, doc); err != nil {
			log.Printf("spawn %s: writing its library folder: %v", agent, err)
			why = "its library folder could not be written"
		}
	}
	if why != "" {
		out.argv, out.lines = l.fb.apply(argv), l.fb.lines
		if errors.Is(mountErr, library.ErrNotShared) {
			out.lines = notSharedLines(out.lines)
		}
		out.drops = slices.Concat(drops, out.lines)
		log.Printf("spawn %s: %s; its library entries are left out", agent, why)
	} else {
		a := argv
		skillsLeft, pluginsLeft := leftOf(left, library.KindSkill), leftOf(left, library.KindPlugin)
		noPlugin := len(pluginsLeft) == len(l.plugins)
		if len(l.plugins) > 0 && noPlugin {
			a = l.fb.applyStrict(slices.Clone(a)) // no plugin made it: nothing needs the strict config
		}
		if noPlugin && len(skillsLeft) == len(l.skills) {
			a = deleteRun(slices.Clone(a), l.fb.addPlugins) // nothing made it: no folder to point at
		}
		out.argv = placeLibraryDir(a, l.pending, path.Join(bundle.BoxLibraryDir, id))
		out.lines = slices.Concat(l.own, left)
		if l.doc != nil {
			drops = l.mcpDrops
		}
		out.drops = slices.Concat(drops, out.lines)
		out.ownsMCP, out.written = l.doc != nil, true
		// The servers of a plugin that did not make it are not in the written
		// config (Sessions.Write), so they are not loaded either.
		var goneServers []string
		for _, pc := range l.plugins {
			if slices.Contains(pluginsLeft, pc.Name) {
				goneServers = append(goneServers, pc.Servers...)
			}
		}
		if l.doc != nil {
			for _, k := range l.mcpKept {
				if !slices.Contains(goneServers, k.Name) {
					out.mcp = append(out.mcp, libName{Name: k.Name, Prod: k.Prod})
				}
			}
			out.grants = slices.Clone(l.grants)
		}
		for _, sk := range l.skills {
			if !slices.Contains(skillsLeft, sk.Name) && !slices.Contains(out.skills, sk.Name) {
				out.skills = append(out.skills, sk.Name)
			}
		}
		out.skillAs = l.skillAs
		for _, pc := range l.plugins {
			if !slices.Contains(pluginsLeft, pc.Name) && !slices.Contains(out.plugins, pc.Name) {
				out.plugins = append(out.plugins, pc.Name)
			}
		}
	}
	if slices.ContainsFunc(out.argv, func(a string) bool { return strings.Contains(a, l.pending) }) {
		return out, fmt.Errorf("spawn %s: the agent command does not carry the library flags as they were given; not starting", agent)
	}
	return out, nil
}

// leftOf is the names of the drops of kind k: the skills or plugins Write left
// out. A skill and a plugin may share a name, so the kind decides.
func leftOf(left []bundle.Drop, k library.Kind) []string {
	var out []string
	for _, d := range left {
		if d.Kind == string(k) {
			out = append(out, d.Name)
		}
	}
	return out
}

// notSharedLines is lines with each "not available in this box" line (what the
// fallback says of an entry the box cannot show) worded as what it is: the box
// VM does not share the Library folder yet, and one apply fixes it. The lines
// of another cause (a missing token, a host skill) keep their own words.
func notSharedLines(lines []bundle.Drop) []bundle.Drop {
	out := slices.Clone(lines)
	for i, d := range out {
		if d.Code == bundle.CodeImage {
			out[i] = library.NotShared(library.Kind(d.Kind), d.Name, d.Entry)
		}
	}
	return out
}

// placeLibraryDir returns argv with the pending folder, and every path in it,
// replaced by the session's folder. argv is not modified.
func placeLibraryDir(argv []string, pending, dir string) []string {
	out := slices.Clone(argv)
	for i, a := range out {
		if a == pending {
			out[i] = dir
		} else if rest, ok := strings.CutPrefix(a, pending+"/"); ok {
			out[i] = dir + "/" + rest
		}
	}
	return out
}

// libOptional marks the session-MCP mount optional for a session whose MCP
// config is its Library one: that mount serves the box's other sessions, so a
// live box without it (#409 C7) is no reason to refuse or to undo this one.
func libOptional(mounts []box.Mount) []box.Mount {
	out := slices.Clone(mounts)
	for i := range out {
		if out[i].Box == bundle.BoxSessionMCPDir {
			out[i].Optional = true
		}
	}
	return out
}

// endLibrary removes a boxed session's Library folder, if it has one.
func (m *Manager) endLibrary(boxName, id string) {
	m.mu.Lock()
	h := m.library
	m.mu.Unlock()
	if h != nil && boxName != "" {
		h.Sessions().End(boxName, id)
	}
}

// LibraryPreview is what a project's next boxed session would do with its
// Library picks: the servers and skills it would load, by name, and the coded drops (the
// reasons the user can act on) for those it would leave out. An entry replaced
// by a token entry's or the image's server of its name is neither: that row is
// uncoded and shows nowhere in New session. Remote is the loaded entries that
// CuliBox reaches for the box with a token (a bearer entry's grant, in MCP
// order): the name and the host only, for the line "<name> through CuliBox".
type LibraryPreview struct {
	MCP    []LibraryPreviewMCP
	Skills []string
	// SkillCalls is what to type for each of Skills, by its name; only in the
	// preview of a Host session (PreviewHostLibrary).
	SkillCalls map[string]string
	Plugins    []string
	LeftOut    []bundle.Drop
	Remote     []config.LibraryGrant
	// PluginServers maps the name of each server a loaded plugin brings to that
	// plugin. A row of MCP or LeftOut whose name is a key and whose entry is the
	// value is the plugin's, not a stand-alone entry's.
	PluginServers map[string]string
	// Folders are the folders of programs that load, and Tools the tools of the
	// tool store that do (PreviewTools), for a program that takes no other Library
	// content too.
	Folders []ToolFolder
	Tools   []library.LoadedTool
}

// OwnsServer reports whether the server of this name and Library entry is one
// a plugin of the preview brings.
func (p LibraryPreview) OwnsServer(name, entry string) bool {
	plugin, ok := p.PluginServers[name]
	return ok && plugin == entry
}

// LibraryPreviewMCP is a server the preview says loads: its name, and the
// Library entry it comes from (an entry given several tokens makes several
// servers, none of them named for it).
//
// Plugin is true for a server a plugin brings (Entry is then the plugin's
// name), so a screen draws it under the plugin and never as a stand-alone entry.
type LibraryPreviewMCP struct {
	Name, Entry string
	Plugin      bool
}

// LibraryPreviewer is what the preview reads of the bundle provider: it never
// builds or probes.
type LibraryPreviewer interface {
	PreviewLibraryMCP(includeUser bool, entries []bundle.EntryServer, lib []bundle.LibServer, reach bundle.Reach) (loaded []string, drops []bundle.Drop)
}

// previewFolder stands for the session's folder in a preview, which has none:
// plugin servers are composed with paths under it, as a spawn's are under its
// pending folder.
const previewFolder = ".preview"

// PreviewLibrary is what libraryPlan decides for a session of bin, account acct
// and bindings bs with these picks, for a box that can show the session's
// Library folder, without writing or probing anything (design section 6.3). It
// resolves the picks as the spawn does, composes the servers as boxMCP and the
// spawn do (token entries, the image's, a bound box's reach check, the programs
// the last bundle's probe found). Left out for a box that was started
// without the Library mount, for a bundle that fails to build and for a skill
// whose copy fails its check are known only to the spawn. src is nil with the
// bundle off. Only coded drops are in LeftOut; a Library server's drops come
// from its own name, never the user's other servers'. broker is whether a
// broker runs, as the spawn passes it.
func PreviewLibrary(src LibraryPreviewer, lib LibraryHooks, bin string, acct account.Resolved, bs config.Bindings, picks []config.LibraryPick, broker bool, tools map[string]library.MCPTool) (LibraryPreview, error) {
	var out LibraryPreview
	takes := takesMCPConfig(bin)
	layout, _ := bundle.LayoutFor(bin)
	if lib == nil || len(picks) == 0 || !takesLibrary(bin, layout) {
		return out, nil
	}
	includeUser := acct.InheritPersonal
	set := lib.Resolve(picks, bs, boxEntryLauncher, broker, path.Join(bundle.BoxLibraryDir, previewFolder, layout.LibraryPlugins), tools)
	left := slices.Clone(set.Drops)
	for _, pc := range set.Plugins {
		if layout.LibraryPluginFlags == nil || !takes || bundle.ReservedPluginName(pc.Name) {
			left = append(left, library.NotInBox(library.KindPlugin, pc.Name, pc.Name))
			set.DropServers(pc.Servers)
			continue
		}
		out.Plugins = append(out.Plugins, pc.Name)
		for _, n := range pc.Servers {
			if out.PluginServers == nil {
				out.PluginServers = map[string]string{}
			}
			out.PluginServers[n] = pc.Name
		}
	}
	for _, sk := range set.Skills {
		switch {
		case !layout.TakesLibrarySkills():
			left = append(left, library.NotInBox(library.KindSkill, sk.Name, sk.Name))
		default:
			out.Skills = append(out.Skills, sk.Name)
		}
	}
	if len(set.MCP) > 0 {
		var loaded []string
		var drops []bundle.Drop
		if takes {
			entries, _ := tokenServers(bs, nil)
			var reach bundle.Reach
			if bs.Any() {
				reach = mcpReach(bs)
			}
			if src != nil {
				loaded, drops = src.PreviewLibraryMCP(includeUser, entries, set.MCP, reach)
			} else {
				servers, d, _ := bundle.ComposeLibraryReach(nil, nil, nil, nil, entries, set.MCP, boxEntryLauncher, reach)
				loaded, drops = bundle.LibraryLoaded(servers, set.MCP), d
			}
		}
		for _, s := range set.MCP {
			switch {
			case !takes:
				left = append(left, library.NotInBox(library.KindMCP, s.Name, s.Entry))
			case slices.Contains(loaded, s.Name):
				out.MCP = append(out.MCP, LibraryPreviewMCP{Name: s.Name, Entry: s.Entry, Plugin: out.OwnsServer(s.Name, s.Entry)})
				if i := slices.IndexFunc(set.Grants, func(g config.LibraryGrant) bool { return g.Name == s.Name }); i >= 0 {
					out.Remote = append(out.Remote, set.Grants[i])
				}
			default:
				for _, d := range drops {
					if d.Kind == string(library.KindMCP) && d.Name == s.Name && d.Code != "" {
						left = append(left, d)
					}
				}
			}
		}
	}
	for _, d := range left {
		if d.Code != "" {
			out.LeftOut = append(out.LeftOut, d)
		}
	}
	return out, nil
}
