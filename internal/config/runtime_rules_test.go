package config

import (
	"errors"
	"strings"
	"testing"
)

// assertRuntimeBoxText pins the wording of a refusal that asks for a stored tier: "runtime: box or host" for the bindings, since a
// project saved as Host may hold credentials (changes #414), and "runtime: box" for websites. The sentence ends at "(set it
// explicitly)" and no longer carries the old "host tier cannot contain credentials" tail.
func assertRuntimeBoxText(t *testing.T, err error, want string) {
	t.Helper()
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q must contain %q", err.Error(), want)
	}
	if !strings.HasSuffix(err.Error(), want) {
		t.Errorf("error %q must end at %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), "host tier cannot contain credentials") {
		t.Errorf("error %q still carries the old host-tier sentence", err.Error())
	}
}

// A project saved as Host keeps its credentials (changes #414): the four bindings take an explicit box or host. An empty runtime is
// still refused, because it means "the instance default" and nobody has said which tier the credentials are for.
func TestBindingsNeedAnExplicitRuntime(t *testing.T) {
	sets := map[string]func(*AgentConfig){
		"tokens":          func(a *AgentConfig) { a.Tokens = []string{"sentry-corp"} },
		"github":          func(a *AgentConfig) { a.GitHub = goodGitHub() },
		"aws_connections": func(a *AgentConfig) { a.AWSConnections = []string{"acme-read"} },
		"aws":             func(a *AgentConfig) { a.AWS = goodBinding() },
	}
	rows := []struct{ binding, runtime, want string }{
		{"tokens", "box", ""},
		{"tokens", "host", ""},
		{"tokens", "", "tokens require runtime: box or host (set it explicitly)"},
		{"github", "box", ""},
		{"github", "host", ""},
		{"github", "", "github binding requires runtime: box or host (set it explicitly)"},
		{"aws_connections", "box", ""},
		{"aws_connections", "host", ""},
		{"aws_connections", "", "aws_connections require runtime: box or host (set it explicitly)"},
		{"aws", "box", ""},
		{"aws", "host", ""},
		{"aws", "", "aws binding requires runtime: box or host (set it explicitly)"},
	}
	for _, r := range rows {
		t.Run(r.binding+"/"+r.runtime, func(t *testing.T) {
			a := AgentConfig{Name: "p", Bin: "claude", Runtime: r.runtime}
			sets[r.binding](&a)
			err := ValidateProfile(a, nil)
			if r.want == "" {
				if err != nil {
					t.Fatalf("runtime %q must be accepted, got %v", r.runtime, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("runtime %q must be refused", r.runtime)
			}
			assertRuntimeBoxText(t, err, r.want)
			// config.json: the instance default does not stand in for the missing word, whichever tier it names.
			c := Config{BindAddr: "127.0.0.1:8899", DefaultRuntime: RuntimeHost, Agents: []AgentConfig{a}}
			if err := c.Validate(); err == nil || !strings.Contains(err.Error(), r.want) {
				t.Fatalf("Config.Validate under default_runtime: host must refuse with %q, got %v", r.want, err)
			}
		})
	}
}

// Websites, folders and the private copy stay box-only: letting credentials onto a Host project opens none of them.
func TestHostProjectWithTokensStillRefusesWebsites(t *testing.T) {
	a := AgentConfig{Name: "p", Bin: "claude", Runtime: RuntimeHost, Tokens: []string{"sentry-corp"}, EgressAllow: []string{"pypi.org"}}
	err := ValidateProfile(a, nil)
	if err == nil {
		t.Fatal("a Host project with a websites list was accepted")
	}
	assertRuntimeBoxText(t, err, "egress_allow and egress_open need runtime: box (set it explicitly)")
	var fe *FieldError
	if !errors.As(err, &fe) || fe.Path != "egress_allow" {
		t.Fatalf("the refusal names %+v, want egress_allow", fe)
	}
}

// TestValidateProfileRulesUnchanged pins the rules that stay box-only (#414 R2): which fields refuse which runtime.
func TestValidateProfileRulesUnchanged(t *testing.T) {
	base := func() AgentConfig { return AgentConfig{Name: "p", Bin: "claude"} }
	fields := []struct {
		name string
		set  func(*AgentConfig)
		// blankRefused: ValidateProfile refuses an empty runtime. The egress rules need an explicit box; the folder
		// and private copy rules look only at an explicit host here, and the instance default is applied by Config.Validate.
		blankRefused bool
		hostWords    string
		// cfgBlankOK: Config.Validate under default_runtime: host does not refuse a blank-runtime private copy; ProfileManager.Save does
		// (internal/web TestSaveCloneProfileNeedsBoxTier). That is today's split and it stays.
		cfgBlankOK bool
	}{
		{"egress_allow", func(a *AgentConfig) { a.EgressAllow = []string{"pypi.org"} }, true, "egress_allow and egress_open need runtime: box (set it explicitly)", false},
		{"egress_open", func(a *AgentConfig) { a.EgressOpen = true }, true, "egress_allow and egress_open need runtime: box (set it explicitly)", false},
		{"context_paths", func(a *AgentConfig) { a.ContextPaths = []string{"/srv/data"} }, false, `context_paths needs runtime "box"`, false},
		{"clone_of", func(a *AgentConfig) { a.CloneOf = "/srv/repo"; a.DefaultCwd = "/home/u/copy" }, false, "clone mode runs only in a box", true},
	}
	for _, f := range fields {
		t.Run(f.name, func(t *testing.T) {
			host := base()
			f.set(&host)
			host.Runtime = RuntimeHost
			err := ValidateProfile(host, nil)
			if err == nil || !strings.Contains(err.Error(), f.hostWords) {
				t.Fatalf("runtime host must be refused with %q, got %v", f.hostWords, err)
			}
			if strings.Contains(err.Error(), "host tier cannot contain credentials") {
				t.Errorf("old sentence left in %q", err.Error())
			}
			blank := base()
			f.set(&blank)
			err = ValidateProfile(blank, nil)
			if f.blankRefused && (err == nil || !strings.Contains(err.Error(), "runtime: box")) {
				t.Fatalf("a missing runtime must be refused, got %v", err)
			}
			if !f.blankRefused && err != nil {
				t.Fatalf("a missing runtime is accepted by ValidateProfile for %s (the instance default decides later), got %v", f.name, err)
			}
			box := base()
			f.set(&box)
			box.Runtime = RuntimeBox
			if err := ValidateProfile(box, nil); err != nil {
				t.Fatalf("runtime box must be accepted, got %v", err)
			}
			// Under default_runtime: host a missing runtime resolves to host, three of the four refuse it here; the private copy is refused by ProfileManager.Save.
			blank = base()
			f.set(&blank)
			c := Config{BindAddr: "127.0.0.1:8899", DefaultRuntime: RuntimeHost, Agents: []AgentConfig{blank}}
			err = c.Validate()
			if !f.cfgBlankOK && err == nil {
				t.Fatalf("a missing runtime under default_runtime: host must be refused for %s", f.name)
			}
			if f.cfgBlankOK && err != nil {
				t.Fatalf("Config.Validate takes %s with a blank runtime today (the manager refuses it), got %v", f.name, err)
			}
		})
	}
}
