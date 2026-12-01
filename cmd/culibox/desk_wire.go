package main

import (
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/desk"
)

// deskClaudeAgent is the config agent Desk takes its bin from: the entry
// `culibox init` writes. It is looked up by this name, not by what the bin is
// (no isClaude gate).
const deskClaudeAgent = "claude"

// deskNeedsClaudeReason is why Desk has no profile when no such agent exists.
// The Desk status of /api/desk carries it with an empty profile.
const deskNeedsClaudeReason = "Desk needs Claude Code configured (culibox init)."

// deskSeed is the built-in Desk profile for this boot, or (zero, false, reason)
// when there is none. agents is the effective list (config agents and the
// detected-shell seed) and storeNames the names in profiles.json: both count as
// taken, so the user's own profile named desk keeps its name and Desk becomes
// desk-culibox. recorded is desk.json's profile_name, which wins once set. The
// chosen name is kept in memory on d (SetProfileName); nothing is written: boot
// never creates or changes desk.json.
func deskSeed(agents []config.AgentConfig, storeNames []string, recorded string, d *desk.Desk) (config.AgentConfig, bool, string) {
	var bin string
	found := false
	taken := append([]string(nil), storeNames...)
	for _, a := range agents {
		taken = append(taken, a.Name)
		if !found && a.Name == deskClaudeAgent {
			bin, found = a.Bin, true
		}
	}
	if !found {
		return config.AgentConfig{}, false, deskNeedsClaudeReason
	}
	name := desk.AssignName(taken, recorded)
	d.SetProfileName(name)
	return desk.Profile(name, bin, d.Path()), true, ""
}

// storeProfileNames are the names of the stored profiles, for deskSeed.
func storeProfileNames(list []config.AgentConfig) []string {
	names := make([]string, 0, len(list))
	for _, p := range list {
		names = append(names, p.Name)
	}
	return names
}
