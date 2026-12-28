package runner

// This file is the Claude-specific part of an Open session (one-agent rule):
// Claude Code's interactive argv. The provider-neutral orchestration is in
// open.go; the pinned config files and the env are the agent step's own
// (headlessConfig, headlessEnv in agent_claude.go).

import (
	"fmt"
	"strings"

	"github.com/culiops/culibox/internal/apps/stepbox"
	"github.com/culiops/culibox/internal/launcher"
)

// openArgv is the interactive command of an Open session: Claude Code
// resuming the step's conversation, with the pinned config of an agent step
// (the step's own --tools, --settings, --setting-sources user and no MCP server) and
// nothing of an unattended run: no -p, no --session-id, no --output-format,
// no --json-schema, no --max-budget-usd. An empty model leaves the account's
// default. The id is checked here, before it can reach argv: a value that
// reads as a flag would be taken for one (launcher.ValidResumeID).
func openArgv(sessionID, model, tools string) ([]string, error) {
	if !launcher.ValidResumeID(sessionID) {
		return nil, fmt.Errorf("runner: %q is not a conversation id", sessionID)
	}
	argv := []string{claudeBin, "--resume", sessionID}
	if model != "" {
		argv = append(argv, "--model", model)
	}
	return append(argv,
		"--tools", strings.Join(toolsFor(tools), ","),
		"--settings", stepbox.AgentDir+"/"+headlessSettingsFile,
		"--setting-sources", "user",
		"--strict-mcp-config",
		"--mcp-config", stepbox.AgentDir+"/"+headlessMCPFile,
	), nil
}
