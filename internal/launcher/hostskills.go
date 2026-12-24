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
// cannot be told: a secret of the project names it, and no secret is read here.
// What a base=login shell's rc files export is not seen.
func HostSkillsFolder(cfg config.AgentConfig, h bundle.HostSkills) string {
	if slices.Contains(cfg.Secrets, h.ConfigEnv) || slices.Contains(cfg.Secrets, "HOME") {
		return ""
	}
	env := baseEnv(cfg.BasePolicy())
	maps.Copy(env, cfg.Env)
	return h.Folder(env)
}
