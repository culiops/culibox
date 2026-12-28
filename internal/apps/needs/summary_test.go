package needs

import (
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/apps/manifest"
)

func TestSummaryText(t *testing.T) {
	r := mustResolve(t, fixture(t), okProject(connA), nil)
	want := "Reads Cost Explorer of account 1234… · " +
		"reaches ce.us-east-1.amazonaws.com, sts.us-east-1.amazonaws.com and the Claude API · " +
		"writes nothing · " +
		"runs Mondays 07:00 (host time) under account box-main · " +
		"about $0.06 a run in Cost Explorer API fees, at most $5.00 a month · " +
		"the first run may use up to 100 Cost Explorer API requests ($1.00) to fill history · " +
		"one agent run a week"
	if r.Summary != want {
		t.Fatalf("summary\n got: %s\nwant: %s", r.Summary, want)
	}
}

func TestSummaryWordsSayProject(t *testing.T) {
	for _, conns := range [][]AWSConn{{connA}, {connS}, {connA, connB}, nil} {
		r := mustResolve(t, fixture(t), okProject(conns...), nil)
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
	r := mustResolve(t, fixture(t), okProject(connA, connB), nil)
	if !strings.Contains(r.Summary, "Reads Cost Explorer of the account of the connection you pick · ") {
		t.Fatalf("summary = %s", r.Summary)
	}
}

func TestSummarySourceOff(t *testing.T) {
	r := mustResolve(t, fixture(t), okProject(), nil)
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
	r := mustResolve(t, m, p, nil)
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
	r := mustResolve(t, m, okProject(connA), nil)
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
	r := mustResolve(t, m, okProject(connA), nil)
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

const caveat = "(this connection cannot be limited to these actions)"

func TestSummarySSODirectCaveatOnWriteOnlySource(t *testing.T) {
	m := fixture(t)
	s := m.Sources["demo"]
	s.AWS = &manifest.AWSNeed{Actions: []string{"s3:PutObject"}}
	m.Sources["demo"] = s
	r := mustResolve(t, m, okProject(connS), nil)
	if !strings.Contains(r.Summary, "changes S3 of account 1234… "+caveat) {
		t.Fatalf("a write-only sso_direct source keeps its caveat: %s", r.Summary)
	}
	if !strings.HasPrefix(r.Summary, "Reads no cloud account · ") {
		t.Fatalf("summary = %s", r.Summary)
	}
	// assume_role: no caveat.
	if r := mustResolve(t, m, okProject(connA), nil); strings.Contains(r.Summary, "cannot be limited") {
		t.Fatalf("summary = %s", r.Summary)
	}
}

func TestSummarySSODirectCaveatStaysWithItsSource(t *testing.T) {
	// Two sources, one connection each kind. "alpha" is served by the
	// assume_role connection and "beta" by the sso_direct one, through choices.
	m := fixture(t)
	m.Sources = map[string]manifest.Source{
		"alpha": {Label: "A", AWS: &manifest.AWSNeed{Actions: []string{"ce:GetTags"}}},
		"beta":  {Label: "B", AWS: &manifest.AWSNeed{Actions: []string{"cloudtrail:LookupEvents", "s3:PutObject"}}},
	}
	for i := range m.Steps {
		if m.Steps[i].Sources == "demo" {
			m.Steps[i].Sources = "alpha"
		}
	}
	p := okProject(connA, connS)
	r := mustResolve(t, m, p, map[string]string{"alpha": "main-read", "beta": "sso-all"})
	want := "Reads Cost Explorer of account 1234… and CloudTrail of account 1234… " + caveat + " · "
	if !strings.HasPrefix(r.Summary, want) {
		t.Fatalf("the caveat belongs to beta's reads only:\n got: %s\nwant prefix: %s", r.Summary, want)
	}
	if !strings.Contains(r.Summary, "changes S3 of account 1234… "+caveat) {
		t.Fatalf("beta's change carries it too: %s", r.Summary)
	}
	if strings.Count(r.Summary, "cannot be limited") != 2 {
		t.Fatalf("summary = %s", r.Summary)
	}
	// Swapped: the caveat moves with the source.
	r = mustResolve(t, m, p, map[string]string{"alpha": "sso-all", "beta": "main-read"})
	want = "Reads Cost Explorer of account 1234… " + caveat + " and CloudTrail of account 1234… · "
	if !strings.HasPrefix(r.Summary, want) {
		t.Fatalf("got: %s\nwant prefix: %s", r.Summary, want)
	}
	if strings.Count(r.Summary, "cannot be limited") != 1 {
		t.Fatalf("summary = %s", r.Summary)
	}
}

func TestSummaryFirstRunCost(t *testing.T) {
	r := mustResolve(t, fixture(t), okProject(connA), nil)
	if !strings.Contains(r.Summary, "the first run may use up to 100 Cost Explorer API requests ($1.00) to fill history") {
		t.Fatalf("summary = %s", r.Summary)
	}
	// Two paid APIs: each says its own.
	m := fixture(t)
	m.Sources["second"] = manifest.Source{Label: "S", PaidAPI: &manifest.PaidAPI{
		Name: "Other API", USDPerRequest: 0.5, PerRunRequests: 4, PerMonthUSD: 20, BackfillRequests: 8,
	}}
	r = mustResolve(t, m, okProject(connA), nil)
	if !strings.Contains(r.Summary, "up to $2.00 a run in Other API fees, at most $20.00 a month") {
		t.Fatalf("summary = %s", r.Summary)
	}
	if !strings.Contains(r.Summary, "the first run may use up to 8 Other API requests ($4.00) to fill history") {
		t.Fatalf("summary = %s", r.Summary)
	}
	// No backfill declared: no clause.
	m = fixture(t)
	s := m.Sources["demo"]
	pa := *s.PaidAPI
	pa.BackfillRequests = 0
	s.PaidAPI = &pa
	m.Sources["demo"] = s
	if r := mustResolve(t, m, okProject(connA), nil); strings.Contains(r.Summary, "first run") {
		t.Fatalf("summary = %s", r.Summary)
	}
}

// An account that is only another name of the default is shown as the default.
// The hash keeps the stored name: nobody is asked to confirm again.
func TestSummaryOnDefaultKeepsTheHash(t *testing.T) {
	p := okProject(connA)
	p.Account = "claude-box"
	before := mustResolve(t, fixture(t), p, nil)
	p.OnDefault = true
	after := mustResolve(t, fixture(t), p, nil)
	if want := strings.Replace(before.Summary, "under account claude-box", "under the default account", 1); after.Summary != want || want == before.Summary {
		t.Fatalf("summary\n got: %s\nwant: %s", after.Summary, want)
	}
	if after.NeedsHash != before.NeedsHash {
		t.Fatal("the needs hash changed")
	}
}

// A step with each is up to 60 conversations, not one: the summary says so, and
// the hash binds it with the rest of what was shown.
func TestSummaryCountsAListStep(t *testing.T) {
	m := fixture(t)
	before := mustResolve(t, m, okProject(connA), nil)
	list := func(id string) {
		for i := range m.Steps {
			if m.Steps[i].ID == id {
				m.Steps[i].Each = "collect/prompts.json"
			}
		}
	}
	list("think")
	r := mustResolve(t, m, okProject(connA), nil)
	if !strings.HasSuffix(r.Summary, " · up to 60 short agent answers a week") || strings.Contains(r.Summary, "agent run") {
		t.Errorf("summary = %s", r.Summary)
	}
	if r.NeedsHash == before.NeedsHash {
		t.Error("the hash does not bind what the summary now says")
	}

	// Beside plain agent steps, and more than one list.
	one := m.Steps[1]
	one.ID, one.Each = "plain", ""
	two := m.Steps[1]
	two.ID = "judge"
	m.Steps = append(m.Steps, one, two)
	r = mustResolve(t, m, okProject(connA), nil)
	if !strings.HasSuffix(r.Summary, " · one agent run a week · up to 120 short agent answers a week") {
		t.Errorf("summary = %s", r.Summary)
	}
}
