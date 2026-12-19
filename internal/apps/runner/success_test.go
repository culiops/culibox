package runner

import (
	"errors"
	"strings"
	"testing"
)

const findingsSchema = `{
  "type": "object",
  "required": ["findings", "summary"],
  "properties": {
    "findings": {"type": "integer", "minimum": 0},
    "summary": {"type": "string"}
  },
  "additionalProperties": false
}`

// agentFromFixture parses a saved stream and adds what the process runner knows.
func agentFromFixture(t *testing.T, name string, exit int, timedOut bool) AgentResult {
	t.Helper()
	f := mustRead(t, "testdata/stream/"+name)
	defer f.Close()
	res := ParseClaudeStream(f)
	res.ExitCode = exit
	res.TimedOut = timedOut
	return res
}

func TestAgentResult(t *testing.T) {
	report := map[string][]byte{"report.md": []byte("# r")}
	tests := []struct {
		name     string
		fixture  string
		exit     int
		timedOut bool
		out      fakeOut
		want     Class
	}{
		{"success", "success.jsonl", 0, false, fakeOut{files: report}, ClassOK},
		{"last result line wins", "two_results_last_wins.jsonl", 0, false, fakeOut{files: report}, ClassOK},
		{"is_error with subtype success and no_credential is auth (measured)", "no_credential.jsonl", 0, false, fakeOut{files: report}, ClassAuth},
		{"permission denials", "denied_tool.jsonl", 0, false, fakeOut{files: report}, ClassDeniedTool},
		{"budget cap", "budget_hit.jsonl", 0, false, fakeOut{files: report}, ClassBudgetHit},
		{"budget cap, process exits 1", "budget_hit.jsonl", 1, false, fakeOut{files: report}, ClassBudgetHit},
		{"usage limit", "quota.jsonl", 0, false, fakeOut{files: report}, ClassQuota},
		{"schema mismatch", "schema_mismatch.jsonl", 0, false, fakeOut{files: report}, ClassSchemaInvalid},
		{"no structured output", "no_structured_output.jsonl", 0, false, fakeOut{files: report}, ClassSchemaInvalid},
		{"declared file missing", "success.jsonl", 0, false, fakeOut{}, ClassMissingFile},
		{"declared file unreadable", "success.jsonl", 0, false, fakeOut{errs: map[string]error{"report.md": errors.New("boom")}}, ClassMissingFile},
		{"no result line", "no_result.jsonl", 0, false, fakeOut{files: report}, ClassCrash},
		{"non-zero exit with a success line", "success.jsonl", 2, false, fakeOut{files: report}, ClassCrash},
		{"other error subtype", "error_during_execution.jsonl", 0, false, fakeOut{files: report}, ClassCrash},
		{"killed by the timeout", "success.jsonl", -1, true, fakeOut{files: report}, ClassTimeout},
		{"timeout with no result at all", "no_result.jsonl", -1, true, fakeOut{}, ClassTimeout},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := agentFromFixture(t, tc.fixture, tc.exit, tc.timedOut)
			got := ClassifyAgent(res, []byte(findingsSchema), []string{"report.md"}, tc.out)
			if got.Class != tc.want {
				t.Fatalf("class = %q (%s), want %q", got.Class, got.Reason, tc.want)
			}
			if (got.Class == ClassOK) != got.OK() {
				t.Fatalf("OK() = %v for class %q", got.OK(), got.Class)
			}
			if got.Class != ClassOK && got.Reason == "" {
				t.Fatalf("class %q has no reason", got.Class)
			}
		})
	}
}

func TestAgentResultFields(t *testing.T) {
	res := agentFromFixture(t, "success.jsonl", 0, false)
	if res.SessionID != "11111111-2222-3333-4444-555555555555" || res.CostUSD != 0.0213 || res.NumTurns != 3 {
		t.Fatalf("fields = %+v", res)
	}
	if !strings.Contains(string(res.StructuredOutput), `"findings":2`) {
		t.Fatalf("structured output = %s", res.StructuredOutput)
	}
}

func TestHasErrorStaysOutOfReason(t *testing.T) {
	cause := errors.New("lstat /home/agent/secret/path: boom")
	out := fakeOut{errs: map[string]error{"report.md": cause}}
	res := agentFromFixture(t, "success.jsonl", 0, false)
	got := ClassifyAgent(res, []byte(findingsSchema), []string{"report.md"}, out)
	if got.Class != ClassMissingFile || strings.Contains(got.Reason, "secret") || strings.Contains(got.Reason, "boom") {
		t.Fatalf("outcome = %+v", got)
	}
	if !errors.Is(got.Err, cause) {
		t.Fatalf("the cause must travel beside the reason for the log: %v", got.Err)
	}
	code := ClassifyCode(0, false, []string{"report.md"}, out)
	if code.Class != ClassMissingFile || strings.Contains(code.Reason, "secret") || !errors.Is(code.Err, cause) {
		t.Fatalf("code outcome = %+v", code)
	}
	rd := ClassifyCode(0, false, nil, fakeOut{errs: map[string]error{"output.json": cause}})
	if rd.Class != ClassCrash || strings.Contains(rd.Reason, "secret") || !errors.Is(rd.Err, cause) {
		t.Fatalf("read outcome = %+v", rd)
	}
}

func TestAgentResultBadSchemaIsCrash(t *testing.T) {
	res := agentFromFixture(t, "success.jsonl", 0, false)
	got := ClassifyAgent(res, []byte(`{"$ref":"https://example.com/x.json"}`), nil, fakeOut{})
	if got.Class != ClassCrash {
		t.Fatalf("a schema that cannot compile = %q, want crash", got.Class)
	}
}

func TestAgentResultNoFilesDeclared(t *testing.T) {
	res := agentFromFixture(t, "success.jsonl", 0, false)
	if got := ClassifyAgent(res, []byte(findingsSchema), nil, fakeOut{}); got.Class != ClassOK {
		t.Fatalf("class = %q (%s)", got.Class, got.Reason)
	}
}

func TestCodeResult(t *testing.T) {
	big := []byte(`{"a":"` + strings.Repeat("x", MaxOutputJSON) + `"}`)
	tests := []struct {
		name     string
		exit     int
		timedOut bool
		files    []string
		out      fakeOut
		want     Class
	}{
		{"ok with file and output.json", 0, false, []string{"a.csv"}, fakeOut{files: map[string][]byte{"a.csv": nil, "output.json": []byte(`{"count": 3}`)}}, ClassOK},
		{"ok, no output.json is fine", 0, false, []string{"a.csv"}, fakeOut{files: map[string][]byte{"a.csv": nil}}, ClassOK},
		{"ok, nothing declared", 0, false, nil, fakeOut{}, ClassOK},
		{"non-zero exit", 1, false, nil, fakeOut{}, ClassCrash},
		{"timeout", -1, true, nil, fakeOut{}, ClassTimeout},
		{"declared file missing", 0, false, []string{"a.csv"}, fakeOut{}, ClassMissingFile},
		{"declared file unreadable", 0, false, []string{"a.csv"}, fakeOut{errs: map[string]error{"a.csv": errors.New("link")}}, ClassMissingFile},
		{"output.json is an array", 0, false, nil, fakeOut{files: map[string][]byte{"output.json": []byte(`[1]`)}}, ClassCrash},
		{"output.json is null", 0, false, nil, fakeOut{files: map[string][]byte{"output.json": []byte(`null`)}}, ClassCrash},
		{"output.json is not JSON", 0, false, nil, fakeOut{files: map[string][]byte{"output.json": []byte(`{oops`)}}, ClassCrash},
		{"output.json has trailing data", 0, false, nil, fakeOut{files: map[string][]byte{"output.json": []byte(`{} {}`)}}, ClassCrash},
		{"output.json over 1 MiB", 0, false, nil, fakeOut{files: map[string][]byte{"output.json": big}}, ClassCrash},
		{"output.json unreadable", 0, false, nil, fakeOut{errs: map[string]error{"output.json": errors.New("is a symlink")}}, ClassCrash},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyCode(tc.exit, tc.timedOut, tc.files, tc.out)
			if got.Class != tc.want {
				t.Fatalf("class = %q (%s), want %q", got.Class, got.Reason, tc.want)
			}
			if got.Class != ClassOK && got.Reason == "" {
				t.Fatalf("class %q has no reason", got.Class)
			}
		})
	}
}

func TestClassesAreDistinctAndDocumented(t *testing.T) {
	seen := map[Class]bool{}
	for _, c := range AllClasses() {
		if c == "" || seen[c] {
			t.Fatalf("class %q empty or repeated", c)
		}
		seen[c] = true
	}
	for _, want := range []string{"ok", "auth", "denied_tool", "budget_hit", "quota", "schema_invalid", "missing_file", "crash", "timeout", "need_unmet", "check_failed"} {
		if !seen[Class(want)] {
			t.Errorf("class %q missing", want)
		}
	}
	if len(seen) != 11 {
		t.Errorf("%d classes, want 11", len(seen))
	}
}
