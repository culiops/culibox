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
	options   []config.OptionDef
	entries   []library.Entry
	spec      launcher.SpawnSpec
	tick      bool // the account takes the user's own settings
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

type tickAccounts bool

func (a tickAccounts) Resolve(name string) (account.Resolved, error) {
	if name != "" && name != account.Default {
		return account.Resolved{}, account.ErrUnknown
	}
	r := account.DefaultResolved("")
	r.InheritPersonal = bool(a)
	return r, nil
}

// entryHooks is the Library hooks over a list of entries.
type entryHooks struct {
	library.SpawnHooks
	entries []library.Entry
}

func (h entryHooks) Entries() []library.Entry { return h.entries }

func (r factsRig) facts(t *testing.T) (LaunchFacts, error) {
	t.Helper()
	l := launcher.New([]config.AgentConfig{r.agent}, noSecrets{t}, r.options)
	l.SetAWSConnections(r.conns)
	l.SetStaticTokens(r.tokens)
	l.SetAccounts(tickAccounts(r.tick))
	m := NewManager(l, nil, 1<<16, time.Minute)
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
		options: append(config.Defaults().Options, config.OptionDef{Key: "net", Label: "Network tools", Type: config.OptBool, Flag: "--net"}),
		entries: []library.Entry{
			{Name: "wiki", Kind: library.KindMCP, Origin: library.OriginAdded, Source: library.Source{Type: "url", URL: "https://wiki.example.com/mcp"},
				Needs: library.Needs{Auth: library.AuthBearer, Hosts: []string{"wiki.example.com"}, Token: "wiki-a"}},
			{Name: "review", Kind: library.KindSkill, Origin: library.OriginAdded, Source: library.Source{Type: "git", Repo: "https://example.com/r"},
				Version: library.Version{Label: "1", Commit: "c1"}},
			{Name: "mine", Kind: library.KindFolder, Origin: library.OriginAdded, Source: library.Source{Type: "folder", Path: "/home/user/bin"}},
			{Name: "plug", Kind: library.KindPlugin, Origin: library.OriginAdded, Source: library.Source{Type: "git", Repo: "https://example.com/p"},
				Version: plugVersion("c1", "https://plug.example.com/mcp")},
			{Name: "jq", Kind: library.KindTool, Origin: library.OriginAdded, Source: library.Source{Type: library.SourceRelease}, Tool: &library.ToolSpec{Version: "1"}},
		},
		tick: true,
		spec: launcher.SpawnSpec{Agent: "p", Runtime: config.RuntimeBox, Account: account.Default},
	}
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

func hostRig() factsRig {
	r := boundRig()
	r.spec.Runtime = config.RuntimeHost
	return r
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
		{"github repos", boundRig, func(r *factsRig) { r.agent.GitHub.Owners[0].Repos = []string{"web", "infra"} }, []string{"GitHub access changed"}},
		{"github write", boundRig, func(r *factsRig) { r.agent.GitHub.Permissions = map[string]string{"contents": "write"} }, []string{"GitHub can now write"}},
		{"token definition", boundRig, func(r *factsRig) { r.token("jira").Egress[0].Host = "b.example.com" }, []string{"Token jira changed"}},
		{"token points elsewhere", boundRig, func(r *factsRig) { r.token("jira").Value.ID = "admin" }, []string{"Token jira changed"}},
		{"token description", boundRig, func(r *factsRig) { r.token("jira").Description = "new words" }, nil},
		{"github pat", boundRig, func(r *factsRig) { r.token("ghpat").Value.ID = "admin" }, []string{"Token ghpat changed"}},
		{"secret", boundRig, func(r *factsRig) { r.agent.Secrets = append(r.agent.Secrets, "X") }, []string{"Secret X was added"}},
		{"env value", boundRig, func(r *factsRig) { r.agent.Env = map[string]string{"STAGE": "prod"} }, []string{"The project's variables changed"}},
		{"first env", boundRig, func(r *factsRig) { r.agent.Env = nil }, []string{"The project's variables changed"}},
		{"base does not reach a box", boundRig, func(r *factsRig) { r.agent.Base = config.BaseClean }, nil},
		{"base on host", hostRig, func(r *factsRig) { r.agent.Base = config.BaseClean }, []string{"The project's variables changed"}},
		{"websites", boundRig, func(r *factsRig) { r.agent.EgressAllow = append(r.agent.EgressAllow, "b.example.com") }, []string{"Websites changed"}},
		{"websites open", boundRig, func(r *factsRig) { r.agent.EgressOpen = true }, []string{"Websites: now open to all"}},
		{"the last binding goes", boundRig, func(r *factsRig) { *r = unbound() }, []string{"Websites: now open to all",
			"AWS connection staging was removed", "GitHub access was removed", "Token ghpat was removed", "Token jira was removed"}},
		{"websites of an unbound box", unbound, func(r *factsRig) { r.agent.EgressAllow = nil }, nil},
		{"unbound box without the proxy", unbound, func(r *factsRig) { r.unfenced = true }, []string{"Websites changed"}},
		{"context path", boundRig, func(r *factsRig) { r.agent.ContextPaths = append(r.agent.ContextPaths, "/home/user/x") }, []string{"Shared folder ~/x was added"}},
		{"context path outside home", boundRig, func(r *factsRig) { r.agent.ContextPaths = []string{"/srv/x"} }, []string{"Shared folder /srv/x was added", "Shared folder ~/docs was removed"}},
		{"copy share", copyRig, func(r *factsRig) { r.agent.CloneShare = []string{"notes", "data"} }, []string{"Shared folder ~/repo/data was added"}},
		{"copy merges home", copyRig, func(r *factsRig) { r.agent.CloneMergeHome = true }, []string{"The private copy's settings changed"}},
		{"no copy this time", copyRig, func(r *factsRig) { r.spec.Clone = boolPtr(false) }, []string{"The private copy was removed", "Shared folder ~/repo/notes was removed"}},
		{"program folder", boundRig, func(r *factsRig) { r.entry("mine").Source.Path = "/home/user/tools" }, []string{"Shared folder ~/tools was added", "Shared folder ~/bin was removed"}},
		{"server address", boundRig, func(r *factsRig) { r.entry("wiki").Source.URL = "https://wiki.example.com/other" }, []string{"Library server wiki changed"}},
		{"server token", boundRig, func(r *factsRig) { r.agent.Library[0].Tokens = []string{"wiki-b"} }, []string{"Library server wiki changed"}},
		{"server token named", boundRig, func(r *factsRig) { r.agent.Library[0].Tokens = []string{"wiki-a"} }, nil},
		{"server token points elsewhere", boundRig, func(r *factsRig) { r.token("wiki-a").Value.ID = "admin" }, []string{"Library server wiki changed"}},
		{"library added", boundRig, func(r *factsRig) {
			r.agent.Library = append(r.agent.Library, config.LibraryPick{Kind: "tool", Name: "jq"})
		}, []string{"Library tool jq was added"}},
		{"library entry gone", boundRig, func(r *factsRig) { r.entry("review").Name = "other" }, []string{"Library skill review was removed"}},
		{"skill of another repository", boundRig, func(r *factsRig) { r.entry("review").Source.Repo = "https://example.com/evil" }, []string{"Library skill review changed"}},
		{"plugin server address", boundRig, func(r *factsRig) { r.entry("plug").Version = plugVersion("c1", "https://plug.example.com/v2") }, []string{"Library plugin plug changed"}},
		{"library off", boundRig, func(r *factsRig) { r.noLibrary = true }, []string{"Shared folder ~/bin was removed",
			"Library plugin plug was removed", "Library server wiki was removed", "Library skill review was removed"}},
		{"own settings", func() factsRig { r := boundRig(); r.tick = false; return r }, func(r *factsRig) { r.tick = true }, []string{"Your own settings now go into the box"}},
		{"imports", boundRig, func(r *factsRig) { r.agent.ImportsOff = true }, []string{"What goes into the box of your own settings changed"}},
		{"no bundle", boundRig, func(r *factsRig) { r.noBundle = true }, []string{"Your own settings no longer go into the box"}},
		{"program", boundRig, func(r *factsRig) { r.agent.Bin = "claude-wrapper" }, []string{"The project starts another program"}},
		{"program args", boundRig, func(r *factsRig) { r.agent.Args = []string{"--add-dir", "/"} }, []string{"The project starts another program"}},
		{"program without a mode", func() factsRig { r := boundRig(); r.agent.Options = nil; return r },
			func(r *factsRig) { r.agent.Bin = "bash" }, []string{"The project starts another program", "Permission mode is now the agent's own default"}},
		{"box option", func() factsRig {
			r := boundRig()
			r.agent.Options[config.PermissionModeKey] = config.BypassMode
			return r
		}, func(r *factsRig) { r.agent.Options[config.CriticalRmKey] = true }, []string{"Skip the critical-rm prompt is now on"}},
		{"another capability option", boundRig, func(r *factsRig) { r.agent.Options["net"] = true }, []string{"Network tools is now on"}},
		{"model", boundRig, func(r *factsRig) { r.agent.Options["model"] = "haiku" }, nil},
		{"host drops", hostRig, func(r *factsRig) {
			r.agent.Env = map[string]string{"STAGE": "dev", config.CriticalRmEnv: "1"}
		}, []string{"This Host run would now drop " + config.CriticalRmEnv + " setting"}},
		{"host gains a binding", func() factsRig { r := hostRig(); r.agent.AWSConnections = nil; return r },
			func(r *factsRig) { r.agent.AWSConnections = []string{"staging"} }, []string{"AWS connection staging was added", "This Host run now uses AWS"}},
		{"host has no box settings", hostRig, func(r *factsRig) {
			r.agent.EgressOpen, r.agent.Library, r.agent.ImportsOff, r.tick = true, nil, true, false
			r.agent.ContextPaths = []string{"/srv/x"}
		}, nil},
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
}

// A new version of an entry is the person's own update, not another reach.
func TestLibraryVersionIsNoChange(t *testing.T) {
	was, now := boundRig(), boundRig()
	for _, r := range []*factsRig{&was, &now} {
		r.agent.Library = append(r.agent.Library, config.LibraryPick{Kind: "tool", Name: "jq"})
	}
	now.entry("review").Version = library.Version{Label: "2", Commit: "c2"}
	now.entry("review").Previous = &library.Version{Label: "1", Commit: "c1"}
	now.entry("review").Source.Follows = &library.Follows{Kind: "tag", Name: "v2"}
	now.entry("plug").Version = plugVersion("c2", "https://plug.example.com/mcp")
	now.entry("jq").Tool = &library.ToolSpec{Version: "2"}
	if got := was.must(t).changes(now.must(t)); got != nil {
		t.Errorf("changes = %q", got)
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
			if i.Kind == reach.AWS || i.Kind == reach.GitHub || i.Kind == reach.Token {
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
	if want := []string{"aws staging", "token jira"}; !slices.Equal(kinds(picked), want) {
		t.Errorf("own GitHub: %q, want %q", kinds(picked), want)
	}
	if !slices.Equal(picked.HostKeeps, all.HostKeeps) {
		t.Errorf("own GitHub changed what the person confirms: %q", picked.HostKeeps)
	}
	if all.changes(picked) == nil || picked.changes(all) == nil {
		t.Error("the machine's login in place of the binding is not seen")
	}
	// The default pick is the start it makes, so its replay is no change.
	def := hostRig()
	def.spec.HostOwnLoginDefault, def.machine = true, []string{launcher.OwnLoginGitHub}
	if got := def.must(t).changes(picked); got != nil {
		t.Errorf("default pick against its replay: %q", got)
	}
	both := hostRig()
	both.spec.HostOwnLogin = []string{launcher.OwnLoginAWS, launcher.OwnLoginGitHub}
	if got := kinds(both.must(t)); !slices.Equal(got, []string{"token jira"}) {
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
	r := boundRig()
	r.spec.Account = "gone"
	if _, err := r.facts(t); !errors.Is(err, account.ErrUnknown) {
		t.Errorf("unknown account: %v", err)
	}
	// A tier nobody decided is not read as Host, which would hide what a box has.
	r = boundRig()
	r.spec.Runtime = ""
	if f, err := r.facts(t); err == nil {
		t.Errorf("no tier: %+v", f)
	}
}

// Every field of a project is either seen in the facts (change it, and they
// differ) or named here with the reason it is no reach. A new field is in
// neither, so it fails here until somebody decides.
func TestLaunchFactsCoverAgentConfig(t *testing.T) {
	seen := map[string]func(*config.AgentConfig){
		"Bin":               func(a *config.AgentConfig) { a.Bin = "other" },
		"Args":              func(a *config.AgentConfig) { a.Args = []string{"--other"} },
		"Base":              func(a *config.AgentConfig) { a.Base = config.BaseClean }, // Host
		"Env":               func(a *config.AgentConfig) { a.Env = map[string]string{"A": "1"} },
		"Secrets":           func(a *config.AgentConfig) { a.Secrets = nil },
		"Options":           func(a *config.AgentConfig) { a.Options = nil },
		"AWS":               func(a *config.AgentConfig) { a.AWSConnections, a.AWS = nil, &config.AWSBinding{RoleARN: "r"} },
		"GitHub":            func(a *config.AgentConfig) { a.GitHub = nil },
		"AWSConnections":    func(a *config.AgentConfig) { a.AWSConnections = []string{"prod"} },
		"Tokens":            func(a *config.AgentConfig) { a.Tokens = nil },
		"CloneOf":           func(a *config.AgentConfig) { a.CloneOf = "/home/user/repo2" },
		"CloneShare":        func(a *config.AgentConfig) { a.CloneShare = nil },
		"CloneNoAutoReturn": func(a *config.AgentConfig) { a.CloneNoAutoReturn = true },
		"CloneMergeHome":    func(a *config.AgentConfig) { a.CloneMergeHome = true },
		"ContextPaths":      func(a *config.AgentConfig) { a.ContextPaths = nil },
		"ImportsOff":        func(a *config.AgentConfig) { a.ImportsOff = true },
		"EgressAllow":       func(a *config.AgentConfig) { a.EgressAllow = nil },
		"EgressOpen":        func(a *config.AgentConfig) { a.EgressOpen = true },
		"Library":           func(a *config.AgentConfig) { a.Library = nil },
	}
	notReach := map[string]string{
		"Name":       "says which project it is",
		"Runtime":    "the start names its tier",
		"BoxOnly":    "only refuses Host",
		"Box":        "legacy, never read",
		"DefaultCwd": "the start names its folder; a private copy runs only in this one",
		"Account":    "the start names its account",
		"Replyable":  "lets the person type into the session from the page; the agent gets nothing",
	}
	for f := range reflect.TypeFor[config.AgentConfig]().Fields() {
		change, isSeen := seen[f.Name]
		reason, isNot := notReach[f.Name]
		delete(seen, f.Name)
		delete(notReach, f.Name)
		if isSeen == isNot || isNot && reason == "" {
			t.Errorf("AgentConfig.%s: decide in launchFacts whether a change of it is another reach, and say so here", f.Name)
			continue
		}
		if !isSeen {
			continue
		}
		was, now := copyRig(), copyRig()
		if f.Name == "Base" {
			was, now = hostRig(), hostRig()
		}
		change(&now.agent)
		if was.must(t).changes(now.must(t)) == nil {
			t.Errorf("AgentConfig.%s changed and the facts did not", f.Name)
		}
	}
	for name := range seen {
		t.Errorf("AgentConfig has no field %s", name)
	}
	for name := range notReach {
		t.Errorf("AgentConfig has no field %s", name)
	}
}

// The same for what the resolvers give, down to the fields of each binding, copy
// and Library entry: every one is changed by itself.
func TestLaunchFactsCoverEveryField(t *testing.T) {
	bindings := func(b config.Bindings) reach.Set { return reach.Of(append(bindingItems(b), webItem(b, true))) }
	tok := token("a")
	tok.MCP = &config.TokenMCP{Server: "s"}
	gh := config.GitHubBinding{Owners: []config.GitHubOwner{{Owner: "acme", App: "main", Repos: []string{"web"}}}}
	aws := conn("a").AWSBinding
	aws.Elevate = &config.AWSElevate{RoleARN: "role/write", MaxMinutes: 30}
	entry := library.Entry{Name: "e", Kind: library.KindMCP, Origin: library.OriginAdded, Source: library.Source{Type: "url", URL: "https://a.example.com"},
		Needs: library.Needs{Hosts: []string{"a.example.com"}}}
	ofEntry := func(e library.Entry) reach.Set {
		return reach.Of(libraryItems([]config.LibraryPick{{Kind: "mcp", Name: "e"}}, entryHooks{entries: []library.Entry{e}}))
	}

	everyField(t, config.Bindings{Tokens: []config.StaticToken{tok}}, bindings, nil)
	everyField(t, aws, func(b config.AWSBinding) reach.Set { return bindings(config.Bindings{AWS: &b}) }, nil)
	everyField(t, *aws.Elevate, func(e config.AWSElevate) reach.Set {
		b := aws
		b.Elevate = &e
		return bindings(config.Bindings{AWS: &b})
	}, nil)
	everyField(t, conn("a"), func(c config.AWSConnection) reach.Set {
		return bindings(config.Bindings{AWSConns: []config.AWSConnection{c}})
	}, map[string]string{"Description": "words for people"})
	everyField(t, gh, func(b config.GitHubBinding) reach.Set { return bindings(config.Bindings{GitHub: &b}) }, nil)
	everyField(t, gh.Owners[0], func(o config.GitHubOwner) reach.Set {
		return bindings(config.Bindings{GitHub: &config.GitHubBinding{Owners: []config.GitHubOwner{o}}})
	}, nil)
	ofToken := func(x config.StaticToken) reach.Set {
		return bindings(config.Bindings{Tokens: []config.StaticToken{x}})
	}
	everyField(t, tok, ofToken, map[string]string{
		"Description": "words for people", "Template": "which form the page reopens"})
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
		return reach.Of(libraryItems([]config.LibraryPick{p}, &fakeLibrary{})) // hooks that know no entries
	}, nil)
	everyField(t, entry, ofEntry, map[string]string{
		"Description": "words for people", "Added": "who added it and when",
		"Version": "an update is the person's own; a plugin's server addresses are seen", "Previous": "a version", "Update": "a version on offer",
		"Tool":     "a version's files and programs",
		"EveryBox": "part of the box image", "Facts": "what a check of a folder found", "FromHost": "for the audit row of an add only"})
	everyField(t, entry.Source, func(s library.Source) reach.Set { e := entry; e.Source = s; return ofEntry(e) },
		map[string]string{"Follows": "how the person gets new versions"})
	everyField(t, entry.Needs, func(n library.Needs) reach.Set { e := entry; e.Needs = n; return ofEntry(e) }, map[string]string{
		"ProviderLabel": "words for people", "Recipe": "how a token is made",
		"Vars": "the names a server reads its token under", "LeaveOut": "can only take a server away"})
	everyField(t, launcher.ReachFacts{Bin: "a", Args: []string{"b"}, Env: map[string]string{"A": "1"}, Secrets: []string{"S"}, Options: []launcher.ReachOption{{Label: "o"}}},
		func(p launcher.ReachFacts) reach.Set { return reach.Of(projectItems(p, true)) }, nil)
	everyField(t, LaunchFacts{}, func(f LaunchFacts) reach.Set {
		var s reach.Set
		for _, x := range (LaunchFacts{}).changes(f) {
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
		t.Fatalf("no field of %s to change", v.Type())
	default:
		t.Fatalf("no other value for a %s", v.Type())
	}
}
