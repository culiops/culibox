package config

import (
	"strings"
	"testing"
)

// assertRuntimeBoxText pins the wording of a refusal that asks for runtime: box: the sentence ends at "(set it explicitly)" and
// no longer carries the old "host tier cannot contain credentials" tail (#414: wording only, no rule change).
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

// TestValidateProfileRulesUnchanged pins TODAY's validation after the rewording (#414 R2): which fields refuse which runtime.
// The web editor now sends runtime: box in the same save, so the server rules must stay exactly as they were.
func TestValidateProfileRulesUnchanged(t *testing.T) {
	base := func() AgentConfig { return AgentConfig{Name: "p", Bin: "claude"} }
	fields := []struct {
		name string
		set  func(*AgentConfig)
		// blankRefused: ValidateProfile refuses an empty runtime. The credential and egress rules need an explicit box; the folder
		// and private copy rules look only at an explicit host here, and the instance default is applied by Config.Validate.
		blankRefused bool
		hostWords    string
		// cfgBlankOK: Config.Validate under default_runtime: host does not refuse a blank-runtime private copy; ProfileManager.Save does
		// (internal/web TestSaveCloneProfileNeedsBoxTier). That is today's split and it stays.
		cfgBlankOK bool
	}{
		{"aws_connections", func(a *AgentConfig) { a.AWSConnections = []string{"acme-read"} }, true, "aws_connections require runtime: box (set it explicitly)", false},
		{"github", func(a *AgentConfig) { a.GitHub = goodGitHub() }, true, "github binding requires runtime: box (set it explicitly)", false},
		{"egress_allow", func(a *AgentConfig) { a.EgressAllow = []string{"pypi.org"} }, true, "egress_allow and egress_open need runtime: box (set it explicitly)", false},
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
			// Under default_runtime: host a missing runtime resolves to host, four of the five refuse it here; the private copy is refused by ProfileManager.Save.
			blank = base()
			f.set(&blank)
			c := Config{BindAddr: "127.0.0.1:8899", DefaultRuntime: RuntimeHost, Agents: []AgentConfig{blank},
				AWSConnections: []AWSConnection{goodConn("acme-read")}}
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
