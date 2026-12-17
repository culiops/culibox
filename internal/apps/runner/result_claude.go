package runner

// This file is the Claude-specific part of the runner (one-agent rule): it
// reads Claude Code's `--output-format stream-json` and fills the neutral
// AgentResult. Every marker that decides a class lives in the block below, in
// one place, so the host rows (H1/H3) can correct it from real lines.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	// MaxLineBytes is the longest stream line accepted (1 MiB). A longer one
	// ends the parse as a stream error (crash).
	MaxLineBytes = 1 << 20
	// MaxStreamBytes bounds the whole stream (the process runner also caps what
	// it saves, R6): 32 MiB.
	MaxStreamBytes = 32 << 20
)

// Markers. MEASURED = seen in a real run (phase 0 §4). DOCUMENTED = a field the
// Claude Code result docs name. INFERRED = a best guess until H1/H3 save real
// lines; the quota marker is the weakest of them.
const (
	claudeSubtypeSuccess = "success"              // DOCUMENTED
	claudeSubtypeBudget  = "error_max_budget_usd" // DOCUMENTED
)

// claudeAuthMarker reports a sign-in problem. Only read when is_error is true.
func claudeAuthMarker(apiError string, status int) bool {
	switch apiError {
	case "no_credential": // MEASURED: exit 0, subtype success, is_error true
		return true
	case "authentication_failed": // INFERRED
		return true
	}
	return status == 401 // INFERRED
}

// claudeQuotaMarker reports a used-up usage limit. Only read when is_error is
// true. INFERRED throughout: no real usage-limit line is saved yet.
func claudeQuotaMarker(apiError string, status int, resultText string) bool {
	if apiError == "rate_limit" || status == 429 {
		return true
	}
	t := strings.ToLower(resultText)
	return strings.Contains(t, "usage limit") || strings.Contains(t, "hit your limit")
}

// claudeResult holds the `result` line's fields the engine reads. api_error
// and api_error_status are `any` so a version that sends another shape is
// "not a marker" instead of a parse failure.
type claudeResult struct {
	Type              string            `json:"type"`
	Subtype           string            `json:"subtype"`
	IsError           bool              `json:"is_error"`
	APIError          any               `json:"api_error"`
	APIErrorStatus    any               `json:"api_error_status"`
	Result            any               `json:"result"`
	PermissionDenials []json.RawMessage `json:"permission_denials"`
	StructuredOutput  json.RawMessage   `json:"structured_output"`
	TotalCostUSD      float64           `json:"total_cost_usd"`
	NumTurns          int               `json:"num_turns"`
	SessionID         string            `json:"session_id"`
}

// ParseClaudeStream reads a stream-json stream and returns what its last
// `result` line says. Lines that are not JSON, and JSON lines of other types,
// are skipped. Reading is bounded: a line over MaxLineBytes or a stream over
// MaxStreamBytes stops the parse with StreamError set. A malformed result line
// also sets StreamError, so an earlier good result cannot win over it.
func ParseClaudeStream(r io.Reader) AgentResult {
	var res AgentResult
	br := bufio.NewReaderSize(r, 64<<10)
	var line []byte
	var total int64
	for {
		chunk, err := br.ReadSlice('\n')
		total += int64(len(chunk))
		if total > MaxStreamBytes {
			res.StreamError = fmt.Sprintf("the agent's output is over %d MiB", MaxStreamBytes>>20)
			return res
		}
		if len(line)+len(chunk) > MaxLineBytes+2 { // +2: a trailing \r\n
			res.StreamError = "the agent's output has a line over 1 MiB"
			return res
		}
		line = append(line, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		body := bytes.TrimRight(line, "\r\n")
		if len(body) > MaxLineBytes {
			res.StreamError = "the agent's output has a line over 1 MiB"
			return res
		}
		if len(body) > 0 {
			if !res.take(body) {
				return res
			}
		}
		line = line[:0]
		if err != nil {
			if !errors.Is(err, io.EOF) {
				res.StreamError = "the agent's output could not be read to the end"
			}
			return res
		}
	}
}

// take handles one stream line. It returns false when the parse must stop.
func (res *AgentResult) take(body []byte) bool {
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(body, &head) != nil || head.Type != "result" {
		return true // noise, or another event type
	}
	var cr claudeResult
	if err := json.Unmarshal(body, &cr); err != nil {
		res.StreamError = "the agent's final result line is malformed"
		return false
	}
	*res = AgentResult{} // the last result line wins: start from nothing
	res.HasResult = true
	res.Subtype = cr.Subtype
	res.IsError = cr.IsError
	res.Completed = cr.Subtype == claudeSubtypeSuccess
	res.PermissionDenials = len(cr.PermissionDenials)
	res.StructuredOutput = cr.StructuredOutput
	res.CostUSD = cr.TotalCostUSD
	res.NumTurns = cr.NumTurns
	res.SessionID = cr.SessionID
	apiError, _ := cr.APIError.(string)
	res.APIError = apiError
	status := 0
	if f, ok := cr.APIErrorStatus.(float64); ok {
		status = int(f)
	}
	text, _ := cr.Result.(string)
	res.BudgetHit = cr.Subtype == claudeSubtypeBudget
	if cr.IsError {
		res.Auth = claudeAuthMarker(apiError, status)
		res.Quota = !res.Auth && claudeQuotaMarker(apiError, status, text)
	}
	return true
}
