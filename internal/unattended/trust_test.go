package unattended

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/awsscope"
)

const (
	trustBoundaryARN = "arn:aws:iam::123456789012:policy/agentbox-workload-boundary"

	trustGuardARN = "arn:aws:iam::123456789012:policy/agentbox-write-guardrail"
	trustAppARN   = "arn:aws:iam::123456789012:policy/agentbox-app-trust-0a1b2c3d"
)

func trustNeedOf(arn string) TrustNeed {
	return TrustNeed{Partition: "aws", Account: tfTestAcct, PolicyARN: arn}
}

var trustOptOutRE = regexp.MustCompile(`(?s)%\{ if allow_irreversible_deletes ~\}\n(.*?)%\{ else ~\}\n(.*?)%\{ endif ~\}\n`)

// trustTemplate is a policy of docs/aws/agent-role as Terraform renders it for
// the example account.
func trustTemplate(t *testing.T, name string, deletesAllowed bool) string {
	t.Helper()
	b, err := os.ReadFile("../../docs/aws/agent-role/" + name + ".json.tftpl")
	if err != nil {
		t.Fatal(err)
	}
	branch := "$2"
	if deletesAllowed {
		branch = "$1"
	}
	return strings.NewReplacer("${guardrail_arn}", trustGuardARN, "${partition}", "aws", "${account}", tfTestAcct,
		"${boundary_arn}", trustBoundaryARN,
	).Replace(trustOptOutRE.ReplaceAllString(string(b), branch))
}

// trustFromFile is the policy text the file attaches to the write role.
func trustFromFile(t *testing.T, writeRole string) string {
	t.Helper()
	in := tfOneApp(t)
	in.WriteRole = writeRole
	_, rest, ok := strings.Cut(tfMustFile(t, in), "policy      = <<-JSON\n")
	doc, _, ok2 := strings.Cut(rest, "\n  JSON\n")
	if !ok || !ok2 {
		t.Fatal("the file holds no policy text")
	}
	return doc
}

// trustEdit applies f to the statement with Sid sid and returns the document.
func trustEdit(t *testing.T, doc, sid string, f func(map[string]any)) string {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal([]byte(doc), &d); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range d["Statement"].([]any) {
		if m := s.(map[string]any); m["Sid"] == sid {
			f(m)
			found = true
		}
	}
	if !found {
		t.Fatalf("no statement %s", sid)
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestTrustDeniesIsWholeService(t *testing.T) {
	b, err := json.Marshal(map[string]any{"Statement": map[string]any{"Effect": "Deny", "Action": TrustDenies(), "Resource": "*"}})
	if err != nil {
		t.Fatal(err)
	}
	ds, err := awsprobe.DenyStatements([]string{string(b)})
	if err != nil {
		t.Fatal(err)
	}
	reads, writes := 0, 0
	for _, a := range awsprobe.Expand("rolesanywhere:*") {
		_, verb, _ := strings.Cut(a, ":")
		read := strings.HasPrefix(verb, "Get") || strings.HasPrefix(verb, "List")
		if read {
			reads++
		} else {
			writes++
		}
		if ds.Denies(a) == read {
			t.Errorf("%s: read %v, denied %v", a, read, ds.Denies(a))
		}
	}
	if reads == 0 || writes < 20 {
		t.Errorf("the catalogue gave %d reads and %d writes of rolesanywhere", reads, writes)
	}
	for _, p := range TrustDenies() {
		if len(awsprobe.Expand(p)) == 0 {
			t.Errorf("%s matches no action", p)
		}
	}
	TrustDenies()[0] = "changed"
	if TrustDenies()[0] == "changed" {
		t.Error("TrustDenies hands out its own list")
	}
}

func TestTrustKept(t *testing.T) {
	guard, app := trustTemplate(t, "guardrail", false), trustFromFile(t, tfOneApp(t).WriteRole)
	mine := trustFromFile(t, "arn:aws:iam::123456789012:role/team/my-writer")
	const power = `{"Statement":[{"Effect":"Allow","NotAction":"iam:*","Resource":"*"}]}`
	for name, c := range map[string]struct {
		docs []string
		arn  string
	}{
		"the guardrail alone":              {[]string{guard}, trustGuardARN},
		"the guardrail, deletes allowed":   {[]string{trustTemplate(t, "guardrail", true)}, trustGuardARN},
		"the app trust policy alone":       {[]string{app}, trustAppARN},
		"a write role with another name":   {[]string{mine}, trustAppARN},
		"among the role's other policies":  {[]string{power, app, guard}, trustAppARN},
		"the boundary, for the guardrail":  {[]string{trustTemplate(t, "boundary", false)}, trustGuardARN},
		"the boundary, deletes allowed":    {[]string{trustTemplate(t, "boundary", true)}, trustGuardARN},
		"URL-encoded, as IAM hands it out": {[]string{url.PathEscape(app)}, trustAppARN},
	} {
		if missing, err := TrustKept(c.docs, trustNeedOf(c.arn)); err != nil || len(missing) != 0 {
			t.Errorf("%s: missing %v, err %v", name, missing, err)
		}
	}

	all := len(TrustDenies()) + 2*len(trustRoleDenies) + 1
	missing := func(name string, need TrustNeed, n int, names string, docs ...string) {
		t.Helper()
		got, err := TrustKept(docs, need)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if len(got) != n || !strings.Contains(strings.Join(got, "\n"), names) {
			t.Errorf("%s: missing %v, want %d with %q", name, got, n, names)
		}
	}
	appNeed := trustNeedOf(trustAppARN)
	missing("neither", appNeed, all, "rolesanywhere:Create* on *", power)
	missing("no document", appNeed, all, "iam:Detach* on arn:aws:iam::123456789012:role/agentbox-*")
	missing("no attached policy", trustNeedOf(""), 1, "a policy named agentbox-*", app)
	const own = "arn:aws:iam::123456789012:policy/my-guardrail"
	missing("a policy whose name nothing protects", trustNeedOf(own), 1, "a policy named agentbox-*", strings.ReplaceAll(app, trustAppARN, own))
	missing("a detach deny that names another policy", trustNeedOf(trustGuardARN), 1, trustGuardARN, app)
	missing("a policy of AWS", trustNeedOf("arn:aws:iam::aws:policy/PowerUserAccess"), 1, "a policy named agentbox-*", app)
	other := appNeed
	other.Account = "111122223333"
	missing("another account's ARNs", other, 2*len(trustRoleDenies)+1, "111122223333:role/agentbox-*", app)
	other = appNeed
	other.Partition = "aws-cn"
	missing("another partition's ARNs", other, 2*len(trustRoleDenies)+1, "arn:aws-cn:", app)

	// Both policies are on the write role and both are good for it. The current
	// boundary keeps only the guardrail on its role, so only that ARN is good
	// for the boundary: a caller must try each.
	boundary := trustTemplate(t, "boundary", false)
	for _, arn := range []string{trustGuardARN, trustAppARN} {
		if got, err := TrustKept([]string{guard, app}, trustNeedOf(arn)); err != nil || len(got) != 0 {
			t.Errorf("both policies, asked for %s: missing %v, err %v", arn, got, err)
		}
	}
	if got, err := TrustKept([]string{boundary}, trustNeedOf(trustGuardARN)); err != nil || len(got) != 0 {
		t.Errorf("the boundary, for the guardrail: missing %v, err %v", got, err)
	}
	missing("the boundary, for the app trust policy", appNeed, 1, "iam:DetachRolePolicy of "+trustAppARN, boundary)

	// Each half in a policy of its own: the one without the detach deny can be
	// taken off the role, so together they keep nothing.
	drop := func(doc, sid string) string {
		return trustEdit(t, doc, sid, func(s map[string]any) { s["Action"] = "s3:GetObject" })
	}
	missing("the halves in two policies", appNeed, len(TrustDenies()), "rolesanywhere:", drop(app, "CuliBoxAppTrustKept"), drop(app, "CuliBoxAppRolesKept"))

	set := func(key string, v any) func(map[string]any) { return func(s map[string]any) { s[key] = v } }
	cond := func(op, key string, v any) any { return map[string]any{op: map[string]any{key: v}} }
	const roles, policies = "arn:aws:iam::123456789012:role/", "arn:aws:iam::123456789012:policy/"
	for _, c := range []struct {
		name, sid string
		change    func(map[string]any)
		n         int
	}{
		{"a condition on the Roles Anywhere half", "CuliBoxAppTrustKept", set("Condition", cond("Bool", "aws:MultiFactorAuthPresent", "false")), len(TrustDenies())},
		{"an empty condition there", "CuliBoxAppTrustKept", set("Condition", map[string]any{}), len(TrustDenies())},
		{"ARNs on the Roles Anywhere half", "CuliBoxAppTrustKept", set("Resource", []any{"arn:aws:rolesanywhere:*:123456789012:*", roles + "agentbox-*"}), len(TrustDenies())},
		{"one Roles Anywhere action less", "CuliBoxAppTrustKept", set("Action", TrustDenies()[1:]), 1},
		{"an Allow instead", "CuliBoxAppTrustKept", set("Effect", "Allow"), len(TrustDenies())},
		{"NotAction instead", "CuliBoxAppTrustKept", func(s map[string]any) { delete(s, "Action"); s["NotAction"] = "rolesanywhere:Get*" }, len(TrustDenies())},
		{"a condition on the IAM half", "CuliBoxAppRolesKept", set("Condition", cond("StringEquals", "aws:RequestedRegion", "us-east-1")), 2 * len(trustRoleDenies)},
		{"roles only", "CuliBoxAppRolesKept", set("Resource", roles+"agentbox-*"), len(trustRoleDenies)},
		{"narrower roles", "CuliBoxAppRolesKept", set("Resource", []any{roles + "agentbox-app-*", policies + "agentbox-*"}), len(trustRoleDenies)},
		{"one role", "CuliBoxAppRolesKept", set("Resource", []any{roles + "agentbox-?", policies + "agentbox-*"}), len(trustRoleDenies)},
		{"another account written in", "CuliBoxAppRolesKept", set("Resource", []any{"arn:aws:iam::111122223333:role/agentbox-*", policies + "agentbox-*"}), len(trustRoleDenies)},
		{"NotResource", "CuliBoxAppRolesKept", func(s map[string]any) { delete(s, "Resource"); s["NotResource"] = roles + "x" }, 2 * len(trustRoleDenies)},
		{"one IAM action less", "CuliBoxAppRolesKept", set("Action", trustRoleDenies[1:]), 2},
		{"no detach deny", "CuliBoxAppTrustAttached", set("Action", "iam:DetachUserPolicy"), 1},
		{"a detach deny on some roles", "CuliBoxAppTrustAttached", set("Resource", roles+"agentbox-*"), 1},
		{"a second key in the detach condition", "CuliBoxAppTrustAttached", set("Condition", map[string]any{"StringEquals": map[string]any{"iam:PolicyARN": trustAppARN, "aws:username": "x"}}), 1},
		{"a second operator there", "CuliBoxAppTrustAttached", set("Condition", map[string]any{"StringEquals": map[string]any{"iam:PolicyARN": trustAppARN}, "Bool": map[string]any{"aws:ViaAWSService": "true"}}), 1},
		{"the opposite operator", "CuliBoxAppTrustAttached", set("Condition", cond("StringNotEquals", "iam:PolicyARN", trustAppARN)), 1},
		{"another key", "CuliBoxAppTrustAttached", set("Condition", cond("StringEquals", "iam:PermissionsBoundary", trustAppARN)), 1},
	} {
		missing(c.name, appNeed, c.n, "", trustEdit(t, mine, c.sid, c.change))
	}

	// Stricter than needed is fine.
	for name, doc := range map[string]string{
		"no condition on the detach deny": trustEdit(t, app, "CuliBoxAppTrustAttached", func(s map[string]any) { delete(s, "Condition") }),
		"more policies in its list": trustEdit(t, app, "CuliBoxAppTrustAttached",
			set("Condition", cond("StringEquals", "iam:PolicyArn", []any{trustGuardARN, trustAppARN}))),
		"every IAM change everywhere":      trustEdit(t, app, "CuliBoxAppRolesKept", set("Resource", "*")),
		"all of IAM on roles and policies": trustEdit(t, app, "CuliBoxAppRolesKept", set("Action", "iam:*")),
	} {
		if got, err := TrustKept([]string{doc}, appNeed); err != nil || len(got) != 0 {
			t.Errorf("%s: missing %v, err %v", name, got, err)
		}
	}

	// What cannot be read is an error, and still names everything.
	for name, c := range map[string]struct {
		docs []string
		need TrustNeed
	}{
		"not JSON":               {[]string{app, "{"}, appNeed},
		"no Statement":           {[]string{app, "{}"}, appNeed},
		"an unknown Effect":      {[]string{strings.ReplaceAll(app, `"Deny"`, `"deny"`)}, appNeed},
		"an account that is not": {[]string{app}, TrustNeed{Partition: "aws", Account: "*", PolicyARN: trustAppARN}},
		"no partition":           {[]string{app}, TrustNeed{Account: tfTestAcct, PolicyARN: trustAppARN}},
	} {
		if got, err := TrustKept(c.docs, c.need); err == nil || len(got) != all {
			t.Errorf("%s: missing %d of %d, err %v", name, len(got), all, err)
		}
	}
}

// The templates and the file hold one and the same pair of statements.
func TestTemplatesHoldTheTrustDenies(t *testing.T) {
	statement := func(doc, sid string) (out map[string]any) {
		trustEdit(t, doc, sid, func(s map[string]any) { out = s })
		return out
	}
	app := trustFromFile(t, tfOneApp(t).WriteRole)
	for _, name := range []string{"guardrail", "boundary"} {
		for _, deletesAllowed := range []bool{false, true} {
			doc := trustTemplate(t, name, deletesAllowed)
			for _, sid := range []string{"CuliBoxAppTrustKept", "CuliBoxAppRolesKept"} {
				if got, want := statement(doc, sid), statement(app, sid); !reflect.DeepEqual(got, want) {
					t.Errorf("%s (deletes allowed %v) %s:\n%v\nwant\n%v", name, deletesAllowed, sid, got, want)
				}
			}
		}
	}
}

// Every IAM action that changes a role or a managed policy itself, by AWS's
// service authorization reference. An action the catalogue gains later with
// "Role" or "Policy" in its name must be put in one of the two lists.
func TestTrustRoleDeniesCoverEveryChange(t *testing.T) {
	ds, err := awsprobe.DenyStatements([]string{trustFromFile(t, tfOneApp(t).WriteRole)})
	if err != nil {
		t.Fatal(err)
	}
	other := regexp.MustCompile(`User|Group|InstanceProfile|AccountPassword|ServiceLinkedRole|^iam:(Get|List|Simulate|PassRole$)`)
	n := 0
	for _, a := range awsprobe.Expand("iam:*") {
		if !strings.Contains(a, "Role") && !strings.Contains(a, "Policy") || other.MatchString(a) {
			continue
		}
		n++
		for _, kind := range []string{"role", "policy"} {
			if arn := fmt.Sprintf("arn:aws:iam::%s:%s/agentbox-*", tfTestAcct, kind); !ds.CoversOn(a, arn) {
				t.Errorf("%s on %s is not denied", a, arn)
			}
		}
	}
	if n < 18 {
		t.Errorf("only %d actions were checked", n)
	}
	for _, read := range []string{"iam:GetRole", "iam:ListRolePolicies", "rolesanywhere:ListProfiles"} {
		if ds.Denies(read) {
			t.Errorf("the read %s is denied", read)
		}
	}
}

// Windows go on for a person who does not use apps without a sign-in: the list
// every window needs does not ask for the new denies.
func TestWindowsDoNotNeedTheTrustDenies(t *testing.T) {
	for _, a := range slices.Concat(awsscope.GuardrailDenies(), awsscope.IrreversibleDenies()) {
		if strings.HasPrefix(strings.ToLower(a), "rolesanywhere:") || slices.Contains(trustRoleDenies, a) {
			t.Errorf("every write window needs %s now", a)
		}
	}
}

// With allow_iam a write role carries the guardrail and the trust policy, and
// the boundary names only the first. Every policy that is good for the role
// counts, so one pass is enough.
func TestTrustPoliciesAndBoundary(t *testing.T) {
	need := func(name string) TrustNeed {
		return TrustNeed{Partition: "aws", Account: tfTestAcct, PolicyARN: "arn:aws:iam::" + tfTestAcct + ":policy/" + name}
	}
	guard, app := need("agentbox-write-guardrail"), need("agentbox-app-trust-"+tfTestID)
	pol := func(n TrustNeed) awsprobe.RolePolicy {
		return awsprobe.RolePolicy{ARN: n.PolicyARN, Doc: trustPolicyJSON(n)}
	}
	power := awsprobe.RolePolicy{ARN: "arn:aws:iam::aws:policy/PowerUserAccess", Doc: `{"Statement":{"Effect":"Allow","NotAction":"iam:*","Resource":"*"}}`}
	// The boundary holds the denies and protects the guardrail's attachment.
	boundary := awsprobe.RolePolicy{ARN: trustBoundaryARN, Doc: trustTemplate(t, "boundary", false)}

	both, missing, err := TrustPolicies([]awsprobe.RolePolicy{power, pol(app), pol(guard)}, "aws", tfTestAcct)
	if err != nil || len(missing) != 0 || !slices.Equal(both, []string{app.PolicyARN, guard.PolicyARN}) {
		t.Fatalf("both = %v, missing %v, %v", both, missing, err)
	}
	if missing, err := BoundaryKept(boundary, both, "aws", tfTestAcct); err != nil || len(missing) != 0 {
		t.Errorf("the boundary passes with the guardrail: missing %v, %v", missing, err)
	}
	if missing, _ := BoundaryKept(boundary, []string{app.PolicyARN}, "aws", tfTestAcct); len(missing) == 0 {
		t.Error("the boundary passed though it lets the role's only policy be detached")
	}
	if missing, _ := BoundaryKept(boundary, nil, "aws", tfTestAcct); len(missing) == 0 {
		t.Error("the boundary passed with no good policy")
	}
	other := boundary
	other.ARN = "arn:aws:iam::" + tfTestAcct + ":policy/team-boundary"
	if missing, _ := BoundaryKept(other, both, "aws", tfTestAcct); len(missing) == 0 {
		t.Error("a boundary that a window may rewrite passed")
	}

	inline := awsprobe.RolePolicy{Doc: trustPolicyJSON(app)}
	unreadable := awsprobe.RolePolicy{ARN: app.PolicyARN, Doc: "{"}
	for name, ps := range map[string][]awsprobe.RolePolicy{
		"none": nil, "only power": {power}, "inline": {inline}, "unreadable": {unreadable},
		"swapped ARN": {{ARN: guard.PolicyARN, Doc: trustPolicyJSON(app)}},
	} {
		good, missing, err := TrustPolicies(ps, "aws", tfTestAcct)
		if len(good) != 0 || len(missing) == 0 {
			t.Errorf("%s: good %v, missing %v", name, good, missing)
		}
		if (err != nil) != (name == "unreadable") {
			t.Errorf("%s: err %v", name, err)
		}
	}
	// One that cannot be read does not spoil another that stands on its own.
	if good, _, err := TrustPolicies([]awsprobe.RolePolicy{unreadable, pol(guard)}, "aws", tfTestAcct); err != nil || len(good) != 1 {
		t.Errorf("good %v, %v", good, err)
	}
}

// A boundary counts only while a role that carries it cannot lose it: both the
// policy on the write role and the boundary itself have to say so.
func TestBoundaryHasToBeKept(t *testing.T) {
	judge := func(guard, boundary string) (policies, onRole, inBoundary []string) {
		t.Helper()
		ps := []awsprobe.RolePolicy{{ARN: trustAppARN, Doc: trustFromFile(t, tfOneApp(t).WriteRole)}, {ARN: trustGuardARN, Doc: guard}, {Doc: trustTemplate(t, "guardrail", false)}}
		good, missing, err := TrustPolicies(ps, "aws", tfTestAcct)
		if err != nil || !slices.Equal(good, []string{trustAppARN, trustGuardARN}) {
			t.Fatalf("good %v, missing %v, %v", good, missing, err)
		}
		policies, onRole, err = BoundaryRequired(ps, good, trustBoundaryARN)
		if err != nil {
			t.Fatal(err)
		}
		inBoundary, err = BoundaryKept(awsprobe.RolePolicy{ARN: trustBoundaryARN, Doc: boundary}, good, "aws", tfTestAcct)
		if err != nil {
			t.Fatal(err)
		}
		return policies, onRole, inBoundary
	}
	for _, deletes := range []bool{false, true} {
		policies, onRole, inBoundary := judge(trustTemplate(t, "guardrail", deletes), trustTemplate(t, "boundary", deletes))
		if !slices.Equal(policies, []string{trustGuardARN}) || len(onRole)+len(inBoundary) != 0 {
			t.Errorf("deletes allowed %v: policies %v, missing on the role %v, in the boundary %v", deletes, policies, onRole, inBoundary)
		}
	}

	const required, kept = "CuliBoxBoundaryRequired", "CuliBoxBoundaryKept"
	without := func(action string) func(map[string]any) {
		return func(s map[string]any) {
			s["Action"] = slices.DeleteFunc(slices.Clone(s["Action"].([]any)), func(a any) bool { return a == action })
		}
	}
	set := func(key string, v any) func(map[string]any) { return func(s map[string]any) { s[key] = v } }
	carries := func(arn any) map[string]any { return map[string]any{"iam:PermissionsBoundary": arn} }
	for _, c := range []struct {
		name, sid string
		change    func(map[string]any)
		want      string // named among what is missing
	}{
		{"a role may lose it", kept, without("iam:DeleteRolePermissionsBoundary"), "iam:DeleteRolePermissionsBoundary"},
		{"a user may lose it", kept, without("iam:DeleteUserPermissionsBoundary"), "iam:DeleteUserPermissionsBoundary"},
		{"kept on some roles only", kept, set("Resource", "arn:aws:iam::123456789012:role/team-*"), "iam:DeleteRolePermissionsBoundary"},
		{"kept under a condition", kept, set("Condition", map[string]any{"Bool": map[string]any{"aws:ViaAWSService": "false"}}), "iam:DeleteRolePermissionsBoundary"},
		{"a role made without it", required, without("iam:CreateRole"), "iam:CreateRole"},
		{"a user made without it", required, without("iam:CreateUser"), "iam:CreateUser"},
		{"another one put on a role", required, without("iam:PutRolePermissionsBoundary"), "iam:PutRolePermissionsBoundary"},
		{"another one put on a user", required, without("iam:PutUserPermissionsBoundary"), "iam:PutUserPermissionsBoundary"},
		{"required on some roles only", required, set("Resource", "arn:aws:iam::123456789012:role/team-*"), "iam:CreateRole"},
		{"required under a second condition", required, set("Condition", map[string]any{"StringNotEquals": carries(trustBoundaryARN), "Bool": map[string]any{"aws:ViaAWSService": "false"}}), "iam:CreateRole"},
		{"a second key in the condition", required, set("Condition", map[string]any{"StringNotEquals": map[string]any{"iam:PermissionsBoundary": trustBoundaryARN, "aws:username": "x"}}), "iam:CreateRole"},
		{"another boundary required", required, set("Condition", map[string]any{"StringNotEquals": carries("arn:aws:iam::123456789012:policy/agentbox-other")}), "iam:CreateRole"},
		{"one of two allowed", required, set("Condition", map[string]any{"StringNotEquals": carries([]any{trustBoundaryARN, "arn:aws:iam::123456789012:policy/agentbox-other"})}), "iam:CreateRole"},
		{"another operator", required, set("Condition", map[string]any{"StringNotLike": carries(trustBoundaryARN)}), "iam:CreateRole"},
	} {
		guard, boundary := trustTemplate(t, "guardrail", false), trustTemplate(t, "boundary", false)
		names := func(missing []string) bool { return strings.Contains(strings.Join(missing, "\n"), c.want) }
		if policies, onRole, inBoundary := judge(trustEdit(t, guard, c.sid, c.change), boundary); len(policies) != 0 || !names(onRole) || len(inBoundary) != 0 {
			t.Errorf("%s, in the guardrail: policies %v, missing on the role %v, in the boundary %v", c.name, policies, onRole, inBoundary)
		}
		if policies, onRole, inBoundary := judge(guard, trustEdit(t, boundary, c.sid, c.change)); len(policies) != 1 || len(onRole) != 0 || !names(inBoundary) {
			t.Errorf("%s, in the boundary: policies %v, missing on the role %v, in the boundary %v", c.name, policies, onRole, inBoundary)
		}
	}

	if left, missing, err := BoundaryRequired(nil, []string{trustGuardARN}, trustBoundaryARN); len(left) != 0 || len(missing) == 0 || err != nil {
		t.Errorf("no policies: %v, missing %v, %v", left, missing, err)
	}
	if left, _, err := BoundaryRequired([]awsprobe.RolePolicy{{ARN: trustGuardARN, Doc: "{"}}, []string{trustGuardARN}, trustBoundaryARN); len(left) != 0 || err == nil {
		t.Errorf("a policy that cannot be read: %v, %v", left, err)
	}
}
