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
	"io"
	"strings"
)

// MaxLineBytes is the longest stream line that is parsed (1 MiB). A longer line
// is dropped unread and counted in SkippedOversize; only an oversized line that
// is the result line is a failure. What the parser retains is bounded by one
// line; how much it reads is not, so the result line at the end is always seen
// (the step's time limit bounds the time). The saved stream.jsonl is a separate,
// capped copy: parse the live pipe, not the saved file.
const MaxLineBytes = 1 << 20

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

// claudeQuotaMarker reports a used-up usage or rate limit. Only read when
// is_error is true. INFERRED throughout: no real usage-limit line is saved yet.
// byCode is true when the match came from a status or error code (which cannot
// tell a rate limit from a usage limit), false when it came from the text.
func claudeQuotaMarker(apiError string, status int, resultText string) (hit, byCode bool) {
	if apiError == "rate_limit" || status == 429 {
		return true, true
	}
	t := strings.ToLower(resultText)
	if strings.Contains(t, "usage limit") || strings.Contains(t, "hit your limit") {
		return true, false
	}
	return false, false
}

// claudeResult holds the `result` line's fields the engine reads. api_error,
// api_error_status and the information-only fields are `any` so a version that sends another shape is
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
	TotalCostUSD      any               `json:"total_cost_usd"` // information only: a type surprise must not fail a good run
	NumTurns          any               `json:"num_turns"`
	SessionID         any               `json:"session_id"`
}

// ParseClaudeStream reads a stream-json stream and returns what its last
// `result` line says. Lines that are not JSON, and JSON lines of other types,
// are skipped. A line over MaxLineBytes is drained without being kept: it is
// counted in SkippedOversize, unless its head shows it is a result line, in
// which case the run is a stream error (unless a later result line replaces
// it). A malformed result line also sets StreamError, so an earlier good
// result cannot win over it. The stream is read to its end.
func ParseClaudeStream(r io.Reader) AgentResult {
	var res AgentResult
	br := bufio.NewReaderSize(r, 64<<10)
	var line []byte
	skipping := false       // inside an oversized line: drop bytes to the newline
	oversizeResult := false // the latest result line was over the cap
	for {
		chunk, err := br.ReadSlice('\n')
		full := errors.Is(err, bufio.ErrBufferFull)
		switch {
		case skipping:
			// drop the chunk; the line ends at the first chunk that is not full
		case len(line)+len(chunk) > MaxLineBytes+2: // +2: a trailing \r\n
			skipping = true
			res.SkippedOversize++
			head := line
			if len(head) == 0 {
				head = chunk
			}
			if oversizeHead(head) {
				oversizeResult = true
				res = AgentResult{SkippedOversize: res.SkippedOversize}
			}
			line = line[:0]
		default:
			line = append(line, chunk...)
		}
		if full {
			continue
		}
		if !skipping {
			body := bytes.TrimRight(line, "\r\n")
			switch {
			case len(body) > MaxLineBytes:
				res.SkippedOversize++
				if oversizeHead(body) {
					oversizeResult = true
					res = AgentResult{SkippedOversize: res.SkippedOversize}
				}
			case len(body) > 0:
				isResult, ok := res.take(body)
				if isResult {
					oversizeResult = false // the last result line wins
				}
				if !ok {
					return res
				}
			}
		}
		line = line[:0]
		skipping = false
		if err != nil {
			if !errors.Is(err, io.EOF) {
				res.StreamError = "the agent's output could not be read to the end"
			}
			break
		}
	}
	if oversizeResult && res.StreamError == "" {
		res.StreamError = "result line over 1 MiB"
	}
	return res
}

// oversizeHead reports whether the first bytes of an over-long line show it is
// a result line (the type key leads in Claude Code's output). An over-long line
// whose type cannot be seen is treated as not a result line; the end of the
// stream still has to bring a parsed result or the run is a crash.
func oversizeHead(head []byte) bool {
	if len(head) > 512 {
		head = head[:512]
	}
	i := bytes.Index(head, []byte(`"type"`))
	if i < 0 {
		return false
	}
	rest := bytes.TrimLeft(head[i+len(`"type"`):], " \t")
	if len(rest) == 0 || rest[0] != ':' {
		return false
	}
	rest = bytes.TrimLeft(rest[1:], " \t")
	return bytes.HasPrefix(rest, []byte(`"result"`))
}

// take handles one stream line. isResult is true for a result line; ok is
// false when the parse must stop.
func (res *AgentResult) take(body []byte) (isResult, ok bool) {
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(body, &head) != nil || head.Type != "result" {
		return false, true // noise, or another event type
	}
	var cr claudeResult
	if err := json.Unmarshal(body, &cr); err != nil {
		res.StreamError = "the agent's final result line is malformed"
		return true, false
	}
	*res = AgentResult{SkippedOversize: res.SkippedOversize} // the last result line wins
	res.HasResult = true
	res.Subtype = cr.Subtype
	res.IsError = cr.IsError
	res.Completed = cr.Subtype == claudeSubtypeSuccess
	res.PermissionDenials = len(cr.PermissionDenials)
	res.StructuredOutput = cr.StructuredOutput
	if f, ok := cr.TotalCostUSD.(float64); ok {
		res.CostUSD = f
	}
	if f, ok := cr.NumTurns.(float64); ok {
		res.NumTurns = int(f)
	}
	res.SessionID, _ = cr.SessionID.(string)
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
		if !res.Auth {
			res.Quota, res.QuotaByCode = claudeQuotaMarker(apiError, status, text)
		}
	}
	return true, true
}
