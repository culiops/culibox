package launcher

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

// The mode PermissionModeFor says is the one in the command Build makes, over
// every way a mode can be picked.
func TestPermissionModeForIsWhatBuildRuns(t *testing.T) {
	legacy := config.OptionDef{Key: "yolo", Label: "Yolo", Type: config.OptBool, Flag: "--dangerously-skip-permissions"}
	defs := append(config.Defaults().Options, legacy)
	const mode = config.PermissionModeKey
	for _, c := range []struct {
		name string
		cfg  config.AgentConfig
		opts map[string]any
		want string
	}{
		{"nothing picked asks first", config.AgentConfig{Bin: "claude"}, nil, "manual"},
		{"project default", config.AgentConfig{Bin: "claude", Options: map[string]any{mode: "auto"}}, nil, "auto"},
		{"override", config.AgentConfig{Bin: "claude", Options: map[string]any{mode: "auto"}}, map[string]any{mode: "plan"}, "plan"},
		{"override not offered", config.AgentConfig{Bin: "claude"}, map[string]any{mode: config.BypassMode}, "manual"},
		{"override not valid", config.AgentConfig{Bin: "claude", Options: map[string]any{mode: "auto"}}, map[string]any{mode: "nope"}, "auto"},
		{"args", config.AgentConfig{Bin: "claude", Args: []string{"--permission-mode=acceptEdits"}}, nil, "acceptEdits"},
		{"args and default", config.AgentConfig{Bin: "claude", Args: []string{"--permission-mode", "plan"}, Options: map[string]any{mode: "auto"}}, nil, "auto"},
		{"bypass in args", config.AgentConfig{Bin: "claude", Args: []string{"--dangerously-skip-permissions"}}, nil, config.BypassMode},
		{"bypass option", config.AgentConfig{Bin: "claude", Options: map[string]any{mode: config.BypassMode}}, nil, config.BypassMode},
		{"legacy bool", config.AgentConfig{Bin: "claude", Options: map[string]any{"yolo": true}}, nil, config.BypassMode},
		{"legacy bool under a mode", config.AgentConfig{Bin: "claude", Options: map[string]any{"yolo": true, mode: "plan"}}, nil, "plan"},
		{"another agent", config.AgentConfig{Bin: "bash"}, nil, ""},
	} {
		for _, tier := range []string{config.RuntimeBox, config.RuntimeHost} {
			c.cfg.Name, c.cfg.Base = "p", config.BaseClean
			l := New([]config.AgentConfig{c.cfg}, fakeResolver{}, defs)
			spec := SpawnSpec{Agent: "p", Runtime: tier, Options: c.opts}
			if got := l.PermissionModeFor(spec); got != c.want {
				t.Errorf("%s on %s: mode %q, want %q", c.name, tier, got, c.want)
			}
			if tier == config.RuntimeHost {
				continue // Build looks the program up on this machine
			}
			argv, _, err := l.Build(spec)
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			built := config.ArgsMode(argv)
			if config.ArgsBypass(argv) {
				built = config.BypassMode
			}
			if built != c.want {
				t.Errorf("%s: Build runs %q, want %q (%q)", c.name, built, c.want, argv)
			}
		}
	}
	if got := New(nil, fakeResolver{}, defs).PermissionModeFor(SpawnSpec{Agent: "none"}); got != "" {
		t.Errorf("unknown agent: %q", got)
	}
}

func TestReachFor(t *testing.T) {
	defs := append(config.Defaults().Options,
		config.OptionDef{Key: "net", Type: config.OptBool, Flag: "--net"},
		config.OptionDef{Key: "yolo", Type: config.OptBool, Flag: "--dangerously-skip-permissions"})
	cfg := config.AgentConfig{Name: "p", Bin: "claude", Args: []string{"-v"},
		Env: map[string]string{"A": "1", config.CriticalRmEnv: "1"}, Secrets: []string{"S", config.CriticalRmEnv},
		Options: map[string]any{"model": "opus", "effort": "low", "net": true, config.PermissionModeKey: config.BypassMode, config.CriticalRmKey: true}}
	l := New([]config.AgentConfig{cfg}, fakeResolver{}, defs)

	box, err := l.ReachFor(SpawnSpec{Agent: "p", Runtime: config.RuntimeBox})
	if err != nil {
		t.Fatal(err)
	}
	labels := func(f ReachFacts) (out []string) {
		for _, o := range f.Options {
			out = append(out, o.Label)
		}
		return out
	}
	if want := []string{"net", "Skip the critical-rm prompt"}; !reflect.DeepEqual(labels(box), want) {
		t.Errorf("box options %q, want %q", labels(box), want)
	}
	if box.Base != "" || len(box.Env) != 2 || len(box.Secrets) != 2 || box.Bin != "claude" || !slices.Equal(box.Args, cfg.Args) {
		t.Errorf("box facts %+v", box)
	}
	host, err := l.ReachFor(SpawnSpec{Agent: "p", Runtime: config.RuntimeHost})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(labels(host), []string{"net"}) || host.Base != config.BaseInherit ||
		!reflect.DeepEqual(host.Env, map[string]string{"A": "1"}) || !slices.Equal(host.Secrets, []string{"S"}) {
		t.Errorf("host facts %+v", host)
	}
	if len(cfg.Env) != 2 || len(cfg.Secrets) != 2 {
		t.Errorf("the profile itself was changed: %+v", cfg)
	}
	if _, err := l.ReachFor(SpawnSpec{Agent: "gone", Runtime: config.RuntimeBox}); !errors.Is(err, ErrUnknownAgent) {
		t.Errorf("unknown agent: %v", err)
	}
}
