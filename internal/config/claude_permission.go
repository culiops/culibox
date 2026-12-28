package config

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
)

// Claude Code's permission rules (#342). Generic option code never checks "is
// Claude"; it calls these.
const (
	PermissionModeKey = "permission_mode"
	BypassMode        = "bypassPermissions"
	ManualMode        = "manual"
	CriticalRmKey     = "skip_critical_rm_prompt"
	CriticalRmEnv     = "CLAUDE_CODE_EVEN_MORE_DANGEROUSLY_SKIP_PERMISSIONS"
	NeedsBypassReason = "needs Permission mode: Bypass"

	legacyBypassFlag = "--dangerously-skip-permissions"
)

// BoxOnlyEnv lists the env names that only a box may set: a host process must
// never see them.
var BoxOnlyEnv = []string{CriticalRmEnv, ToolPathEnv}

// ArgsBypass reports whether args turn Claude Code's permission checks off: the
// bare --dangerously-skip-permissions flag, or --permission-mode
// bypassPermissions (two args or one). Claude Code shows its one-time "Bypass
// Permissions mode" warning for either. An unrecognised spelling reads as "not
// bypassing", so the answer errs toward the dialog staying, never toward
// consent that was not given.
func ArgsBypass(args []string) bool {
	for i, a := range args {
		switch {
		case a == legacyBypassFlag, a == "--permission-mode="+BypassMode:
			return true
		case a == "--permission-mode" && i+1 < len(args) && args[i+1] == BypassMode:
			return true
		}
	}
	return false
}

// ArgsAskFirst reports whether the last --permission-mode in args (two args or
// one) is ManualMode: the mode Claude Code will actually run in is the one that
// asks first. No --permission-mode at all reads as false, since Claude Code
// would then use whatever mode its settings inherit. Scanning stops at the first
// "--": what follows is the prompt operand, never a flag.
func ArgsAskFirst(args []string) bool { return ArgsMode(args) == ManualMode }

// ArgsMode is the value of the last --permission-mode in args (two args or one),
// "" for none. Scanning stops at the first "--".
func ArgsMode(args []string) string {
	last := ""
	for i, a := range args {
		if a == "--" {
			break
		}
		switch {
		case strings.HasPrefix(a, "--permission-mode="):
			last = strings.TrimPrefix(a, "--permission-mode=")
		case a == "--permission-mode" && i+1 < len(args):
			last = args[i+1]
		}
	}
	return last
}

// permissionModeRank is what the agent may do without asking, least to most
// (PERM_MODE_RANK in spawnform.js).
var permissionModeRank = map[string]int{"plan": 0, ManualMode: 1, "acceptEdits": 2, "auto": 3, BypassMode: 4}

// PermissionModes are the modes CuliBox knows, in no order.
func PermissionModes() []string { return slices.Collect(maps.Keys(permissionModeRank)) }

// PermissionModeWider reports whether an agent in the mode now may do more
// without asking than in was. "" (the agent's own default) and a mode CuliBox
// does not know can be as wide as Bypass, so a change to one is wider; a change
// from one is measured from Manual.
func PermissionModeWider(was, now string) bool {
	rank := func(mode string, unknown int) int {
		if r, ok := permissionModeRank[mode]; ok {
			return r
		}
		return unknown
	}
	return was != now && rank(now, permissionModeRank[BypassMode]) > rank(was, permissionModeRank[ManualMode])
}

// PermissionModeLabel is the word the page has for a permission mode
// (PERM_MODE_LABELS in spawnform.js); a mode it has none for is said as it is,
// and "" is the agent's own default.
func PermissionModeLabel(mode string) string {
	switch mode {
	case "":
		return "the agent's own default"
	case ManualMode:
		return "Manual"
	case "acceptEdits":
		return "Accept edits"
	case "auto":
		return "Auto"
	case "plan":
		return "Plan"
	case BypassMode:
		return "Bypass"
	}
	return mode
}

// IsLegacyBypassDef reports whether d is the older single-bool form of bypass:
// recognised by its flag, never by its key name.
func IsLegacyBypassDef(d OptionDef) bool {
	return d.Type == OptBool && d.Flag == legacyBypassFlag
}

// EnumOwnsLegacyBypass reports whether the Permission mode control owns the
// older bypass bool for bin: the permission_mode def applies to bin and can say
// Bypass. A def whose choices omit bypassPermissions cannot stand in for the
// bool, so the bool stays a normal option of its own.
func EnumOwnsLegacyBypass(defs map[string]OptionDef, bin string) bool {
	d, ok := defs[PermissionModeKey]
	return ok && d.AppliesTo(bin) && d.hasChoice(BypassMode)
}

// LegacyBypassKey returns the first (sorted) key the profile sets, to any
// value, whose def is a legacy bypass bool that applies to the profile's bin,
// while the Permission mode control owns it (EnumOwnsLegacyBypass). "" when
// there is none.
func LegacyBypassKey(defs map[string]OptionDef, a AgentConfig) string {
	if !EnumOwnsLegacyBypass(defs, a.Bin) {
		return ""
	}
	keys := make([]string, 0, len(a.Options))
	for k := range a.Options {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if d, ok := defs[k]; ok && IsLegacyBypassDef(d) && d.AppliesTo(a.Bin) {
			return k
		}
	}
	return ""
}

// OptionOffered reports whether the profile offers d at spawn time: OfferedBy,
// and also permission_mode on a profile that carries the legacy bypass bool the
// enum owns, so the older form can be replaced by the enum.
func OptionOffered(d OptionDef, a AgentConfig, defs map[string]OptionDef) bool {
	if d.OfferedBy(a) {
		return true
	}
	return d.Key == PermissionModeKey && d.AppliesTo(a.Bin) && LegacyBypassKey(defs, a) != ""
}

// SupersedeLegacyBypass drops the legacy bypass bools when permission_mode is
// on, so the enum wins. Otherwise opts is returned as it is. The input is
// never changed.
func SupersedeLegacyBypass(defs map[string]OptionDef, opts map[string]any) map[string]any {
	mode, ok := defs[PermissionModeKey]
	if !ok || !mode.On(opts[PermissionModeKey]) {
		return opts
	}
	out := make(map[string]any, len(opts))
	for k, v := range opts {
		if d, ok := defs[k]; ok && IsLegacyBypassDef(d) {
			continue
		}
		out[k] = v
	}
	return out
}

// AskFirstOptions returns a copy of opts that makes Claude Code ask before it
// acts: every legacy bypass bool and the critical-rm option are dropped, and
// permission_mode is set to ManualMode when that def applies to bin. The input
// is never changed.
func AskFirstOptions(defs map[string]OptionDef, bin string, opts map[string]any) map[string]any {
	out := make(map[string]any, len(opts)+1)
	for k, v := range opts {
		if k == CriticalRmKey {
			continue
		}
		if d, ok := defs[k]; ok && IsLegacyBypassDef(d) {
			continue
		}
		out[k] = v
	}
	if d, ok := defs[PermissionModeKey]; ok && d.AppliesTo(bin) {
		out[PermissionModeKey] = ManualMode
	}
	return out
}

// UnsetModeAsksFirst returns opts with permission_mode set to ManualMode when the
// command would pick no permission mode at all: neither the profile's own args
// nor the flags opts map to carry --permission-mode (two args or one) or the
// bare bypass flag. Claude Code 2.1.354 and later run in auto when no mode is
// passed; CuliBox keeps the asking mode instead (founder 2026-12-22, #472). A
// mode picked in any form is kept. Nothing is set when the permission_mode def
// cannot pass ManualMode for bin (it does not apply, has no flag, or a declared
// def has no "manual" choice): the agent then runs in its own default. Only
// flags before a "--" count, since what follows is the prompt operand. The
// input is never changed.
func UnsetModeAsksFirst(defs map[string]OptionDef, bin string, args []string, opts map[string]any) map[string]any {
	d, ok := defs[PermissionModeKey]
	if !ok || d.Flag == "" || !d.AppliesTo(bin) || !d.hasChoice(ManualMode) {
		return opts
	}
	if ArgsPickMode(args) || ArgsPickMode(OptionFlags(defs, opts)) {
		return opts
	}
	out := make(map[string]any, len(opts)+1)
	for k, v := range opts {
		out[k] = v
	}
	out[PermissionModeKey] = ManualMode
	return out
}

// ArgsPickMode reports whether args (up to a "--") name a permission mode: any
// --permission-mode, or the bare bypass flag.
func ArgsPickMode(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "--permission-mode" || strings.HasPrefix(a, "--permission-mode=") || a == legacyBypassFlag {
			return true
		}
	}
	return false
}

// ProfileBypasses reports whether the profile's command would run with bypass:
// its own args, then the flags of opts (with the legacy form superseded by
// permission_mode, as the launcher merges them).
func ProfileBypasses(a AgentConfig, defs map[string]OptionDef, opts map[string]any) bool {
	cmd := append([]string{}, a.Args...)
	cmd = append(cmd, OptionFlags(defs, SupersedeLegacyBypass(defs, opts))...)
	return ArgsBypass(cmd)
}

// ValidateBoxOnlyEnvDef refuses a config option def whose env is one only a box
// may set unless the def is box tier: without the tier the host would be offered
// an option that puts the env into a host process.
func ValidateBoxOnlyEnvDef(d OptionDef) error {
	if d.Tier != RuntimeBox && contains(BoxOnlyEnv, d.Env) {
		return fmt.Errorf("config: option %q sets %s, which runs only in a box; add \"tier\": \"box\"", d.Key, d.Env)
	}
	return nil
}

// validateClaudePermission refuses the critical-rm option on a profile that does
// not bypass permissions, and on one that pins the host (the option is box tier).
func validateClaudePermission(a AgentConfig, defs map[string]OptionDef) error {
	const field = "options." + CriticalRmKey
	if !defs[CriticalRmKey].On(a.Options[CriticalRmKey]) {
		return nil
	}
	if !ProfileBypasses(a, defs, a.Options) {
		return WithField(field, fmt.Errorf("profile %q: %s", a.Name, NeedsBypassReason))
	}
	if a.Runtime == RuntimeHost {
		reason := BoxOnlyOptionReason(defs, a.Options)
		if reason == "" {
			// A config def that replaced the built-in without tier "box" is not named by the tier rule.
			label := defs[CriticalRmKey].Label
			if label == "" {
				label = CriticalRmKey
			}
			reason = fmt.Sprintf("%q runs only in a box", label)
		}
		return WithField(field, fmt.Errorf("profile %q: %s", a.Name, reason))
	}
	return nil
}
