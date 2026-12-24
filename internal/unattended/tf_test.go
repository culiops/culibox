package unattended

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/awsprobe"
)

const (
	tfTestID   = "0a1b2c3d"
	tfTestAcct = "123456789012"
)

func tfTestCert(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/ca.pem")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// tfOneApp is one app on a connection whose write role has the usual name.
func tfOneApp(t *testing.T) FileInput {
	return FileInput{ID: tfTestID, Partition: "aws", Account: tfTestAcct, Region: "ap-southeast-1", CertPEM: tfTestCert(t),
		WriteRole: "arn:aws:iam::123456789012:role/agentbox-agent-write",
		Roles:     []AppRole{{App: "1cost", Actions: []string{"ce:GetCostAndUsage", "ce:GetCostForecast", "ec2:DescribeVolumes"}}}}
}

// tfTwoProjects is two projects that approved different reads for one app, and
// the same reads for another, on a connection with no write role.
func tfTwoProjects(t *testing.T) FileInput {
	return FileInput{ID: "9f8e7d6c", Partition: "aws", Account: "111122223333", Region: "us-east-1", CertPEM: tfTestCert(t),
		Roles: []AppRole{
			{App: "1cost", Actions: []string{"ce:GetCostAndUsage", "ce:GetCostForecast"}},
			{App: "idle_check", Actions: []string{"cloudwatch:GetMetricData", "ec2:DescribeInstances"}},
			{App: "1cost", Actions: []string{"ce:GetCostAndUsage", "ec2:DescribeVolumes", "rds:DescribeDBInstances"}},
			{App: "idle_check", Actions: []string{"ec2:DescribeInstances", "cloudwatch:GetMetricData"}},
		}}
}

func tfMustFile(t *testing.T, in FileInput) string {
	t.Helper()
	s, err := File(in)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// UPDATE_GOLDEN=1 rewrites the files; read the difference before committing.
func TestFileGolden(t *testing.T) {
	for name, in := range map[string]FileInput{"one-app.tf": tfOneApp(t), "two-projects.tf": tfTwoProjects(t)} {
		got, path := tfMustFile(t, in), filepath.Join("testdata", name)
		if os.Getenv("UPDATE_GOLDEN") == "1" {
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got != string(want) {
			t.Errorf("%s differs from File's text:\n%s", name, got)
		}
	}
}

// What the file promises, read from its text, so that a golden file rewritten
// without care still fails.
func TestFileHolds(t *testing.T) {
	one, two := tfMustFile(t, tfOneApp(t)), tfMustFile(t, tfTwoProjects(t))
	for _, s := range []string{
		`allowed_account_ids = ["123456789012"]`,
		`region              = "ap-southeast-1"`,
		"duration_seconds = 900\n  role_arns        = [for role in aws_iam_role.app : role.arn]\n",
		`variable "only_from"`,
		"precondition {\n      condition     = length(local.app_reads[each.key]) <= 10240\n",
		`output "culibox_unattended"`,
		`name        = "agentbox-app-trust-0a1b2c3d"`,
		`role       = "agentbox-agent-write"`,
		tfOneApp(t).Roles[0].Name(tfTestID),
	} {
		if n := strings.Count(one, s); n != 1 {
			t.Errorf("one-app holds %q %d times, want once", s, n)
		}
	}
	if n := strings.Count(one, `= "agentbox-apps-0a1b2c3d"`); n != 2 {
		t.Errorf("the anchor and the profile are named agentbox-apps-<id> %d times, want 2", n)
	}
	if strings.Contains(two, "agentbox-app-trust") || strings.Contains(two, "aws_iam_policy\"") {
		t.Error("a connection with no write role gets a policy for one")
	}
	// Four approvals, three roles: the same app with the same list is one.
	names := map[string]bool{}
	for _, n := range regexp.MustCompile(`"(agentbox-app-[a-z0-9_-]+-9f8e7d6c-[0-9a-f]{8})" = \{`).FindAllStringSubmatch(two, -1) {
		names[n[1]] = true
	}
	if len(names) != 3 {
		t.Errorf("two-projects has roles %v, want 3", names)
	}
}

// tfRoleTrust is an app role's trust policy as the generated file holds it, with
// the two values Terraform would fill in.
func tfRoleTrust(t *testing.T, file, anchorARN, app string) string {
	t.Helper()
	_, rest, ok := strings.Cut(file, "assume_role_policy = <<-JSON\n")
	doc, _, ok2 := strings.Cut(rest, "\n  JSON\n")
	if !ok || !ok2 {
		t.Fatal("the file holds no trust policy")
	}
	doc = strings.NewReplacer("${aws_rolesanywhere_trust_anchor.apps.arn}", anchorARN, "${each.value.app}", app).Replace(doc)
	if strings.Contains(doc, "${") {
		t.Fatalf("a value is not filled in: %s", doc)
	}
	return doc
}

// The trust of the file, asked by a real session request: only our anchor, and
// only the app's own certificate, open the role.
func TestFileTrustOpensOnlyForItsApp(t *testing.T) {
	w := newWorld(t)
	file := tfMustFile(t, tfOneApp(t))
	w.svc.Roles[demoRole] = tfRoleTrust(t, file, testAnchor, "demo")
	w.svc.Roles[otherRole] = tfRoleTrust(t, file, testAnchor, "other")

	if _, err := w.client.CreateSession(context.Background(), w.input(t), t0); err != nil {
		t.Fatalf("the app's own certificate: %v", err)
	}
	for name, change := range map[string]func(*SessionInput){
		"another app's certificate":      func(in *SessionInput) { in.Leaf = newLeaf(t, w.ca, "other", t0) },
		"an app whose name starts alike": func(in *SessionInput) { in.Leaf = newLeaf(t, w.ca, "demo2", t0) },
		"another app's role":             func(in *SessionInput) { in.RoleARN = otherRole },
		// This anchor holds the same certificate: only the role's trust refuses it.
		"another anchor": func(in *SessionInput) { in.AnchorARN = otherAnchor },
	} {
		in := w.input(t)
		change(&in)
		_, err := w.client.CreateSession(context.Background(), in, t0)
		if err == nil || !strings.Contains(err.Error(), "trust policy does not allow") {
			t.Errorf("%s: err %v, want a refusal by the role's trust", name, err)
		}
	}
	if n := len(w.svc.Issued()); n != 1 {
		t.Errorf("%d sessions were made, want 1", n)
	}
}

func TestFileIsStable(t *testing.T) {
	for _, mk := range []func(*testing.T) FileInput{tfOneApp, tfTwoProjects} {
		want, in := tfMustFile(t, mk(t)), mk(t)
		slices.Reverse(in.Roles)
		for _, r := range in.Roles {
			slices.Reverse(r.Actions)
		}
		in.Roles = append(in.Roles, in.Roles[0])
		in.Roles[0].Actions = append(slices.Clone(in.Roles[0].Actions), in.Roles[0].Actions[0])
		before := fmt.Sprint(in)
		if got := tfMustFile(t, in); got != want {
			t.Error("the same roles in another order, or named twice, give another file")
		}
		if fmt.Sprint(in) != before {
			t.Error("File changed its input")
		}
	}
}

// Two connections of one account, or two CuliBox installs, share no name.
func TestFileNamesHoldTheID(t *testing.T) {
	a, b := tfOneApp(t), tfOneApp(t)
	b.ID = "ffffffff"
	re := regexp.MustCompile(`"(agentbox-(?:app|apps|app-trust)-[^"*]+)"`)
	seen := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(tfMustFile(t, a), -1) {
		seen[m[1]] = true
	}
	if len(seen) != 3 { // apps, one role, app-trust
		t.Fatalf("names %v, want 3", seen)
	}
	for _, m := range re.FindAllStringSubmatch(tfMustFile(t, b), -1) {
		if seen[m[1]] {
			t.Errorf("both files name %s", m[1])
		}
	}
}

func TestFileRefusesHostileInput(t *testing.T) {
	refused := func(what string, change func(*FileInput)) {
		t.Helper()
		in := tfOneApp(t)
		change(&in)
		if s, err := File(in); err == nil || s != "" {
			t.Errorf("%s: File gave a file (err %v)", what, err)
		}
	}
	fields := map[string]func(in *FileInput) *string{
		"id":         func(in *FileInput) *string { return &in.ID },
		"partition":  func(in *FileInput) *string { return &in.Partition },
		"account":    func(in *FileInput) *string { return &in.Account },
		"region":     func(in *FileInput) *string { return &in.Region },
		"cert":       func(in *FileInput) *string { return &in.CertPEM },
		"write role": func(in *FileInput) *string { return &in.WriteRole },
		"app":        func(in *FileInput) *string { return &in.Roles[0].App },
		"action":     func(in *FileInput) *string { return &in.Roles[0].Actions[0] },
	}
	for name, f := range fields {
		for _, bad := range []string{`"`, "\n", "${", "%{", "\\", " ", "*", "\x00", "é"} {
			refused(fmt.Sprintf("%s with %q after", name, bad), func(in *FileInput) { *f(in) += bad + "x" })
			refused(fmt.Sprintf("%s with %q before", name, bad), func(in *FileInput) { *f(in) = bad + *f(in) })
		}
		if name != "write role" {
			refused(name+" empty", func(in *FileInput) { *f(in) = "" })
		}
	}
	refused("an id with capitals", func(in *FileInput) { in.ID = "0A1B2C3D" })
	refused("an unknown partition", func(in *FileInput) { in.Partition = "aws-x" })
	refused("a write role of another account", func(in *FileInput) { in.WriteRole = "arn:aws:iam::111122223333:role/w" })
	refused("a write role of another partition", func(in *FileInput) { in.WriteRole = "arn:aws-cn:iam::123456789012:role/w" })
	refused("a write role by its name only", func(in *FileInput) { in.WriteRole = "agentbox-agent-write" })
	refused("two certificates", func(in *FileInput) { in.CertPEM += in.CertPEM })
	refused("no certificate inside the PEM", func(in *FileInput) {
		in.CertPEM = "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"
	})
	refused("another kind of PEM", func(in *FileInput) { in.CertPEM = strings.ReplaceAll(in.CertPEM, "CERTIFICATE", "PUBLIC KEY") })

	for what, a := range map[string]string{
		"a write":                     "ec2:RunInstances",
		"a wildcard":                  "ce:Get*",
		"an action nobody knows":      "ce:GetNothingLikeThis",
		"a data read":                 "s3:GetObject",
		"a read of table items":       "dynamodb:Query",
		"a parameter read":            "ssm:GetParameter",
		"a session of its own":        "sts:GetSessionToken",
		"a secret of the sign-in":     "cognito-idp:DescribeUserPoolClient",
		"a change of Roles Anywhere":  "rolesanywhere:UpdateTrustAnchor",
		"a credential of a container": "ecr:GetAuthorizationToken",
	} {
		refused(what, func(in *FileInput) { in.Roles[0].Actions = append(in.Roles[0].Actions, a) })
	}
	refused("no roles", func(in *FileInput) { in.Roles = nil })
	refused("a role with no action", func(in *FileInput) { in.Roles = append(in.Roles, AppRole{App: "x"}) })
	many := func(n int) func(*FileInput) {
		return func(in *FileInput) {
			in.Roles = nil
			for i := range n {
				in.Roles = append(in.Roles, AppRole{App: fmt.Sprintf("app%d", i), Actions: []string{"ce:GetCostAndUsage"}})
			}
		}
	}
	refused("41 roles", many(41))
	in := tfOneApp(t)
	many(40)(&in)
	tfMustFile(t, in)
}

func TestRoleName(t *testing.T) {
	valid := regexp.MustCompile(`^agentbox-app-[a-z0-9_-]{1,32}-[0-9a-f]{8}-[0-9a-f]{8}$`)
	acts := []string{"ce:GetCostAndUsage", "ec2:DescribeVolumes"}
	long := strings.Repeat("a", 32)
	base := AppRole{App: "1cost", Actions: acts}
	names := map[string]string{}
	for what, n := range map[string]string{
		"base":          base.Name(tfTestID),
		"another id":    base.Name("ffffffff"),
		"another app":   AppRole{App: "2cost", Actions: acts}.Name(tfTestID),
		"fewer actions": AppRole{App: "1cost", Actions: acts[:1]}.Name(tfTestID),
		"long one":      AppRole{App: long + "one", Actions: acts}.Name(tfTestID),
		"long two":      AppRole{App: long + "two", Actions: acts}.Name(tfTestID),
		"longest":       AppRole{App: strings.Repeat("b", 63), Actions: acts}.Name(tfTestID),
	} {
		if len(n) > 64 || !valid.MatchString(n) {
			t.Errorf("%s: %q is not a role name CuliBox makes", what, n)
		}
		if o, dup := names[n]; dup {
			t.Errorf("%s and %s share the name %s", what, o, n)
		}
		names[n] = what
	}
	if got := (AppRole{App: "1cost", Actions: []string{acts[1], acts[0], acts[1]}}).Name(tfTestID); got != base.Name(tfTestID) {
		t.Errorf("the order of the actions changes the name: %s", got)
	}
}

// IAM takes 10,240 characters of inline policy on a role. File keeps 1,000 of
// them free for only_from.
func TestFileRefusesAListTooLongForARole(t *testing.T) {
	size := func(actions []string) int {
		return len(`{"Statement":[{"Action":["` + strings.Join(actions, `","`) + `"],"Effect":"Allow","Resource":"*"}],"Version":"2012-10-17"}`)
	}
	const limit = 10240 - 1000
	var reads []string
	for _, service := range []string{"ec2", "rds", "ce", "cloudwatch", "elasticache", "redshift", "sagemaker", "ssm", "glue"} {
		for _, a := range awsprobe.Expand(service + ":Describe*") {
			if awsprobe.AppRead(a) == nil {
				reads = append(reads, a)
			}
		}
	}
	fits := 0
	for fits < len(reads) && size(reads[:fits+1]) <= limit {
		fits++
	}
	if fits == len(reads) {
		t.Fatalf("%d reads are only %d characters; the test needs more", len(reads), size(reads))
	}
	in := tfOneApp(t)
	in.Roles = append(in.Roles, AppRole{App: "greedy", Actions: reads[:fits]})
	tfMustFile(t, in)
	in.Roles[1].Actions = append(slices.Clone(reads[:fits]), reads[0]) // named twice, written once
	tfMustFile(t, in)
	in.Roles[1].Actions = reads[:fits+1]
	if s, err := File(in); err == nil || s != "" || !strings.Contains(err.Error(), "greedy") {
		t.Errorf("a list of %d characters: err %v, want a refusal that names the app", size(reads[:fits+1]), err)
	}
}

func TestFileRefusesARegionOfAnotherPartition(t *testing.T) {
	for _, c := range []struct {
		partition, region string
		ok                bool
	}{
		{"aws", "ap-southeast-1", true}, {"aws-cn", "cn-north-1", true}, {"aws-us-gov", "us-gov-west-1", true},
		{"aws", "cn-north-1", false}, {"aws", "us-gov-west-1", false}, {"aws", "us-iso-east-1", false}, {"aws", "us-isob-east-1", false}, {"aws", "eu-isoe-west-1", false},
		{"aws-cn", "us-east-1", false}, {"aws-cn", "us-gov-east-1", false}, {"aws-us-gov", "us-east-1", false}, {"aws-us-gov", "cn-northwest-1", false},
	} {
		in := tfOneApp(t)
		in.Partition, in.Region = c.partition, c.region
		in.WriteRole = "arn:" + c.partition + ":iam::123456789012:role/agentbox-agent-write"
		if _, err := File(in); (err == nil) != c.ok {
			t.Errorf("%s with %s: err %v, want ok %v", c.partition, c.region, err, c.ok)
		}
	}
}
