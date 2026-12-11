// Package mcpfwd forwards MCP exchanges from a box to a Library server. This
// file holds only the outcome words, so the broker's audit row and the audit
// reader can name them without importing the forwarder (which imports no
// broker).
package mcpfwd

// The outcome of one forwarded exchange, as stored in mcp_audit.outcome. These
// words are stored: changing one orphans the rows already written.
const (
	OutcomeOK               = "mcp_ok"
	OutcomeUpstreamStatus   = "mcp_upstream_status"
	OutcomeTokenRefused     = "mcp_token_refused"
	OutcomeRemoved          = "mcp_removed"
	OutcomeChanged          = "mcp_changed"
	OutcomeTokenMissing     = "mcp_token_missing"
	OutcomeTokenHost        = "mcp_token_host"
	OutcomeStoreLocked      = "mcp_store_locked"
	OutcomeStoreUnavailable = "mcp_store_unavailable"
	OutcomePrivateAddress   = "mcp_private_address"
	OutcomeRedirect         = "mcp_redirect"
	OutcomeTooLarge         = "mcp_too_large"
	OutcomeTimeout          = "mcp_timeout"
	OutcomeReflected        = "mcp_reflected"
	OutcomeBusy             = "mcp_busy"
	OutcomeCancelled        = "mcp_cancelled"
	OutcomeBadLine          = "mcp_bad_line"
	// OutcomeSessionEnd is the DELETE that ends the server's session when a
	// stream closes: it carries the token, so it has its own row.
	OutcomeSessionEnd = "mcp_session_end"
)
