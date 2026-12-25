package session

// The capabilities of the agent binary a session starts, as named questions.
// Callers ask these, never "is it Claude" (CLAUDE.md, "One agent now, more
// later"): when another provider is scheduled, each answer changes here and
// nowhere else. Today the only agent with any of them is Claude Code.

// appendsSystemPrompt reports whether the agent takes extra system-prompt text
// as flags (--append-system-prompt <text>), the way the credential note and the
// clone line reach it.
func appendsSystemPrompt(bin string) bool { return isClaudeBin(bin) }

// takesMCPConfig reports whether the agent reads an MCP server config from a
// flag (--mcp-config <file>), the way a token entry's server reaches it.
func takesMCPConfig(bin string) bool { return isClaudeBin(bin) }

// resumesConversation reports whether the agent continues an earlier
// conversation by its id (--resume <id>).
func resumesConversation(bin string) bool { return isClaudeBin(bin) }

// keepsTranscript reports whether the agent writes a transcript that CuliBox
// can find by the conversation's id, so a start can tell whether it is there.
func keepsTranscript(bin string) bool { return isClaudeBin(bin) }

// saysItWaits reports whether the agent shows CuliBox that it waits for its
// person, for what, and its last words (remote.go).
func saysItWaits(bin string) bool { return isClaudeBin(bin) }

// takesPastedText reports whether text pasted at the agent's prompt, then one
// Enter, is a message to it.
func takesPastedText(bin string) bool { return isClaudeBin(bin) }

// closesPrompt reports whether one Esc closes the agent's question or
// permission prompt without a yes.
func closesPrompt(bin string) bool { return isClaudeBin(bin) }

// allowsOnce reports whether the agent's permission prompt takes one key for
// "yes, this once" (answerKey).
func allowsOnce(bin string) bool { return isClaudeBin(bin) }
