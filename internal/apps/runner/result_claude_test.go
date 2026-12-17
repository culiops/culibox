package runner

import (
	"bytes"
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

func TestParseClaudeStreamLineCap(t *testing.T) {
	long := `{"type":"assistant","x":"` + strings.Repeat("a", MaxLineBytes) + `"}` + "\n"
	in := long + `{"type":"result","subtype":"success","is_error":false}` + "\n"
	res := ParseClaudeStream(strings.NewReader(in))
	if res.StreamError == "" {
		t.Fatalf("a line over %d bytes must be an error: %+v", MaxLineBytes, res)
	}
	if res.HasResult {
		t.Fatal("reading must stop at the over-long line")
	}
	if got := ClassifyAgent(res, []byte(`{}`), nil, fakeOut{}); got.Class != ClassCrash {
		t.Fatalf("class = %q, want crash", got.Class)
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

type endlessReader struct{ n int64 }

func (e *endlessReader) Read(p []byte) (int, error) {
	e.n += int64(len(p))
	for i := range p {
		p[i] = 'z'
		if i%1000 == 999 {
			p[i] = '\n'
		}
	}
	return len(p), nil
}

func TestParseClaudeStreamTotalCap(t *testing.T) {
	e := &endlessReader{}
	res := ParseClaudeStream(e)
	if res.StreamError == "" {
		t.Fatal("an endless stream must stop with an error")
	}
	if e.n > MaxStreamBytes+(1<<20) {
		t.Fatalf("read %d bytes, cap is %d", e.n, MaxStreamBytes)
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
