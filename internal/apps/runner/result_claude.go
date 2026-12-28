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

	"github.com/culiops/culibox/internal/apps/manifest"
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
	claudeTypeSystem     = "system"               // DOCUMENTED
	claudeSubtypeInit    = "init"                 // DOCUMENTED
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
// counted in SkippedOversize, unless a scan of the whole line (markerScan, no
// byte kept) finds it is a result line, in which case the run is a stream
// error (unless a later result line replaces it). A malformed result line also sets StreamError, so an earlier good
// result cannot win over it. The stream is read to its end.
func ParseClaudeStream(r io.Reader) AgentResult {
	var res AgentResult
	br := bufio.NewReaderSize(r, 64<<10)
	var line []byte
	skipping := false       // inside an oversized line: drop bytes to the newline
	oversizeResult := false // the latest result line was over the cap
	var scan markerScan     // looks for the result marker in the oversized line
	endOversize := func() {
		res.SkippedOversize++
		if scan.found {
			oversizeResult = true
			res = AgentResult{SkippedOversize: res.SkippedOversize}
		}
	}
	for {
		chunk, err := br.ReadSlice('\n')
		full := errors.Is(err, bufio.ErrBufferFull)
		switch {
		case skipping:
			scan.feed(chunk)
		case len(line)+len(chunk) > MaxLineBytes+2: // +2: a trailing \r\n
			skipping = true
			scan = markerScan{}
			scan.feed(line)
			scan.feed(chunk)
			line = line[:0]
		default:
			line = append(line, chunk...)
		}
		if full {
			continue
		}
		if skipping {
			endOversize()
		} else {
			body := bytes.TrimRight(line, "\r\n")
			switch {
			case len(body) > MaxLineBytes:
				scan = markerScan{}
				scan.feed(body)
				endOversize()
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

// markerScan looks through a line it never keeps for the structural marker
// `"type"` `:` `"result"`, with any JSON whitespace between the parts, fed in
// pieces of any size (a byte-at-a-time state machine, so a marker split across
// reads is found and nothing is retained). A marker inside a JSON string is
// escaped (\"), so it cannot match. A false positive from a nested object fails
// safe: the run is a crash unless a later result line replaces it.
type markerScan struct {
	state int // scanType, scanColon or scanResult
	at    int // bytes matched of the current literal
	found bool
}

const (
	scanType   = iota // matching the literal "type"
	scanColon         // after "type": whitespace, then ':'
	scanResult        // after ':': whitespace, then the literal "result"
)

func (m *markerScan) feed(p []byte) {
	const typeLit, resultLit = `"type"`, `"result"`
	for i := 0; i < len(p) && !m.found; i++ {
		c := p[i]
		switch m.state {
		case scanType:
			if m.at == 0 {
				// fast path: jump to the next quote
				j := bytes.IndexByte(p[i:], '"')
				if j < 0 {
					return
				}
				i += j
				c = '"'
			}
			if c == typeLit[m.at] {
				m.at++
				if m.at == len(typeLit) {
					m.state, m.at = scanColon, 0
				}
			} else {
				m.restart(c)
			}
		case scanColon:
			switch {
			case isJSONSpace(c):
			case c == ':':
				m.state, m.at = scanResult, 0
			default:
				m.restart(c)
			}
		case scanResult:
			if m.at == 0 && isJSONSpace(c) {
				continue
			}
			if c == resultLit[m.at] {
				m.at++
				if m.at == len(resultLit) {
					m.found = true
				}
			} else {
				m.restart(c)
			}
		}
	}
}

// restart handles a mismatch: c may itself begin a new "type" literal.
func (m *markerScan) restart(c byte) {
	m.state, m.at = scanType, 0
	if c == '"' {
		m.at = 1
	}
}

func isJSONSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// take handles one stream line. isResult is true for a result line; ok is
// false when the parse must stop.
func (res *AgentResult) take(body []byte) (isResult, ok bool) {
	var head struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		Model   any    `json:"model"`
	}
	if json.Unmarshal(body, &head) != nil {
		return false, true // noise
	}
	if head.Type == claudeTypeSystem && head.Subtype == claudeSubtypeInit {
		// DOCUMENTED (R21 fixture): the init line names the model the session runs.
		// The line is stream text the agent can forge, so only the shape of a
		// manifest model is kept: no token, no flag, no free text.
		if m, ok := head.Model.(string); ok && manifest.ValidModel(m) {
			res.Model = m
		}
		return false, true
	}
	if head.Type != "result" {
		return false, true // another event type
	}
	var cr claudeResult
	if err := json.Unmarshal(body, &cr); err != nil {
		res.StreamError = "the agent's final result line is malformed"
		return true, false
	}
	*res = AgentResult{SkippedOversize: res.SkippedOversize, Model: res.Model} // the last result line wins
	res.HasResult = true
	res.Subtype = cr.Subtype
	res.IsError = cr.IsError
	res.Completed = cr.Subtype == claudeSubtypeSuccess
	res.PermissionDenials = len(cr.PermissionDenials)
	res.StructuredOutput = cr.StructuredOutput
	// A negative cost is nothing a run can report: the line can be forged.
	if f, ok := cr.TotalCostUSD.(float64); ok && f >= 0 {
		res.CostUSD, res.CostKnown = f, true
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
