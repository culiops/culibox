package runner

// This file is the Claude-specific part of an agent step (one-agent rule):
// Claude Code's argv, its pinned config files and its env. agentstep.go, the
// provider-neutral orchestration, calls only the headless* names below; the
// stream is read by ParseClaudeStream (result_claude.go).

import (
	"encoding/json"
	"io"
	"strconv"
	"strings"

	"github.com/culiops/culibox/internal/account"
	"github.com/culiops/culibox/internal/apps/stepbox"
)

// claudeBin is Claude Code in the box image: `npm install -g` under the node
// base image's /usr/local prefix (docker/culibox/Dockerfile). An absolute path,
// never a PATH lookup (R23). INFERRED from the Dockerfile; host row H1 runs it.
const claudeBin = "/usr/local/bin/claude"

// The pinned config files in the step folder's agent/ piece (R8), and where
// the box sees them.
const (
	headlessSettingsFile = "settings.json"
	headlessMCPFile      = "mcp.json"
)

// claudeTools are the only built-in tools the agent is offered (--tools) and
// the pinned permissions.allow, the same list (R8, amended in C4 fix round 1).
// A tool never offered cannot be attempted, so WebFetch and WebSearch never
// become denied_tool (WebSearch runs server-side through the API host, so it
// must stay off). Bash is allowed whole: the agent reads the inputs and the
// state copy with python3 and duckdb (R23 dropped sqlite3, it is not in the
// image), and a narrow Bash list would turn a harmless `ls` into denied_tool,
// which is never retried (D9). Write and Edit reach nothing Bash does not. The
// box is the fence: no credentials, API-only egress, a state copy thrown away.
var claudeTools = []string{"Read", "Glob", "Grep", "Bash", "Write", "Edit"}

// claudeTrafficEnv keeps Claude Code to its API host (H1: with it, -p needs
// only api.anthropic.com, needs.AgentHosts).
const claudeTrafficEnv = "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"

// headlessArgv is the agent's argv: one unattended prompt read from stdin (R9:
// the prompt never goes into argv), a known session id, the result stream, the
// output schema, the step's money cap, the model, only the claudeTools, and the
// pinned config with only user settings (the fresh step home has none) and no
// MCP server. An empty model leaves the account's default.
func headlessArgv(sessionID string, schema []byte, usd float64, model string) []string {
	argv := []string{
		claudeBin, "-p",
		"--session-id", sessionID,
		"--output-format", "stream-json", "--verbose",
		"--json-schema", string(schema),
		"--max-budget-usd", strconv.FormatFloat(usd, 'f', -1, 64),
	}
	if model != "" {
		argv = append(argv, "--model", model)
	}
	return append(argv,
		"--tools", strings.Join(claudeTools, ","),
		"--settings", stepbox.AgentDir+"/"+headlessSettingsFile,
		"--setting-sources", "user",
		"--strict-mcp-config",
		"--mcp-config", stepbox.AgentDir+"/"+headlessMCPFile,
	)
}

// claudeSettings is the pinned settings file: the model (a keep-list key of the
// session bundle) and the allowed tools, nothing else. No hooks, no env, no
// host CLAUDE.md, agents or commands: none of those are written anywhere the
// step reads.
type claudeSettings struct {
	Model       string `json:"model,omitempty"`
	Permissions struct {
		Allow []string `json:"allow"`
	} `json:"permissions"`
}

// headlessConfig is the content of the pinned config files, by file name.
func headlessConfig(model string) (map[string][]byte, error) {
	var s claudeSettings
	s.Model = model
	s.Permissions.Allow = claudeTools
	settings, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		headlessSettingsFile: settings,
		headlessMCPFile:      []byte(`{"mcpServers":{}}`),
	}, nil
}

// headlessEnv is the step's env: the account's token from the launcher's
// headless capability (any other name it carried is dropped) and the traffic
// switch. Nothing else: no AWS, broker, GitHub or project env.
func headlessEnv(auth []string) []string {
	var env []string
	for _, kv := range auth {
		if strings.HasPrefix(kv, account.TokenEnv+"=") {
			env = append(env, kv)
		}
	}
	return append(env, claudeTrafficEnv+"=1")
}

// parseHeadlessStream reads the live stdout of the agent to its end.
func parseHeadlessStream(r io.Reader) AgentResult { return ParseClaudeStream(r) }
