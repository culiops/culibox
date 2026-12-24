package launcher

import (
	"maps"
	"slices"

	"github.com/culiops/culibox/internal/bundle"
	"github.com/culiops/culibox/internal/config"
)

// HostSkillsFolder is the folder a Host session of cfg on the default account
// reads the user's own skills from: told by the env such a session is started
// with. A named account has a config folder of its own. "" when the folder
// cannot be told: a secret names it and no secret is read here, a base=login
// shell runs its rc files after this env, and an option (options) that sets it
// can be picked for one session.
func HostSkillsFolder(cfg config.AgentConfig, options []config.OptionDef, h bundle.HostSkills) string {
	return h.Folder(hostSetupEnv(cfg, options, h))
}

// HostConfigDir is the folder such a session keeps the agent's setup in, its
// settings among it; "" when HostSkillsFolder is.
func HostConfigDir(cfg config.AgentConfig, options []config.OptionDef, h bundle.HostSkills) string {
	return h.ConfigDir(hostSetupEnv(cfg, options, h))
}

// hostSetupEnv is the env that names the folder; nil when it cannot be told.
func hostSetupEnv(cfg config.AgentConfig, options []config.OptionDef, h bundle.HostSkills) map[string]string {
	names := func(env string) bool { return env == h.ConfigEnv || env == "HOME" }
	if cfg.BasePolicy() == config.BaseLogin || slices.ContainsFunc(cfg.Secrets, names) ||
		slices.ContainsFunc(options, func(o config.OptionDef) bool { return names(o.Env) }) {
		return nil
	}
	env := baseEnv(cfg.BasePolicy())
	maps.Copy(env, cfg.Env)
	return env
}
