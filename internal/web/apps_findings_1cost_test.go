package web

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// The report.json files under testdata/ are what the 1cost chain harness
// (internal/apps/catalog/testdata/1cost_tests/chainrun.py) kept from the real
// report step, run on a fake account (123456789012): the reader's rules are
// checked against the app that writes the file, not against a hand-made one.
// The python chain test fails when they go stale; CHAIN_UPDATE_FIXTURES=1
// rewrites them.
func TestOneCostReportJSONFollowsTheFindingsContract(t *testing.T) {
	cases := []struct {
		file      string
		collapsed bool
		title     string
	}{
		{"1cost_report_spike.json", false, "Amazon Elastic Compute Cloud - Compute us-east-1: +210.00 USD a week (R1, week 1)"},
		{"1cost_report_answered.json", true, "Amazon Elastic Compute Cloud - Compute us-east-1: +210.00 USD a week (R1, week 2)"},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join("testdata", c.file))
			if err != nil {
				t.Fatal(err)
			}
			if ids := regexp.MustCompile(`[0-9]{12,}`).FindAllString(string(b), -1); len(ids) != 0 {
				t.Fatalf("a fixture names a long number (only the documentation account may appear, and it does not here): %v", ids)
			}
			got, err := parseReportFindings(b)
			if err != nil {
				t.Fatalf("the Go reader refuses 1cost's report.json: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("parsed %d findings, want 1", len(got))
			}
			f := got[0]
			if f.ID != "r1-ad6e11dee8334b4a" || f.Group != "r1" || f.Title != c.title || f.Collapsed != c.collapsed {
				t.Fatalf("finding = %+v", f)
			}
			var ids []string
			for _, o := range f.Options {
				ids = append(ids, o.ID+"="+o.Label)
			}
			want := []string{"real=Real", "planned=Planned", "false_alarm=False alarm"}
			if len(ids) != len(want) {
				t.Fatalf("options = %v, want %v", ids, want)
			}
			for i := range want {
				if ids[i] != want[i] {
					t.Fatalf("options = %v, want %v", ids, want)
				}
			}
			if n := openFindingCount(got); (n == 1) == c.collapsed {
				t.Fatalf("openFindingCount = %d with collapsed = %v", n, c.collapsed)
			}
		})
	}
}
