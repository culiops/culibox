package runner

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestParseClaudeStreamIgnoresNoise(t *testing.T) {
	in := "not json at all\n\n# comment\n{\"type\":\"system\"}\n" +
		`{"type":"result","subtype":"success","is_error":false,"permission_denials":[]}` + "\n"
	res := ParseClaudeStream(strings.NewReader(in))
	if !res.HasResult || res.StreamError != "" || !res.Completed || res.IsError {
		t.Fatalf("res = %+v", res)
	}
}

func TestParseClaudeStreamNoTrailingNewline(t *testing.T) {
	res := ParseClaudeStream(strings.NewReader(`{"type":"result","subtype":"success","is_error":false}`))
	if !res.HasResult {
		t.Fatalf("a last line without a newline is still a line: %+v", res)
	}
}

const goodResult = `{"type":"result","subtype":"success","is_error":false,"permission_denials":[],"structured_output":{"findings":1,"summary":"s"}}` + "\n"

func TestParseClaudeStreamSkipsOversizedNonResultLine(t *testing.T) {
	long := `{"type":"user","message":"` + strings.Repeat("a", MaxLineBytes) + `"}` + "\n"
	res := ParseClaudeStream(strings.NewReader(long + long + goodResult))
	if res.StreamError != "" || !res.HasResult || res.SkippedOversize != 2 {
		t.Fatalf("an oversized tool/user line is normal and skipped: %+v", res)
	}
	if got := ClassifyAgent(res, []byte(findingsSchema), nil, fakeOut{}); got.Class != ClassOK {
		t.Fatalf("class = %q (%s), want ok", got.Class, got.Reason)
	}
}

func TestParseClaudeStreamOversizedLineAtEOFWithoutNewline(t *testing.T) {
	long := `{"type":"user","message":"` + strings.Repeat("a", MaxLineBytes) + `"}`
	res := ParseClaudeStream(strings.NewReader(goodResult + long))
	if res.StreamError != "" || !res.HasResult || res.SkippedOversize != 1 {
		t.Fatalf("res = %+v", res)
	}
}

func TestParseClaudeStreamOversizedFinalResultLineIsCrash(t *testing.T) {
	for name, line := range map[string]string{
		"type first":     `{"type":"result","subtype":"success","is_error":false,"result":"` + strings.Repeat("a", 2<<20) + `"}`,
		"spaces in head": `{ "type" : "result", "subtype":"success","result":"` + strings.Repeat("a", 2<<20) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			res := ParseClaudeStream(strings.NewReader(goodResult + line + "\n"))
			got := ClassifyAgent(res, []byte(findingsSchema), nil, fakeOut{})
			if got.Class != ClassCrash || !strings.Contains(got.Reason, "result line over 1 MiB") {
				t.Fatalf("class = %q (%s); an earlier good result must not win over an oversized final one", got.Class, got.Reason)
			}
		})
	}
}

func TestParseClaudeStreamOversizedResultMarkerAnywhereInTheLine(t *testing.T) {
	big := strings.Repeat("a", 2<<20)
	// the marker's first byte at offset 65536-3, so it straddles the first read chunk
	head := `{"subtype":"success","pad":"`
	straddle := head + strings.Repeat("p", 65536-3-len(head)-2) + `","type":"result","is_error":true}`
	cases := map[string]string{
		"marker after a long pad (probe)": `{"subtype":"success","pad":"` + strings.Repeat("p", 600) + `","type":"result","is_error":true,"result":"` + big + `"}`,
		"marker with spaces, after pad":   `{"subtype":"success","pad":"` + strings.Repeat("p", 600) + `","type" :   "result","is_error":true,"result":"` + big + `"}`,
		"marker with 5000 spaces":         `{"pad":"` + strings.Repeat("p", 600) + `","type"` + strings.Repeat(" ", 5000) + `:` + strings.Repeat(" ", 5000) + `"result","result":"` + big + `"}`,
		"marker after the 1 MiB point":    `{"subtype":"success","result":"` + big + `","type":"result","is_error":true}`,
		"marker straddling a read chunk":  straddle[:len(straddle)-1] + `,"result":"` + big + `"}`,
	}
	for name, line := range cases {
		t.Run(name, func(t *testing.T) {
			res := ParseClaudeStream(strings.NewReader(goodResult + line + "\n"))
			got := ClassifyAgent(res, []byte(findingsSchema), nil, fakeOut{})
			if got.Class != ClassCrash || !strings.Contains(got.Reason, "result line over 1 MiB") {
				t.Fatalf("class = %q (%s); the earlier good result must not win", got.Class, got.Reason)
			}
		})
	}
}

func TestParseClaudeStreamOversizedLineWithEscapedMarkerIsSkipped(t *testing.T) {
	// A marker inside a JSON string is escaped (\"), so it is content, not structure.
	line := `{"type":"user","message":"` + `\"type\":\"result\"` + strings.Repeat("a", MaxLineBytes) + `"}`
	res := ParseClaudeStream(strings.NewReader(goodResult + line + "\n"))
	if res.StreamError != "" || !res.HasResult || res.SkippedOversize != 1 {
		t.Fatalf("res = %+v", res)
	}
}

func TestParseClaudeStreamLaterGoodResultSupersedesOversizedOne(t *testing.T) {
	big := `{"type":"result","subtype":"success","is_error":false,"result":"` + strings.Repeat("a", 2<<20) + `"}` + "\n"
	res := ParseClaudeStream(strings.NewReader(big + goodResult))
	if res.StreamError != "" || !res.HasResult {
		t.Fatalf("last result line wins: %+v", res)
	}
}

func TestParseClaudeStreamOnlyOversizedLinesIsNoResultLine(t *testing.T) {
	long := `{"type":"user","message":"` + strings.Repeat("a", MaxLineBytes) + `"}` + "\n"
	res := ParseClaudeStream(strings.NewReader(long))
	got := ClassifyAgent(res, []byte(findingsSchema), nil, fakeOut{})
	if got.Class != ClassCrash || !strings.Contains(got.Reason, "no result line") {
		t.Fatalf("class = %q (%s)", got.Class, got.Reason)
	}
}

func TestParseClaudeStreamLineExactlyAtCap(t *testing.T) {
	pad := MaxLineBytes - len(`{"type":"assistant","x":""}`)
	line := `{"type":"assistant","x":"` + strings.Repeat("a", pad) + `"}`
	if len(line) != MaxLineBytes {
		t.Fatalf("test bug: len = %d", len(line))
	}
	res := ParseClaudeStream(strings.NewReader(line + "\r\n" + `{"type":"result","subtype":"success","is_error":false}` + "\n"))
	if res.StreamError != "" || !res.HasResult {
		t.Fatalf("a line of exactly the cap is fine: %+v", res)
	}
}

// lineFiller yields n bytes of 1000-byte lines.
type lineFiller struct{ left, pos int64 }

func (l *lineFiller) Read(p []byte) (int, error) {
	if l.left <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > l.left {
		p = p[:l.left]
	}
	for i := range p {
		p[i] = 'z'
		if (l.pos+int64(i))%1000 == 999 {
			p[i] = '\n'
		}
	}
	l.pos += int64(len(p))
	l.left -= int64(len(p))
	return len(p), nil
}

func TestParseClaudeStreamReadsPastThirtyTwoMiB(t *testing.T) {
	// What is retained is bounded by one line; what is read is not, so a result
	// line at the very end is always seen.
	in := io.MultiReader(&lineFiller{left: 42000 * 1000}, strings.NewReader(goodResult))
	res := ParseClaudeStream(in)
	if res.StreamError != "" || !res.HasResult {
		t.Fatalf("res = %+v", res)
	}
	if got := ClassifyAgent(res, []byte(findingsSchema), nil, fakeOut{}); got.Class != ClassOK {
		t.Fatalf("class = %q (%s)", got.Class, got.Reason)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("pipe broke") }

func TestParseClaudeStreamReadErrorIsStreamError(t *testing.T) {
	res := ParseClaudeStream(io.MultiReader(strings.NewReader(goodResult), failingReader{}))
	if res.StreamError == "" {
		t.Fatalf("a read failure must not pass: %+v", res)
	}
}

func TestParseClaudeStreamTolerantInfoFields(t *testing.T) {
	in := `{"type":"result","subtype":"success","is_error":false,"num_turns":"three","total_cost_usd":"free","session_id":7,"permission_denials":[],"structured_output":{"findings":1,"summary":"s"}}` + "\n"
	res := ParseClaudeStream(strings.NewReader(in))
	if res.StreamError != "" || !res.HasResult || res.CostUSD != 0 || res.NumTurns != 0 {
		t.Fatalf("a type surprise in an unused field must not fail the run: %+v", res)
	}
	if got := ClassifyAgent(res, []byte(findingsSchema), nil, fakeOut{}); got.Class != ClassOK {
		t.Fatalf("class = %q (%s)", got.Class, got.Reason)
	}
	res = ParseClaudeStream(strings.NewReader(`{"type":"result","subtype":"success","is_error":false,"total_cost_usd":0.5,"num_turns":4.0}` + "\n"))
	if res.CostUSD != 0.5 || res.NumTurns != 4 {
		t.Fatalf("numbers still feed the fields: %+v", res)
	}
}

func TestQuotaReasonWording(t *testing.T) {
	byCode := ParseClaudeStream(strings.NewReader(`{"type":"result","subtype":"success","is_error":true,"api_error_status":429}` + "\n"))
	byText := ParseClaudeStream(strings.NewReader(`{"type":"result","subtype":"success","is_error":true,"result":"Claude AI usage limit reached|1766000000"}` + "\n"))
	both := ParseClaudeStream(strings.NewReader(`{"type":"result","subtype":"success","is_error":true,"api_error":"rate_limit","result":"usage limit reached"}` + "\n"))
	for name, tc := range map[string]struct {
		res  AgentResult
		want string
	}{
		"status":      {byCode, "the agent account hit a rate or usage limit"},
		"text":        {byText, "the agent account's usage limit is used up"},
		"code + text": {both, "the agent account hit a rate or usage limit"},
	} {
		got := ClassifyAgent(tc.res, []byte(`{}`), nil, fakeOut{})
		if got.Class != ClassQuota || got.Reason != tc.want {
			t.Errorf("%s: %q / %q, want quota / %q", name, got.Class, got.Reason, tc.want)
		}
	}
}

func TestParseClaudeStreamMalformedResultLine(t *testing.T) {
	good := `{"type":"result","subtype":"success","is_error":false}` + "\n"
	bad := `{"type":"result","subtype":"success","is_error":"yes"}` + "\n"
	res := ParseClaudeStream(strings.NewReader(good + bad))
	if res.StreamError == "" {
		t.Fatalf("a malformed later result must not let the earlier one win: %+v", res)
	}
}

func TestParseClaudeStreamResultFieldsLenient(t *testing.T) {
	// api_error may be an object in some versions: not a string, so not a marker, not an error.
	in := `{"type":"result","subtype":"success","is_error":true,"api_error":{"x":1},"permission_denials":null}` + "\n"
	res := ParseClaudeStream(strings.NewReader(in))
	if res.StreamError != "" || res.APIError != "" || res.PermissionDenials != 0 || res.Auth || res.Quota {
		t.Fatalf("res = %+v", res)
	}
}

func TestClaudeMarkers(t *testing.T) {
	tests := []struct {
		name        string
		line        string
		auth, quota bool
		budget      bool
	}{
		{"no_credential", `{"type":"result","subtype":"success","is_error":true,"api_error":"no_credential"}`, true, false, false},
		{"no_credential but not an error", `{"type":"result","subtype":"success","is_error":false,"api_error":"no_credential"}`, false, false, false},
		{"401 status", `{"type":"result","subtype":"success","is_error":true,"api_error_status":401}`, true, false, false},
		{"429 status", `{"type":"result","subtype":"success","is_error":true,"api_error_status":429}`, false, true, false},
		{"usage limit text", `{"type":"result","subtype":"success","is_error":true,"result":"Claude AI usage limit reached|1766000000"}`, false, true, false},
		{"hit your limit text", `{"type":"result","subtype":"success","is_error":true,"result":"You've hit your limit · resets 3pm"}`, false, true, false},
		{"limit text in a normal answer", `{"type":"result","subtype":"success","is_error":false,"result":"the usage limit reached 80%"}`, false, false, false},
		{"budget", `{"type":"result","subtype":"error_max_budget_usd","is_error":true}`, false, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := ParseClaudeStream(bytes.NewReader([]byte(tc.line + "\n")))
			if res.Auth != tc.auth || res.Quota != tc.quota || res.BudgetHit != tc.budget {
				t.Fatalf("auth/quota/budget = %v/%v/%v, want %v/%v/%v", res.Auth, res.Quota, res.BudgetHit, tc.auth, tc.quota, tc.budget)
			}
		})
	}
}

// M6: the model the agent ran with comes from the init line (recorded when the
// manifest leaves the model to the account's default). The last init wins; a
// non-string model is no model.
func TestParseClaudeStreamModelFromInit(t *testing.T) {
	in := `{"type":"system","subtype":"init","session_id":"s","model":"claude-sonnet-4-5"}` + "\n" + goodResult
	if res := ParseClaudeStream(strings.NewReader(in)); res.Model != "claude-sonnet-4-5" {
		t.Fatalf("model %q", res.Model)
	}
	in = `{"type":"system","subtype":"init","model":7}` + "\n" + goodResult
	if res := ParseClaudeStream(strings.NewReader(in)); res.Model != "" {
		t.Fatalf("model %q", res.Model)
	}
	if res := ParseClaudeStream(strings.NewReader(goodResult)); res.Model != "" {
		t.Fatalf("model %q", res.Model)
	}
}

// Review C minor 1: the init line is stream text the agent can forge, so its
// model is kept only when it has the shape of a manifest model. A token-shaped
// value (capitals, underscore, too long) is no model.
func TestParseClaudeStreamModelMustHaveModelShape(t *testing.T) {
	for _, m := range []string{"sk-ant-OAT01_abcDEF", "-flag", "Claude-Sonnet", strings.Repeat("a", 65), "a b", ""} {
		in := `{"type":"system","subtype":"init","model":"` + m + `"}` + "\n" + goodResult
		if res := ParseClaudeStream(strings.NewReader(in)); res.Model != "" {
			t.Errorf("model %q kept as %q", m, res.Model)
		}
	}
	in := `{"type":"system","subtype":"init","model":"claude-sonnet-4-5[1m]"}` + "\n" + goodResult
	if res := ParseClaudeStream(strings.NewReader(in)); res.Model != "claude-sonnet-4-5[1m]" {
		t.Errorf("model %q", res.Model)
	}
}
