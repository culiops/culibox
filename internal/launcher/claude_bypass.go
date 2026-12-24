package launcher

import (
	"fmt"
	"slices"

	"github.com/culiops/culibox/internal/config"
)

// ArgsBypassPermissions reports whether args turn Claude Code's permission
// checks off. The rule lives in config.ArgsBypass.
func ArgsBypassPermissions(args []string) bool { return config.ArgsBypass(args) }

// BypassesPermissions reports whether a spawn runs its agent with the bypass
// option: the flags come from the same merge Build uses (the profile's args, then
// its option defaults with the per-spawn overrides it accepts), so the answer is
// what will actually run. spec.ExtraArgs are the daemon's own flags (bundle,
// MCP) and never carry it. An unknown agent does not bypass.
//
// The box layer uses it to pre-accept the warning in a new box home: the option
// the user chose for the profile or the spawn is the consent.
func (l *AgentLauncher) BypassesPermissions(spec SpawnSpec) bool {
	cfg, ok := l.agent(spec.Agent)
	if !ok {
		return false
	}
	return config.ProfileBypasses(cfg, l.optionDefs, l.mergeOptions(cfg, spec))
}

// PermissionModeFor is the permission mode a spawn's agent runs in, as Build
// composes it: the profile's args, then the options in effect (its defaults with
// the per-spawn overrides it accepts, and the asking mode when nothing picks
// one). Any form of bypass is config.BypassMode, also next to another mode, as
// BypassesPermissions reads it. "" when nothing in the command says a mode: the
// agent's own default, or an agent that has none, or an unknown one.
func (l *AgentLauncher) PermissionModeFor(spec SpawnSpec) string {
	cfg, ok := l.agent(spec.Agent)
	if !ok {
		return ""
	}
	cmd := append(slices.Clone(cfg.Args), config.OptionFlags(l.optionDefs, l.optionsInEffect(cfg, spec))...)
	if config.ArgsBypass(cmd) {
		return config.BypassMode
	}
	return config.ArgsMode(cmd)
}

// isModeFlag reports whether all d does is put into the command what
// PermissionModeFor reads there.
func isModeFlag(d config.OptionDef) bool {
	return d.Env == "" && (d.Key == config.PermissionModeKey && d.Flag == "--permission-mode" || config.IsLegacyBypassDef(d))
}

// BoxOnlyOptionFor names the box-only option the spawn's own overrides turn on
// (config.BoxOnlyOptionReason), "" when there is none. The profile's defaults
// are not looked at: HostDropsFor lists those, and a host run drops them. An
// unknown agent is an error, as in HostBlockFor, so a spawn naming one is
// refused.
func (l *AgentLauncher) BoxOnlyOptionFor(spec SpawnSpec) (string, error) {
	cfg, ok := l.agent(spec.Agent)
	if !ok {
		return "", fmt.Errorf("%w %q", ErrUnknownAgent, spec.Agent)
	}
	return config.BoxOnlyOptionReason(l.optionDefs, l.acceptedOverrides(cfg, spec)), nil
}

// claudeGateOptions deletes the critical-rm option unless the profile runs in
// bypass: the env only means something there, and in any other mode it would
// look like a setting that does nothing. opts is not changed.
func (l *AgentLauncher) claudeGateOptions(cfg config.AgentConfig, opts map[string]any) map[string]any {
	if _, ok := opts[config.CriticalRmKey]; !ok || config.ProfileBypasses(cfg, l.optionDefs, opts) {
		return opts
	}
	out := make(map[string]any, len(opts))
	for k, v := range opts {
		if k != config.CriticalRmKey {
			out[k] = v
		}
	}
	return out
}

// loginAskFirst is the options a login session runs with: ask-first, whatever
// the profile's defaults or the request's overrides say (config.AskFirstOptions).
// opts is not changed.
func (l *AgentLauncher) loginAskFirst(cfg config.AgentConfig, opts map[string]any) map[string]any {
	return config.AskFirstOptions(l.optionDefs, cfg.Bin, opts)
}

// loginCannotAskFirst reports whether a login session's composed command fails
// to put Claude Code in the asking mode although the permission_mode option
// applies to the profile's bin. A declared def replaces the built-in whole, so
// one without a "manual" choice (or without a flag) emits no --permission-mode
// and the session would run in whatever mode is inherited. Only the agent's own
// flags count (config.ArgsAskFirst stops at the prompt's "--").
func (l *AgentLauncher) loginCannotAskFirst(cfg config.AgentConfig, cmd []string) bool {
	d, ok := l.optionDefs[config.PermissionModeKey]
	return ok && d.AppliesTo(cfg.Bin) && !config.ArgsAskFirst(cmd)
}

// claudeDrops reports the critical-rm option as dropped when the merged
// options (before the gate) have it on and the profile does not bypass.
func (l *AgentLauncher) claudeDrops(cfg config.AgentConfig, merged map[string]any) []OptionDrop {
	def, ok := l.optionDefs[config.CriticalRmKey]
	if !ok || !def.On(merged[config.CriticalRmKey]) || config.ProfileBypasses(cfg, l.optionDefs, merged) {
		return nil
	}
	return []OptionDrop{{Key: config.CriticalRmKey, Reason: config.NeedsBypassReason}}
}

// stripBoxOnlyEnv deletes the env names only a box may set. A host spawn calls
// it after every env layer has been written.
func stripBoxOnlyEnv(env map[string]string) {
	for _, n := range config.BoxOnlyEnv {
		delete(env, n)
	}
}
