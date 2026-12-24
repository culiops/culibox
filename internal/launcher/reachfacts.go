package launcher

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/culiops/culibox/internal/config"
)

// ReachFacts is what a project itself hands the agent a spawn starts, beyond its
// bindings: for comparing two starts (session.launchFacts). Env and Options hold
// values, so only a digest of them may be kept or shown.
type ReachFacts struct {
	Bin     string
	Args    []string
	Base    string            // the base environment; "" in a box, which always has the same
	Env     map[string]string // without the names only a box may set, for a host spawn
	Secrets []string          // names; the same rule
	Options []ReachOption     // sorted by key
}

// ReachOption is a launch option in effect that can change what the agent may
// do. Label is only the words for it; Value also names the flag and the variable
// it goes to.
type ReachOption struct {
	Key   string
	Label string
	Value []string
}

// ReachFor is the ReachFacts of a spawn, from one snapshot of its profile. The
// options are those of the finished command, without the ones that only pick how
// the agent thinks (config.OptionDef.PicksThinking) and the permission mode in
// any form, which PermissionModeFor says.
func (l *AgentLauncher) ReachFor(spec SpawnSpec) (ReachFacts, error) {
	cfg, ok := l.agent(spec.Agent)
	if !ok {
		return ReachFacts{}, fmt.Errorf("%w %q", ErrUnknownAgent, spec.Agent)
	}
	f := ReachFacts{Bin: cfg.Bin, Args: slices.Clone(cfg.Args), Env: maps.Clone(cfg.Env), Secrets: slices.Clone(cfg.Secrets)}
	if !l.boxed(cfg, spec) {
		f.Base = cfg.BasePolicy()
		stripBoxOnlyEnv(f.Env)
		f.Secrets = slices.DeleteFunc(f.Secrets, func(n string) bool { return slices.Contains(config.BoxOnlyEnv, n) })
	}
	opts := l.optionsInEffect(cfg, spec)
	for _, k := range sortedKeys(opts) {
		def, ok := l.optionDefs[k]
		if !ok || !def.On(opts[k]) || def.PicksThinking() || isModeFlag(def) {
			continue
		}
		label := def.Label
		if label == "" {
			label = k
		}
		value := "on"
		if s, ok := opts[k].(string); ok && def.Type == config.OptEnum {
			value = s
		}
		f.Options = append(f.Options, ReachOption{Key: k, Label: label, Value: []string{value, def.Flag, def.Env}})
	}
	return f, nil
}

// boxed is the tier of a spawn, as Build reads it.
func (l *AgentLauncher) boxed(cfg config.AgentConfig, spec SpawnSpec) bool {
	return spec.Runtime == config.RuntimeBox || spec.Runtime == "" && l.tierOf(cfg) == config.RuntimeBox
}

// optionsInEffect is the options Build composes the command and its environment
// from, step by step as it does. TestPermissionModeForIsWhatBuildRuns holds the
// two together.
func (l *AgentLauncher) optionsInEffect(cfg config.AgentConfig, spec SpawnSpec) map[string]any {
	opts := l.mergeOptions(cfg, spec)
	if !l.boxed(cfg, spec) {
		opts = config.StripBoxOnly(l.optionDefs, opts)
	}
	opts = l.claudeGateOptions(cfg, opts)
	opts = config.UnsetModeAsksFirst(l.optionDefs, cfg.Bin, cfg.Args, opts)
	if spec.Login {
		opts = l.loginAskFirst(cfg, opts)
	}
	return opts
}

// SetGitHubApps installs the instance's GitHub App connections, for
// GitHubAppsFor: a spawn hands an agent none of them. Safe to call again (a
// credential save pushes the new list).
func (l *AgentLauncher) SetGitHubApps(apps []config.GitHubApp) {
	cp := slices.Clone(apps) // no field of an App is a reference
	l.mu.Lock()
	l.ghApps = cp
	l.mu.Unlock()
}

// GitHubAppsFor is the Apps the agent's GitHub binding takes its tokens from,
// sorted by name, without a name the instance does not define.
func (l *AgentLauncher) GitHubAppsFor(agent string) []config.GitHubApp {
	b := l.GitHubFor(agent)
	if b == nil {
		return nil
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	var out []config.GitHubApp
	for _, a := range l.ghApps {
		if slices.ContainsFunc(b.Owners, func(o config.GitHubOwner) bool { return o.App == a.Name }) {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, func(x, y config.GitHubApp) int { return strings.Compare(x.Name, y.Name) })
	return out
}
