package manifest

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const fixtureFile = "../catalog/testdata/fixture/app.yaml"

func fixtureBytes(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.FromSlash(fixtureFile))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return b
}

func TestParseFixture(t *testing.T) {
	m, err := Parse(fixtureBytes(t))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if m.App != "fixture" || m.Version != "1.0.0" || m.Workspace != "none" {
		t.Errorf("header = %q %q %q", m.App, m.Version, m.Workspace)
	}
	if m.Summary == "" {
		t.Error("summary empty")
	}
	if m.Schedule != (Schedule{Default: "0 7 * * 1", Timezone: "host", Missed: "catch_up_once"}) {
		t.Errorf("schedule = %+v", m.Schedule)
	}
	if !reflect.DeepEqual(m.State.Migrate, []string{"python3", "scripts/migrate.py"}) {
		t.Errorf("migrate = %v", m.State.Migrate)
	}
	if len(m.Params) != 2 || m.Params["window_days"].Type != "number" || m.Params["window_days"].Default != 30 ||
		!m.Params["note"].Optional || m.Params["note"].Label == "" {
		t.Errorf("params = %+v", m.Params)
	}
	demo, ok := m.Sources["demo"]
	if !ok {
		t.Fatalf("sources = %+v", m.Sources)
	}
	if demo.Label != "Demo account" || demo.AWS == nil || len(demo.AWS.Actions) != 2 || demo.AWS.Actions[0] != "ce:GetCostAndUsage" {
		t.Errorf("demo aws = %+v", demo)
	}
	if !reflect.DeepEqual(demo.Egress, []string{"ce.us-east-1.amazonaws.com", "sts.us-east-1.amazonaws.com"}) {
		t.Errorf("egress = %v", demo.Egress)
	}
	want := PaidAPI{Name: "Cost Explorer API", USDPerRequest: 0.01, PerRunRequests: 20, PerMonthUSD: 5, BackfillRequests: 100, TypicalRequests: 6}
	if demo.PaidAPI == nil || *demo.PaidAPI != want {
		t.Errorf("paid_api = %+v", demo.PaidAPI)
	}
	if len(m.Steps) != 4 {
		t.Fatalf("steps = %d", len(m.Steps))
	}
	collect, think, check, report := m.Steps[0], m.Steps[1], m.Steps[2], m.Steps[3]
	if collect.ID != "collect" || collect.Kind != "code" || collect.State != "write" || collect.Sources != "demo" ||
		!reflect.DeepEqual(collect.Command, []string{"python3", "scripts/collect.py"}) || collect.Limits.Minutes != 10 {
		t.Errorf("collect = %+v", collect)
	}
	if think.Kind != "agent" || think.When != "collect.count > 0" || think.Sources != "none" || think.State != "read" ||
		think.Prompt != "prompts/think.md" || think.OutputSchema != "schemas/think.json" || think.Model != "sonnet" ||
		think.Limits.USD != 1.5 || think.Limits.Minutes != 15 || !reflect.DeepEqual(think.Inputs, []string{"collect"}) {
		t.Errorf("think = %+v", think)
	}
	if check.RetryAgent == nil || *check.RetryAgent != (Retry{Step: "think", Max: 1}) {
		t.Errorf("check retry = %+v", check.RetryAgent)
	}
	if !reflect.DeepEqual(report.Files, []string{"report.md", "report.json"}) || len(report.Inputs) != 3 {
		t.Errorf("report = %+v", report)
	}
}

func TestParseRefusesUnknownField(t *testing.T) {
	data := append(fixtureBytes(t), []byte("stepz:\n  - id: x\n")...)
	_, err := Parse(data)
	if err == nil {
		t.Fatal("unknown top-level field accepted")
	}
	if !strings.Contains(err.Error(), "stepz") {
		t.Errorf("error does not name the field: %v", err)
	}
	// An unknown field nested inside a step is refused too.
	nested := strings.Replace(string(fixtureBytes(t)), "    kind: code\n", "    kind: code\n    comand: [x]\n", 1)
	if _, err := Parse([]byte(nested)); err == nil || !strings.Contains(err.Error(), "comand") {
		t.Errorf("nested unknown field: %v", err)
	}
}

func TestParseRefusesShellString(t *testing.T) {
	data := strings.Replace(string(fixtureBytes(t)), "command: [python3, scripts/collect.py]", `command: "python3 scripts/collect.py"`, 1)
	if data == string(fixtureBytes(t)) {
		t.Fatal("test fixture edit did not apply")
	}
	_, err := Parse([]byte(data))
	if err == nil {
		t.Fatal("a shell string for command was accepted")
	}
	if !strings.Contains(err.Error(), "command") && !strings.Contains(err.Error(), "unmarshal") {
		t.Errorf("error does not say why: %v", err)
	}
}

func TestParseSizeCap(t *testing.T) {
	big := append(fixtureBytes(t), []byte("\n# "+strings.Repeat("x", MaxBytes)+"\n")...)
	_, err := Parse(big)
	if err == nil {
		t.Fatal("manifest over the cap accepted")
	}
	if want := fmt.Sprintf("%d KiB", MaxBytes>>10); !strings.Contains(err.Error(), want) {
		t.Errorf("error = %v, want it to say %q", err, want)
	}
	// Exactly at the cap is fine for the size check (padding with comment lines).
	pad := MaxBytes - len(fixtureBytes(t)) - 3 // "\n# " is 3 bytes
	ok := append(fixtureBytes(t), []byte("\n# "+strings.Repeat("x", pad))...)
	if len(ok) != MaxBytes {
		t.Fatalf("len = %d want %d", len(ok), MaxBytes)
	}
	if _, err := Parse(ok); err != nil {
		t.Errorf("manifest at the cap refused: %v", err)
	}
}

func TestParseRefusesEmptyAndMultiDocument(t *testing.T) {
	if _, err := Parse(nil); err == nil {
		t.Error("empty manifest accepted")
	}
	two := append(fixtureBytes(t), []byte("\n---\napp: other\n")...)
	if _, err := Parse(two); err == nil {
		t.Error("two documents accepted")
	}
}

// Only a code step takes a source: the one it names, or each of them.
func TestStepUses(t *testing.T) {
	for _, c := range []struct {
		kind, sources string
		want          bool
	}{
		{"code", "code", true}, {"code", "all", true}, {"code", "lists", false}, {"code", "none", false}, {"code", "", false},
		{"agent", "code", false}, {"agent", "all", false}, {"", "all", false},
	} {
		if got := (Step{Kind: c.kind, Sources: c.sources}).Uses("code"); got != c.want {
			t.Errorf("a %q step with sources %q uses it: %v", c.kind, c.sources, got)
		}
	}
	// No source has these names, and a step that says it takes none takes none.
	for _, name := range []string{"none", ""} {
		if (Step{Kind: "code", Sources: name}).Uses(name) {
			t.Errorf("sources %q is a source", name)
		}
	}
}
