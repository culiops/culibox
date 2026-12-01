package main

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/desk"
	"github.com/culiops/culibox/internal/launcher"
	"github.com/culiops/culibox/internal/session"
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

type deskSetter struct{ got session.DeskPrep }

func (s *deskSetter) SetDesk(d session.DeskPrep) { s.got = d }

// wireDesk is what boot calls: the session manager gets Desk (so spawns in its
// folder are gated and prepared) and Desk gets the guides embedded in the binary,
// at this build's version. A missed wiring would leave guides/ empty without an
// error, so the result is read back from disk.
func TestWireDeskGivesGuidesAndTheSpawnGate(t *testing.T) {
	d, _, _ := deskForTest(t)
	set := &deskSetter{}
	wireDesk(d, set, "v1.2.3", "abc1234")
	if set.got != session.DeskPrep(d) {
		t.Fatalf("the session manager was given %v, want the Desk", set.got)
	}
	if st, err := d.Create(""); err != nil || st.Kind != desk.Ours {
		t.Fatalf("Create = %+v, %v", st, err)
	}
	for _, rel := range []string{"README.md", "ABOUT.md", filepath.Join("docs", "INSTALL.md")} {
		b, err := os.ReadFile(filepath.Join(d.Path(), "guides", rel))
		if err != nil || len(b) == 0 {
			t.Fatalf("guides/%s after wireDesk and Create: %d bytes, %v", rel, len(b), err)
		}
		if rel == "ABOUT.md" && !strings.Contains(string(b), "v1.2.3") {
			t.Fatalf("ABOUT.md does not carry the build's version: %s", b)
		}
	}
	if v, ok := desk.GuidesVersion(d.Path()); !ok || v != "v1.2.3" {
		t.Fatalf("guides version = %q, %v", v, ok)
	}
}

// Boot must call wireDesk: nothing else gives the manager its Desk or Desk its
// guides, and a Desk with neither still builds and runs.
func TestMainCallsWireDesk(t *testing.T) {
	b, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "wireDesk(dk, mgr, version, buildCommit())") {
		t.Fatal("main.go does not call wireDesk(dk, mgr, version, buildCommit())")
	}
}

// The built-in Desk profile through the real launcher, on a manager with no box
// layer: the spawn is refused as containment unavailable, in Desk's folder and
// out of it, and no session of any tier is made. Desk never falls back to Host.
func TestDeskProfileWithNoBoxLayerNeverRunsOnHost(t *testing.T) {
	d, _, _ := deskForTest(t)
	if err := os.MkdirAll(d.Path(), 0o755); err != nil {
		t.Fatal(err)
	}
	lnch := launcher.New([]config.AgentConfig{desk.Profile("desk", "sleep", d.Path())}, nil, nil)
	mgr := session.NewManager(lnch, nil, 1<<16, time.Minute)
	wireDesk(d, mgr, "v1", "abc")
	for _, cwd := range []string{d.Path(), t.TempDir(), ""} {
		s, err := mgr.Spawn(launcher.SpawnSpec{Agent: "desk", Cwd: cwd})
		if err == nil {
			_ = mgr.Kill(s.ID)
			t.Fatalf("the Desk profile started in %q with no box layer (runtime %q)", cwd, s.Runtime)
		}
		if !errors.Is(err, box.ErrBoxUnavailable) {
			t.Fatalf("cwd %q: err = %v, want box.ErrBoxUnavailable", cwd, err)
		}
	}
	if n := len(mgr.List()); n != 0 {
		t.Fatalf("%d sessions after refused spawns", n)
	}
}
