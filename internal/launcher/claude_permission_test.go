package launcher

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/config"
)

// permDefs are the two built-in capability options plus the older bypass bool,
// as a profile with a hand-written options block still carries it.
func permDefs() []config.OptionDef {
	return []config.OptionDef{
		{Key: "skip_permissions", Label: "Skip permissions", Type: config.OptBool, Flag: "--dangerously-skip-permissions", Bins: []string{"claude"}},
		{Key: config.PermissionModeKey, Label: "Permission mode", Type: config.OptEnum, Flag: "--permission-mode",
			Choices: []string{"manual", "acceptEdits", "auto", "plan", config.BypassMode}, Bins: []string{"claude"}},
		{Key: config.CriticalRmKey, Label: "Skip the critical-rm prompt", Type: config.OptBool, Env: config.CriticalRmEnv,
			Bins: []string{"claude"}, Tier: config.RuntimeBox},
	}
}

// fakeClaudeOnPath puts an executable named claude first on PATH, so an
// inherit-base profile resolves it.
func fakeClaudeOnPath(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func permLauncher(base string, opts map[string]any) *AgentLauncher {
	return New([]config.AgentConfig{{Name: "a", Bin: "claude", Base: base, Options: opts}}, fakeResolver{}, permDefs())
}

func hasArg(argv []string, s string) bool {
	for _, a := range argv {
		if a == s {
			return true
		}
	}
	return false
}

func hasDrop(drops []OptionDrop, key, reason string) bool {
	for _, d := range drops {
		if d.Key == key && d.Reason == reason {
			return true
		}
	}
	return false
}

// Review Focus 1: an untouched legacy profile keeps its flag, with no enum flag.
func TestLegacyBypassArgvUnchanged(t *testing.T) {
	fakeClaudeOnPath(t)
	l := New([]config.AgentConfig{{Name: "a", Bin: "claude", Base: config.BaseInherit,
		Options: map[string]any{"skip_permissions": true}}}, fakeResolver{}, permDefs())
	argv, _, err := l.Build(SpawnSpec{Agent: "a", Runtime: config.RuntimeHost})
	if err != nil {
		t.Fatal(err)
	}
	if !hasArg(argv, "--dangerously-skip-permissions") || hasArg(argv, "--permission-mode") {
		t.Fatalf("argv = %v", argv)
	}
}

// Review Focus 4: both forms on one profile give only the enum.
func TestEnumSupersedesLegacy(t *testing.T) {
	fakeClaudeOnPath(t)
	l := New([]config.AgentConfig{{Name: "a", Bin: "claude", Base: config.BaseInherit,
		Options: map[string]any{"skip_permissions": true, "permission_mode": "plan"}}}, fakeResolver{}, permDefs())
	argv, _, err := l.Build(SpawnSpec{Agent: "a", Runtime: config.RuntimeHost})
	if err != nil {
		t.Fatal(err)
	}
	if !argvHasPair(argv, "--permission-mode", "plan") || hasArg(argv, "--dangerously-skip-permissions") {
		t.Fatalf("argv = %v", argv)
	}
}

func TestPermissionModeOverrideOnLegacyProfileAccepted(t *testing.T) {
	fakeClaudeOnPath(t)
	l := New([]config.AgentConfig{{Name: "a", Bin: "claude", Base: config.BaseInherit,
		Options: map[string]any{"skip_permissions": true}}}, fakeResolver{}, permDefs())
	spec := SpawnSpec{Agent: "a", Runtime: config.RuntimeHost, Options: map[string]any{"permission_mode": "plan"}}
	if d := l.DroppedOptions(spec); len(d) != 0 {
		t.Fatalf("dropped = %v", d)
	}
	argv, _, err := l.Build(spec)
	if err != nil {
		t.Fatal(err)
	}
	if !argvHasPair(argv, "--permission-mode", "plan") || hasArg(argv, "--dangerously-skip-permissions") {
		t.Fatalf("argv = %v", argv)
	}
}

func TestCriticalRmEnvBoxedBypassOnly(t *testing.T) {
	bypass := map[string]any{"permission_mode": config.BypassMode, "skip_critical_rm_prompt": true}
	l := permLauncher(config.BaseClean, bypass)
	_, env, err := l.Build(SpawnSpec{Agent: "a", Runtime: config.RuntimeBox})
	if err != nil {
		t.Fatal(err)
	}
	if got := envMap(env)[config.CriticalRmEnv]; got != "1" {
		t.Fatalf("boxed bypass: env = %q, want 1", got)
	}

	plan := map[string]any{"permission_mode": "plan", "skip_critical_rm_prompt": true}
	l = permLauncher(config.BaseClean, plan)
	spec := SpawnSpec{Agent: "a", Runtime: config.RuntimeBox}
	_, env, err = l.Build(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := envMap(env)[config.CriticalRmEnv]; ok {
		t.Fatal("boxed plan must not carry the critical-rm env")
	}
	if d := l.DroppedOptions(spec); !hasDrop(d, "skip_critical_rm_prompt", "needs Permission mode: Bypass") {
		t.Fatalf("dropped = %v", d)
	}
}

// The older bypass bool is Bypass too: boxed with critical-rm on, the env is injected, and the enum flag stays out.
func TestCriticalRmEnvBoxedLegacyBypass(t *testing.T) {
	legacy := map[string]any{"skip_permissions": true, "skip_critical_rm_prompt": true}
	l := permLauncher(config.BaseClean, legacy)
	spec := SpawnSpec{Agent: "a", Runtime: config.RuntimeBox}
	argv, env, err := l.Build(spec)
	if err != nil {
		t.Fatal(err)
	}
	if got := envMap(env)[config.CriticalRmEnv]; got != "1" {
		t.Fatalf("boxed legacy bypass: env = %q, want 1", got)
	}
	if !hasArg(argv, "--dangerously-skip-permissions") || hasArg(argv, "--permission-mode") {
		t.Fatalf("argv = %v", argv)
	}
	if d := l.DroppedOptions(spec); len(d) != 0 {
		t.Fatalf("dropped = %v", d)
	}
}

// Review Focus 3.
func TestCriticalRmNeverOnHost(t *testing.T) {
	fakeClaudeOnPath(t)
	bypass := map[string]any{"permission_mode": config.BypassMode, "skip_critical_rm_prompt": true}
	l := permLauncher(config.BaseClean, bypass)
	_, env, err := l.Build(SpawnSpec{Agent: "a", Runtime: config.RuntimeHost})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := envMap(env)[config.CriticalRmEnv]; ok {
		t.Fatal("host spawn carries the critical-rm env")
	}

	t.Setenv(config.CriticalRmEnv, "1")
	l = permLauncher(config.BaseInherit, bypass)
	_, env, err = l.Build(SpawnSpec{Agent: "a", Runtime: config.RuntimeHost})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := envMap(env)[config.CriticalRmEnv]; ok {
		t.Fatal("inherited daemon env leaked the critical-rm env to a host spawn")
	}
	// profile env and the secret layer too
	l = New([]config.AgentConfig{{Name: "a", Bin: "claude", Base: config.BaseInherit,
		Env: map[string]string{config.CriticalRmEnv: "1"}, Secrets: []string{config.CriticalRmEnv}}},
		fakeResolver{vals: map[string]string{config.CriticalRmEnv: "1"}}, permDefs())
	_, env, err = l.Build(SpawnSpec{Agent: "a", Runtime: config.RuntimeHost})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := envMap(env)[config.CriticalRmEnv]; ok {
		t.Fatal("profile env/secret carried the critical-rm env onto the host")
	}
}

func TestLoginBaseUnsetsBoxOnlyEnv(t *testing.T) {
	l := permLauncher(config.BaseLogin, nil)
	argv, _, err := l.Build(SpawnSpec{Agent: "a", Runtime: config.RuntimeHost})
	if err != nil {
		t.Fatal(err)
	}
	last := argv[len(argv)-1]
	if !strings.HasPrefix(last, "exec env -u "+config.CriticalRmEnv+" ") {
		t.Fatalf("login -c string = %q", last)
	}
}

func TestBoxOnlyOptionFor(t *testing.T) {
	l := permLauncher(config.BaseClean, map[string]any{"skip_critical_rm_prompt": false})
	got, err := l.BoxOnlyOptionFor(SpawnSpec{Agent: "a", Options: map[string]any{"skip_critical_rm_prompt": true}})
	if err != nil || got != `"Skip the critical-rm prompt" runs only in a box` {
		t.Fatalf("got %q, %v", got, err)
	}
	got, err = l.BoxOnlyOptionFor(SpawnSpec{Agent: "a"})
	if err != nil || got != "" {
		t.Fatalf("no override: got %q, %v", got, err)
	}
	// Host runtime must not hide the request: the override is still refused.
	got, err = l.BoxOnlyOptionFor(SpawnSpec{Agent: "a", Runtime: config.RuntimeHost, Options: map[string]any{"skip_critical_rm_prompt": true}})
	if err != nil || got == "" {
		t.Fatalf("host override: got %q, %v", got, err)
	}
	if _, err := l.BoxOnlyOptionFor(SpawnSpec{Agent: "nope"}); err == nil {
		t.Fatal("unknown agent should error")
	}
}

// A profile default is not a request: only the spawn's own overrides count.
func TestBoxOnlyOptionForIgnoresProfileDefault(t *testing.T) {
	l := permLauncher(config.BaseClean, map[string]any{"skip_critical_rm_prompt": true})
	got, err := l.BoxOnlyOptionFor(SpawnSpec{Agent: "a"})
	if err != nil || got != "" {
		t.Fatalf("profile default on, no override: got %q, %v", got, err)
	}
	got, err = l.BoxOnlyOptionFor(SpawnSpec{Agent: "a", Options: map[string]any{"skip_critical_rm_prompt": true}})
	if err != nil || got != `"Skip the critical-rm prompt" runs only in a box` {
		t.Fatalf("override on: got %q, %v", got, err)
	}
}

func TestHostBlockForCriticalRm(t *testing.T) {
	l := permLauncher(config.BaseClean, map[string]any{"skip_critical_rm_prompt": true})
	got, err := l.HostBlockFor("a")
	if err != nil || got != "" {
		t.Fatalf("HostBlockFor = %q, %v, want no lock (the option is a drop)", got, err)
	}
	drops, err := l.HostDropsFor("a")
	if err != nil || len(drops) != 1 || drops[0] != `"Skip the critical-rm prompt" option` {
		t.Fatalf("HostDropsFor = %q, %v", drops, err)
	}
}

func TestAcceptedOptionsHostStripsBoxOnly(t *testing.T) {
	l := permLauncher(config.BaseClean, map[string]any{"skip_critical_rm_prompt": false, "permission_mode": "plan"})
	opts := map[string]any{"skip_critical_rm_prompt": true, "permission_mode": "bypassPermissions"}
	box := l.AcceptedOptions(SpawnSpec{Agent: "a", Runtime: config.RuntimeBox, Options: opts})
	if _, ok := box["skip_critical_rm_prompt"]; !ok {
		t.Fatalf("box keeps the box-only key: %v", box)
	}
	host := l.AcceptedOptions(SpawnSpec{Agent: "a", Runtime: config.RuntimeHost, Options: opts})
	if _, ok := host["skip_critical_rm_prompt"]; ok {
		t.Fatalf("host strips the box-only key: %v", host)
	}
	if host["permission_mode"] != "bypassPermissions" {
		t.Fatalf("host keeps the other overrides: %v", host)
	}
}

// countArg counts the args equal to s, or starting with s+"=".
func countArg(argv []string, s string) int {
	n := 0
	for _, a := range argv {
		if a == s || strings.HasPrefix(a, s+"=") {
			n++
		}
	}
	return n
}

// #472: a profile that sets no permission mode starts Claude Code in Manual on
// both tiers, so 2.1.354's auto default never decides. A mode the profile or the
// spawn picks is passed as it is, once.
func TestUnsetModeAsksFirstBothTiers(t *testing.T) {
	fakeClaudeOnPath(t)
	tiers := []struct {
		rt, base string
	}{{config.RuntimeHost, config.BaseInherit}, {config.RuntimeBox, config.BaseClean}}
	for _, tier := range tiers {
		for _, c := range []struct {
			name     string
			profile  map[string]any
			override map[string]any
			args     []string
			want     string // "" = no --permission-mode at all
		}{
			{"unset", nil, nil, nil, config.ManualMode},
			{"blank", map[string]any{config.PermissionModeKey: ""}, nil, nil, config.ManualMode},
			{"profile auto", map[string]any{config.PermissionModeKey: "auto"}, nil, nil, "auto"},
			{"profile acceptEdits", map[string]any{config.PermissionModeKey: "acceptEdits"}, nil, nil, "acceptEdits"},
			{"profile plan", map[string]any{config.PermissionModeKey: "plan"}, nil, nil, "plan"},
			{"profile bypass", map[string]any{config.PermissionModeKey: config.BypassMode}, nil, nil, config.BypassMode},
			// A profile that sets no mode does not offer it (unsetOfferKeys): the override is dropped.
			{"spawn auto, not offered", nil, map[string]any{config.PermissionModeKey: "auto"}, nil, config.ManualMode},
			{"spawn auto over profile plan", map[string]any{config.PermissionModeKey: "plan"}, map[string]any{config.PermissionModeKey: "auto"}, nil, "auto"},
			{"args mode", nil, nil, []string{"--permission-mode", "plan"}, "plan"},
			{"older bool", map[string]any{"skip_permissions": true}, nil, nil, ""},
		} {
			l := New([]config.AgentConfig{{Name: "a", Bin: "claude", Base: tier.base, Args: c.args, Options: c.profile}}, fakeResolver{}, permDefs())
			argv, _, err := l.Build(SpawnSpec{Agent: "a", Runtime: tier.rt, Options: c.override})
			if err != nil {
				t.Fatalf("%s/%s: %v", tier.rt, c.name, err)
			}
			n := countArg(argv, "--permission-mode")
			switch {
			case c.want == "" && n != 0:
				t.Errorf("%s/%s: want no --permission-mode: %v", tier.rt, c.name, argv)
			case c.want != "" && (n != 1 || !argvHasPair(argv, "--permission-mode", c.want)):
				t.Errorf("%s/%s: want one --permission-mode %s: %v", tier.rt, c.name, c.want, argv)
			}
		}
	}
}

// A first message that spells a mode is the prompt operand, not a pick: the
// session still starts in Manual.
func TestUnsetModePromptDoesNotPickMode(t *testing.T) {
	fakeClaudeOnPath(t)
	l := permLauncher(config.BaseInherit, nil)
	argv, _, err := l.Build(SpawnSpec{Agent: "a", Runtime: config.RuntimeHost, Prompt: "--permission-mode=auto"})
	if err != nil {
		t.Fatal(err)
	}
	if !config.ArgsAskFirst(argv) {
		t.Fatalf("argv does not ask first: %v", argv)
	}
}

// A profile whose own args hold a "--" would put the added mode after it, where
// Claude Code reads it as the prompt: the start is refused instead of running
// in Claude Code's default while the page says Manual.
func TestUnsetModeRefusedWhenArgsEndOptions(t *testing.T) {
	fakeClaudeOnPath(t)
	l := New([]config.AgentConfig{{Name: "a", Bin: "claude", Base: config.BaseInherit, Args: []string{"--", "hello"}}}, fakeResolver{}, permDefs())
	_, _, err := l.Build(SpawnSpec{Agent: "a", Runtime: config.RuntimeHost})
	if err == nil || !strings.Contains(err.Error(), `"a"`) || !strings.Contains(err.Error(), "Manual") {
		t.Fatalf("err = %v, want a refusal naming the profile and Manual", err)
	}
	// A mode the profile picks itself is its own choice: no refusal.
	l = New([]config.AgentConfig{{Name: "a", Bin: "claude", Base: config.BaseInherit, Args: []string{"--", "hello"},
		Options: map[string]any{config.PermissionModeKey: "plan"}}}, fakeResolver{}, permDefs())
	if _, _, err := l.Build(SpawnSpec{Agent: "a", Runtime: config.RuntimeHost}); err != nil {
		t.Fatalf("a picked mode must not be refused: %v", err)
	}
}
