package launcher

import (
	"testing"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
)

// The folder is the one a Host session of the project would read: the env it
// is composed from, not the daemon's (#485).
func TestHostSkillsFolder(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	t.Setenv("CLAUDE_CONFIG_DIR", "/srv/daemon")
	l, ok := bundle.LayoutFor("claude")
	if !ok || l.HostSkills == nil {
		t.Fatal("no Host skills for claude")
	}
	for _, c := range []struct {
		name string
		cfg  config.AgentConfig
		want string
	}{
		{"inherit takes the daemon's config folder", config.AgentConfig{}, "/srv/daemon/skills"},
		{"clean drops it", config.AgentConfig{Base: config.BaseClean}, "/home/u/.claude/skills"},
		{"login starts clean", config.AgentConfig{Base: config.BaseLogin}, "/home/u/.claude/skills"},
		{"the project's env wins", config.AgentConfig{Env: map[string]string{"CLAUDE_CONFIG_DIR": "/srv/own"}}, "/srv/own/skills"},
		{"the project's HOME", config.AgentConfig{Base: config.BaseClean, Env: map[string]string{"HOME": "/srv/home"}}, "/srv/home/.claude/skills"},
		{"a secret names the folder", config.AgentConfig{Secrets: []string{"CLAUDE_CONFIG_DIR"}}, ""},
		{"a secret names HOME", config.AgentConfig{Base: config.BaseClean, Secrets: []string{"HOME"}}, ""},
	} {
		if got := HostSkillsFolder(c.cfg, *l.HostSkills); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
