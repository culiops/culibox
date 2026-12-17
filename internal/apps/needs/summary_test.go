package needs

import (
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/manifest"
)

func TestSummaryText(t *testing.T) {
	r := Resolve(fixture(t), okProject(connA), nil)
	want := "Reads Cost Explorer of account 1234… · " +
		"reaches ce.us-east-1.amazonaws.com, sts.us-east-1.amazonaws.com and the Claude API · " +
		"writes nothing · " +
		"runs Mondays 07:00 (host time) under account box-main · " +
		"about $0.06 a run in Cost Explorer API fees, at most $5.00 a month · " +
		"one agent run a week"
	if r.Summary != want {
		t.Fatalf("summary\n got: %s\nwant: %s", r.Summary, want)
	}
}

func TestSummaryWordsSayProject(t *testing.T) {
	for _, conns := range [][]AWSConn{{connA}, {connS}, {connA, connB}, nil} {
		r := Resolve(fixture(t), okProject(conns...), nil)
		if strings.Contains(strings.ToLower(r.Summary), "profile") {
			t.Errorf("summary says profile: %s", r.Summary)
		}
		for _, u := range r.Unmet {
			if strings.Contains(strings.ToLower(u.Text), "profile") {
				t.Errorf("unmet says profile: %s", u.Text)
			}
		}
	}
}

func TestSummaryPendingPick(t *testing.T) {
	r := Resolve(fixture(t), okProject(connA, connB), nil)
	if !strings.Contains(r.Summary, "Reads Cost Explorer of the account of the connection you pick · ") {
		t.Fatalf("summary = %s", r.Summary)
	}
}

func TestSummarySourceOff(t *testing.T) {
	r := Resolve(fixture(t), okProject(), nil)
	want := "Reads no cloud account · reaches the Claude API · writes nothing · " +
		"runs Mondays 07:00 (host time) under account box-main · no paid API fees · one agent run a week"
	if r.Summary != want {
		t.Fatalf("summary\n got: %s\nwant: %s", r.Summary, want)
	}
}

func TestSummaryDefaultAccountAndUpTo(t *testing.T) {
	m := fixture(t)
	s := m.Sources["demo"]
	pa := *s.PaidAPI
	pa.TypicalRequests = 0 // R15: absent, so the cap is the best statement
	s.PaidAPI = &pa
	m.Sources["demo"] = s
	p := okProject(connA)
	p.Account = ""
	r := Resolve(m, p, nil)
	if !strings.Contains(r.Summary, "under the default account") {
		t.Fatalf("summary = %s", r.Summary)
	}
	if !strings.Contains(r.Summary, "up to $0.20 a run in Cost Explorer API fees, at most $5.00 a month") {
		t.Fatalf("summary = %s", r.Summary)
	}
}

func TestSummaryChangesAndCodeOnly(t *testing.T) {
	m := fixture(t)
	s := m.Sources["demo"]
	s.AWS = &manifest.AWSNeed{Actions: []string{"ce:GetTags", "s3:PutObject", "cloudtrail:LookupEvents"}}
	s.PaidAPI = nil
	m.Sources["demo"] = s
	m.Steps = m.Steps[:1] // collect only: no agent step
	r := Resolve(m, okProject(connA), nil)
	if !strings.HasPrefix(r.Summary, "Reads CloudTrail and Cost Explorer of account 1234… · ") {
		t.Fatalf("summary = %s", r.Summary)
	}
	if !strings.Contains(r.Summary, " · changes S3 of account 1234… · ") || strings.Contains(r.Summary, "writes nothing") {
		t.Fatalf("summary = %s", r.Summary)
	}
	if strings.Contains(r.Summary, "Claude API") || strings.Contains(r.Summary, " under ") {
		t.Fatalf("a code-only app needs no agent or account: %s", r.Summary)
	}
	if !strings.HasSuffix(r.Summary, " · no paid API fees · no agent run") {
		t.Fatalf("summary = %s", r.Summary)
	}
}

func TestSummaryTwoAccounts(t *testing.T) {
	m := fixture(t)
	m.Sources["second"] = manifest.Source{Label: "Second", AWS: &manifest.AWSNeed{Actions: []string{"cloudtrail:LookupEvents"}}}
	r := Resolve(m, okProject(connA), nil)
	if !strings.HasPrefix(r.Summary, "Reads Cost Explorer of account 1234… and CloudTrail of account 1234… · ") {
		t.Fatalf("summary = %s", r.Summary)
	}
}

func TestDescribeSchedule(t *testing.T) {
	cases := []struct {
		cron, text, per string
	}{
		{"0 7 * * 1", "runs Mondays 07:00 (host time)", "a week"},
		{"30 18 * * 5", "runs Fridays 18:30 (host time)", "a week"},
		{"0 7 * * 0", "runs Sundays 07:00 (host time)", "a week"},
		{"0 7 * * 7", "runs Sundays 07:00 (host time)", "a week"},
		{"5 0 * * 3", "runs Wednesdays 00:05 (host time)", "a week"},
		{"0 7 * * *", "runs on schedule 0 7 * * * (host time)", "each time it runs"},
		{"0 7 * * 1,3", "runs on schedule 0 7 * * 1,3 (host time)", "each time it runs"},
		{"*/15 * * * 1", "runs on schedule */15 * * * 1 (host time)", "each time it runs"},
		{"0 7 1 * 1", "runs on schedule 0 7 1 * 1 (host time)", "each time it runs"},
		{"0 7 * 6 1", "runs on schedule 0 7 * 6 1 (host time)", "each time it runs"},
		{"0 7 * * 8", "runs on schedule 0 7 * * 8 (host time)", "each time it runs"},
		{"60 7 * * 1", "runs on schedule 60 7 * * 1 (host time)", "each time it runs"},
		{"0 24 * * 1", "runs on schedule 0 24 * * 1 (host time)", "each time it runs"},
		{"0 7 * * MON", "runs on schedule 0 7 * * MON (host time)", "each time it runs"},
		{"0 7 * * 1 2", "runs on schedule 0 7 * * 1 2 (host time)", "each time it runs"},
		{"", "runs only when you start it", "each time it runs"},
	}
	for _, c := range cases {
		text, per := describeSchedule(c.cron)
		if text != c.text || per != c.per {
			t.Errorf("%q = %q, %q; want %q, %q", c.cron, text, per, c.text, c.per)
		}
	}
}

func TestShortAccount(t *testing.T) {
	cases := map[string]string{
		"123456789012": "1234…",
		"1234":         "1234",
		"12":           "12",
		"":             "",
	}
	for in, want := range cases {
		if got := shortAccount(in); got != want {
			t.Errorf("shortAccount(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMoney(t *testing.T) {
	cases := map[float64]string{0.06: "$0.06", 5: "$5.00", 0.5: "$0.50", 0.2: "$0.20", 0.004: "under $0.01", 12.345: "$12.35", 1000: "$1000.00"}
	for in, want := range cases {
		if got := money(in); got != want {
			t.Errorf("money(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestServiceNames(t *testing.T) {
	cases := map[string]string{
		"ce:GetTags":                 "Cost Explorer",
		"cloudtrail:LookupEvents":    "CloudTrail",
		"cloudwatch:GetMetricData":   "CloudWatch",
		"logs:StartQuery":            "CloudWatch Logs",
		"athena:StartQueryExecution": "athena",
	}
	for in, want := range cases {
		if got := serviceName(in); got != want {
			t.Errorf("serviceName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReadAction(t *testing.T) {
	read := []string{"ce:GetTags", "ce:GetCostAndUsage", "ec2:DescribeInstances", "s3:ListBucket", "cloudtrail:LookupEvents", "dynamodb:BatchGetItem", "dynamodb:Query"}
	write := []string{"s3:PutObject", "ec2:TerminateInstances", "iam:CreateUser", "ce:StartSavingsPlansPurchaseRecommendationGeneration", "lambda:InvokeFunction", "logs:StartQuery"}
	for _, a := range read {
		if !isRead(a) {
			t.Errorf("%s should be a read", a)
		}
	}
	for _, a := range write {
		if isRead(a) {
			t.Errorf("%s should not be a read", a)
		}
	}
}
