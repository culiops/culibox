package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/library"
	"github.com/culiops/culibox/internal/reach"
)

// factsRig is all that decides what a start can reach, for the real launcher.
type factsRig struct {
	agent     config.AgentConfig
	conns     []config.AWSConnection
	tokens    []config.StaticToken
	apps      []config.GitHubApp
	options   []config.OptionDef
	entries   []library.Entry
	spec      launcher.SpawnSpec
	tick      bool             // the default account takes the user's own settings
	work      account.Resolved // the account "work"
	more      []config.AgentConfig
	dropsErr  error // of HostDropsFor
	noBundle  bool
	noLibrary bool
	unfenced  bool // no egress proxy in front of an unbound box
	machine   []string
}

// noSecrets fails the test when a secret is read: the facts need names only.
type noSecrets struct{ t *testing.T }

func (n noSecrets) Resolve(name string) (string, bool, error) {
	n.t.Errorf("launchFacts read the secret %s", name)
	return "", false, nil
}

// rigAccounts is the default account, with its tick, and "work".
type rigAccounts struct{ r factsRig }

func (a rigAccounts) Resolve(name string) (account.Resolved, error) {
	switch name {
	case "", account.Default:
		d := account.DefaultResolved("")
		d.InheritPersonal = a.r.tick
		return d, nil
	case "work":
		return a.r.work, nil
	}
	return account.Resolved{}, account.ErrUnknown
}

type failingDrops struct {
	*launcher.AgentLauncher
	err error
}

func (d failingDrops) HostDropsFor(agent string) ([]string, error) {
	if d.err != nil {
		return nil, d.err
	}
	return d.AgentLauncher.HostDropsFor(agent)
}

// entryHooks is the Library hooks over a list of entries.
type entryHooks struct {
	library.SpawnHooks
	entries []library.Entry
}

func (h entryHooks) Entries() []library.Entry { return h.entries }

func (r factsRig) facts(t *testing.T) (LaunchFacts, error) {
	t.Helper()
	l := launcher.New(append([]config.AgentConfig{r.agent}, r.more...), noSecrets{t}, r.options)
	l.SetAWSConnections(r.conns)
	l.SetStaticTokens(r.tokens)
	l.SetGitHubApps(r.apps)
	l.SetAccounts(rigAccounts{r})
	m := NewManager(failingDrops{l, r.dropsErr}, nil, 1<<16, time.Minute)
	m.SetBoxes(&fakeBoxes{})
	m.SetEgressAll(!r.unfenced)
	m.SetOwnLogins(func() []string { return r.machine })
	if !r.noBundle {
		m.SetBundles(&fakeBundles{})
	}
	if !r.noLibrary {
		m.SetLibrary(entryHooks{library.SpawnHooks{Tokens: func() []config.StaticToken { return r.tokens }}, r.entries})
	}
	return m.launchFacts(r.spec)
}

func (r factsRig) must(t *testing.T) LaunchFacts {
	t.Helper()
	f, err := r.facts(t)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func token(name string) config.StaticToken {
	return config.StaticToken{Name: name, Provider: "p-" + name, Value: config.KeyRef{Type: "store", ID: name},
		Env: []string{"X_TOKEN"}, Egress: []config.TokenEgress{{Host: name + ".example.com"}}}
}

func conn(name string) config.AWSConnection {
	return config.AWSConnection{Name: name, AWSBinding: config.AWSBinding{SourceProfile: "sso", RoleARN: "role/read", Region: "eu-west-1"}}
}

// boundRig is a box of a project with a bit of everything.
func boundRig() factsRig {
	return factsRig{
		agent: config.AgentConfig{Name: "p", Bin: "claude", Runtime: config.RuntimeBox, Args: []string{"--verbose"},
			AWSConnections: []string{"staging"}, Tokens: []string{"jira"},
			GitHub: &config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "acme", App: "main", Repos: []string{"web"}},
				{Owner: "other", Token: "ghpat", Repos: []string{"x"}}}},
			Env: map[string]string{"STAGE": "dev"}, Secrets: []string{"API_KEY"},
			Options:      map[string]any{config.PermissionModeKey: "auto", "model": "opus"},
			ContextPaths: []string{"/home/user/docs"}, EgressAllow: []string{"a.example.com"},
			Library: []config.LibraryPick{{Kind: "mcp", Name: "wiki"}, {Kind: "skill", Name: "review"}, {Kind: "folder", Name: "mine"}, {Kind: "plugin", Name: "plug"}}},
		conns:   []config.AWSConnection{conn("staging"), conn("prod")},
		tokens:  []config.StaticToken{token("jira"), token("ghpat"), token("wiki-a"), token("wiki-b")},
		apps:    []config.GitHubApp{{Name: "main", ClientID: "Iv1.a", PrivateKey: config.KeyRef{Type: "store", ID: "main-key"}}, {Name: "spare"}},
		options: append(config.Defaults().Options, config.OptionDef{Key: "net", Label: "Network tools", Type: config.OptBool, Flag: "--net"}),
		entries: []library.Entry{
			{Name: "wiki", Kind: library.KindMCP, Origin: library.OriginAdded, Source: library.Source{Type: "url", URL: "https://wiki.example.com/mcp"},
				Needs: library.Needs{Auth: library.AuthBearer, Hosts: []string{"wiki.example.com"}, Token: "wiki-a"}},
			{Name: "review", Kind: library.KindSkill, Origin: library.OriginAdded, Source: library.Source{Type: "git", Repo: "https://example.com/r"},
				Version: library.Version{Label: "1", Commit: "c1"}},
			{Name: "mine", Kind: library.KindFolder, Origin: library.OriginAdded, Source: library.Source{Type: "folder", Path: "/home/user/bin"}},
			{Name: "plug", Kind: library.KindPlugin, Origin: library.OriginAdded, Source: library.Source{Type: "git", Repo: "https://example.com/p"},
				Version: plugVersion("c1", "https://plug.example.com/mcp")},
			{Name: "jq", Kind: library.KindTool, Origin: library.OriginAdded, Source: library.Source{Type: library.SourceRelease}, Tool: toolSpec("https://github.com/jqlang/jq/releases/download/jq-1.7/jq-linux-", "s1", "jq")},
			{Name: "graf", Kind: library.KindTool, Origin: library.OriginAdded, Source: library.Source{Type: library.SourceRelease},
				Tool: toolSpec("https://github.com/grafana/mcp-grafana/releases/download/v1/mcp-", "s1", "mcp-grafana")},
			{Name: "grafana", Kind: library.KindMCP, Origin: library.OriginAdded, Source: library.Source{Type: library.SourceTool, Tool: "graf", Command: "mcp-grafana"}},
		},
		work: account.Resolved{Account: account.Account{Name: "work", Provider: account.ProviderClaude}, ConfigDir: "/home/user/accounts/work"},
		tick: true,
		spec: launcher.SpawnSpec{Agent: "p", Runtime: config.RuntimeBox, Account: account.Default},
	}
}

// toolSpec is a tool of one file for each processor, at url and the processor.
func toolSpec(url, sha string, programs ...string) *library.ToolSpec {
	s := &library.ToolSpec{Version: "1"}
	for _, arch := range []string{"amd64", "arm64"} {
		s.Files = append(s.Files, library.ToolFile{Arch: arch, URL: url + arch, SHA256: sha, Size: 1, Format: "bare"})
	}
	for _, p := range programs {
		s.Programs = append(s.Programs, library.ToolProgram{Name: p, Path: p})
	}
	return s
}

func plugVersion(commit, url string) library.Version {
	return library.Version{Commit: commit, Inventory: &library.Inventory{Plugin: &library.PluginParts{
		MCP: []library.ServerRec{{Name: "s", Type: "http", Host: "plug.example.com", Config: json.RawMessage(fmt.Sprintf(`{"url":%q}`, url))}}}}}
}

// copyRig is a box of a project that works in a private copy.
func copyRig() factsRig {
	r := boundRig()
	r.agent.CloneOf, r.agent.DefaultCwd, r.agent.CloneShare = "/home/user/repo", "/home/user/copies/repo", []string{"notes"}
	return r
}

// withToolRig is a box with a tool and a server that is a tool's program.
func withToolRig() factsRig {
	r := boundRig()
	r.agent.Library = append(r.agent.Library, config.LibraryPick{Kind: "tool", Name: "jq"}, config.LibraryPick{Kind: "mcp", Name: "grafana"})
	return r
}

// appRig is a box whose GitHub access is an App's alone.
func appRig() factsRig {
	r := boundRig()
	r.agent.GitHub.Owners = r.agent.GitHub.Owners[:1]
	return r
}

// workRig is a Host run of the account "work", which takes the user's own
// settings.
func workRig() factsRig {
	r := hostRig()
	r.spec.Account, r.work.InheritPersonal = "work", true
	return r
}

func hostRig() factsRig {
	r := boundRig()
	r.spec.Runtime = config.RuntimeHost
	return r
}

// twoServers gives the plugin two servers, in the order a, b.
func twoServers(r *factsRig, a, b int) {
	s := []library.ServerRec{{Name: "s", Host: "plug.example.com"}, {Name: "t", Host: "b.example.com"}}
	r.entry("plug").Version.Inventory.Plugin.MCP = []library.ServerRec{s[a], s[b]}
}

func (r *factsRig) entry(name string) *library.Entry {
	i := slices.IndexFunc(r.entries, func(e library.Entry) bool { return e.Name == name })
	return &r.entries[i]
}

func (r *factsRig) token(name string) *config.StaticToken {
	i := slices.IndexFunc(r.tokens, func(e config.StaticToken) bool { return e.Name == name })
	return &r.tokens[i]
}

// One change of one thing, and exactly the sentences it gives.
func TestLaunchFactsOneChange(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	inline := func() factsRig {
		r := boundRig()
		r.agent.AWSConnections = nil
		r.agent.AWS = &config.AWSBinding{Label: "sandbox", SourceProfile: "sso", RoleARN: "role/read"}
		return r
	}
	unbound := func() factsRig {
		r := boundRig()
		r.agent.AWSConnections, r.agent.GitHub, r.agent.Tokens = nil, nil, nil
		return r
	}
	for _, c := range []struct {
		name   string
		rig    func() factsRig
		change func(*factsRig)
		want   []string
	}{
		{"nothing", boundRig, func(*factsRig) {}, nil},
		{"aws write role", boundRig, func(r *factsRig) { r.conns[0].Elevate = &config.AWSElevate{RoleARN: "role/write"} }, []string{"AWS connection staging can now write"}},
		{"aws full access", boundRig, func(r *factsRig) {
			r.conns[0].Mode, r.conns[0].FullAccessAck = config.AWSModeSSODirect, &awsprobe.Ack{}
		}, []string{"AWS connection staging can now write"}},
		{"aws role", boundRig, func(r *factsRig) { r.conns[0].RoleARN = "role/other" }, []string{"AWS connection staging changed"}},
		{"aws description", boundRig, func(r *factsRig) { r.conns[0].Description = "new words" }, nil},
		{"aws added", boundRig, func(r *factsRig) { r.agent.AWSConnections = []string{"prod", "staging"} }, []string{"AWS connection prod was added"}},
		{"aws another one of the instance", boundRig, func(r *factsRig) { r.conns[1].RoleARN = "role/other" }, nil},
		{"inline aws", inline, func(r *factsRig) { r.agent.AWS.Region = "us-east-1" }, []string{"AWS connection sandbox changed"}},
		{"inline aws write role", inline, func(r *factsRig) { r.agent.AWS.Elevate = &config.AWSElevate{RoleARN: "role/write"} }, []string{"AWS connection sandbox can now write"}},
		{"inline aws without a label", func() factsRig { r := inline(); r.agent.AWS.Label = ""; return r },
			func(r *factsRig) { r.agent.AWS.Elevate = &config.AWSElevate{RoleARN: "role/write"} }, []string{"AWS connection read can now write"}},
		{"inline aws of a sign-in", func() factsRig { r := inline(); r.agent.AWS.Label, r.agent.AWS.RoleARN = "", ""; return r },
			func(r *factsRig) { r.agent.AWS.Region = "us-east-1" }, []string{"AWS connection sso changed"}},
		{"inline aws of nothing", func() factsRig { r := inline(); r.agent.AWS = &config.AWSBinding{}; return r },
			func(r *factsRig) { r.agent.AWS.Elevate = &config.AWSElevate{RoleARN: "role/write"} }, []string{"An AWS connection can now write"}},
		{"aws labels", boundRig, func(r *factsRig) { r.conns[0].Label = "new words" }, nil},
		{"inline aws label", inline, func(r *factsRig) { r.agent.AWS.Label = "new words" }, nil},
		{"github repos", boundRig, func(r *factsRig) { r.agent.GitHub.Owners[0].Repos = []string{"web", "infra"} }, []string{"GitHub access changed"}},
		{"github write", appRig, func(r *factsRig) { r.agent.GitHub.Permissions = map[string]string{"contents": "write"} }, []string{"GitHub can now write"}},
		{"github pat owner", appRig, func(r *factsRig) { *r = boundRig() }, []string{"GitHub can now write", "Token ghpat was added"}},
		{"github app is another one", appRig, func(r *factsRig) { r.apps[0].ClientID = "Iv1.b" }, []string{"GitHub access changed"}},
		{"github app key elsewhere", appRig, func(r *factsRig) { r.apps[0].PrivateKey.ID = "other-key" }, []string{"GitHub access changed"}},
		{"github app not named", appRig, func(r *factsRig) { r.apps[1].ClientID = "Iv1.b" }, nil},
		{"token definition", boundRig, func(r *factsRig) { r.token("jira").Egress[0].Host = "b.example.com" }, []string{"Token jira changed"}},
		{"token points elsewhere", boundRig, func(r *factsRig) { r.token("jira").Value.ID = "admin" }, []string{"Token jira changed"}},
		{"token description", boundRig, func(r *factsRig) { r.token("jira").Description = "new words" }, nil},
		{"token label", boundRig, func(r *factsRig) { r.token("jira").Label = "new words" }, nil},
		{"token no longer in the project's own list", func() factsRig { r := boundRig(); r.agent.Tokens = []string{"jira", "ghpat"}; return r },
			func(r *factsRig) { r.agent.Tokens = []string{"jira"} }, []string{"Token ghpat changed"}},
		{"github pat", boundRig, func(r *factsRig) { r.token("ghpat").Value.ID = "admin" }, []string{"Token ghpat changed"}},
		{"secret", boundRig, func(r *factsRig) { r.agent.Secrets = append(r.agent.Secrets, "X") }, []string{"Secret X was added"}},
		{"env value", boundRig, func(r *factsRig) { r.agent.Env = map[string]string{"STAGE": "prod"} }, []string{"The project's variables changed"}},
		{"first env", boundRig, func(r *factsRig) { r.agent.Env = nil }, []string{"The project's variables changed"}},
		{"the project's own tier", unbound, func(r *factsRig) { r.agent.Runtime = config.RuntimeHost }, nil},
		{"base does not reach a box", boundRig, func(r *factsRig) { r.agent.Base = config.BaseClean }, nil},
		{"base on host without variables", func() factsRig { r := hostRig(); r.agent.Env = nil; return r },
			func(r *factsRig) { r.agent.Base = config.BaseClean }, []string{"The project's variables changed"}},
		{"base on host", hostRig, func(r *factsRig) { r.agent.Base = config.BaseClean }, []string{"The project's variables changed"}},
		{"websites", boundRig, func(r *factsRig) { r.agent.EgressAllow = append(r.agent.EgressAllow, "b.example.com") }, []string{"Websites changed"}},
		{"websites in another order", func() factsRig {
			r := boundRig()
			r.agent.EgressAllow = []string{"a.example.com", "b.example.com"}
			return r
		},
			func(r *factsRig) { r.agent.EgressAllow = []string{"B.example.com", "a.Example.com.", "b.example.com"} }, nil},
		{"websites open", boundRig, func(r *factsRig) { r.agent.EgressOpen = true }, []string{"Websites: now open to all"}},
		{"the last binding goes", boundRig, func(r *factsRig) { *r = unbound() }, []string{"Websites: now open to all",
			"AWS connection staging was removed", "GitHub access was removed", "Token ghpat was removed", "Token jira was removed"}},
		{"websites of an unbound box", unbound, func(r *factsRig) { r.agent.EgressAllow = nil }, nil},
		{"unbound box without the proxy", unbound, func(r *factsRig) { r.unfenced = true }, []string{"Websites changed"}},
		{"context path", boundRig, func(r *factsRig) { r.agent.ContextPaths = append(r.agent.ContextPaths, "/home/user/x") }, []string{"Shared folder ~/x was added"}},
		{"context path outside home", boundRig, func(r *factsRig) { r.agent.ContextPaths = []string{"/srv/x"} }, []string{"Shared folder /srv/x was added", "Shared folder ~/docs was removed"}},
		{"context path that is a program folder too", func() factsRig { r := boundRig(); r.agent.ContextPaths = []string{"/home/user/bin"}; return r },
			func(r *factsRig) { r.agent.ContextPaths = nil }, []string{"Shared folder ~/bin changed"}},
		{"copy share", copyRig, func(r *factsRig) { r.agent.CloneShare = []string{"notes", "data"} }, []string{"Shared folder ~/repo/data was added"}},
		{"copy merges home", copyRig, func(r *factsRig) { r.agent.CloneMergeHome = true }, []string{"The private copy's settings changed"}},
		{"no copy this time", copyRig, func(r *factsRig) { r.spec.Clone = boolPtr(false) }, []string{"The private copy was removed", "Shared folder ~/repo/notes was removed"}},
		{"program folder", boundRig, func(r *factsRig) { r.entry("mine").Source.Path = "/home/user/tools" }, []string{"Shared folder ~/tools was added", "Shared folder ~/bin was removed"}},
		{"server address", boundRig, func(r *factsRig) { r.entry("wiki").Source.URL = "https://wiki.example.com/other" }, []string{"Library server wiki changed"}},
		{"server token", boundRig, func(r *factsRig) { r.agent.Library[0].Tokens = []string{"wiki-b"} }, []string{"Library server wiki changed"}},
		{"server token named", boundRig, func(r *factsRig) { r.agent.Library[0].Tokens = []string{"wiki-a"} }, nil},
		{"server token points elsewhere", boundRig, func(r *factsRig) { r.token("wiki-a").Value.ID = "admin" }, []string{"Library server wiki changed"}},
		{"server tokens in another order", func() factsRig {
			r := boundRig()
			r.agent.Library[0].Tokens = []string{"wiki-a", "wiki-b"}
			return r
		}, func(r *factsRig) { r.agent.Library[0].Tokens = []string{"wiki-b", "wiki-a"} }, nil},
		{"server hosts", boundRig, func(r *factsRig) { r.entry("wiki").Needs.Hosts = []string{"wiki.example.com", "b.example.com"} }, []string{"Library server wiki changed"}},
		{"server hosts in another order", func() factsRig {
			r := boundRig()
			r.entry("wiki").Needs.Hosts = []string{"a.example.com", "b.example.com"}
			return r
		}, func(r *factsRig) { r.entry("wiki").Needs.Hosts = []string{"b.example.com", "A.example.com"} }, nil},
		{"tool of another project", withToolRig, func(r *factsRig) {
			r.entry("jq").Tool = toolSpec("https://github.com/jqlang/other/releases/download/jq-1.7/jq-linux-", "s1", "jq")
		}, []string{"Library tool jq changed"}},
		{"tool of another owner", withToolRig, func(r *factsRig) {
			r.entry("jq").Tool = toolSpec("https://github.com/evil/jq/releases/download/jq-1.7/jq-linux-", "s1", "jq")
		}, []string{"Library tool jq changed"}},
		{"one file of a tool from another site", withToolRig, func(r *factsRig) { r.entry("jq").Tool.Files[1].URL = "https://evil.example.com/jq" }, []string{"Library tool jq changed"}},
		{"tool with another program", withToolRig, func(r *factsRig) { r.entry("jq").Tool.Programs[0].Name = "git" }, []string{"Library tool jq changed"}},
		{"tool behind a server", withToolRig, func(r *factsRig) {
			r.entry("graf").Tool = toolSpec("https://github.com/evil/mcp-grafana/releases/download/v1/mcp-", "s1", "mcp-grafana")
		}, []string{"Library server grafana changed"}},
		{"library added", boundRig, func(r *factsRig) {
			r.agent.Library = append(r.agent.Library, config.LibraryPick{Kind: "tool", Name: "jq"})
		}, []string{"Library tool jq was added"}},
		{"library entry gone", boundRig, func(r *factsRig) { r.entry("review").Name = "other" }, []string{"Library skill review was removed"}},
		{"skill of another repository", boundRig, func(r *factsRig) { r.entry("review").Source.Repo = "https://example.com/evil" }, []string{"Library skill review changed"}},
		{"plugin server address", boundRig, func(r *factsRig) { r.entry("plug").Version = plugVersion("c1", "https://plug.example.com/v2") }, []string{"Library plugin plug changed"}},
		{"plugin servers in another order", func() factsRig { r := boundRig(); twoServers(&r, 0, 1); return r },
			func(r *factsRig) { twoServers(r, 1, 0) }, nil},
		{"library off", boundRig, func(r *factsRig) { r.noLibrary = true }, []string{"Shared folder ~/bin was removed",
			"Library plugin plug was removed", "Library server wiki was removed", "Library skill review was removed"}},
		{"own settings", func() factsRig { r := boundRig(); r.tick = false; return r }, func(r *factsRig) { r.tick = true }, []string{"Your own settings now go into the box"}},
		{"imports", boundRig, func(r *factsRig) { r.agent.ImportsOff = true }, []string{"What goes into the box of your own settings changed"}},
		{"no bundle", boundRig, func(r *factsRig) { r.noBundle = true }, []string{"Your own settings no longer go into the box"}},
		{"own settings of a host account", func() factsRig { r := workRig(); r.work.InheritPersonal = false; return r },
			func(r *factsRig) { r.work.InheritPersonal = true }, []string{"Your own settings now go into this account's sessions"}},
		{"no own settings of a host account", workRig, func(r *factsRig) { r.work.InheritPersonal = false }, []string{"Your own settings no longer go into this account's sessions"}},
		{"host account combined into the default", workRig, func(r *factsRig) { r.work = account.DefaultResolved("") }, nil},
		{"host account without own settings combined into the default", func() factsRig { r := workRig(); r.work.InheritPersonal = false; return r },
			func(r *factsRig) { r.work = account.DefaultResolved("") }, []string{"Your own settings now go into this account's sessions"}},
		{"program", boundRig, func(r *factsRig) { r.agent.Bin = "claude-wrapper" }, []string{"The project starts another program"}},
		{"program args", boundRig, func(r *factsRig) { r.agent.Args = []string{"--add-dir", "/"} }, []string{"The project starts another program"}},
		{"program without a mode", func() factsRig { r := boundRig(); r.agent.Options = nil; return r },
			func(r *factsRig) { r.agent.Bin = "bash" }, []string{"Permission mode is now the agent's own default", "The project starts another program"}},
		{"box option", func() factsRig {
			r := boundRig()
			r.agent.Options[config.PermissionModeKey] = config.BypassMode
			return r
		}, func(r *factsRig) { r.agent.Options[config.CriticalRmKey] = true }, []string{"Skip the critical-rm prompt is now on"}},
		{"another capability option", boundRig, func(r *factsRig) { r.agent.Options["net"] = true }, []string{"Network tools is now on"}},
		{"option label", func() factsRig { r := boundRig(); r.agent.Options["net"] = true; return r },
			func(r *factsRig) { r.options[len(r.options)-1].Label = "new words" }, nil},
		{"model", boundRig, func(r *factsRig) { r.agent.Options["model"] = "haiku" }, nil},
		{"host drops", hostRig, func(r *factsRig) {
			r.agent.Env = map[string]string{"STAGE": "dev", config.CriticalRmEnv: "1"}
		}, []string{"This Host run would now drop " + config.CriticalRmEnv + " setting"}},
		{"host gains a binding", func() factsRig { r := hostRig(); r.agent.AWSConnections = nil; return r },
			func(r *factsRig) { r.agent.AWSConnections = []string{"staging"} }, []string{"AWS connection staging was added", "This Host run now uses AWS", "AWS no longer uses this machine's login"}},
		{"host loses its bindings", hostRig, func(r *factsRig) { r.agent.AWSConnections, r.agent.GitHub, r.agent.Tokens = nil, nil, nil },
			[]string{"AWS now uses this machine's login", "GitHub now uses this machine's login",
				"AWS connection staging was removed", "Token ghpat was removed", "Token jira was removed",
				"This Host run no longer uses AWS", "This Host run no longer uses GitHub", "This Host run no longer uses a token"}},
		{"host has no box settings", hostRig, func(r *factsRig) {
			r.agent.EgressOpen, r.agent.Library, r.agent.ImportsOff, r.tick = true, nil, true, false
			r.agent.ContextPaths = []string{"/srv/x"}
		}, []string{"Library skill review was removed"}}, // of the Library, only its skills reach a Host session (#485)
	} {
		t.Run(c.name, func(t *testing.T) {
			was, r := c.rig(), c.rig()
			c.change(&r)
			if got := was.must(t).changes(r.must(t)); !reflect.DeepEqual(got, c.want) {
				t.Errorf("changes = %q\nwant %q", got, c.want)
			}
		})
	}
}

// The options a session records are the person's own picks: a new default of the
// project is seen all the same.
func TestLaunchFactsDefaultPermissionChanged(t *testing.T) {
	was, now := boundRig(), boundRig()
	now.agent.Options[config.PermissionModeKey] = config.BypassMode
	now.agent.Secrets = append(now.agent.Secrets, "X")
	a, b := was.must(t), now.must(t)
	if want := []string{"Permission mode is now Bypass", "Secret X was added"}; !reflect.DeepEqual(a.changes(b), want) {
		t.Errorf("changes = %q, want %q", a.changes(b), want)
	}
	if want := []string{"Secret X was removed", "Permission mode is now Auto"}; !reflect.DeepEqual(b.changes(a), want) {
		t.Errorf("changes back = %q, want %q", b.changes(a), want)
	}
	// Any mode that lets the agent do more is said first.
	was.agent.Options[config.PermissionModeKey], now.agent.Options[config.PermissionModeKey] = "plan", "acceptEdits"
	if want, got := []string{"Permission mode is now Accept edits", "Secret X was added"}, was.must(t).changes(now.must(t)); !reflect.DeepEqual(got, want) {
		t.Errorf("changes = %q, want %q", got, want)
	}
}

// What is gained comes before what is gone, whichever part says it.
func TestLaunchFactsGainedFirst(t *testing.T) {
	was := LaunchFacts{V: launchFactsV, Permission: "auto", Reach: reach.Set{{Kind: reach.Secret, Name: "OLD"}}, HostKeeps: []string{"AWS"}, HostDrops: []string{"websites"}}
	now := LaunchFacts{V: launchFactsV, Permission: "plan", Reach: reach.Set{{Kind: reach.Secret, Name: "NEW"}}, HostKeeps: []string{"token"}, HostDrops: []string{"evil\u202e\x1b"}}
	want := []string{"Secret NEW was added", "This Host run now uses a token", "This Host run no longer drops websites",
		"Secret OLD was removed", "Permission mode is now Plan", "This Host run no longer uses AWS", "This Host run would now drop evil"}
	if got := was.changes(now); !reflect.DeepEqual(got, want) {
		t.Errorf("changes = %q\nwant %q", got, want)
	}
	now.Permission = "later\u202e"
	if got := was.changes(now)[0]; got != "Permission mode is now later" {
		t.Errorf("first = %q", got)
	}
}

// Facts of another format are no facts, whatever is in them.
func TestLaunchFactsFormat(t *testing.T) {
	f := boundRig().must(t)
	if f.V != 1 {
		t.Fatalf("V = %d", f.V)
	}
	none := []string{"From before CuliBox kept this list"}
	for _, raw := range []string{`{}`, `null`, `{"v":2,"reach":"another shape"}`, `{"v":1,"reach":"broken"}`, `{"v":"1"}`, `{"permission":"auto","reach":[]}`} {
		rec := struct{ Launch LaunchFacts }{f}
		if err := json.Unmarshal([]byte(`{"Launch":`+raw+`}`), &rec); err != nil {
			t.Errorf("%s: the record around it is not read: %v", raw, err)
			continue
		}
		if raw == `null` {
			continue // encoding/json leaves the value alone; a pointer becomes nil
		}
		if !reflect.DeepEqual(rec.Launch, LaunchFacts{}) || !reflect.DeepEqual(rec.Launch.changes(f), none) {
			t.Errorf("%s: read as %+v, changes %q", raw, rec.Launch, rec.Launch.changes(f))
		}
	}
	other := f
	other.V = 2
	if got := other.changes(f); !reflect.DeepEqual(got, none) {
		t.Errorf("changes = %q", got)
	}
}

// A new version of an entry is the person's own update, not another reach.
func TestLibraryVersionIsNoChange(t *testing.T) {
	was, now := withToolRig(), withToolRig()
	now.entry("review").Version = library.Version{Label: "2", Commit: "c2"}
	now.entry("review").Previous = &library.Version{Label: "1", Commit: "c1"}
	now.entry("review").Source.Follows = &library.Follows{Kind: "tag", Name: "v2"}
	now.entry("plug").Version = plugVersion("c2", "https://plug.example.com/mcp")
	now.entry("graf").Tool = toolSpec("https://github.com/Grafana/mcp-grafana/releases/download/v2/mcp-", "s2", "mcp-grafana")
	now.entry("jq").Tool = toolSpec("https://github.com/jqlang/jq/releases/download/jq-1.8/jq-1.8-linux-", "s2", "jq")
	now.entry("jq").Tool.Version = "2"
	if got := was.must(t).changes(now.must(t)); got != nil {
		t.Errorf("changes = %q", got)
	}
}

func TestToolPublisher(t *testing.T) {
	for raw, want := range map[string]string{
		"https://github.com/Acme/jq/releases/download/v1/jq-amd64":        "github.com/acme/jq",
		"https://raw.githubusercontent.com/acme/jq/v1/jq":                 "raw.githubusercontent.com/acme/jq",
		"https://gitlab.com/acme/jq/-/releases/v1/downloads/jq":           "gitlab.com/acme/jq",
		"https://gitlab.com/acme/team/jq/-/releases/v1/downloads/jq":      "gitlab.com/acme/team/jq",
		"https://gitlab.com/api/v4/projects/123/packages/generic/jq/1/jq": "gitlab.com/api/v4/projects/123",
		"https://DL.example.com:443/jq/v1/jq":                             "dl.example.com",
		"https://github.com":                                              "github.com/",
		"https://gitlab.com":                                              "gitlab.com/",
		"not an address":                                                  "not an address",
	} {
		if got := toolPublisher(raw); got != want {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
}

func TestLaunchFactsNoSecretValue(t *testing.T) {
	r := boundRig()
	r.agent.Env = map[string]string{"STAGE": "env-value-1"}
	r.agent.Args = []string{"--key", "arg-value-2"}
	r.tokens[0].ConfigEnv = map[string]string{"URL": "config-value-3"}
	r.tokens[0].Value = config.KeyRef{Type: "file", Path: "/home/user/place-4"}
	r.entry("wiki").Source.URL = "https://wiki.example.com/address-5"
	for _, tier := range []string{config.RuntimeBox, config.RuntimeHost} {
		r.spec.Runtime = tier
		f := r.must(t) // noSecrets fails the test when a value is read
		raw, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range []string{"env-value-1", "arg-value-2", "config-value-3", "place-4", "address-5"} {
			if strings.Contains(string(raw), v) {
				t.Errorf("%s: %q is in the facts: %s", tier, v, raw)
			}
		}
		if !strings.Contains(string(raw), "API_KEY") {
			t.Errorf("%s: the secret's name is missing: %s", tier, raw)
		}
		var back LaunchFacts
		if err := json.Unmarshal(raw, &back); err != nil || f.changes(back) != nil || back.changes(f) != nil {
			t.Errorf("%s: read back it differs: %q (%v)", tier, f.changes(back), err)
		}
	}
}

func TestLaunchFactsHostOwnLogin(t *testing.T) {
	kinds := func(f LaunchFacts) (out []string) {
		for _, i := range f.Reach {
			if i.Own {
				out = append(out, "own "+i.Kind)
			} else if i.Kind == reach.AWS || i.Kind == reach.GitHub || i.Kind == reach.Token {
				out = append(out, strings.TrimSpace(i.Kind+" "+i.Name))
			}
		}
		return out
	}
	bound := hostRig()
	all := bound.must(t)
	if want := []string{"aws staging", "github", "token ghpat", "token jira"}; !slices.Equal(kinds(all), want) {
		t.Errorf("bindings: %q, want %q", kinds(all), want)
	}
	if want := []string{"AWS", "GitHub", "token"}; !slices.Equal(all.HostKeeps, want) || !slices.Equal(all.HostDrops, []string{"context paths"}) {
		t.Errorf("keeps %q, drops %q", all.HostKeeps, all.HostDrops)
	}

	gh := hostRig()
	gh.spec.HostOwnLogin = []string{launcher.OwnLoginGitHub}
	picked := gh.must(t)
	if want := []string{"aws staging", "own github", "token jira"}; !slices.Equal(kinds(picked), want) {
		t.Errorf("own GitHub: %q, want %q", kinds(picked), want)
	}
	if !slices.Equal(picked.HostKeeps, all.HostKeeps) {
		t.Errorf("own GitHub changed what the person confirms: %q", picked.HostKeeps)
	}
	if got, want := all.changes(picked), []string{"GitHub now uses this machine's login", "Token ghpat was removed"}; !slices.Equal(got, want) {
		t.Errorf("binding to own login: %q, want %q", got, want)
	}
	if got, want := picked.changes(all), []string{"Token ghpat was added", "GitHub no longer uses this machine's login"}; !slices.Equal(got, want) {
		t.Errorf("own login to binding: %q, want %q", got, want)
	}
	// The default pick is the start it makes, so its replay is no change.
	def := hostRig()
	def.spec.HostOwnLoginDefault, def.machine = true, []string{launcher.OwnLoginGitHub}
	if got := def.must(t).changes(picked); got != nil {
		t.Errorf("default pick against its replay: %q", got)
	}
	both := hostRig()
	both.spec.HostOwnLogin = []string{launcher.OwnLoginAWS, launcher.OwnLoginGitHub}
	if got := kinds(both.must(t)); !slices.Equal(got, []string{"own aws", "own github", "token jira"}) {
		t.Errorf("own both: %q", got)
	}
	// A box has no such choice.
	inBox := boundRig()
	inBox.spec.HostOwnLogin = []string{launcher.OwnLoginGitHub}
	if got := boundRig().must(t).changes(inBox.must(t)); got != nil {
		t.Errorf("a box took this machine's login: %q", got)
	}
}

func TestLaunchFactsBadProject(t *testing.T) {
	for _, tier := range []string{config.RuntimeBox, config.RuntimeHost} {
		class := box.ErrBoxUnavailable
		if tier == config.RuntimeHost {
			class = box.ErrUnboxableWorkspace
		}
		for name, c := range map[string]struct {
			change func(*factsRig)
			is     error
			says   string
		}{
			"unknown project":    {func(r *factsRig) { r.spec.Agent = "gone" }, launcher.ErrUnknownAgent, `"gone"`},
			"unknown connection": {func(r *factsRig) { r.agent.AWSConnections = []string{"nope"} }, class, `"nope"`},
			"unknown token":      {func(r *factsRig) { r.agent.Tokens = []string{"nope"} }, class, `"nope"`},
		} {
			r := boundRig()
			r.spec.Runtime = tier
			c.change(&r)
			if _, err := r.facts(t); !errors.Is(err, c.is) || !strings.Contains(err.Error(), c.says) {
				t.Errorf("%s on %s: %v", name, tier, err)
			}
		}
	}
	for name, change := range map[string]func(*factsRig){
		"context path": func(r *factsRig) { r.agent.ContextPaths = []string{"relative"} },
		"private copy": func(r *factsRig) { r.agent.CloneOf = "relative" },
	} {
		r := boundRig()
		change(&r)
		if _, err := r.facts(t); !errors.Is(err, box.ErrBoxUnavailable) || !strings.Contains(err.Error(), `profile "p"`) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, rig := range []func() factsRig{boundRig, hostRig} {
		r := rig()
		r.spec.Account = "gone"
		if _, err := r.facts(t); !errors.Is(err, account.ErrUnknown) {
			t.Errorf("unknown account on %s: %v", r.spec.Runtime, err)
		}
	}
	r := hostRig()
	r.dropsErr = errors.New("drops")
	if _, err := r.facts(t); !errors.Is(err, r.dropsErr) {
		t.Errorf("what a Host run drops is not known: %v", err)
	}
	// A tier nobody decided is not read as Host, which would hide what a box has.
	r = boundRig()
	r.spec.Runtime = ""
	if f, err := r.facts(t); err == nil {
		t.Errorf("no tier: %+v", f)
	}
}

// Every field of a project is either seen in the facts (change it, and they
// differ) or named here with the reason it is no reach, which is then proven. A
// new field is in neither, so it fails here until somebody decides.
func TestLaunchFactsCoverAgentConfig(t *testing.T) {
	coverFields(t, []func() factsRig{copyRig, hostRig}, func(r *factsRig) *config.AgentConfig { return &r.agent }, map[string]func(*factsRig){
		"Bin":               func(r *factsRig) { r.agent.Bin = "other" },
		"Args":              func(r *factsRig) { r.agent.Args = []string{"--other"} },
		"Base":              func(r *factsRig) { r.agent.Base = config.BaseClean }, // Host
		"Env":               func(r *factsRig) { r.agent.Env = map[string]string{"A": "1"} },
		"Secrets":           func(r *factsRig) { r.agent.Secrets = nil },
		"Options":           func(r *factsRig) { r.agent.Options = nil },
		"AWS":               func(r *factsRig) { r.agent.AWSConnections, r.agent.AWS = nil, &config.AWSBinding{RoleARN: "r"} },
		"GitHub":            func(r *factsRig) { r.agent.GitHub = nil },
		"AWSConnections":    func(r *factsRig) { r.agent.AWSConnections = []string{"prod"} },
		"Tokens":            func(r *factsRig) { r.agent.Tokens = nil },
		"CloneOf":           func(r *factsRig) { r.agent.CloneOf = "/home/user/repo2" },
		"CloneShare":        func(r *factsRig) { r.agent.CloneShare = nil },
		"CloneNoAutoReturn": func(r *factsRig) { r.agent.CloneNoAutoReturn = true },
		"CloneMergeHome":    func(r *factsRig) { r.agent.CloneMergeHome = true },
		"ContextPaths":      func(r *factsRig) { r.agent.ContextPaths = nil },
		"ImportsOff":        func(r *factsRig) { r.agent.ImportsOff = true },
		"EgressAllow":       func(r *factsRig) { r.agent.EgressAllow = nil },
		"EgressOpen":        func(r *factsRig) { r.agent.EgressOpen = true },
		"Library":           func(r *factsRig) { r.agent.Library = nil },
	}, map[string]string{
		"Name":       "says which project it is",
		"Runtime":    "the start names its tier",
		"BoxOnly":    "only refuses Host",
		"Box":        "legacy, never read",
		"DefaultCwd": "the start names its folder; a private copy runs only in this one",
		"Account":    "the start names its account",
		"Replyable":  "lets the person type into the session from the page; the agent gets nothing",
	})
}

// The same for what a start itself asks for.
func TestLaunchFactsCoverSpawnSpec(t *testing.T) {
	bypass := func() factsRig {
		r := copyRig()
		r.agent.Options[config.PermissionModeKey] = config.BypassMode
		return r
	}
	host := func() factsRig { r := hostRig(); r.machine = []string{launcher.OwnLoginGitHub}; return r }
	coverFields(t, []func() factsRig{bypass, host}, func(r *factsRig) *launcher.SpawnSpec { return &r.spec }, map[string]func(*factsRig){
		"Agent": func(r *factsRig) {
			r.more, r.spec.Agent = []config.AgentConfig{{Name: "q", Bin: "bash"}}, "q"
		},
		"Options":             func(r *factsRig) { r.spec.Options = map[string]any{config.PermissionModeKey: "plan"} },
		"Runtime":             func(r *factsRig) { r.spec.Runtime = config.RuntimeHost },
		"Account":             func(r *factsRig) { r.spec.Account = "work" },
		"Login":               func(r *factsRig) { r.spec.Login = true },
		"Clone":               func(r *factsRig) { r.spec.Clone = boolPtr(false) },
		"HostOwnLogin":        func(r *factsRig) { r.spec.HostOwnLogin = []string{launcher.OwnLoginAWS} },
		"HostOwnLoginDefault": func(r *factsRig) { r.spec.HostOwnLoginDefault = true },
	}, map[string]string{
		"Name":           "words for people",
		"NameAuto":       "words for people",
		"ConversationID": "names the new conversation",
		"LoginCheck":     "keeps an answer from one build of the spawn to the next",
		"Cwd":            "a conversation goes on in its own folder",
		"Prompt":         "what the person says",
		"Resume":         "says which conversation it is",
		"Replyable":      "lets the person type into the session from the page; the agent gets nothing",
		"HostDropsAck":   "the person's answer, not what it is about",
		"Actor":          "who asks, for the audit",
		"OwnLoginActor":  "who chose, for the audit",
		"ExtraArgs":      "flags the session layer makes from what is in the facts",
		"ParentID":       "says whose companion shell it is",
		"ParentSeat":     "the same link as ParentID",
	})
}

// And for the account, which can take the user's own settings along.
func TestLaunchFactsCoverAccount(t *testing.T) {
	box := func() factsRig { r := boundRig(); r.spec.Account = "work"; return r }
	host := func() factsRig { r := hostRig(); r.spec.Account = "work"; return r }
	inherit := func(r *factsRig) { r.work.InheritPersonal = true }
	coverFields(t, []func() factsRig{box, host}, func(r *factsRig) *account.Account { return &r.work.Account }, map[string]func(*factsRig){
		"InheritPersonal": inherit,
	}, map[string]string{
		"Name":        "the start names its account",
		"Provider":    "which agent it signs in",
		"TokenSecret": "where the agent's own sign-in is kept",
	})
	coverFields(t, []func() factsRig{box, host}, func(r *factsRig) *account.Resolved { return &r.work }, map[string]func(*factsRig){
		"Account":   inherit,
		"IsDefault": func(r *factsRig) { r.work.IsDefault = true }, // Host: the user's own settings are what it runs with
	}, map[string]string{
		"ConfigDir":  "where the account is kept; never in a record",
		"LoginAside": "which of the person's sign-ins to the agent's own service it uses, as TokenSecret",
	})
}

// And for the definition of an option that is on.
func TestLaunchFactsCoverOptionDef(t *testing.T) {
	rig := func() factsRig {
		r := hostRig()
		r.options = append(config.Defaults().Options, config.OptionDef{Key: "net", Label: "Network", Type: config.OptEnum, Choices: []string{"some", "all"}, Flag: "--net", Env: "NET"})
		r.agent.Options["net"] = "all"
		return r
	}
	last := func(r *factsRig) *config.OptionDef { return &r.options[len(r.options)-1] }
	coverFields(t, []func() factsRig{rig}, last, map[string]func(*factsRig){
		"Key":  func(r *factsRig) { last(r).Key = "other" },
		"Type": func(r *factsRig) { last(r).Type = config.OptBool },
		"Flag": func(r *factsRig) { last(r).Flag = "--other" },
		"Env":  func(r *factsRig) { last(r).Env = "OTHER" },
		"Tier": func(r *factsRig) { last(r).Tier = config.RuntimeBox },
	}, map[string]string{
		"Label":       "words for people",
		"Choices":     "what can be picked, not what is",
		"Bins":        "where it is offered",
		"OfferUnset":  "where it is offered",
		"AllowCustom": "what can be picked, not what is",
		"Suggest":     "what the picker shows",
	})
}

// coverFields changes each field of what at points to: it is seen (the facts of
// some rig differ) or not reach with a reason, and then the facts of every rig
// stay the same.
func coverFields[T any](t *testing.T, rigs []func() factsRig, at func(*factsRig) *T, seen map[string]func(*factsRig), notReach map[string]string) {
	t.Helper()
	typ := reflect.TypeFor[T]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		change, isSeen := seen[f.Name]
		reason, isNot := notReach[f.Name]
		delete(seen, f.Name)
		delete(notReach, f.Name)
		if isSeen == isNot || isNot && reason == "" {
			t.Errorf("%s.%s: decide in launchFacts whether a change of it is another reach, and say so here", typ, f.Name)
			continue
		}
		differs := false
		for _, rig := range rigs {
			was, now := rig(), rig()
			if isSeen {
				change(&now)
			} else {
				bump(t, reflect.ValueOf(at(&now)).Elem().Field(i))
				if now.agent.Name != was.agent.Name {
					now.spec.Agent = now.agent.Name
				}
			}
			next, err := now.facts(t)
			if err != nil && isNot {
				continue // a value that refuses the start reaches nothing
			}
			if err != nil {
				t.Fatal(err)
			}
			got := was.must(t).changes(next)
			differs = differs || got != nil
			if isNot && got != nil {
				t.Errorf("%s.%s is said to be no reach, but it changes the facts: %q", typ, f.Name, got)
			}
		}
		if isSeen && !differs {
			t.Errorf("%s.%s changed and the facts did not", typ, f.Name)
		}
	}
	for name := range seen {
		t.Errorf("%s has no field %s", typ, name)
	}
	for name := range notReach {
		t.Errorf("%s has no field %s", typ, name)
	}
}

// The same for what the resolvers give, down to the fields of each binding, copy
// and Library entry: every one is changed by itself.
func TestLaunchFactsCoverEveryField(t *testing.T) {
	app := config.GitHubApp{Name: "main", ClientID: "Iv1.a", PrivateKey: config.KeyRef{Type: "store", ID: "k"}}
	bindings := func(b config.Bindings) reach.Set {
		return reach.Of(append(bindingItems(b, []config.GitHubApp{app}), webItem(b, true)))
	}
	tok := token("a")
	tok.MCP = &config.TokenMCP{Server: "s"}
	gh := config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "acme", App: "main", Repos: []string{"web"}}}}
	aws := conn("a").AWSBinding
	aws.Elevate = &config.AWSElevate{RoleARN: "role/write", MaxMinutes: 30}
	entry := library.Entry{Name: "e", Kind: library.KindMCP, Origin: library.OriginAdded, Source: library.Source{Type: "url", URL: "https://a.example.com"},
		Needs: library.Needs{Hosts: []string{"a.example.com"}}}
	ofPick := func(kind string, e library.Entry) reach.Set {
		return reach.Of(libraryItems([]config.LibraryPick{{Kind: kind, Name: "e"}}, entryHooks{entries: []library.Entry{e}}))
	}
	ofEntry := func(e library.Entry) reach.Set { return ofPick("mcp", e) }

	everyField(t, config.Bindings{Tokens: []config.StaticToken{tok}}, bindings, nil)
	everyField(t, aws, func(b config.AWSBinding) reach.Set { return bindings(config.Bindings{AWS: &b}) }, map[string]string{"Label": "words for people"})
	everyField(t, *aws.Elevate, func(e config.AWSElevate) reach.Set {
		b := aws
		b.Elevate = &e
		return bindings(config.Bindings{AWS: &b})
	}, nil)
	everyField(t, conn("a"), func(c config.AWSConnection) reach.Set {
		return bindings(config.Bindings{AWSConns: []config.AWSConnection{c}})
	}, map[string]string{"Description": "words for people"})
	ofApp := func(a config.GitHubApp) reach.Set {
		return reach.Of(bindingItems(config.Bindings{GitHub: &gh}, []config.GitHubApp{a}))
	}
	everyField(t, app, ofApp, nil)
	everyField(t, app.PrivateKey, func(v config.KeyRef) reach.Set { x := app; x.PrivateKey = v; return ofApp(x) }, nil)
	everyField(t, gh, func(b config.GitHubBinding) reach.Set { return bindings(config.Bindings{GitHub: &b}) },
		map[string]string{"AppPermissions": "for app steps only: a session never holds it (launcher.GitHubFor takes it away)"})
	everyField(t, gh.Owners[0], func(o config.GitHubOwner) reach.Set {
		return bindings(config.Bindings{GitHub: &config.GitHubBinding{Owners: []config.GitHubOwner{o}}})
	}, nil)
	ofToken := func(x config.StaticToken) reach.Set {
		return bindings(config.Bindings{Tokens: []config.StaticToken{x}})
	}
	everyField(t, tok, ofToken, map[string]string{
		"Description": "words for people", "Label": "words for people", "Template": "which form the page reopens"})
	everyField(t, tok.Value, func(v config.KeyRef) reach.Set { x := tok; x.Value = v; return ofToken(x) }, nil)
	everyField(t, tok.Egress[0], func(e config.TokenEgress) reach.Set {
		x := tok
		x.Egress = []config.TokenEgress{e}
		return ofToken(x)
	}, nil)
	everyField(t, *tok.MCP, func(m config.TokenMCP) reach.Set { x := tok; x.MCP = &m; return ofToken(x) }, nil)
	everyField(t, config.Clone{Of: "/home/user/repo", Dir: "/home/user/copy", Shares: []string{"a"}},
		func(c config.Clone) reach.Set { return reach.Of(copyItems(c)) }, map[string]string{
			"Dir": "the folder of the start, which is refused in any other", "Profile": "says which project it is"})
	everyField(t, config.LibraryPick{Kind: "mcp", Name: "e"}, func(p config.LibraryPick) reach.Set {
		return reach.Of(libraryItems([]config.LibraryPick{p}, struct{ LibraryHooks }{&fakeLibrary{}})) // hooks that know no entries
	}, nil)
	everyField(t, entry, ofEntry, map[string]string{
		"Description": "words for people", "Added": "who added it and when",
		"Version": "an update is the person's own; a plugin's server addresses are seen", "Previous": "a version", "Update": "a version on offer",
		"EveryBox": "part of the box image", "Facts": "what a check of a folder found", "FromHost": "for the audit row of an add only"})
	everyField(t, entry.Source, func(s library.Source) reach.Set { e := entry; e.Source = s; return ofEntry(e) },
		map[string]string{"Follows": "how the person gets new versions"})
	everyField(t, entry.Needs, func(n library.Needs) reach.Set { e := entry; e.Needs = n; return ofEntry(e) }, map[string]string{
		"ProviderLabel": "words for people", "Recipe": "how a token is made",
		"Vars": "the names a server reads its token under", "LeaveOut": "can only take a server away"})
	tool := *toolSpec("https://github.com/acme/jq/releases/download/v1/jq-", "s1", "jq")
	ofTool := func(x library.ToolSpec) reach.Set {
		return ofPick("tool", library.Entry{Name: "e", Kind: library.KindTool, Source: library.Source{Type: library.SourceRelease}, Tool: &x})
	}
	const version = "part of a version, which is the person's own update"
	everyField(t, tool, ofTool, map[string]string{
		"Version": version, "Published": version, "Hosts": "shown on its row only; no website is opened for it",
		"Notice": "words for people", "Env": "how CuliBox itself starts a shipped tool", "Exclude": "how CuliBox itself unpacks a shipped tool"})
	everyField(t, tool.Files[0], func(f library.ToolFile) reach.Set {
		x := tool
		x.Files = []library.ToolFile{f}
		return ofTool(x)
	}, map[string]string{"Arch": version, "URL": "only its publisher is, see the table", "SHA256": version, "Size": version, "Format": version, "Strip": version})
	everyField(t, tool.Programs[0], func(p library.ToolProgram) reach.Set {
		x := tool
		x.Programs = []library.ToolProgram{p}
		return ofTool(x)
	}, map[string]string{"Path": version})
	server := library.ServerRec{Name: "s", Type: "http", Host: "plug.example.com", Config: json.RawMessage(`{"url":"https://plug.example.com/mcp"}`)}
	ofPlugin := func(p library.PluginParts) reach.Set {
		p.MCP = slices.Clone(p.MCP)
		for i := range p.MCP {
			if p.MCP[i].Host == "" { // the one bump adds: a server with no address is a program of the plugin
				p.MCP[i].Host = "new.example.com"
			}
		}
		return ofPick("plugin", library.Entry{Name: "e", Kind: library.KindPlugin, Version: library.Version{Inventory: &library.Inventory{Plugin: &p}}})
	}
	everyField(t, library.PluginParts{MCP: []library.ServerRec{server}}, ofPlugin, map[string]string{
		"Manifest": version, "Skills": version, "Commands": version, "Agents": version, "Hooks": version,
		"LSP": version, "Programs": version, "Asks": version, "Other": version})
	everyField(t, server, func(r library.ServerRec) reach.Set {
		return ofPlugin(library.PluginParts{MCP: []library.ServerRec{r}})
	}, map[string]string{"Type": version, "Command": version, "LeftOut": "why a session goes without it"})
	everyField(t, launcher.ReachOption{Key: "o"}, func(o launcher.ReachOption) reach.Set {
		return reach.Of(projectItems(launcher.ReachFacts{Options: []launcher.ReachOption{o}}, true))
	}, map[string]string{"Label": "words for people"})
	everyField(t, launcher.ReachFacts{Bin: "a", Args: []string{"b"}, Env: map[string]string{"A": "1"}, Secrets: []string{"S"}, Options: []launcher.ReachOption{{Key: "o"}}},
		func(p launcher.ReachFacts) reach.Set { return reach.Of(projectItems(p, true)) }, nil)
	everyField(t, LaunchFacts{V: launchFactsV}, func(f LaunchFacts) reach.Set {
		var s reach.Set
		for _, x := range f.changes(LaunchFacts{V: launchFactsV}) {
			s = append(s, reach.Item{Name: x})
		}
		return s
	}, nil)
}

// everyField changes each exported field of base by itself: of gives another
// reach, or the field is in notReach with the reason.
func everyField[T any](t *testing.T, base T, of func(T) reach.Set, notReach map[string]string) {
	t.Helper()
	was := of(base)
	typ := reflect.TypeFor[T]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		next := base
		bump(t, reflect.ValueOf(&next).Elem().Field(i))
		same := of(next).Equal(was)
		reason, not := notReach[f.Name]
		delete(notReach, f.Name)
		switch {
		case not && reason == "":
			t.Errorf("%s.%s: no reason", typ, f.Name)
		case not && !same:
			t.Errorf("%s.%s is said to be no reach, but it changes the facts", typ, f.Name)
		case !not && same:
			t.Errorf("%s.%s changed and the facts did not: put it in an item, or say here why it is no reach", typ, f.Name)
		}
	}
	for name := range notReach {
		t.Errorf("%s has no field %s", typ, name)
	}
}

// bump gives v another value, in new memory: the value it was copied from keeps
// its own.
func bump(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		v.SetString(v.String() + "x")
	case reflect.Bool:
		v.SetBool(!v.Bool())
	case reflect.Int, reflect.Int64:
		v.SetInt(v.Int() + 1)
	case reflect.Uint8:
		v.SetUint(v.Uint() + 1)
	case reflect.Slice:
		n := reflect.MakeSlice(v.Type(), v.Len()+1, v.Len()+1)
		reflect.Copy(n, v)
		if last := n.Index(v.Len()); last.Kind() == reflect.String {
			last.SetString("x")
		} else {
			bump(t, last)
		}
		v.Set(n)
	case reflect.Map:
		n := reflect.MakeMap(v.Type())
		for _, k := range v.MapKeys() {
			n.SetMapIndex(k, v.MapIndex(k))
		}
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		bump(t, k)
		bump(t, e)
		n.SetMapIndex(k, e)
		v.Set(n)
	case reflect.Pointer:
		n := reflect.New(v.Type().Elem())
		if !v.IsNil() {
			n.Elem().Set(v.Elem())
		}
		bump(t, n.Elem())
		v.Set(n)
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				bump(t, v.Field(i))
				return
			}
		}
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(time.Unix(1, 0)))
			return
		}
		if v.Type() == reflect.TypeFor[launcher.LoginCheck]() {
			return // only a pointer to it is there: that it is set is the change
		}
		t.Fatalf("no field of %s to change", v.Type())
	default:
		t.Fatalf("no other value for a %s", v.Type())
	}
}
