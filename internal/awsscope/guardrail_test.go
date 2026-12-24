package awsscope

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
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
	return renderTemplateOpt(t, name, partition, account, false)
}

// renderTemplateOpt is renderTemplate with the allow_irreversible_deletes
// variable (#392): it keeps the lines of the branch the value picks and drops
// the three directive lines, as templatefile() does.
func renderTemplateOpt(t *testing.T, name, partition, account string, deletesAllowed bool) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "aws", "agent-role", name+".json.tftpl"))
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	in, taking := false, true // in: inside an if; taking: this branch is the one picked
	for _, ln := range strings.SplitAfter(string(b), "\n") {
		switch strings.TrimRight(ln, "\r\n") {
		case "%{ if allow_irreversible_deletes ~}":
			in, taking = true, deletesAllowed
			continue
		case "%{ else ~}":
			taking = !deletesAllowed
			continue
		case "%{ endif ~}":
			in, taking = false, true
			continue
		}
		if !in || taking {
			kept = append(kept, ln)
		}
	}
	pol := "arn:" + partition + ":iam::" + account + ":policy/"
	return strings.NewReplacer(
		"${guardrail_arn}", pol+"agentbox-write-guardrail",
		"${boundary_arn}", pol+"agentbox-workload-boundary",
		"${partition}", partition, "${account}", account,
	).Replace(strings.Join(kept, ""))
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
			for _, deletesAllowed := range []bool{false, true} {
				p := renderTemplateOpt(t, name, part, testAccount, deletesAllowed)
				if strings.Contains(p, "${") || strings.Contains(p, "%{") {
					t.Errorf("%s %s (deletes allowed %v): unreplaced placeholder or directive", part, name, deletesAllowed)
				}
				renderedStatements(t, p) // valid JSON, Version, unique Sids
				if n := nonSpace(p); n >= 6144 {
					t.Errorf("%s %s (deletes allowed %v) is %d non-whitespace characters; a managed policy takes 6144", part, name, deletesAllowed, n)
				} else {
					t.Logf("%s %s (deletes allowed %v): %d non-whitespace characters", part, name, deletesAllowed, n)
				}
			}
		}
	}
}

// The renderers of these tests fill every variable they know, so a template
// could use one that Terraform is never given. This reads what main.tf passes.
func TestMainPassesEveryTemplateVariable(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", "docs", "aws", "agent-role", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	mainTF := read("main.tf")
	for _, name := range []string{"guardrail", "boundary"} {
		_, call, ok := strings.Cut(mainTF, `templatefile("${path.module}/`+name+`.json.tftpl", {`)
		call, _, ok2 := strings.Cut(call, "})")
		if !ok || !ok2 {
			t.Fatalf("main.tf does not render %s", name)
		}
		passed, used := map[string]bool{}, map[string]bool{}
		for _, m := range regexp.MustCompile(`(?m)^\s*(\w+)\s*=`).FindAllStringSubmatch(call, -1) {
			passed[m[1]] = true
		}
		for _, m := range regexp.MustCompile(`\$\{([^}]*)\}|%\{ if (.*?) ~\}`).FindAllStringSubmatch(read(name+".json.tftpl"), -1) {
			used[m[1]+m[2]] = true
		}
		if len(used) == 0 || !reflect.DeepEqual(passed, used) {
			t.Errorf("%s: main.tf passes %v, the template uses %v", name, passed, used)
		}
	}
}

func TestGuardrailDeniesMatchTemplate(t *testing.T) {
	g := renderTemplate(t, "guardrail", "aws", testAccount)
	b := renderTemplate(t, "boundary", "aws", testAccount)
	gSids, gBy := renderedStatements(t, g)
	bSids, bBy := renderedStatements(t, b)

	wantG := []string{"CuliBoxWindowDenies", "CuliBoxAccountIntegrity", IrreversibleSid, "CuliBoxBoundaryRequired",
		"CuliBoxBoundaryKept", "CuliBoxPoliciesKept", "CuliBoxGuardrailAttached",
		"CuliBoxAppTrustKept", "CuliBoxAppRolesKept"}
	if !slices.Equal(gSids, wantG) {
		t.Fatalf("guardrail statements %v, want %v", gSids, wantG)
	}
	if len(bSids) != len(wantG) || !slices.Equal(bSids[1:], wantG[1:]) || bBy[bSids[0]]["Effect"] != "Allow" {
		t.Fatalf("boundary statements %v: want an Allow, then %v", bSids, wantG[1:])
	}
	for _, sid := range wantG[:3] { // statements 1 to 3: unconditional denies on every resource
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
	all = append(all, IrreversibleDenies()...)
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
	const appRole = "arn:aws:iam::" + testAccount + ":role/agentbox-app-1cost-0a1b2c3d-1234abcd"
	boundaryCases = append(boundaryCases, []struct {
		r    evalReq
		want string
	}{
		{evalReq{"rolesanywhere:CreateTrustAnchor", "*", nil}, "deny"},
		{evalReq{"rolesanywhere:UpdateProfile", "arn:aws:rolesanywhere:us-east-1:" + testAccount + ":profile/p", nil}, "deny"},
		{evalReq{"rolesanywhere:ListProfiles", "*", nil}, "not deny"},
		{evalReq{"iam:UpdateAssumeRolePolicy", appRole, nil}, "deny"},
		{evalReq{"iam:AttachRolePolicy", appRole, nil}, "deny"},
		{evalReq{"iam:CreatePolicyVersion", "arn:aws:iam::" + testAccount + ":policy/agentbox-app-trust-0a1b2c3d", nil}, "deny"},
		{evalReq{"iam:GetRole", appRole, nil}, "not deny"},
		{evalReq{"iam:AttachRolePolicy", "arn:aws:iam::" + testAccount + ":role/culibox-x", nil}, "not deny"},
	}...)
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

// directiveLines are the three template directives of the opt-out (#392), each
// alone on a line at column 0.
var directiveLines = []string{"%{ if allow_irreversible_deletes ~}", "%{ else ~}", "%{ endif ~}"}

func TestTemplateDirectivesAreTheOptOutOnly(t *testing.T) {
	for _, name := range []string{"guardrail", "boundary"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "docs", "aws", "agent-role", name+".json.tftpl"))
		if err != nil {
			t.Fatal(err)
		}
		raw := string(b)
		if n := strings.Count(raw, "%{"); n != 3 {
			t.Errorf("%s: %d \"%%{\" in the file, want 3 (the opt-out directives only)", name, n)
		}
		at := -1
		for _, d := range directiveLines {
			if n := strings.Count(raw, "\n"+d+"\n"); n != 1 {
				t.Errorf("%s: directive line %q appears %d times, want once on its own line at column 0", name, d, n)
				continue
			}
			i := strings.Index(raw, "\n"+d+"\n")
			if i < at {
				t.Errorf("%s: directive %q is out of order", name, d)
			}
			at = i
		}
		off := renderTemplateOpt(t, name, "aws", testAccount, false)
		on := renderTemplateOpt(t, name, "aws", testAccount, true)
		if !strings.Contains(off, IrreversibleSid) || strings.Contains(off, DeletesAllowedSid) {
			t.Errorf("%s with the class on must hold %s and not %s", name, IrreversibleSid, DeletesAllowedSid)
		}
		if !strings.Contains(on, DeletesAllowedSid) || strings.Contains(on, IrreversibleSid) {
			t.Errorf("%s with deletes allowed must hold %s and not %s", name, DeletesAllowedSid, IrreversibleSid)
		}
		for _, r := range []string{off, on} {
			if strings.Contains(r, "%{") {
				t.Errorf("%s: a directive survived the render", name)
			}
		}
	}
}

func TestIrreversibleDeniesMatchTemplates(t *testing.T) {
	_, gBy := renderedStatements(t, renderTemplate(t, "guardrail", "aws", testAccount))
	_, bBy := renderedStatements(t, renderTemplate(t, "boundary", "aws", testAccount))
	for name, by := range map[string]map[string]map[string]any{"guardrail": gBy, "boundary": bBy} {
		s := by[IrreversibleSid]
		if s["Effect"] != "Deny" || s["Resource"] != "*" || s["Condition"] != nil {
			t.Fatalf("%s %s is not an unconditional Deny on *: %v", name, IrreversibleSid, s)
		}
		if got := strs(s["Action"]); !slices.Equal(got, IrreversibleDenies()) {
			t.Errorf("%s %s Action differs from IrreversibleDenies:\ntemplate only: %v\nlist only: %v",
				name, IrreversibleSid, diff(got, IrreversibleDenies()), diff(IrreversibleDenies(), got))
		}
	}
	if !reflect.DeepEqual(gBy[IrreversibleSid], bBy[IrreversibleSid]) {
		t.Errorf("%s differs between guardrail and boundary:\n%v\n%v", IrreversibleSid, gBy[IrreversibleSid], bBy[IrreversibleSid])
	}
	seen := map[string]bool{}
	for _, a := range IrreversibleDenies() {
		la := strings.ToLower(a)
		if seen[la] {
			t.Errorf("IrreversibleDenies repeats %s", a)
		}
		seen[la] = true
		for _, g := range GuardrailDenies() {
			if strings.EqualFold(a, g) {
				t.Errorf("%s is in both IrreversibleDenies and GuardrailDenies: the class is a separate list", a)
			}
		}
	}
	if len(IrreversibleDenies()) == 0 {
		t.Error("IrreversibleDenies is empty")
	}
}

func TestDeletesAllowedMarkerIsANoOp(t *testing.T) {
	const grARN = "arn:aws:iam::" + testAccount + ":policy/agentbox-write-guardrail"
	for _, name := range []string{"guardrail", "boundary"} {
		render := renderTemplateOpt(t, name, "aws", testAccount, true)
		var doc struct{ Statement []map[string]any }
		if err := json.Unmarshal([]byte(render), &doc); err != nil {
			t.Fatal(err)
		}
		var marker map[string]any
		var rest []map[string]any
		for _, s := range doc.Statement {
			if s["Sid"] == DeletesAllowedSid {
				marker = s
			} else {
				rest = append(rest, s)
			}
		}
		if marker == nil {
			t.Fatalf("%s: no %s statement", name, DeletesAllowedSid)
		}
		if marker["Effect"] != "Deny" || marker["Action"] != "iam:DeletePolicy" || marker["Resource"] != grARN || marker["Condition"] != nil {
			t.Errorf("%s: marker is not an unconditional Deny of iam:DeletePolicy on the guardrail: %v", name, marker)
		}
		with := forEval(t, render)
		doc.Statement = rest
		b, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		without := forEval(t, string(b))
		req := evalReq{"iam:DeletePolicy", grARN, nil}
		for label, pol := range map[string]string{"with the marker": with, "without the marker": without} {
			if got := evaluate(t, pol, req); got != "deny" {
				t.Errorf("%s %s: iam:DeletePolicy on the guardrail = %s, want deny (CuliBoxPoliciesKept)", name, label, got)
			}
		}
	}
}

func TestIrreversibleClassDeniedInEveryWindow(t *testing.T) {
	bound := forEval(t, renderTemplateOpt(t, "boundary", "aws", testAccount, false))
	for _, a := range IrreversibleDenies() {
		if got := evaluate(t, bound, evalReq{a, "*", nil}); got != "deny" {
			t.Errorf("boundary: %s = %s, want deny", a, got)
		}
	}
	n := 0
	for _, c := range equivConfigs() {
		if c.el == nil {
			continue
		}
		full, err := ElevatedPolicy(c.partition, c.s3Read, *c.el)
		if err != nil {
			t.Fatal(err)
		}
		guarded, err := ElevatedPolicyGuarded(c.partition, c.s3Read, *c.el)
		if err != nil {
			t.Fatal(err)
		}
		g := forEval(t, renderTemplateOpt(t, "guardrail", c.partition, testAccount, false))
		for name, sess := range map[string]string{"ElevatedPolicy": full, "ElevatedPolicyGuarded": guarded} {
			for _, a := range IrreversibleDenies() {
				r := evalReq{a, "*", nil}
				if evaluate(t, sess, r) != "deny" && evaluate(t, g, r) != "deny" {
					t.Errorf("%s %v %+v with %s and the guardrail: %s is not denied", c.partition, c.s3Read, c.el, name, a)
				}
				n++
			}
		}
	}
	if n == 0 {
		t.Error("no window config was checked")
	}
}

func TestIrreversibleClassOptOutAllows(t *testing.T) {
	guard := forEval(t, renderTemplateOpt(t, "guardrail", "aws", testAccount, true))
	bound := forEval(t, renderTemplateOpt(t, "boundary", "aws", testAccount, true))
	for _, a := range IrreversibleDenies() {
		if got := evaluate(t, guard, evalReq{a, "*", nil}); got == "deny" {
			t.Errorf("guardrail with deletes allowed denies %s", a)
		}
		if got := evaluate(t, bound, evalReq{a, "*", nil}); got != "allow" {
			t.Errorf("boundary with deletes allowed: %s = %s, want allow", a, got)
		}
	}
}
