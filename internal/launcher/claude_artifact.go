package launcher

// ArtifactOffEnv turns off Claude Code's own way to publish a page, which goes to
// its maker's site. In a box the page belongs in the workspace, where CuliBox shows
// it (documented by Claude Code).
const ArtifactOffEnv = "CLAUDE_CODE_DISABLE_ARTIFACT"

// artifactOff sets ArtifactOffEnv for Claude Code in a box. A value that is there
// already is the project's own and stays.
func artifactOff(bin string, boxed bool, env map[string]string) {
	if !boxed || !IsClaudeBin(bin) {
		return
	}
	if _, ok := env[ArtifactOffEnv]; !ok {
		env[ArtifactOffEnv] = "1"
	}
}
