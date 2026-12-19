package session

// appOpenAgentBin is the agent an app's Open session runs inside its box: the
// image's Claude Code, the binary the apps runner resumes the step's
// conversation with (runner/open_claude.go). Bin makes the row an agent row
// (activity, Interrupt's key); locate never reads a transcript for it (G2).
const appOpenAgentBin = "/usr/local/bin/claude"
