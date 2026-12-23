package session

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/reach"
)

// LaunchFacts is what a start could reach and in which permission mode it ran,
// kept so a later start of the same conversation can be compared with it. Names
// and digests only, never a value.
//
// HostKeeps and HostDrops are what the person confirms for a Host run: the kinds
// of credentials it keeps ("AWS", "GitHub", "token") and what it goes without
// (config.HostDrops). Empty for a box.
type LaunchFacts struct {
	Permission string    `json:"permission,omitempty"`
	Reach      reach.Set `json:"reach"`
	HostKeeps  []string  `json:"host_keeps,omitempty"`
	HostDrops  []string  `json:"host_drops,omitempty"`
}

// ReachResolver is implemented by launchers that know what a project itself hands
// its agent (launcher.ReachFacts) and the permission mode of a spawn. Optional,
// like BinResolver: without it the facts lack those, so the launcher in use has
// it (asserted below).
type ReachResolver interface {
	ReachFor(spec launcher.SpawnSpec) (launcher.ReachFacts, error)
	PermissionModeFor(spec launcher.SpawnSpec) string
}

// LibraryEntries is the part of the Library hooks that says what an entry is now,
// from memory. LibraryHooks.Resolve is not it: that looks at the disk, and
// leaves entries out while the credential store is locked.
type LibraryEntries interface {
	Entries() []library.Entry
	TokenEntries() []config.StaticToken
}

// A missing method would silently take items out of every start's facts.
var (
	_ ReachResolver  = (*launcher.AgentLauncher)(nil)
	_ LibraryEntries = library.SpawnHooks{}
)

// launchFacts is what a start of spec can reach now. It asks the resolvers spawn
// asks, and it is the one place that answers this, for a start and for the
// comparison with an earlier one. spec.Runtime is the tier spawn decided and
// spec.Account the account. An error is a resolver's, worded as spawn words it;
// the other refusals of a start stay spawn's.
//
// It reads memory only. The project can be saved in between its reads, so a
// caller that acts on the answer asks again.
func (m *Manager) launchFacts(spec launcher.SpawnSpec) (LaunchFacts, error) {
	var f LaunchFacts
	boxed := spec.Runtime == config.RuntimeBox
	if !boxed && spec.Runtime != config.RuntimeHost {
		// Read as Host, a box would lose its websites and folders here.
		return f, fmt.Errorf("session: the reach of a start with no tier (%q)", spec.Runtime)
	}
	refuse := func(prefix string, err error) error {
		if !boxed {
			return hostBindRefusal(prefix+err.Error(), err)
		}
		return fmt.Errorf("%w: %s%w", box.ErrBoxUnavailable, prefix, err)
	}
	profile := fmt.Sprintf("profile %q: ", spec.Agent)

	var items []reach.Item
	add := func(i reach.Item) { items = append(items, i) }

	if r, ok := m.launcher.(ReachResolver); ok {
		p, err := r.ReachFor(spec)
		if err != nil {
			return f, err
		}
		f.Permission = r.PermissionModeFor(spec)
		items = append(items, projectItems(p, boxed)...)
	}

	var bs config.Bindings
	var err error
	if r, ok := m.launcher.(AWSResolver); ok {
		bs.AWS = r.AWSFor(spec.Agent)
	}
	if r, ok := m.launcher.(GitHubResolver); ok {
		bs.GitHub = r.GitHubFor(spec.Agent)
	}
	if r, ok := m.launcher.(AWSConnResolver); ok {
		if bs.AWSConns, err = r.AWSConnectionsFor(spec.Agent); err != nil {
			return f, refuse("", err) // it names the project
		}
	}
	if r, ok := m.launcher.(TokenResolver); ok {
		if bs.Tokens, bs.PATs, err = r.TokensFor(spec.Agent); err != nil {
			return f, refuse("", err)
		}
	}

	if !boxed {
		if r, ok := m.launcher.(HostDropsResolver); ok {
			if f.HostDrops, err = r.HostDropsFor(spec.Agent); err != nil {
				return f, err
			}
			guard, err := r.HostGuardrailFor(spec.Agent)
			if err != nil {
				return f, err
			}
			for _, g := range guard {
				f.HostKeeps = append(f.HostKeeps, strings.TrimSuffix(g, " binding"))
			}
		}
		// The kinds taken from this machine's own login never go through a
		// binding (spawn drops them the same way, the default pick included).
		own, err := launcher.NormalizeHostOwnLogin(spec.HostOwnLogin)
		if err != nil {
			return f, profileRefusal(spec.Agent, err.Error())
		}
		if spec.HostOwnLoginDefault && len(own) == 0 {
			own = defaultOwnLogin(boundOwnLoginKinds(bs.AWS, bs.AWSConns, bs.GitHub, bs.PATs), m.ownLogins())
		}
		if slices.Contains(own, launcher.OwnLoginGitHub) {
			bs.GitHub, bs.PATs = nil, nil
		}
		if slices.Contains(own, launcher.OwnLoginAWS) {
			bs.AWS, bs.AWSConns = nil, nil
		}
		f.Reach = reach.Of(append(items, bindingItems(bs)...))
		return f, nil
	}

	if r, ok := m.launcher.(EgressResolver); ok {
		bs.EgressAllow, bs.EgressOpen = r.EgressFor(spec.Agent)
	}
	items = append(items, bindingItems(bs)...)

	m.mu.Lock()
	fenced, bundled, lib := m.egressAll, m.bundles != nil, m.library
	m.mu.Unlock()
	add(webItem(bs, fenced))

	if r, ok := m.launcher.(ContextResolver); ok {
		paths, err := r.ContextPathsFor(spec.Agent)
		if err != nil {
			return f, refuse(profile, err)
		}
		for _, p := range paths {
			add(folderItem(p, "read"))
		}
	}
	// false: this start works in the person's own folder, as if the project had
	// no private copy.
	if r, ok := m.launcher.(CloneResolver); ok && (spec.Clone == nil || *spec.Clone) {
		cl, err := r.CloneFor(spec.Agent)
		if err != nil {
			return f, refuse(profile, err)
		}
		if cl != nil {
			items = append(items, copyItems(*cl)...)
		}
	}

	acct := account.DefaultResolved("")
	if r, ok := m.launcher.(AccountForResolver); ok {
		if acct, err = r.AccountFor(spec); err != nil {
			return f, err
		}
	}
	if acct.InheritPersonal && bundled {
		importsOff := false
		if r, ok := m.launcher.(ImportsResolver); ok {
			importsOff = r.ImportsOffFor(spec.Agent)
		}
		add(reach.Item{Kind: reach.Personal, Digest: reach.Digest("imports off", strconv.FormatBool(importsOff))})
	}

	if r, ok := m.launcher.(LibraryResolver); ok && lib != nil {
		if picks := r.LibraryFor(spec.Agent); len(picks) > 0 {
			items = append(items, libraryItems(picks, lib)...)
		}
	}
	f.Reach = reach.Of(items)
	return f, nil
}

// projectItems is what the project itself hands the agent.
func projectItems(p launcher.ReachFacts, boxed bool) []reach.Item {
	out := []reach.Item{{Kind: reach.Program, Digest: reach.Digest(append([]string{p.Bin}, p.Args...)...)}}
	// On Host the variables start from CuliBox's own, or not (Base), so there is
	// always something to compare.
	if len(p.Env) > 0 || !boxed {
		parts := []string{p.Base}
		for _, k := range slices.Sorted(maps.Keys(p.Env)) {
			parts = append(parts, k, p.Env[k])
		}
		out = append(out, reach.Item{Kind: reach.Env, Digest: reach.Digest(parts...)})
	}
	for _, n := range p.Secrets {
		out = append(out, reach.Item{Kind: reach.Secret, Name: n, Digest: reach.Digest(n)})
	}
	for _, o := range p.Options {
		out = append(out, reach.Item{Kind: reach.Option, Name: o.Label, Digest: reach.Digest(o.Value...)})
	}
	return out
}

// bindingItems is the credentials of bs, without its websites (webItem).
func bindingItems(bs config.Bindings) []reach.Item {
	var out []reach.Item
	if b := bs.AWS; b != nil {
		out = append(out, reach.Item{Kind: reach.AWS, Name: b.Label, Write: b.Elevate != nil, Digest: b.Hash()})
	}
	for _, c := range bs.AWSConns {
		c.Description = ""
		out = append(out, reach.Item{Kind: reach.AWS, Name: c.Name, Write: c.Elevate != nil || c.FullAccess(), Digest: c.DefHash()})
	}
	if g := bs.GitHub; g != nil {
		write := slices.Contains(slices.Collect(maps.Values(g.EffectivePermissions())), "write")
		out = append(out, reach.Item{Kind: reach.GitHub, Write: write, Digest: g.Hash()})
	}
	for _, t := range bs.Tokens {
		out = append(out, tokenItem("token", t))
	}
	for _, t := range bs.PATs {
		out = append(out, tokenItem("pat", t))
	}
	return out
}

func tokenItem(role string, t config.StaticToken) reach.Item {
	return reach.Item{Kind: reach.Token, Name: t.Name, Digest: reach.Digest(append([]string{role}, tokenParts(t)...)...)}
}

// tokenParts is the definition of a token entry. DefHash leaves out where the
// value lives; it is in here, since an entry that points at another stored value
// is another credential. A new value in the same place is not seen: nothing of a
// value is kept.
func tokenParts(t config.StaticToken) []string {
	t.Description = ""
	v := t.Value
	return []string{t.DefHash(), v.Type, v.Path, v.Var, v.ID}
}

// webItem is the websites a box reaches: the project's list, or every one. A
// box without a binding reaches every one whatever the project says (spawn), so
// the item is always there: a project that loses its last binding opens its box.
// fenced is whether such a box still goes through the egress proxy.
func webItem(bs config.Bindings, fenced bool) reach.Item {
	i := reach.Item{Kind: reach.Web, Write: bs.EgressOpen || !bs.Any()}
	parts := []string{"fenced", strconv.FormatBool(fenced || bs.Any()), "open", strconv.FormatBool(i.Write)}
	if !i.Write {
		hosts := slices.Clone(bs.EgressAllow)
		slices.Sort(hosts)
		parts = append(parts, slices.Compact(hosts)...)
	}
	i.Digest = reach.Digest(parts...)
	return i
}

// folderItem is a folder of this machine that a box reads. use says for what, so
// a folder that is shared in two ways changes when one of them goes.
func folderItem(path, use string) reach.Item {
	name := path
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rel, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
			name = "~/" + rel
		}
	}
	return reach.Item{Kind: reach.Folder, Name: name, Digest: reach.Digest(path, "ro", use)}
}

// copyItems is a private copy: the folders of its repository it shows, and what
// it does with the work, which can reach the person's own checked-out branch.
func copyItems(cl config.Clone) []reach.Item {
	out := []reach.Item{{Kind: reach.Copy, Digest: reach.Digest(cl.Of,
		"returns by itself", strconv.FormatBool(!cl.NoAutoReturn), "merges home", strconv.FormatBool(cl.MergeHome))}}
	for _, s := range cl.Shares {
		out = append(out, folderItem(filepath.Join(cl.Of, s), "copy"))
	}
	return out
}

// libraryItems is the Library entries the project turned on, without those the
// Library does not have: the session goes without them. Hooks that cannot say
// what an entry is (LibraryEntries) give items that stand for the picks alone.
func libraryItems(picks []config.LibraryPick, h LibraryHooks) []reach.Item {
	le, known := h.(LibraryEntries)
	var entries []library.Entry
	var tokens []config.StaticToken
	if known {
		entries, tokens = le.Entries(), le.TokenEntries()
	}
	var out []reach.Item
	for _, p := range picks {
		if !known {
			out = append(out, libraryItem(p, nil, nil))
			continue
		}
		i := slices.IndexFunc(entries, func(e library.Entry) bool { return string(e.Kind) == p.Kind && e.Name == p.Name })
		if i >= 0 {
			out = append(out, libraryItem(p, &entries[i], tokens))
		}
	}
	return out
}

// libraryItem is the entry e of the pick p (nil: not known); all is every token
// entry.
//
// What the person updates by hand is not in it: the version, and the branch or
// tag it follows. What is: where the entry comes from, the address and command
// line of its server, and the tokens it is started with.
func libraryItem(p config.LibraryPick, e *library.Entry, all []config.StaticToken) reach.Item {
	name := p.Kind
	if p.Kind == config.LibraryKindMCP {
		name = "server"
	}
	tokens := slices.Sorted(slices.Values(p.Tokens))
	var parts []string
	if e != nil {
		if e.Kind == library.KindFolder {
			return folderItem(e.Source.Path, "programs")
		}
		if len(tokens) == 0 && e.Needs.Token != "" {
			tokens = []string{e.Needs.Token} // what a server with no choice starts with
		}
		s := e.Source
		parts = append(parts, e.Origin, s.Type, s.Repo, s.Path, s.URL, s.Tool, s.Command, reach.Digest(s.Args...),
			e.Needs.Provider, e.Needs.Auth, reach.Digest(e.Needs.Hosts...), reach.Digest(pluginServers(*e)...))
	}
	for _, n := range tokens {
		parts = append(parts, "token", n)
		// It need not be one of the project's own, so no other item has it.
		if t, ok := config.TokenByName(all, n); ok {
			parts = append(parts, tokenParts(t)...)
		}
	}
	return reach.Item{Kind: reach.Library, Name: name + " " + p.Name, Digest: reach.Digest(parts...)}
}

// pluginServers is the remote servers a plugin declares, by name and address,
// sorted. An update that keeps them is a version like any other.
func pluginServers(e library.Entry) []string {
	if e.Version.Inventory == nil || e.Version.Inventory.Plugin == nil {
		return nil
	}
	var out []string
	for _, s := range e.Version.Inventory.Plugin.MCP {
		var c struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(s.Config, &c) // no address then, only the host
		if s.Host != "" || c.URL != "" {
			out = append(out, reach.Digest(s.Name, s.Host, c.URL))
		}
	}
	slices.Sort(out)
	return out
}

// changes is what differs in now, in words, the most serious first; nil when it
// is the same start.
func (f LaunchFacts) changes(now LaunchFacts) []string {
	out := reach.Diff(f.Reach, now.Reach)
	if f.Permission != now.Permission {
		s := "Permission mode is now " + config.PermissionModeLabel(now.Permission)
		if now.Permission == config.BypassMode {
			out = slices.Insert(out, 0, s)
		} else {
			out = append(out, s)
		}
	}
	host := func(was, now []string, format string) {
		for _, x := range now {
			if !slices.Contains(was, x) {
				if x == "token" {
					x = "a token"
				}
				out = append(out, fmt.Sprintf(format, x))
			}
		}
	}
	host(f.HostKeeps, now.HostKeeps, "This Host run now uses %s")
	host(f.HostDrops, now.HostDrops, "This Host run would now drop %s")
	host(now.HostKeeps, f.HostKeeps, "This Host run no longer uses %s")
	host(now.HostDrops, f.HostDrops, "This Host run no longer drops %s")
	return out
}
