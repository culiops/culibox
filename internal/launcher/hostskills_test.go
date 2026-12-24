package launcher

import (
	"strings"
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
		{"login: the shell's rc files may name another", config.AgentConfig{Base: config.BaseLogin}, ""},
		{"the project's env wins", config.AgentConfig{Env: map[string]string{"CLAUDE_CONFIG_DIR": "/srv/own"}}, "/srv/own/skills"},
		{"the project's HOME", config.AgentConfig{Base: config.BaseClean, Env: map[string]string{"HOME": "/srv/home"}}, "/srv/home/.claude/skills"},
		{"a secret names the folder", config.AgentConfig{Secrets: []string{"CLAUDE_CONFIG_DIR"}}, ""},
		{"a secret names HOME", config.AgentConfig{Base: config.BaseClean, Secrets: []string{"HOME"}}, ""},
	} {
		if got := HostSkillsFolder(c.cfg, nil, *l.HostSkills); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		if got := HostConfigDir(c.cfg, nil, *l.HostSkills); got != strings.TrimSuffix(c.want, "/skills") {
			t.Errorf("%s: the config folder is %q", c.name, got)
		}
	}
	// An option can set the folder too, and New session can pick one.
	for env, want := range map[string]string{"CLAUDE_CONFIG_DIR": "", "HOME": "", "OTHER": "/home/u/.claude/skills"} {
		opts := []config.OptionDef{{Key: "where", Type: config.OptEnum, Choices: []string{"/srv/a"}, Env: env}}
		if got := HostSkillsFolder(config.AgentConfig{Base: config.BaseClean}, opts, *l.HostSkills); got != want {
			t.Errorf("an option sets %s: %q, want %q", env, got, want)
		}
	}
}

// The folder on the page is the one in the env a Host start really gets.
func TestHostSkillsFolderIsTheOneBuildUses(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	t.Setenv("CLAUDE_CONFIG_DIR", "/srv/daemon")
	layout, _ := bundle.LayoutFor("claude")
	for name, cfg := range map[string]config.AgentConfig{
		"inherit":  {},
		"clean":    {Base: config.BaseClean},
		"own env":  {Env: map[string]string{"CLAUDE_CONFIG_DIR": "/srv/own"}},
		"own HOME": {Base: config.BaseClean, Env: map[string]string{"HOME": "/srv/home"}},
	} {
		cfg.Name, cfg.Bin, cfg.Runtime = "p", "claude", config.RuntimeHost
		_, environ, err := New([]config.AgentConfig{cfg}, fakeResolver{}, nil).Build(SpawnSpec{Agent: "p", Cwd: t.TempDir()})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		env := map[string]string{}
		for _, kv := range environ {
			k, v, _ := strings.Cut(kv, "=")
			env[k] = v
		}
		if got, want := HostSkillsFolder(cfg, nil, *layout.HostSkills), layout.HostSkills.Folder(env); got != want || want == "" {
			t.Errorf("%s: the page says %q, the session gets %q", name, got, want)
		}
		if got, want := HostConfigDir(cfg, nil, *layout.HostSkills), layout.HostSkills.ConfigDir(env); got != want || want == "" {
			t.Errorf("%s: the preview reads %q, the session %q", name, got, want)
		}
	}
}
