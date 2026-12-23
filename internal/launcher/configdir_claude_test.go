package launcher

import (
	"testing"

	"github.com/culiops/culibox/internal/config"
)

// What a Host start will read is said only when nothing but the base env can
// decide it: a wrong folder would refuse a conversation that is there.
func TestConfigDirFor(t *testing.T) {
	t.Setenv("HOME", "/home/user")
	t.Setenv("CLAUDE_CONFIG_DIR", "/srv/claude")
	on := true
	defs := []config.OptionDef{{Key: "folder", Type: config.OptEnum, Choices: []string{"/opt/one"}, Env: "CLAUDE_CONFIG_DIR", OfferUnset: &on}}
	for _, tc := range []struct {
		name string
		cfg  config.AgentConfig
		opts map[string]any
		want string
	}{
		{"inherit", config.AgentConfig{Base: config.BaseInherit}, nil, "/srv/claude"},
		{"clean drops the daemon's", config.AgentConfig{Base: config.BaseClean}, nil, "/home/user/.claude"},
		{"login drops it too", config.AgentConfig{Base: config.BaseLogin}, nil, "/home/user/.claude"},
		{"its own folder", config.AgentConfig{Base: config.BaseClean, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/x"}}, nil, ""},
		{"another HOME", config.AgentConfig{Base: config.BaseClean, Env: map[string]string{"HOME": "/x"}}, nil, ""},
		{"the same HOME", config.AgentConfig{Base: config.BaseClean, Env: map[string]string{"HOME": "/home/user"}}, nil, "/home/user/.claude"},
		{"another HOME beside the daemon's folder", config.AgentConfig{Base: config.BaseInherit, Env: map[string]string{"HOME": "/x"}}, nil, "/srv/claude"},
		{"a secret names it", config.AgentConfig{Base: config.BaseClean, Secrets: []string{"CLAUDE_CONFIG_DIR"}}, nil, ""},
		{"a secret names HOME", config.AgentConfig{Base: config.BaseClean, Secrets: []string{"HOME"}}, nil, ""},
		{"another secret", config.AgentConfig{Base: config.BaseClean, Secrets: []string{"SOME_NAME"}}, nil, "/home/user/.claude"},
		{"an option of this start", config.AgentConfig{Base: config.BaseClean}, map[string]any{"folder": "/opt/one"}, ""},
	} {
		tc.cfg.Name, tc.cfg.Bin = "p", "claude"
		l := New([]config.AgentConfig{tc.cfg}, nil, defs)
		if got := l.ConfigDirFor(SpawnSpec{Agent: "p", Runtime: config.RuntimeHost, Options: tc.opts}); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := New(nil, nil, nil).ConfigDirFor(SpawnSpec{Agent: "p"}); got != "" {
		t.Errorf("no such project: %q", got)
	}
}
