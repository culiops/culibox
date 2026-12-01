package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/desk"
)

func deskForTest(t *testing.T) (*desk.Desk, string, string) {
	t.Helper()
	home := t.TempDir()
	data := filepath.Join(home, "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	return desk.New(desk.Options{Home: home, DataDir: data, DefaultInstance: true}), home, data
}

func TestDeskSeedNeedsAClaudeAgent(t *testing.T) {
	d, _, data := deskForTest(t)
	agents := []config.AgentConfig{{Name: "zsh", Bin: "/bin/zsh"}, {Name: "work", Bin: "claude"}}
	p, ok, reason := deskSeed(agents, nil, "", d)
	if ok || p.Name != "" {
		t.Fatalf("seeded without an agent named claude: %+v", p)
	}
	if reason != "Desk needs Claude Code configured (culibox init)." {
		t.Fatalf("reason = %q", reason)
	}
	if d.ProfileName() != "" {
		t.Fatalf("name set with no profile: %q", d.ProfileName())
	}
	if _, err := os.Stat(filepath.Join(data, desk.FileName)); !os.IsNotExist(err) {
		t.Fatal("boot wrote desk.json")
	}
}

func TestDeskSeedUsesTheClaudeAgentsBinNotItsKind(t *testing.T) {
	d, home, data := deskForTest(t)
	agents := []config.AgentConfig{{Name: "claude", Bin: "/opt/bin/my-agent", Account: "work", Options: map[string]any{"model": "x"}}}
	p, ok, reason := deskSeed(agents, nil, "", d)
	if !ok || reason != "" {
		t.Fatalf("no seed: %q", reason)
	}
	if p.Name != "desk" || p.Bin != "/opt/bin/my-agent" || p.Runtime != config.RuntimeBox || !p.BoxOnly ||
		p.DefaultCwd != filepath.Join(home, "culibox") || p.Account != "" || p.Options != nil {
		t.Fatalf("seed = %+v", p)
	}
	if d.ProfileName() != "desk" {
		t.Fatalf("name = %q", d.ProfileName())
	}
	if _, err := os.Stat(filepath.Join(data, desk.FileName)); !os.IsNotExist(err) {
		t.Fatal("boot wrote desk.json")
	}
}

func TestDeskSeedNameCollisions(t *testing.T) {
	claude := config.AgentConfig{Name: "claude", Bin: "claude"}
	cases := []struct {
		name     string
		agents   []config.AgentConfig
		store    []string
		recorded string
		want     string
	}{
		{"free", []config.AgentConfig{claude}, nil, "", "desk"},
		{"config profile named desk", []config.AgentConfig{claude, {Name: "desk", Bin: "bash"}}, nil, "", "desk-culibox"},
		{"stored profile named desk", []config.AgentConfig{claude}, []string{"desk"}, "", "desk-culibox"},
		{"both taken", []config.AgentConfig{claude, {Name: "desk"}}, []string{"desk-culibox"}, "", "desk-culibox-2"},
		{"recorded name is its own override, not a collision", []config.AgentConfig{claude}, []string{"desk-culibox"}, "desk-culibox", "desk-culibox"},
		{"recorded desk with a desk override in the store", []config.AgentConfig{claude}, []string{"desk"}, "desk", "desk"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, _, _ := deskForTest(t)
			p, ok, _ := deskSeed(c.agents, c.store, c.recorded, d)
			if !ok || p.Name != c.want || d.ProfileName() != c.want {
				t.Fatalf("name = %q (desk knows %q), want %q", p.Name, d.ProfileName(), c.want)
			}
		})
	}
}

func TestStoreProfileNames(t *testing.T) {
	got := storeProfileNames([]config.AgentConfig{{Name: "a"}, {Name: "b"}})
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("got %v", got)
	}
	if storeProfileNames(nil) == nil {
		t.Fatal("nil result")
	}
}
