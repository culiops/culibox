package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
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

func TestBootBoxedCwdsLeavesDeskOutUntilItIsOurs(t *testing.T) {
	d, home, _ := deskForTest(t)
	deskDir := filepath.Join(home, "culibox")
	other := filepath.Join(home, "proj")
	cwds := []string{other, deskDir}

	// A pre-existing user folder at the Desk path: Desk is not Ours, so boot
	// does not record it as a boxed workspace.
	if err := os.Mkdir(deskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deskDir, "mine.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := bootBoxedCwds(cwds, d); len(got) != 1 || got[0] != other {
		t.Fatalf("foreign folder: got %v", got)
	}
	// Absent too.
	if err := os.RemoveAll(deskDir); err != nil {
		t.Fatal(err)
	}
	if got := bootBoxedCwds(cwds, d); len(got) != 1 || got[0] != other {
		t.Fatalf("absent: got %v", got)
	}
	// Ours: kept (a spawn would record it anyway).
	if _, err := d.Create(""); err != nil {
		t.Fatal(err)
	}
	if got := bootBoxedCwds(cwds, d); len(got) != 2 {
		t.Fatalf("ours: got %v", got)
	}
	// No Desk profile this boot: nothing is filtered.
	if got := bootBoxedCwds(cwds, nil); len(got) != 2 {
		t.Fatalf("no desk: got %v", got)
	}
	// The input is not changed.
	if len(cwds) != 2 || cwds[1] != deskDir {
		t.Fatalf("input changed: %v", cwds)
	}
}

func TestDeskSeedWarnsWhenARecordedNameShadowsAConfigAgent(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	claude := config.AgentConfig{Name: "claude", Bin: "claude"}

	d, _, _ := deskForTest(t)
	p, ok, _ := deskSeed([]config.AgentConfig{claude, {Name: "desk", Bin: "bash"}}, nil, "desk", d)
	if !ok || p.Name != "desk" {
		t.Fatalf("resolution changed: %+v", p)
	}
	if n := strings.Count(buf.String(), "\n"); n != 1 || !strings.Contains(buf.String(), `"desk"`) || !strings.Contains(buf.String(), "config") {
		t.Fatalf("want one warning naming the profile, got %q", buf.String())
	}

	// No warning for a recorded name that only a stored override has, or none at all.
	buf.Reset()
	d2, _, _ := deskForTest(t)
	deskSeed([]config.AgentConfig{claude}, []string{"desk"}, "desk", d2)
	d3, _, _ := deskForTest(t)
	deskSeed([]config.AgentConfig{claude, {Name: "desk"}}, nil, "", d3)
	if buf.Len() != 0 {
		t.Fatalf("unexpected warning: %q", buf.String())
	}
}
