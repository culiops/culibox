package launcher

import (
	"maps"
	"slices"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
)

// HostConfigDir is the folder a Host session of cfg on the default account keeps
// the agent's setup in, its settings among it: told by the env such a session is
// started with. A named account has a config folder of its own. "" when the folder
// cannot be told: a secret names it and no secret is read here, a base=login
// shell runs its rc files after this env, and an option (options) that sets it
// can be picked for one session.
func HostConfigDir(cfg config.AgentConfig, options []config.OptionDef, h bundle.HostSkills) string {
	names := func(env string) bool { return env == h.ConfigEnv || env == "HOME" }
	if cfg.BasePolicy() == config.BaseLogin || slices.ContainsFunc(cfg.Secrets, names) ||
		slices.ContainsFunc(options, func(o config.OptionDef) bool { return names(o.Env) }) {
		return ""
	}
	return h.ConfigDir(hostStartEnv(cfg))
}

// HostEnvValue is what a Host session of cfg would find in a variable, as far as
// it can be told before the start: no secret, launch option or shell file is read.
func HostEnvValue(cfg config.AgentConfig, name string) string { return hostStartEnv(cfg)[name] }

func hostStartEnv(cfg config.AgentConfig) map[string]string {
	env := baseEnv(cfg.BasePolicy())
	maps.Copy(env, cfg.Env)
	return env
}
