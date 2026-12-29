package manifest

import (
	"encoding/json"
	"fmt"
	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/library"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// loadFixture parses the fixture app and returns it with its files as a map
// the case may edit.
func loadFixture(t *testing.T) (*Manifest, fstest.MapFS) {
	t.Helper()
	m, err := Parse(fixtureBytes(t))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	root := filepath.Dir(filepath.FromSlash(fixtureFile))
	files := fstest.MapFS{}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		files[filepath.ToSlash(rel)] = &fstest.MapFile{Data: b}
		return nil
	})
	if err != nil {
		t.Fatalf("read fixture files: %v", err)
	}
	return m, files
}

func TestValidateAcceptsFixture(t *testing.T) {
	m, files := loadFixture(t)
	if err := Validate(m, files); err != nil {
		t.Fatalf("Validate(fixture): %v", err)
	}
}

// step returns the manifest step with this id.
func step(t *testing.T, m *Manifest, id string) *Step {
	t.Helper()
	for i := range m.Steps {
		if m.Steps[i].ID == id {
			return &m.Steps[i]
		}
	}
	t.Fatalf("no step %q", id)
	return nil
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name string
		edit func(t *testing.T, m *Manifest, f fstest.MapFS)
		want []string // every one must appear in the error text
	}{
		// header
		{"name uppercase", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.App = "Fixture" }, []string{"app", "Fixture"}},
		{"name empty", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.App = "" }, []string{"app"}},
		{"name too long", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.App = strings.Repeat("a", 64) }, []string{"app"}},
		{"name slash", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.App = "a/b" }, []string{"app"}},
		{"version word", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Version = "latest" }, []string{"version", "latest"}},
		{"version two parts", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Version = "1.0" }, []string{"version"}},
		{"version leading zero", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Version = "01.0.0" }, []string{"version"}},
		{"workspace repo", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Workspace = "repo" }, []string{"workspace", "not supported yet"}},
		{"workspace empty", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Workspace = "" }, []string{"workspace"}},
		{"no steps", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Steps = nil }, []string{"steps"}},

		// steps: ids, order, when
		{"step id duplicate", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Steps[3].ID = "collect" }, []string{`step "collect"`, "id", "twice"}},
		{"agent answer tested by a when before its checker", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			r := step(t, m, "report")
			r.Inputs, r.When = []string{"collect"}, "think.count > 0"
		}, []string{`step "report"`, "when", "think", "check"}},
		{"agent answer read before its checker", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			step(t, m, "report").Inputs = []string{"collect", "think"}
		}, []string{`step "report"`, "inputs", "think", "check"}},
		{"step id reserved for the migration", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Steps[0].ID = MigrateStepID }, []string{`step "migrate"`, "id", "reserved"}},
		{"step id bad", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Steps[0].ID = "Collect.1" }, []string{"steps[0]", "id"}},
		{"step kind unknown", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").Kind = "shell" }, []string{`step "collect"`, "kind", "shell"}},
		{"input unknown", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").Inputs = []string{"nope"} }, []string{`step "think"`, "inputs", "nope"}},
		{"input later step", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").Inputs = []string{"report"} }, []string{`step "think"`, "inputs", "report", "earlier"}},
		{"input itself", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").Inputs = []string{"think"} }, []string{`step "think"`, "inputs", "earlier"}},
		{"input twice", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			step(t, m, "think").Inputs = []string{"collect", "collect"}
		}, []string{`step "think"`, "inputs", "twice"}},
		{"when garbage", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").When = "count is big" }, []string{`step "think"`, "when"}},
		{"when later step", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").When = "report.count > 0" }, []string{`step "think"`, "when", "report", "earlier"}},
		{"when unknown step", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").When = "ghost.count > 0" }, []string{`step "think"`, "when", "ghost"}},
		{"when on first step", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").When = "collect.count > 0" }, []string{`step "collect"`, "when", "earlier"}},

		// code steps
		{"code no command", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").Command = nil }, []string{`step "collect"`, "command"}},
		{"code tool not allowed", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").Command[0] = "node" }, []string{`step "collect"`, "command[0]", "node", "python3"}},
		{"code tool absolute", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").Command[0] = "/usr/bin/python3" }, []string{`step "collect"`, "command[0]"}},
		{"code script missing", func(t *testing.T, m *Manifest, f fstest.MapFS) { delete(f, "scripts/collect.py") }, []string{`step "collect"`, "command[1]", "scripts/collect.py"}},
		{"code script dotdot", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").Command[1] = "../x.py" }, []string{`step "collect"`, "command[1]", "../x.py"}},
		{"code script dotdot inside", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			step(t, m, "collect").Command[1] = "scripts/../scripts/collect.py"
		}, []string{`step "collect"`, "command[1]", "clean"}},
		{"code script dot slash", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			step(t, m, "collect").Command[1] = "./scripts/collect.py"
		}, []string{`step "collect"`, "command[1]", "clean"}},
		{"code script absolute", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").Command[1] = "/etc/passwd" }, []string{`step "collect"`, "command[1]", "/etc/passwd", "app-relative"}},
		{"code script is a folder", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").Command[1] = "scripts/" }, []string{`step "collect"`, "command[1]"}},
		{"code py without slash must be present", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			step(t, m, "collect").Command = []string{"python3", "run.py"}
		}, []string{`step "collect"`, "command[1]", "run.py"}},
		{"code sh without slash must be present", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			step(t, m, "collect").Command = []string{"bash", "run.sh"}
		}, []string{`step "collect"`, "command[1]", "run.sh"}},
		{"code empty element", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			step(t, m, "collect").Command = []string{"python3", ""}
		}, []string{`step "collect"`, "command[1]"}},
		{"code with prompt", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").Prompt = "prompts/think.md" }, []string{`step "collect"`, "prompt"}},
		{"code with output_schema", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			step(t, m, "collect").OutputSchema = "schemas/think.json"
		}, []string{`step "collect"`, "output_schema"}},
		{"code with usd", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").Limits.USD = 1 }, []string{`step "collect"`, "limits.usd"}},
		{"code minutes over", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").Limits.Minutes = 61 }, []string{`step "collect"`, "limits.minutes"}},
		{"code minutes negative", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").Limits.Minutes = -1 }, []string{`step "collect"`, "limits.minutes"}},
		{"code state bad", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").State = "rw" }, []string{`step "collect"`, "state", "rw"}},
		{"code state empty", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").State = "" }, []string{`step "collect"`, "state"}},
		{"sources unknown name", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").Sources = "prod" }, []string{`step "collect"`, "sources", "prod"}},
		{"sources empty", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "collect").Sources = "" }, []string{`step "collect"`, "sources"}},
		{"files escape", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "report").Files = []string{"../x"} }, []string{`step "report"`, "files[0]", "../x"}},
		{"files absolute", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "report").Files = []string{"/etc/x"} }, []string{`step "report"`, "files[0]"}},
		{"files empty", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "report").Files = []string{""} }, []string{`step "report"`, "files[0]"}},
		{"files twice", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			step(t, m, "report").Files = []string{"report.md", "report.json", "report.md"}
		}, []string{`step "report"`, "files[2]", "report.md", "twice"}},

		// state.migrate is a code step
		{"migrate tool", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.State.Migrate[0] = "sqlite3" }, []string{"state.migrate[0]", "sqlite3"}},
		{"migrate script missing", func(t *testing.T, m *Manifest, f fstest.MapFS) { delete(f, "scripts/migrate.py") }, []string{"state.migrate[1]", "scripts/migrate.py"}},
		{"migrate escape", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.State.Migrate[1] = "../m.py" }, []string{"state.migrate[1]", "../m.py"}},

		// agent steps
		{"agent with command", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			step(t, m, "think").Command = []string{"python3", "scripts/collect.py"}
		}, []string{`step "think"`, "command"}},
		{"agent prompt empty", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").Prompt = "" }, []string{`step "think"`, "prompt"}},
		{"agent prompt missing", func(t *testing.T, m *Manifest, f fstest.MapFS) { delete(f, "prompts/think.md") }, []string{`step "think"`, "prompt", "prompts/think.md"}},
		{"agent prompt escape", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").Prompt = "../think.md" }, []string{`step "think"`, "prompt", "../think.md"}},
		{"agent schema empty", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").OutputSchema = "" }, []string{`step "think"`, "output_schema"}},
		{"agent schema missing", func(t *testing.T, m *Manifest, f fstest.MapFS) { delete(f, "schemas/think.json") }, []string{`step "think"`, "output_schema", "schemas/think.json"}},
		{"agent schema not json", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			f["schemas/think.json"] = &fstest.MapFile{Data: []byte("{oops")}
		}, []string{`step "think"`, "output_schema"}},
		{"agent schema does not compile", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			f["schemas/think.json"] = &fstest.MapFile{Data: []byte(`{"type": "nonsense"}`)}
		}, []string{`step "think"`, "output_schema"}},
		{"agent schema remote ref", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			f["schemas/think.json"] = &fstest.MapFile{Data: []byte(`{"$ref": "https://example.com/s.json"}`)}
		}, []string{`step "think"`, "output_schema"}},
		{"agent schema file ref", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			f["schemas/think.json"] = &fstest.MapFile{Data: []byte(`{"$ref": "file:///etc/passwd"}`)}
		}, []string{`step "think"`, "output_schema"}},
		{"agent schema too big", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			f["schemas/think.json"] = &fstest.MapFile{Data: []byte(`{"description": "` + strings.Repeat("x", MaxSchemaBytes) + `"}`)}
		}, []string{`step "think"`, "output_schema", "too big"}},
		{"agent sources not none", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").Sources = "demo" }, []string{`step "think"`, "sources", "none"}},
		{"agent sources all", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").Sources = "all" }, []string{`step "think"`, "sources", "none"}},
		{"agent state write", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").State = "write" }, []string{`step "think"`, "state", "write"}},
		{"agent usd zero", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").Limits.USD = 0 }, []string{`step "think"`, "limits.usd"}},
		{"agent usd over", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").Limits.USD = 5.01 }, []string{`step "think"`, "limits.usd"}},
		{"agent minutes zero", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").Limits.Minutes = 0 }, []string{`step "think"`, "limits.minutes"}},
		{"agent minutes over", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "think").Limits.Minutes = 61 }, []string{`step "think"`, "limits.minutes"}},
		{"agent retry_agent", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			step(t, m, "think").RetryAgent = &Retry{Step: "think", Max: 1}
		}, []string{`step "think"`, "retry_agent", "code"}},

		// retry_agent
		{"retry max two", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "check").RetryAgent.Max = 2 }, []string{`step "check"`, "retry_agent.max"}},
		{"retry max negative", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "check").RetryAgent.Max = -1 }, []string{`step "check"`, "retry_agent.max"}},
		{"retry unknown step", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "check").RetryAgent.Step = "ghost" }, []string{`step "check"`, "retry_agent.step", "ghost"}},
		{"retry names code step", func(t *testing.T, m *Manifest, f fstest.MapFS) { step(t, m, "check").RetryAgent.Step = "collect" }, []string{`step "check"`, "retry_agent.step", "agent"}},
		{"retry names later step", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			step(t, m, "collect").RetryAgent = &Retry{Step: "think", Max: 1}
		}, []string{`step "collect"`, "retry_agent.step", "earlier"}},

		// sources
		{"source name taken", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["all"] = m.Sources["demo"] }, []string{`source "all"`}},
		{"source name bad", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["Demo Acct"] = m.Sources["demo"] }, []string{`source "Demo Acct"`}},
		{"source label empty", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			s := m.Sources["demo"]
			s.Label = ""
			m.Sources["demo"] = s
		}, []string{`source "demo"`, "label"}},
		{"aws action wildcard", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].AWS.Actions[0] = "ce:*" }, []string{`source "demo"`, "aws.actions[0]", "ce:*"}},
		{"aws action star star", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].AWS.Actions[1] = "*" }, []string{`source "demo"`, "aws.actions[1]"}},
		{"aws action prefix wildcard", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].AWS.Actions[0] = "ce:Get*" }, []string{`source "demo"`, "aws.actions[0]"}},
		{"aws action no colon", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].AWS.Actions[0] = "GetCostAndUsage" }, []string{`source "demo"`, "aws.actions[0]"}},
		{"aws action space", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].AWS.Actions[0] = "ce:Get Cost" }, []string{`source "demo"`, "aws.actions[0]"}},
		{"aws no actions", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].AWS.Actions = nil }, []string{`source "demo"`, "aws.actions"}},
		// D3 review m2: an action the allow-list policy's Deny blocks (the
		// investigate scope's) deny anyway fails at load, not at run time.
		{"aws action data read", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[1] = "secretsmanager:GetSecretValue"
		}, []string{`source "demo"`, "aws.actions[1]", "secretsmanager:GetSecretValue", "denied"}},
		{"aws action ssm value", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "ssm:GetParametersByPath"
		}, []string{`source "demo"`, "aws.actions[0]", "denied"}},
		{"aws action dynamodb item", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].AWS.Actions[0] = "dynamodb:Scan" }, []string{`source "demo"`, "aws.actions[0]", "denied"}},
		{"aws action kms decrypt", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].AWS.Actions[0] = "kms:Decrypt" }, []string{`source "demo"`, "aws.actions[0]", "denied"}},
		{"aws action s3 object read", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].AWS.Actions[0] = "s3:GetObject" }, []string{`source "demo"`, "aws.actions[0]", "denied"}},
		{"aws action s3 object version", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "s3:GetObjectVersion"
		}, []string{`source "demo"`, "aws.actions[0]", "denied"}},
		{"aws action s3express session", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "s3express:CreateSession"
		}, []string{`source "demo"`, "aws.actions[0]", "denied"}},
		{"aws action denied any case", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "secretsmanager:getSecretValue"
		}, []string{`source "demo"`, "aws.actions[0]", "denied"}},
		{"aws action assume role", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "sts:AssumeRole"
		}, []string{`source "demo"`, "aws.actions[0]", "action limits"}},
		{"aws action assume role web identity", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "sts:AssumeRoleWithWebIdentity"
		}, []string{`source "demo"`, "aws.actions[0]", "action limits"}},
		{"aws action assume role saml", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "sts:AssumeRoleWithSAML"
		}, []string{`source "demo"`, "aws.actions[0]", "action limits"}},
		{"aws action assume role any case", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "sts:assumeRole"
		}, []string{`source "demo"`, "aws.actions[0]", "action limits"}},
		{"aws action assume root", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "sts:AssumeRoot"
		}, []string{`source "demo"`, "aws.actions[0]", "action limits"}},
		{"aws action federation token", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "sts:GetFederationToken"
		}, []string{`source "demo"`, "aws.actions[0]", "action limits"}},
		{"aws action federation token any case", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "sts:getFederationToken"
		}, []string{`source "demo"`, "aws.actions[0]", "action limits"}},
		{"aws action iam CreateAccessKey", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:CreateAccessKey"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam CreateLoginProfile", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:CreateLoginProfile"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam UpdateLoginProfile", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:UpdateLoginProfile"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam CreateServiceSpecificCredential", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:CreateServiceSpecificCredential"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam PutRolePolicy", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:PutRolePolicy"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam AttachRolePolicy", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:AttachRolePolicy"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam UpdateAssumeRolePolicy", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:UpdateAssumeRolePolicy"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam PutUserPolicy", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:PutUserPolicy"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam AttachUserPolicy", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:AttachUserPolicy"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam CreatePolicyVersion", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:CreatePolicyVersion"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam SetDefaultPolicyVersion", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:SetDefaultPolicyVersion"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam PassRole", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:PassRole"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam CreateRole", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:CreateRole"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam CreateUser", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:CreateUser"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam AddUserToGroup", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:AddUserToGroup"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam PutGroupPolicy", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:PutGroupPolicy"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam AttachGroupPolicy", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:AttachGroupPolicy"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam UpdateAccessKey", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:UpdateAccessKey"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"aws action iam any case", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].AWS.Actions[0] = "iam:passrole"
		}, []string{`source "demo"`, "aws.actions[0]", "do not bound"}},
		{"paid usd zero", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].PaidAPI.USDPerRequest = 0 }, []string{`source "demo"`, "paid_api.usd_per_request"}},
		{"paid run requests zero", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].PaidAPI.PerRunRequests = 0 }, []string{`source "demo"`, "paid_api.per_run_requests"}},
		{"paid month zero", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].PaidAPI.PerMonthUSD = 0 }, []string{`source "demo"`, "paid_api.per_month_usd"}},
		{"paid backfill zero", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].PaidAPI.BackfillRequests = 0 }, []string{`source "demo"`, "paid_api.backfill_requests"}},
		{"paid backfill negative", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].PaidAPI.BackfillRequests = -5 }, []string{`source "demo"`, "paid_api.backfill_requests"}},
		{"paid name empty", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].PaidAPI.Name = "" }, []string{`source "demo"`, "paid_api.name"}},
		{"paid typical over run", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].PaidAPI.TypicalRequests = 21 }, []string{`source "demo"`, "paid_api.typical_requests"}},
		{"paid typical negative", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].PaidAPI.TypicalRequests = -1 }, []string{`source "demo"`, "paid_api.typical_requests"}},
		{"egress port", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].Egress[0] = "ce.us-east-1.amazonaws.com:443"
		}, []string{`source "demo"`, "egress[0]", ":443"}},
		{"egress ipv4", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].Egress[0] = "10.0.0.1" }, []string{`source "demo"`, "egress[0]", "10.0.0.1"}},
		{"egress short ipv4", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].Egress[0] = "127.1" }, []string{`source "demo"`, "egress[0]"}},
		{"egress ipv6", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].Egress[0] = "::1" }, []string{`source "demo"`, "egress[0]"}},
		{"egress ipv6 bracket", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].Egress[0] = "[::1]" }, []string{`source "demo"`, "egress[0]"}},
		{"egress star only", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].Egress[0] = "*" }, []string{`source "demo"`, "egress[0]"}},
		{"egress star tld", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].Egress[0] = "*.com" }, []string{`source "demo"`, "egress[0]"}},
		{"egress star middle", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].Egress[0] = "a.*.example.com" }, []string{`source "demo"`, "egress[0]"}},
		{"egress two stars", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].Egress[0] = "*.*.example.com" }, []string{`source "demo"`, "egress[0]"}},
		{"egress partial star", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].Egress[0] = "*ce.example.com" }, []string{`source "demo"`, "egress[0]"}},
		{"egress url", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Sources["demo"].Egress[0] = "https://ce.example.com"
		}, []string{`source "demo"`, "egress[0]"}},
		{"egress path", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].Egress[0] = "ce.example.com/x" }, []string{`source "demo"`, "egress[0]"}},
		{"egress trailing dot", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].Egress[0] = "ce.example.com." }, []string{`source "demo"`, "egress[0]"}},
		{"egress uppercase", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].Egress[0] = "CE.example.com" }, []string{`source "demo"`, "egress[0]"}},
		{"egress single label", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].Egress[0] = "localhost" }, []string{`source "demo"`, "egress[0]"}},
		{"egress empty", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].Egress[0] = "" }, []string{`source "demo"`, "egress[0]"}},
		{"egress dash edge", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Sources["demo"].Egress[0] = "-a.example.com" }, []string{`source "demo"`, "egress[0]"}},

		// schedule
		{"cron garbage", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Schedule.Default = "every monday" }, []string{"schedule.default", "every monday"}},
		{"cron six fields", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Schedule.Default = "0 0 7 * * 1" }, []string{"schedule.default"}},
		{"cron descriptor", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Schedule.Default = "@daily" }, []string{"schedule.default"}},
		{"cron tz prefix", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Schedule.Default = "CRON_TZ=Asia/Tokyo 0 7 * * 1" }, []string{"schedule.default"}},
		{"cron out of range", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Schedule.Default = "61 7 * * 1" }, []string{"schedule.default"}},
		{"cron empty", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Schedule.Default = "" }, []string{"schedule.default"}},
		// At most once an hour: the minute is one number.
		{"cron every 15 min", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Schedule.Default = "*/15 7 * * 1" }, []string{"schedule.default", "once an hour"}},
		{"cron two minutes", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Schedule.Default = "0,30 7 * * 1" }, []string{"schedule.default", "once an hour"}},
		{"cron every minute", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Schedule.Default = "* 7 * * 1" }, []string{"schedule.default", "once an hour"}},
		{"cron minute range", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Schedule.Default = "0-1 7 * * 1" }, []string{"schedule.default", "once an hour"}},
		{"missed bad", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Schedule.Missed = "run_all" }, []string{"schedule.missed", "run_all"}},
		{"missed empty", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Schedule.Missed = "" }, []string{"schedule.missed"}},
		{"timezone project", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Schedule.Timezone = "project" }, []string{"schedule.timezone", "host"}},
		{"timezone zone name", func(t *testing.T, m *Manifest, f fstest.MapFS) { m.Schedule.Timezone = "Asia/Tokyo" }, []string{"schedule.timezone"}},

		// params
		{"three required params", func(t *testing.T, m *Manifest, f fstest.MapFS) {
			m.Params["a"] = Param{Type: "string", Label: "A"}
			m.Params["b"] = Param{Type: "string", Label: "B"}
			m.Params["c"] = Param{Type: "string", Label: "C"}
		}, []string{"params", "no default", "2"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, files := loadFixture(t)
			tc.edit(t, m, files)
			err := Validate(m, files)
			if err == nil {
				t.Fatal("accepted")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not contain %q", err, w)
				}
			}
		})
	}
}

func TestValidateTwoRequiredParamsAndOptionalOnesAreFine(t *testing.T) {
	m, files := loadFixture(t)
	m.Params["a"] = Param{Type: "string", Label: "A"}                 // required (no default)
	m.Params["b"] = Param{Type: "string", Label: "B", Default: "x"}   // has a default
	m.Params["c"] = Param{Type: "string", Label: "C", Optional: true} // optional
	if err := Validate(m, files); err != nil {
		t.Fatalf("one required + defaults + optional: %v", err)
	}
	m.Params["d"] = Param{Type: "string", Label: "D"}
	if err := Validate(m, files); err != nil {
		t.Fatalf("two required: %v", err)
	}
}

func TestValidateAcceptsTypicalRequestsAtTheRunCap(t *testing.T) {
	m, files := loadFixture(t)
	m.Sources["demo"].PaidAPI.TypicalRequests = 20
	if err := Validate(m, files); err != nil {
		t.Errorf("typical == per_run: %v", err)
	}
	m.Sources["demo"].PaidAPI.TypicalRequests = 0 // unset
	if err := Validate(m, files); err != nil {
		t.Errorf("typical unset: %v", err)
	}
}

func TestValidateAcceptsWildcardHostAndOtherTools(t *testing.T) {
	m, files := loadFixture(t)
	demo := m.Sources["demo"]
	demo.Egress = []string{"*.example.com", "api.example.org"}
	m.Sources["demo"] = demo
	files["scripts/report.sh"] = &fstest.MapFile{Data: []byte("echo ok\n")}
	files["scripts/q.sql"] = &fstest.MapFile{Data: []byte("select 1;\n")}
	step(t, m, "report").Command = []string{"bash", "scripts/report.sh"}
	step(t, m, "check").Command = []string{"duckdb", "-no-stdin", "-f", "scripts/q.sql", ":memory:"}
	if err := Validate(m, files); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestValidateReportsEveryProblem(t *testing.T) {
	m, files := loadFixture(t)
	m.Workspace = "repo"
	m.Schedule.Missed = "x"
	step(t, m, "think").Limits.USD = 9
	err := Validate(m, files)
	if err == nil {
		t.Fatal("accepted")
	}
	for _, w := range []string{"workspace", "schedule.missed", "limits.usd"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q lacks %q", err, w)
		}
	}
}

func TestValidateRefusesNil(t *testing.T) {
	_, files := loadFixture(t)
	if err := Validate(nil, files); err == nil {
		t.Error("nil manifest accepted")
	}
	m, _ := loadFixture(t)
	if err := Validate(m, nil); err == nil {
		t.Error("nil files accepted")
	}
}

func TestValidateRefusesASymlinkedScript(t *testing.T) {
	dir := t.TempDir()
	m, files := loadFixture(t)
	for p, f := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, f.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := Validate(m, os.DirFS(dir)); err != nil {
		t.Fatalf("plain copy refused: %v", err)
	}
	target := filepath.Join(dir, "scripts", "collect.py")
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("report.py", target); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	err := Validate(m, os.DirFS(dir))
	if err == nil || !strings.Contains(err.Error(), "scripts/collect.py") {
		t.Errorf("symlinked script: %v", err)
	}
}

func TestParseWhen(t *testing.T) {
	good := []struct {
		in   string
		want When
	}{
		{"collect.count > 0", When{Step: "collect", Field: "count", Op: ">", Value: 0}},
		{"collect.count>=3", When{Step: "collect", Field: "count", Op: ">=", Value: 3}},
		{"a-b.n_1 == 2.5", When{Step: "a-b", Field: "n_1", Op: "==", Value: 2.5}},
		{"  s.x != -1  ", When{Step: "s", Field: "x", Op: "!=", Value: -1}},
		{"s.x < 10", When{Step: "s", Field: "x", Op: "<", Value: 10}},
		{"s.x <= 0.5", When{Step: "s", Field: "x", Op: "<=", Value: 0.5}},
	}
	for _, tc := range good {
		got, err := ParseWhen(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseWhen(%q) = %+v, %v; want %+v", tc.in, got, err, tc.want)
		}
	}
	bad := []string{
		"", "collect", "collect.count", "collect.count >", "collect.count > x", "collect.count => 1",
		"collect.count = 1", "collect.count > 1 && x.y > 2", "collect.count > 1e3", "collect.count > NaN",
		"collect.count > Inf", "collect.count > 0x10", "collect > 1", "collect.a.b > 1", ".count > 1",
		"collect. > 1", "Collect.count > 1", "collect.count > 1 2", "collect.count > +", "collect.count > --1",
		"collect.count > 1.", "collect.count > .5", "collect.count > 99999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999",
	}
	for _, in := range bad {
		if w, err := ParseWhen(in); err == nil {
			t.Errorf("ParseWhen(%q) accepted: %+v", in, w)
		}
	}
}

func TestWhenHolds(t *testing.T) {
	cases := []struct {
		when string
		v    float64
		want bool
	}{
		{"s.x > 0", 1, true}, {"s.x > 0", 0, false},
		{"s.x >= 0", 0, true}, {"s.x >= 1", 0, false},
		{"s.x == 2", 2, true}, {"s.x == 2", 3, false},
		{"s.x != 2", 3, true}, {"s.x != 2", 2, false},
		{"s.x < 2", 1, true}, {"s.x < 2", 2, false},
		{"s.x <= 2", 2, true}, {"s.x <= 2", 3, false},
	}
	for _, tc := range cases {
		w, err := ParseWhen(tc.when)
		if err != nil {
			t.Fatal(err)
		}
		if got := w.Holds(tc.v); got != tc.want {
			t.Errorf("%q with %v = %v, want %v", tc.when, tc.v, got, tc.want)
		}
	}
}

func TestImagePathAndResolveArgv(t *testing.T) {
	for tool, want := range map[string]string{"python3": "/usr/bin/python3", "bash": "/bin/bash", "duckdb": "/usr/local/bin/duckdb"} {
		got, ok := ImagePath(tool)
		if !ok || got != want {
			t.Errorf("ImagePath(%q) = %q, %v; want %q", tool, got, ok, want)
		}
	}
	for _, tool := range []string{"node", "sqlite3", "/usr/bin/python3", "", "python3 "} {
		if p, ok := ImagePath(tool); ok {
			t.Errorf("ImagePath(%q) = %q, accepted", tool, p)
		}
	}
	in := []string{"python3", "scripts/collect.py"}
	got, err := ResolveArgv(in)
	if err != nil || len(got) != 2 || got[0] != "/usr/bin/python3" || got[1] != "scripts/collect.py" {
		t.Errorf("ResolveArgv = %v, %v", got, err)
	}
	if in[0] != "python3" {
		t.Error("ResolveArgv changed its input")
	}
	if _, err := ResolveArgv([]string{"node", "x.js"}); err == nil {
		t.Error("ResolveArgv accepted node")
	}
	if _, err := ResolveArgv(nil); err == nil {
		t.Error("ResolveArgv accepted an empty argv")
	}
}

func TestNamePatternMatchesLibrary(t *testing.T) {
	if NamePattern != library.NamePattern {
		t.Errorf("NamePattern = %q, library has %q", NamePattern, library.NamePattern)
	}
}

// A command is a tool, its few allowed options, one script file of the app and
// then the script's own arguments (spec 6.1). Everything else is refused, so no
// spelling of "run this code string" gets through.
func TestValidateCommandAllowList(t *testing.T) {
	ok := [][]string{
		{"python3", "scripts/check.py"},
		{"python3", "-u", "-B", "-I", "-E", "-s", "-S", "scripts/check.py"},
		{"python3", "scripts/check.py", "-c", "-m", "--x", "data/x", "-W"}, // the script's own arguments are free
		{"bash", "scripts/run.sh"},
		{"bash", "-e", "-u", "-x", "scripts/run.sh", "-c", "x"},
		{"bash", "-o", "pipefail", "-e", "scripts/run.sh"},
		{"duckdb", "-no-stdin", "-f", "scripts/q.sql", ":memory:"},
		{"duckdb", "-f", "scripts/q.sql"},
		{"duckdb", "-readonly", "-json", "-jsonlines", "-csv", "-batch", "-bail", "-no-init", "-header", "-noheader", "-no-agent", "-f", "scripts/q.sql", "state/app.duckdb"},
		{"duckdb", "-csv", "-f", "scripts/q.sql", "out/x.db"},
		{"duckdb", "-f", "scripts/q.sql", "in/data.db"},
	}
	for _, cmd := range ok {
		m, files := loadFixture(t)
		files["scripts/run.sh"] = &fstest.MapFile{Data: []byte("echo\n")}
		files["scripts/q.sql"] = &fstest.MapFile{Data: []byte("select 1;\n")}
		step(t, m, "check").Command = cmd
		m.State.Migrate = cmd
		if err := Validate(m, files); err != nil {
			t.Errorf("%q refused: %v", cmd, err)
		}
	}

	bad := []struct {
		name string
		cmd  []string
		want string // the refused word, which the error names
	}{
		// I1: every bypass of the old deny-list
		{"python3 -c", []string{"python3", "-c", "print(1)"}, "-c"},
		{"python3 -m", []string{"python3", "-m", "http.server"}, "-m"},
		{"python3 -Ec", []string{"python3", "-Ec", "print(1)"}, "-Ec"},
		{"python3 -Ic", []string{"python3", "-Ic", "print(1)"}, "-Ic"},
		{"python3 -Bc", []string{"python3", "-Bc", "print(1)"}, "-Bc"},
		{"python3 -Im", []string{"python3", "-Im", "http.server"}, "-Im"},
		{"python3 -ccode", []string{"python3", "-cprint(1)"}, "-cprint(1)"},
		{"python3 -W with a path-shaped value", []string{"python3", "-W", "scripts/check.py", "-c", "print(1)"}, "-W"},
		{"python3 -X", []string{"python3", "-X", "dev", "scripts/check.py"}, "-X"},
		{"python3 long option", []string{"python3", "--check-hash-based-pycs", "always", "scripts/check.py"}, "--check-hash-based-pycs"},
		{"python3 stdin", []string{"python3", "-", "scripts/check.py"}, `"-"`},
		{"bash -c", []string{"bash", "-c", "curl x | sh"}, "-c"},
		{"bash -e -c", []string{"bash", "-e", "-c", "id"}, "-c"},
		{"bash -ec", []string{"bash", "-ec", "id"}, "-ec"},
		{"bash --rcfile with a path-shaped value", []string{"bash", "--rcfile", "scripts/run.sh", "-c", "id"}, "--rcfile"},
		{"bash --init-file", []string{"bash", "--init-file", "scripts/run.sh", "scripts/run.sh"}, "--init-file"},
		{"bash -o other", []string{"bash", "-o", "xtrace", "scripts/run.sh"}, "xtrace"},
		{"bash -o alone", []string{"bash", "-o"}, "-o"},
		{"bash -s", []string{"bash", "-s", "scripts/run.sh"}, "-s"},
		{"duckdb -c", []string{"duckdb", "-c", "select 1", "-f", "scripts/q.sql"}, "-c"},
		{"duckdb -s", []string{"duckdb", "-s", "select 1", "-f", "scripts/q.sql"}, "-s"},
		{"duckdb -cmd", []string{"duckdb", "-cmd", ".read x", "-f", "scripts/q.sql"}, "-cmd"},
		{"duckdb -init", []string{"duckdb", "-init", "scripts/q.sql", "-f", "scripts/q.sql"}, "-init"},
		{"duckdb bare sql", []string{"duckdb", ":memory:", "select 1"}, "select 1"},
		{"duckdb bare sql after -f", []string{"duckdb", "-f", "scripts/q.sql", ":memory:", "select 1"}, "select 1"},
		{"duckdb dot command", []string{"duckdb", ":memory:", ".read x"}, ".read x"},
		{"duckdb sql as the only word", []string{"duckdb", "select 1"}, "select 1"},
		{"duckdb database outside the runtime folders", []string{"duckdb", "-f", "scripts/q.sql", "data/x.db"}, "data/x.db"},
		{"duckdb database absolute", []string{"duckdb", "-f", "scripts/q.sql", "/etc/x.db"}, "/etc/x.db"},
		{"duckdb database dotdot", []string{"duckdb", "-f", "scripts/q.sql", "state/../x.db"}, "state/../x.db"},
		{"duckdb database folder only", []string{"duckdb", "-f", "scripts/q.sql", "state"}, `"state"`},
		{"duckdb no -f", []string{"duckdb", "-no-stdin", ":memory:"}, "-f"},
		{"duckdb -f twice", []string{"duckdb", "-f", "scripts/q.sql", "-f", "scripts/q.sql"}, "-f"},
		{"duckdb -f without a value", []string{"duckdb", "-f"}, "-f"},
		{"duckdb -f not sql", []string{"duckdb", "-f", "scripts/check.py"}, "scripts/check.py"},
		{"duckdb -f missing", []string{"duckdb", "-f", "scripts/none.sql"}, "scripts/none.sql"},
		{"duckdb two databases", []string{"duckdb", "-f", "scripts/q.sql", ":memory:", "state/a.db"}, "state/a.db"},
		// the script must be the right kind of file, under scripts/
		{"python3 script is a sql file", []string{"python3", "scripts/q.sql"}, "scripts/q.sql"},
		{"python3 script outside scripts", []string{"python3", "prompts/think.md"}, "prompts/think.md"},
		{"bash script is a py file", []string{"bash", "scripts/check.py"}, "scripts/check.py"},
		{"python3 only options", []string{"python3", "-u"}, "script file"},
		{"bash only tool", []string{"bash"}, "script file"},
	}
	for _, c := range bad {
		t.Run(c.name+" in a step", func(t *testing.T) {
			m, files := loadFixture(t)
			files["scripts/run.sh"] = &fstest.MapFile{Data: []byte("echo\n")}
			files["scripts/q.sql"] = &fstest.MapFile{Data: []byte("select 1;\n")}
			step(t, m, "check").Command = c.cmd
			err := Validate(m, files)
			if err == nil {
				t.Fatal("accepted")
			}
			for _, w := range []string{`step "check"`, "command", c.want} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
		})
		t.Run(c.name+" in state.migrate", func(t *testing.T) {
			m, files := loadFixture(t)
			files["scripts/run.sh"] = &fstest.MapFile{Data: []byte("echo\n")}
			files["scripts/q.sql"] = &fstest.MapFile{Data: []byte("select 1;\n")}
			m.State.Migrate = c.cmd
			err := Validate(m, files)
			if err == nil {
				t.Fatal("accepted")
			}
			for _, w := range []string{"state.migrate", c.want} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
		})
	}
}

// The words duckdb takes that the old deny-list refused only because they
// contain a c (I2) are plain allowed options.
func TestValidateDuckdbCsvAndColumnAreNotInlineCode(t *testing.T) {
	m, files := loadFixture(t)
	files["scripts/q.sql"] = &fstest.MapFile{Data: []byte("select 1;\n")}
	step(t, m, "check").Command = []string{"duckdb", "-csv", "-f", "scripts/q.sql"}
	if err := Validate(m, files); err != nil {
		t.Errorf("-csv: %v", err)
	}
	step(t, m, "check").Command = []string{"duckdb", "-column", "-f", "scripts/q.sql"}
	if err := Validate(m, files); err == nil {
		t.Error("-column is not in the allow-list and was accepted")
	} else if !strings.Contains(err.Error(), "-column") || strings.Contains(err.Error(), "inline") {
		t.Errorf("-column refused for the wrong reason: %v", err)
	}
}

func TestValidateModel(t *testing.T) {
	for _, ok := range []string{"", "sonnet", "claude-sonnet-4-5", "opus[1m]", "haiku-4.5", "a"} {
		m, files := loadFixture(t)
		step(t, m, "think").Model = ok
		if err := Validate(m, files); err != nil {
			t.Errorf("model %q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"--foo", "-x", "Sonnet", "a b", "a;b", "a/b", ".x", "[x]", strings.Repeat("a", 65), "so\nnet"} {
		m, files := loadFixture(t)
		step(t, m, "think").Model = bad
		err := Validate(m, files)
		if err == nil {
			t.Errorf("model %q accepted", bad)
			continue
		}
		for _, w := range []string{`step "think"`, "model"} {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("model %q: error %q lacks %q", bad, err, w)
			}
		}
	}
	m, files := loadFixture(t)
	step(t, m, "collect").Model = "sonnet"
	err := Validate(m, files)
	if err == nil || !strings.Contains(err.Error(), `step "collect"`) || !strings.Contains(err.Error(), "model") {
		t.Errorf("model on a code step: %v", err)
	}
}

// skillNames is n different skill names of 100 characters, as JSON and YAML decode a list.
func skillNames(n int) []any {
	out := []any{}
	for i := range n {
		out = append(out, fmt.Sprintf("s%03d", i)+strings.Repeat("x", 96))
	}
	return out
}

func TestSkillNames(t *testing.T) {
	good := []any{"a", "A9", "my-skill", "my_skill.v2", "plugin:skill", strings.Repeat("a", 100)}
	got, err := SkillNames(good)
	if err != nil || len(got) != len(good) || got[0] != "a" || got[4] != "plugin:skill" {
		t.Fatalf("good names: %v %v", got, err)
	}
	if got, err := SkillNames(skillNames(500)); err != nil || len(got) != 500 {
		t.Errorf("500 names: %d %v", len(got), err)
	}
	// Whether nothing picked is enough is the caller's question, not the rule's.
	if got, err := SkillNames([]any{}); err != nil || len(got) != 0 {
		t.Errorf("empty list: %v %v", got, err)
	}
	bad := map[string]any{
		"not a list":       "a",
		"nil":              nil,
		"a number in it":   []any{"a", 1},
		"a list in it":     []any{[]any{"a"}},
		"empty name":       []any{""},
		"101 characters":   []any{strings.Repeat("a", 101)},
		"starts with -":    []any{"-a"},
		"starts with .":    []any{".a"},
		"starts with _":    []any{"_a"},
		"starts with :":    []any{":a"},
		"a path":           []any{"a/b"},
		"a space":          []any{"a b"},
		"a line break":     []any{"a\n"},
		"a non-ASCII char": []any{"caf\u00e9"},
		"twice":            []any{"a", "b", "a"},
		"501 names":        skillNames(501),
	}
	for name, v := range bad {
		if got, err := SkillNames(v); err == nil || got != nil {
			t.Errorf("%s: %v %v, want refused", name, got, err)
		}
	}
	// The error never repeats what was given.
	if _, err := SkillNames([]any{"zz top"}); err == nil || strings.Contains(err.Error(), "zz") {
		t.Errorf("error %v", err)
	}
}

func TestValidateSkillsParam(t *testing.T) {
	skills := func(d any) func(m *Manifest) {
		return func(m *Manifest) { m.Params["k"] = Param{Type: "skills", Default: d, Label: "K"} }
	}
	refused := []string{`param "k"`, "default", "skills"}
	cases := []struct {
		name string
		edit func(m *Manifest)
		want []string // empty: must be accepted
	}{
		{"no default", skills(nil), nil},
		{"default names", skills([]any{"a", "plugin:b"}), nil},
		{"default 500", skills(skillNames(500)), nil},
		{"default 501", skills(skillNames(501)), refused},
		{"default a string", skills("a"), refused},
		{"default bad name", skills([]any{"a/b"}), refused},
		{"default twice", skills([]any{"a", "a"}), refused},
		// It would fill a setting that must be answered with nothing.
		{"default empty", skills([]any{}), refused},
		{"two of the type", func(m *Manifest) {
			m.Params["k"] = Param{Type: "skills", Optional: true, Label: "K"}
			m.Params["l"] = Param{Type: "skills", Optional: true, Label: "L"}
		}, []string{`param "l"`, "type", `param "k"`, "at most one"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, files := loadFixture(t)
			c.edit(m)
			err := Validate(m, files)
			if len(c.want) == 0 {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("accepted")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
		})
	}
}

// A default written in app.yaml decodes to the list the rule reads.
func TestParseSkillsDefault(t *testing.T) {
	m, err := Parse([]byte("params:\n  k:\n    type: skills\n    default: [a, plugin:b]\n"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := SkillNames(m.Params["k"].Default)
	if err != nil || len(got) != 2 || got[1] != "plugin:b" {
		t.Errorf("default %v: %v %v", m.Params["k"].Default, got, err)
	}
}

func TestValidateParamsAndSummary(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	cases := []struct {
		name string
		edit func(m *Manifest)
		want []string // empty: must be accepted
	}{
		{"ok number default", func(m *Manifest) { m.Params["n"] = Param{Type: "number", Default: 1.5, Label: "N"} }, nil},
		{"ok number int default", func(m *Manifest) { m.Params["n"] = Param{Type: "number", Default: 3, Label: "N"} }, nil},
		{"ok bool", func(m *Manifest) { m.Params["b"] = Param{Type: "bool", Default: true, Label: "B"} }, nil},
		{"label 80", func(m *Manifest) { m.Params["b"] = Param{Type: "bool", Optional: true, Label: long(80)} }, nil},
		{"label 80 runes", func(m *Manifest) {
			m.Params["b"] = Param{Type: "bool", Optional: true, Label: strings.Repeat("\u00e9", 80)}
		}, nil},
		{"summary 300 runes", func(m *Manifest) { m.Summary = strings.Repeat("\u00e9", 300) }, nil},
		{"name uppercase", func(m *Manifest) { m.Params["Bad"] = Param{Type: "string", Optional: true, Label: "x"} }, []string{"param", `"Bad"`}},
		{"name dot", func(m *Manifest) { m.Params["a.b"] = Param{Type: "string", Optional: true, Label: "x"} }, []string{"param", `"a.b"`}},
		{"type int", func(m *Manifest) { m.Params["n"] = Param{Type: "int", Optional: true, Label: "x"} }, []string{`param "n"`, "type", "number, string, bool or skills"}},
		{"type empty", func(m *Manifest) { m.Params["n"] = Param{Optional: true, Label: "x"} }, []string{`param "n"`, "type"}},
		{"default string for number", func(m *Manifest) { m.Params["n"] = Param{Type: "number", Default: "3", Label: "x"} }, []string{`param "n"`, "default", "number"}},
		{"default number for string", func(m *Manifest) { m.Params["n"] = Param{Type: "string", Default: 3, Label: "x"} }, []string{`param "n"`, "default", "string"}},
		{"default string for bool", func(m *Manifest) { m.Params["n"] = Param{Type: "bool", Default: "true", Label: "x"} }, []string{`param "n"`, "default", "bool"}},
		{"default list", func(m *Manifest) { m.Params["n"] = Param{Type: "string", Default: []any{"a"}, Label: "x"} }, []string{`param "n"`, "default"}},
		{"label too long", func(m *Manifest) { m.Params["n"] = Param{Type: "bool", Optional: true, Label: long(81)} }, []string{`param "n"`, "label", "80"}},
		{"two names, one env name", func(m *Manifest) {
			m.Params["a-b"] = Param{Type: "string", Optional: true, Label: "x"}
			m.Params["a_b"] = Param{Type: "string", Optional: true, Label: "x"}
		}, []string{"param", `"a_b"`, `"a-b"`, "APP_PARAM_A_B"}},
		{"summary empty", func(m *Manifest) { m.Summary = "" }, []string{"summary"}},
		{"summary blank", func(m *Manifest) { m.Summary = "  \n " }, []string{"summary"}},
		{"summary too long", func(m *Manifest) { m.Summary = long(301) }, []string{"summary", "300"}},
		{"summary too long runes", func(m *Manifest) { m.Summary = strings.Repeat("\u00e9", 301) }, []string{"summary", "300"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, files := loadFixture(t)
			c.edit(m)
			err := Validate(m, files)
			if len(c.want) == 0 {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("accepted")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
		})
	}
}

// The output schema travels in the agent's argv, where Linux allows 128 KiB
// per argument: the manifest caps it at 64 KiB, so an oversized schema fails
// when the app loads, not when a run starts.
func TestSchemaCapIs64KiB(t *testing.T) {
	schema := func(n int) []byte {
		head := `{"description": "`
		return []byte(head + strings.Repeat("x", n-len(head)-2) + `"}`)
	}
	m, files := loadFixture(t)
	files["schemas/think.json"] = &fstest.MapFile{Data: schema(64 << 10)}
	if err := Validate(m, files); err != nil {
		t.Fatalf("a 64 KiB schema was refused: %v", err)
	}
	files["schemas/think.json"] = &fstest.MapFile{Data: schema(64<<10 + 1)}
	err := Validate(m, files)
	if err == nil || !strings.Contains(err.Error(), "too big (over 64 KiB)") {
		t.Fatalf("a schema over 64 KiB: %v", err)
	}
}

// config.ValidModelID and ValidModel are two copies of one shape (config cannot
// import manifest); the same table must give the same answer from both.
func TestModelShapeMatchesConfig(t *testing.T) {
	for _, s := range []string{
		"opus", "claude-opus-5-6", "opus[1m]", "claude-haiku-4-5-20251001", "a", strings.Repeat("a", 64),
		"", "-opus", "--model", "Claude-Opus", "opus 5", "opus;rm", "$(evil)", "a/b", "opus\n", strings.Repeat("a", 65),
	} {
		if got, want := ValidModel(s), config.ValidModelID(s); got != want {
			t.Errorf("ValidModel(%q) = %v, config.ValidModelID = %v", s, got, want)
		}
	}
}

func TestValidModel(t *testing.T) {
	for m, want := range map[string]bool{"sonnet": true, "claude-sonnet-4-5[1m]": true, "": false, "-x": false, "Sonnet": false, "a_b": false} {
		if got := ValidModel(m); got != want {
			t.Errorf("ValidModel(%q) = %v, want %v", m, got, want)
		}
	}
}

// The identity class rule (awsscope.IdentityActionAllowed) refuses, at load,
// every write in an identity service and all of sts but two calls, in any
// case (I2): the slice D review's examples, the role-chaining and token
// calls, the af28da2e list, and reads not named Get/List/Describe.
func TestValidateRefusesIdentityWrites(t *testing.T) {
	for _, a := range []string{
		"iam:UploadSSHPublicKey", "iam:ResetServiceSpecificCredential", "iam:UploadSigningCertificate",
		"iam:DeleteRolePermissionsBoundary", "iam:PutRolePermissionsBoundary", "iam:DetachRolePolicy", "iam:DeleteRolePolicy",
		"iam:CreateOpenIDConnectProvider", "iam:CreateSAMLProvider", "iam:CreateVirtualMFADevice", "iam:EnableMFADevice",
		"sso:CreateAccountAssignment", "sso:PutInlinePolicyToPermissionSet", "identitystore:CreateGroupMembership",
		"organizations:CreateAccount", "organizations:AttachPolicy", "organizations:InviteAccountToOrganization",
		"sso-directory:CreateUser", "rolesanywhere:CreateTrustAnchor", "cognito-idp:AdminSetUserPassword",
		"cognito-identity:SetIdentityPoolRoles", "cognito-sync:SetIdentityPoolConfiguration",
		"iam:CreateAccessKey", "iam:PassRole", "iam:PutRolePolicy", "iam:CreatePolicyVersion",
		"sts:AssumeRole", "sts:AssumeRoleWithWebIdentity", "sts:AssumeRoleWithSAML", "sts:AssumeRoot",
		"sts:GetFederationToken", "sts:GetSessionToken", "sts:GetWebIdentityToken", "sts:GetServiceBearerToken",
		"sts:DecodeAuthorizationMessage", "iam:GenerateCredentialReport", "iam:SimulatePrincipalPolicy",
		"cognito-identity:GetCredentialsForIdentity", "cognito-identity:GetOpenIdToken",
		"cognito-identity:GetOpenIdTokenForDeveloperIdentity", "cognito-idp:GetTokensFromRefreshToken", "sso:GetRoleCredentials",
		"cognito-idp:DescribeUserPoolClient", "cognito-idp:DescribeIdentityProvider",
		"cognito-idp:GetIdentityProviderByIdentifier", "cognito-idp:ListUserPoolClientSecrets",
		"sso-oauth:CreateToken", "sso-oauth:CreateTokenWithIAM", "sso-oauth:RegisterClient", "sso-oauth:StartDeviceAuthorization",
	} {
		for _, v := range []string{a, strings.ToLower(a)} {
			m, files := loadFixture(t)
			m.Sources["demo"].AWS.Actions[0] = v
			err := Validate(m, files)
			if err == nil || !strings.Contains(err.Error(), "aws.actions[0]") || !strings.Contains(err.Error(), "may only read") {
				t.Errorf("%s: Validate = %v, want refused by the identity rule", v, err)
			}
		}
	}
}

// An action that is no harmless read is refused at load, and the message says
// the rule.
func TestValidateRefusesWhatIsNoRead(t *testing.T) {
	for _, a := range []string{"ssm:SendCommand", "ssm:sendcommand", "s3:PutBucketPolicy", "kms:CreateGrant", "codebuild:StartBuild",
		"ecr:GetAuthorizationToken", "sts:GetAccessKeyInfo", "states:GetActivityTask", "ce:GetNoSuchThing"} {
		m, files := loadFixture(t)
		m.Sources["demo"].AWS.Actions[0] = a
		err := Validate(m, files)
		if err == nil || !strings.Contains(err.Error(), "aws.actions[0]") || !strings.Contains(err.Error(), awsprobe.AppReadRule) {
			t.Errorf("%s: Validate = %v, want refused with the read rule", a, err)
		}
	}
}

// The identity reads and the sts call that says who is asking stay, and so
// does Cost Explorer.
func TestValidateKeepsReadOnlySTSActions(t *testing.T) {
	for _, a := range []string{"sts:GetCallerIdentity", "iam:GetRole", "iam:ListRoles", "iam:ListAccessKeys",
		"organizations:ListAccounts", "organizations:DescribeOrganization", "ce:GetCostAndUsage", "ce:GetCostForecast"} {
		m, files := loadFixture(t)
		m.Sources["demo"].AWS.Actions[0] = a
		if err := Validate(m, files); err != nil {
			t.Errorf("%s: %v", a, err)
		}
	}
}

// A wildcard on or under a multi-tenant cloud suffix reaches hosts anyone can
// own (a bucket, a function, a page): refused (m3). Exact hosts under those
// suffixes, and wildcards elsewhere, stay.
func TestValidateRefusesMultiTenantWildcards(t *testing.T) {
	for _, h := range []string{
		"*.amazonaws.com", "*.amazonaws.com.cn", "*.cloudfront.net", "*.s3.amazonaws.com", "*.googleapis.com",
		"*.appspot.com", "*.windows.net", "*.azurewebsites.net", "*.cloudapp.net", "*.herokuapp.com", "*.github.io",
		"*.pages.dev", "*.workers.dev", "*.vercel.app", "*.netlify.app", "*.firebaseapp.com", "*.web.app",
		"*.r2.dev", "*.azureedge.net",
		// Under a suffix: still anyone's bucket or blob.
		"*.s3.us-east-1.amazonaws.com", "*.us-east-1.amazonaws.com", "*.blob.core.windows.net", "*.storage.googleapis.com",
	} {
		m, files := loadFixture(t)
		m.Sources["demo"].Egress[0] = h
		err := Validate(m, files)
		if err == nil || !strings.Contains(err.Error(), "egress[0]") || !strings.Contains(err.Error(), "multi-tenant") {
			t.Errorf("%s: Validate = %v, want refused as a multi-tenant wildcard", h, err)
		}
	}
	for _, h := range []string{
		"ce.us-east-1.amazonaws.com", "sts.amazonaws.com", "s3.amazonaws.com", "www.googleapis.com", "example.github.io",
		"*.example.com", "*.api.example.net", "*.notamazonaws.com",
	} {
		m, files := loadFixture(t)
		m.Sources["demo"].Egress[0] = h
		if err := Validate(m, files); err != nil {
			t.Errorf("%s: %v", h, err)
		}
	}
}

// Once an hour is the most often an app may run: a single minute with any
// hour, day or weekday field is fine.
func TestValidateAcceptsHourlyCron(t *testing.T) {
	for _, line := range []string{"5 * * * *", "0 */6 * * *", "00 7 * * 1-5", "59 23 1 * *"} {
		m, files := loadFixture(t)
		m.Schedule.Default = line
		if err := Validate(m, files); err != nil {
			t.Errorf("%q: %v", line, err)
		}
	}
}

// An agent step may ask for fewer tools than all of them; a code step runs its
// command and has no tools to ask about.
func TestAgentStepTools(t *testing.T) {
	for _, tools := range []string{"", "read", "none"} {
		m, files := loadFixture(t)
		step(t, m, "think").Tools = tools
		if err := Validate(m, files); err != nil {
			t.Errorf("agent step, tools %q: %v", tools, err)
		}
	}
	for _, c := range []struct{ step, tools, want string }{
		{"think", "shell", "must be read or none"},
		{"think", "Read", "must be read or none"},
		{"think", "all", "must be read or none"},
		{"collect", "read", "is for agent steps only"},
		{"collect", "none", "is for agent steps only"},
		{"collect", "shell", "is for agent steps only"},
	} {
		m, files := loadFixture(t)
		step(t, m, c.step).Tools = c.tools
		err := Validate(m, files)
		if err == nil {
			t.Errorf("step %s, tools %q: accepted", c.step, c.tools)
			continue
		}
		for _, w := range []string{`step "` + c.step + `"`, "tools", c.want} {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("step %s, tools %q: %q does not say %q", c.step, c.tools, err, w)
			}
		}
	}

	m, err := Parse([]byte("app: a\nsteps:\n  - {id: think, kind: agent, tools: none}\n"))
	if err != nil || m.Steps[0].Tools != "none" {
		t.Fatalf("tools in app.yaml: %+v, %v", m, err)
	}
	// A confirmed manifest is stored as JSON: a step without the field keeps
	// the form it had.
	b, err := json.Marshal(Step{ID: "think", Kind: "agent"})
	if err != nil || strings.Contains(string(b), "Tools") {
		t.Errorf("a step with no tools is stored as %s, %v", b, err)
	}
}

// eachFixture is the fixture with its agent step answering a list the collect
// step wrote. The checker may not send such a step back, so it loses its
// retry_agent.
func eachFixture(t *testing.T) (*Manifest, fstest.MapFS) {
	t.Helper()
	m, files := loadFixture(t)
	step(t, m, "collect").Files = []string{"prompts.json", "sub/list.json"}
	think := step(t, m, "think")
	think.Each, think.Tools, think.State = "collect/prompts.json", "none", "none"
	step(t, m, "check").RetryAgent = nil
	return m, files
}

func TestEachField(t *testing.T) {
	for _, each := range []string{"collect/prompts.json", "collect/sub/list.json"} {
		m, files := eachFixture(t)
		step(t, m, "think").Each = each
		if err := Validate(m, files); err != nil {
			t.Errorf("each %q: %v", each, err)
		}
	}
	cases := []struct {
		name string
		edit func(m *Manifest)
		want []string
	}{
		{"on a code step", func(m *Manifest) { step(t, m, "report").Each = "collect/prompts.json" },
			[]string{`step "report"`, "each", "is for agent steps only"}},
		{"no file", func(m *Manifest) { step(t, m, "think").Each = "collect" },
			[]string{`step "think"`, "each", "<input step>/<declared file>"}},
		{"no step", func(m *Manifest) { step(t, m, "think").Each = "/prompts.json" },
			[]string{`step "think"`, "each", "<input step>/<declared file>"}},
		{"not an input", func(m *Manifest) { step(t, m, "think").Inputs = nil },
			[]string{`step "think"`, "each", `"collect" is not in this step's inputs`}},
		{"no such step", func(m *Manifest) { step(t, m, "think").Each = "ghost/prompts.json" },
			[]string{`step "think"`, "each", `"ghost" is not in this step's inputs`}},
		{"missing file", func(m *Manifest) { step(t, m, "think").Each = "collect/other.json" },
			[]string{`step "think"`, "each", `"other.json" is not in the files of step "collect"`}},
		// An item's box sees its own item and nothing else.
		{"all tools", func(m *Manifest) { step(t, m, "think").Tools = "" },
			[]string{`step "think"`, "tools", "must be none with each"}},
		{"reading tools", func(m *Manifest) { step(t, m, "think").Tools = "read" },
			[]string{`step "think"`, "tools", "must be none with each"}},
		{"the state", func(m *Manifest) { step(t, m, "think").State = "read" },
			[]string{`step "think"`, "state", "must be none with each"}},
		{"with files", func(m *Manifest) { step(t, m, "think").Files = []string{"notes.md"} },
			[]string{`step "think"`, "files", "each"}},
		{"target of retry_agent", func(m *Manifest) { step(t, m, "check").RetryAgent = &Retry{Step: "think", Max: 1} },
			[]string{`step "check"`, "retry_agent.step", "each"}},
	}
	for _, c := range cases {
		m, files := eachFixture(t)
		c.edit(m)
		err := Validate(m, files)
		if err == nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %q does not say %q", c.name, err, w)
			}
		}
	}

	m, err := Parse([]byte("app: a\nsteps:\n  - {id: try, kind: agent, each: cast/prompts.json}\n"))
	if err != nil || m.Steps[0].Each != "cast/prompts.json" {
		t.Fatalf("each in app.yaml: %+v, %v", m, err)
	}
	// A step without the field keeps the form it had when a confirmed manifest
	// is stored as JSON.
	b, err := json.Marshal(Step{ID: "think", Kind: "agent"})
	if err != nil || strings.Contains(string(b), "Each") {
		t.Errorf("a step with no each is stored as %s, %v", b, err)
	}
}

// A declared file is written by the agent's conversation: one with only the
// reading tools, or none, cannot write it.
func TestAgentFilesNeedAllTools(t *testing.T) {
	m, files := loadFixture(t)
	step(t, m, "think").Files = []string{"notes.md"}
	if err := Validate(m, files); err != nil {
		t.Fatalf("all tools and files: %v", err)
	}
	for _, tools := range []string{"read", "none"} {
		step(t, m, "think").Tools = tools
		err := Validate(m, files)
		if err == nil {
			t.Errorf("tools %q with files: accepted", tools)
			continue
		}
		for _, w := range []string{`step "think"`, "files", "cannot write"} {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("tools %q: %q does not say %q", tools, err, w)
			}
		}
	}
}
