package needs

// This file is the Claude-specific part of the needs package (one-agent rule:
// Claude-specific code lives in Claude-named files). The generic files use only
// AgentHosts and agentAPIWords.

// AgentHosts is every host an agent step reaches: Claude Code in -p mode with
// CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 needs only the Claude API
// (founder measurement, phase 0). The egress principal of a step box reuses this
// list, so it is read-only: copy it before changing anything.
var AgentHosts = []string{"api.anthropic.com"}

// agentAPIWords is how the summary names the hosts of AgentHosts.
const agentAPIWords = "the Claude API"
