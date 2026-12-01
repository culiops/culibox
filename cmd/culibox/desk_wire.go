package main

import (
	"log"
	"path/filepath"

	"github.com/culiops/culibox"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/desk"
	"github.com/culiops/culibox/internal/session"
)

// deskSpawnGate is the part of the session manager Desk is wired to.
type deskSpawnGate interface{ SetDesk(session.DeskPrep) }

// wireDesk connects Desk at boot: the guides embedded in the binary (at this
// build's version and commit, for ABOUT.md and the guides marker) and the session
// manager's spawn gate, which refuses a spawn in Desk's folder unless Desk is
// CuliBox's and mounts guides/ and the marker read-only. Call it before anything
// can create or spawn into Desk. Without the guides Desk would still make an
// empty guides/, with no error, so the wiring is tested (TestWireDeskGivesGuidesAndTheSpawnGate).
func wireDesk(d *desk.Desk, gate deskSpawnGate, version, commit string) {
	d.SetGuides(culibox.Guides(), version, commit)
	gate.SetDesk(d)
}

// newInitDesk is the Desk `culibox init` creates on a fresh install: the same
// options as serve's, with the embedded guides set (as serve's wireDesk does),
// so a Desk made by init has guides/ and not an empty one.
func newInitDesk(home, dataDir string, kind config.RootKind, explicitConfig bool, protected []box.ProtectedDir, version, commit string) *desk.Desk {
	d := desk.New(desk.Options{Home: home, DataDir: dataDir,
		DefaultInstance: desk.IsDefaultInstance(kind, explicitConfig), Protected: protected})
	d.SetGuides(culibox.Guides(), version, commit)
	return d
}

// deskClaudeAgent is the config agent Desk takes its bin from: the entry
// `culibox init` writes. It is looked up by this name, not by what the bin is
// (no isClaude gate).
const deskClaudeAgent = "claude"

// deskNeedsClaudeReason is why Desk has no profile when no such agent exists.
// The Desk status of /api/desk carries it with an empty profile.
const deskNeedsClaudeReason = desk.NeedsClaudeReason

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
	if recorded != "" {
		// A recorded name is kept as it is, so a config agent that has the name
		// since is shadowed by the Desk profile. Say so once.
		for _, a := range agents {
			if a.Name == recorded {
				log.Printf("desk: the config profile %q has the name Desk's profile was given earlier (desk.json profile_name); Desk's profile is shown under it and the config profile is hidden. Rename the config profile", recorded)
				break
			}
		}
	}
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

// bootBoxedCwds is the boxed default_cwds that boot may record as boxed
// workspaces: cwds, except Desk's own folder unless Desk is Ours. Before that a
// folder at the Desk path may be the user's own (Desk never adopts it), and
// recording it here would make it a boxed workspace they never asked for; a
// Desk spawn records its folder itself. d nil (no Desk profile) filters nothing.
// cwds is not changed.
func bootBoxedCwds(cwds []string, d *desk.Desk) []string {
	if d == nil || d.State().Kind == desk.Ours {
		return cwds
	}
	deskDir := filepath.Clean(d.Path())
	out := make([]string, 0, len(cwds))
	for _, c := range cwds {
		if filepath.Clean(c) != deskDir {
			out = append(out, c)
		}
	}
	return out
}
