package awsscope

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The guardrail and boundary are the Terraform templates in docs/aws/agent-role
// (#331). These tests read those files, so the template is what they prove.

const testAccount = "123456789012"

// renderTemplate renders docs/aws/agent-role/<name>.json.tftpl the way
// templatefile() does for the four values the templates use: the policy ARNs
// are built from the partition and account as main.tf's locals build them.
// The result is the policy as AWS would receive it (Sids included).
func renderTemplate(t *testing.T, name, partition, account string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "aws", "agent-role", name+".json.tftpl"))
	if err != nil {
		t.Fatal(err)
	}
	pol := "arn:" + partition + ":iam::" + account + ":policy/"
	return strings.NewReplacer(
		"${guardrail_arn}", pol+"agentbox-write-guardrail",
		"${boundary_arn}", pol+"agentbox-workload-boundary",
		"${partition}", partition, "${account}", account,
	).Replace(string(b))
}

// forEval drops the Sids of a rendered policy: the test evaluator refuses
// every key it does not implement, and a Sid changes no decision.
func forEval(t *testing.T, policy string) string {
	t.Helper()
	var doc struct {
		Version   string
		Statement []map[string]any
	}
	if err := json.Unmarshal([]byte(policy), &doc); err != nil {
		t.Fatal(err)
	}
	for _, s := range doc.Statement {
		delete(s, "Sid")
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// renderedStatements decodes a rendered policy's statements by Sid, in order.
func renderedStatements(t *testing.T, policy string) (sids []string, by map[string]map[string]any) {
	t.Helper()
	var doc struct {
		Version   string
		Statement []map[string]any
	}
	if err := json.Unmarshal([]byte(policy), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Version != "2012-10-17" {
		t.Fatalf("Version %q", doc.Version)
	}
	by = map[string]map[string]any{}
	for _, s := range doc.Statement {
		sid, _ := s["Sid"].(string)
		if sid == "" || by[sid] != nil {
			t.Fatalf("statement Sid %q missing or repeated", sid)
		}
		sids = append(sids, sid)
		by[sid] = s
	}
	return sids, by
}

func nonSpace(s string) int { return len(strings.Join(strings.Fields(s), "")) }

func TestGuardrailTemplatesRender(t *testing.T) {
	for _, part := range []string{"aws", "aws-cn", "aws-us-gov"} {
		for _, name := range []string{"guardrail", "boundary"} {
			p := renderTemplate(t, name, part, testAccount)
			if strings.Contains(p, "${") {
				t.Errorf("%s %s: unreplaced placeholder", part, name)
			}
			renderedStatements(t, p) // valid JSON, Version, unique Sids
			if n := nonSpace(p); n >= 6144 {
				t.Errorf("%s %s is %d non-whitespace characters; a managed policy takes 6144", part, name, n)
			} else {
				t.Logf("%s %s: %d non-whitespace characters", part, name, n)
			}
		}
	}
}

func TestGuardrailDeniesMatchTemplate(t *testing.T) {
	g := renderTemplate(t, "guardrail", "aws", testAccount)
	b := renderTemplate(t, "boundary", "aws", testAccount)
	gSids, gBy := renderedStatements(t, g)
	bSids, bBy := renderedStatements(t, b)

	wantG := []string{"CuliBoxWindowDenies", "CuliBoxAccountIntegrity", "CuliBoxBoundaryRequired", "CuliBoxBoundaryKept",
		"CuliBoxPoliciesKept", "CuliBoxGuardrailAttached"}
	if !slices.Equal(gSids, wantG) {
		t.Fatalf("guardrail statements %v, want %v", gSids, wantG)
	}
	if len(bSids) != 6 || !slices.Equal(bSids[1:], wantG[1:]) || bBy[bSids[0]]["Effect"] != "Allow" {
		t.Fatalf("boundary statements %v: want an Allow, then %v", bSids, wantG[1:])
	}
	for _, sid := range wantG[:2] { // statements 1 and 2: unconditional denies on every resource
		s := gBy[sid]
		if s["Effect"] != "Deny" || s["Resource"] != "*" || s["Condition"] != nil {
			t.Errorf("%s is not an unconditional Deny on *: %v", sid, s)
		}
	}
	var tmpl []string
	for _, sid := range wantG[:2] {
		tmpl = append(tmpl, strs(gBy[sid]["Action"])...)
	}
	lower := func(in []string) []string {
		out := make([]string, len(in))
		for i, a := range in {
			out[i] = strings.ToLower(a)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	if got, want := lower(tmpl), lower(GuardrailDenies()); !slices.Equal(got, want) {
		t.Errorf("template statements 1+2 and GuardrailDenies differ:\ntemplate only: %v\nGuardrailDenies only: %v",
			diff(got, want), diff(want, got))
	}
	if len(lower(GuardrailDenies())) != len(GuardrailDenies()) {
		t.Error("GuardrailDenies has a repeated entry")
	}
	// The boundary carries the account-integrity and boundary statements verbatim.
	for _, sid := range wantG[1:] {
		if !reflect.DeepEqual(gBy[sid], bBy[sid]) {
			t.Errorf("%s differs between guardrail and boundary:\n%v\n%v", sid, gBy[sid], bBy[sid])
		}
	}
	if !reflect.DeepEqual(wantG[1:], bSids[1:]) {
		t.Errorf("boundary statement order %v", bSids)
	}
}

func diff(a, b []string) []string {
	var out []string
	for _, x := range a {
		if !slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

// policyActions are every Action entry of every statement of a rendered policy.
func policyActions(t *testing.T, policy string) []string {
	t.Helper()
	var doc struct{ Statement []evalStmt }
	// evalStmt has no Sid field: decode through forEval's Sid-free form.
	if err := json.Unmarshal([]byte(forEval(t, policy)), &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range doc.Statement {
		if s.Effect == "Deny" {
			out = append(out, strs(s.Action)...)
		}
	}
	return out
}

func TestGuardrailActionsAreInTheCatalog(t *testing.T) {
	var all []string
	all = append(all, policyActions(t, renderTemplate(t, "guardrail", "aws", testAccount))...)
	all = append(all, policyActions(t, renderTemplate(t, "boundary", "aws", testAccount))...)
	all = append(all, GuardrailDenies()...)
	for _, a := range all {
		got := expandCatalog(t, a)
		switch {
		case !strings.ContainsAny(a, "*?"):
			if len(got) != 1 || !strings.EqualFold(got[0], a) {
				t.Errorf("literal action %q is not in the catalog (expands to %v)", a, got)
			}
		case len(got) == 0:
			t.Errorf("pattern %q matches no catalog action", a)
		}
	}
}

func TestGuardrailCoversEveryMovedDeny(t *testing.T) {
	if len(guardedMoved) == 0 {
		t.Fatal("guardedMoved is empty")
	}
	// The literals, and the packed forms ElevatedPolicy actually writes
	// (dynamodb:*GetItem, dynamodb:Export*): an action AWS adds later under a
	// pack pattern is denied in a full window, so the guardrail must hold the
	// pattern too, not only the names it covers today.
	moved := slices.Concat(guardedMoved, packActions(guardedMoved))
	var packed int
	for _, m := range moved {
		if strings.Contains(m, "*") {
			packed++
		}
		ok := false
		for _, p := range GuardrailDenies() {
			if !strings.Contains(p, "?") && glob(p, m, true) {
				ok = true
				break
			}
		}
		if !ok {
			t.Errorf("moved entry %q is not matched by any GuardrailDenies entry", m)
		}
	}
	if packed == 0 {
		t.Error("no packed moved entry was checked")
	}
}

func TestGuardrailEvaluatorDeniesEachClass(t *testing.T) {
	const (
		gr = "arn:aws:iam::" + testAccount + ":policy/agentbox-write-guardrail"
		bd = "arn:aws:iam::" + testAccount + ":policy/agentbox-workload-boundary"
	)
	guard := forEval(t, renderTemplate(t, "guardrail", "aws", testAccount))
	bound := forEval(t, renderTemplate(t, "boundary", "aws", testAccount))
	integrity := []string{"sts:GetSessionToken", "sts:GetWebIdentityToken", "sts:AssumeRole", "iam:CreateAccessKey",
		"iam:UploadSigningCertificate", "iam:ResetServiceSpecificCredential", "iam:EnableMFADevice",
		"cloudtrail:StopLogging", "cloudtrail:DeleteEventDataStore", "budgets:ModifyBudget",
		"budgets:ExecuteBudgetAction", "account:CloseAccount", "organizations:LeaveOrganization",
		"ec2:DisableEbsEncryptionByDefault", "iam:AcceptDelegationRequest", "iam:AssociateDelegationRequest",
		"iam:SendDelegationToken"}
	windowOnly := []string{"dynamodb:EnableKinesisStreamingDestination", "s3:DeleteAccessPointPolicy",
		"s3express:DeleteAccessPointPolicy", "dynamodb:GetItem", "dynamodb:BatchGetItem", "dynamodb:ExportTableToPointInTime",
		"s3:PutAccessPointPublicAccessBlock", "secretsmanager:GetSecretValue", "dynamodb:PutResourcePolicy"}
	boundaryCases := []struct {
		r    evalReq
		want string
	}{
		{evalReq{"iam:CreateRole", "*", nil}, "deny"},
		{evalReq{"iam:CreateRole", "*", map[string]string{"iam:PermissionsBoundary": bd}}, "not deny"},
		{evalReq{"iam:CreateRole", "*", map[string]string{"iam:PermissionsBoundary": "arn:aws:iam::" + testAccount + ":policy/p"}}, "deny"},
		{evalReq{"iam:CreateUser", "*", nil}, "deny"},
		{evalReq{"iam:PutRolePermissionsBoundary", "*", nil}, "deny"},
		{evalReq{"iam:PutUserPermissionsBoundary", "*", map[string]string{"iam:PermissionsBoundary": bd}}, "not deny"},
		{evalReq{"iam:DeleteRolePermissionsBoundary", "*", nil}, "deny"},
		{evalReq{"iam:DeleteUserPermissionsBoundary", "*", nil}, "deny"},
		{evalReq{"iam:CreatePolicyVersion", gr, nil}, "deny"},
		{evalReq{"iam:CreatePolicyVersion", bd, nil}, "deny"},
		{evalReq{"iam:DeletePolicy", gr, nil}, "deny"},
		{evalReq{"iam:DeletePolicyVersion", bd, nil}, "deny"},
		{evalReq{"iam:SetDefaultPolicyVersion", gr, nil}, "deny"},
		{evalReq{"iam:CreatePolicyVersion", "arn:aws:iam::" + testAccount + ":policy/p", nil}, "not deny"},
		{evalReq{"iam:DetachRolePolicy", "*", map[string]string{"iam:PolicyARN": gr}}, "deny"},
		{evalReq{"iam:DetachRolePolicy", "*", map[string]string{"iam:PolicyARN": "arn:aws:iam::aws:policy/ReadOnlyAccess"}}, "not deny"},
	}
	check := func(name, policy string, r evalReq, want string) {
		t.Helper()
		got := evaluate(t, policy, r)
		if want == "not deny" && got != "deny" || got == want {
			return
		}
		t.Errorf("%s: %s on %s (ctx %v) = %s, want %s", name, r.action, r.resource, r.ctx, got, want)
	}
	for _, a := range append(slices.Clone(integrity), windowOnly...) {
		check("guardrail", guard, evalReq{a, "*", nil}, "deny")
	}
	for _, a := range integrity {
		check("boundary", bound, evalReq{a, "*", nil}, "deny")
	}
	for _, c := range boundaryCases {
		check("guardrail", guard, c.r, c.want)
		check("boundary", bound, c.r, c.want)
	}
	// The boundary leaves a workload's own calls alone, data reads included.
	for _, a := range []string{"dynamodb:GetItem", "s3:PutObject", "lambda:InvokeFunction", "secretsmanager:GetSecretValue"} {
		check("boundary", bound, evalReq{a, "*", nil}, "allow")
	}
}
