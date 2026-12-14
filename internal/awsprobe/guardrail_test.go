package awsprobe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/culiops/culibox/internal/awsscope"
)

// renderAgentRole renders an agent-role template ("guardrail" or "boundary")
// from dir the way Terraform does, for the public example account, with the
// allow_irreversible_deletes variable (#392): it keeps the lines of the branch
// the value picks and drops the three directive lines. dir is the real
// docs/aws/agent-role or testdata/agent-role-pre392 (the templates as they
// were before #392, no directives).
func renderAgentRole(t *testing.T, dir, name string, deletesAllowed bool) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name+".json.tftpl"))
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	in, taking := false, true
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
	return strings.NewReplacer(
		"${guardrail_arn}", "arn:aws:iam::123456789012:policy/agentbox-write-guardrail",
		"${boundary_arn}", "arn:aws:iam::123456789012:policy/agentbox-workload-boundary",
		"${partition}", "aws",
		"${account}", "123456789012",
	).Replace(strings.Join(kept, ""))
}

// renderedGuardrail is the real guardrail with the class denied (the default).
func renderedGuardrail(t *testing.T) string {
	t.Helper()
	return renderAgentRole(t, "../../docs/aws/agent-role", "guardrail", false)
}

// withoutAction removes every Action entry equal to name from the rendered
// guardrail's Deny statements.
func withoutAction(t *testing.T, doc, name string) string {
	t.Helper()
	return editStatements(t, doc, func(s map[string]any) {
		acts, _ := s["Action"].([]any)
		s["Action"] = slices.DeleteFunc(acts, func(a any) bool { return a == name })
	})
}

// editStatements applies f to every statement that has an Action list.
func editStatements(t *testing.T, doc string, f func(map[string]any)) string {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal([]byte(doc), &d); err != nil {
		t.Fatal(err)
	}
	for _, s := range d["Statement"].([]any) {
		m := s.(map[string]any)
		if _, ok := m["Action"].([]any); ok {
			f(m)
		}
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const powerUserShaped = `{"Version":"2012-10-17","Statement":[
 {"Effect":"Allow","NotAction":["iam:*","organizations:*","account:*"],"Resource":"*"},
 {"Effect":"Allow","Action":["iam:CreateServiceLinkedRole"],"Resource":"*"}]}`

func TestGuardrailCoverageAttached(t *testing.T) {
	r := CheckGuardrailDocs([]string{renderedGuardrail(t)}, awsscope.GuardrailDenies())
	if r.State != GuardrailAttached || len(r.Missing) != 0 || r.Reason != "" || !r.CheckedAt.IsZero() {
		t.Fatalf("got %+v, want attached", r)
	}
}

func TestGuardrailCoverageMissingNamesEntry(t *testing.T) {
	doc := withoutAction(t, renderedGuardrail(t), "cloudtrail:StopLogging")
	r := CheckGuardrailDocs([]string{doc}, awsscope.GuardrailDenies())
	if r.State != GuardrailMissing || !slices.Equal(r.Missing, []string{"cloudtrail:StopLogging"}) {
		t.Fatalf("got %+v, want missing [cloudtrail:StopLogging]", r)
	}
	// A pattern entry is named too, and in list order.
	doc = withoutAction(t, withoutAction(t, renderedGuardrail(t), "sts:AssumeRo*"), "s3:*eAccessGrant*")
	r = CheckGuardrailDocs([]string{doc}, awsscope.GuardrailDenies())
	if r.State != GuardrailMissing || !slices.Equal(r.Missing, []string{"s3:*eAccessGrant*", "sts:AssumeRo*"}) {
		t.Fatalf("got %+v, want both pattern entries", r)
	}
}

func TestGuardrailCoverageSplitAcrossDocuments(t *testing.T) {
	// The denies may sit in several policies; one per document still counts.
	req := []string{"cloudtrail:StopLogging", "sts:AssumeRo*"}
	docs := []string{
		`{"Statement":{"Effect":"Deny","Action":"cloudtrail:StopLogging","Resource":"*"}}`,
		`{"Statement":[{"Effect":"Deny","Action":["sts:*"],"Resource":["*"]}]}`,
	}
	if r := CheckGuardrailDocs(docs, req); r.State != GuardrailAttached {
		t.Fatalf("got %+v", r)
	}
	if r := CheckGuardrailDocs(docs[:1], req); r.State != GuardrailMissing || !slices.Equal(r.Missing, req[1:]) {
		t.Fatalf("got %+v", r)
	}
}

func TestGuardrailCoverageIgnoresNotActionAllow(t *testing.T) {
	docs := []string{powerUserShaped, renderedGuardrail(t)}
	if r := CheckGuardrailDocs(docs, awsscope.GuardrailDenies()); r.State != GuardrailAttached {
		t.Fatalf("got %+v, want attached", r)
	}
	// The Allow alone proves nothing.
	if r := CheckGuardrailDocs(docs[:1], awsscope.GuardrailDenies()); r.State != GuardrailMissing {
		t.Fatalf("got %+v, want missing", r)
	}
}

func TestGuardrailCoverageIgnoresConditionalAndScopedDenies(t *testing.T) {
	req := awsscope.GuardrailDenies()
	for name, edit := range map[string]func(map[string]any){
		"condition": func(s map[string]any) {
			s["Condition"] = map[string]any{"Bool": map[string]any{"aws:SecureTransport": "true"}}
		},
		"empty condition":    func(s map[string]any) { s["Condition"] = map[string]any{} },
		"arn resource":       func(s map[string]any) { s["Resource"] = "arn:aws:s3:::bucket" },
		"notresource":        func(s map[string]any) { delete(s, "Resource"); s["NotResource"] = "arn:aws:s3:::bucket" },
		"resource list no *": func(s map[string]any) { s["Resource"] = []any{"arn:aws:s3:::a", "arn:aws:s3:::b"} },
	} {
		doc := editStatements(t, renderedGuardrail(t), func(s map[string]any) {
			if s["Effect"] == "Deny" {
				edit(s)
			}
		})
		r := CheckGuardrailDocs([]string{doc}, req)
		if r.State != GuardrailMissing || len(r.Missing) == 0 {
			t.Errorf("%s: got %+v, want missing", name, r)
		}
	}
}

func TestGuardrailCoverageAllowIsNotADeny(t *testing.T) {
	doc := `{"Statement":{"Effect":"Allow","Action":"cloudtrail:StopLogging","Resource":"*"}}`
	if r := CheckGuardrailDocs([]string{doc}, []string{"cloudtrail:StopLogging"}); r.State != GuardrailMissing {
		t.Fatalf("got %+v", r)
	}
}

func TestCoversPatternEntry(t *testing.T) {
	deny := func(a ...string) DenySet {
		ds, err := DenyStatements([]string{mustDoc(t, "Deny", a)})
		if err != nil {
			t.Fatal(err)
		}
		return ds
	}
	const entry = "sts:AssumeRo*"
	for _, c := range []struct {
		deny []string
		want bool
	}{
		{[]string{"sts:AssumeRo*"}, true},
		{[]string{"sts:*"}, true},
		{[]string{"*"}, true},
		{[]string{"STS:ASSUMERO*"}, true},
		{[]string{"sts:AssumeRo?"}, false},
		{[]string{"sts:Assume?o*"}, false}, // a ? pattern is never trusted
		{[]string{"sts:AssumeRole"}, false},
		{[]string{"sts:AssumeRol*"}, false},
		{[]string{"sts:AssumeRoleWith*"}, false},
		{[]string{"sts:Get*Token"}, false},
		{[]string{"sts:AssumeRole", "sts:AssumeRoleWithSAML"}, false},
	} {
		if got := deny(c.deny...).Covers(entry); got != c.want {
			t.Errorf("deny %v covers %q = %v, want %v", c.deny, entry, got, c.want)
		}
	}
	// A middle wildcard entry.
	if !deny("s3:*").Covers("s3:*eAccessGrant*") || !deny("s3:*eAccessGrant*").Covers("s3:*eAccessGrant*") {
		t.Error("s3:*eAccessGrant* should be covered by s3:* and itself")
	}
	if deny("s3:Get*").Covers("s3:*eAccessGrant*") || deny("s3:*eAccessGrant").Covers("s3:*eAccessGrant*") {
		t.Error("narrower patterns must not cover s3:*eAccessGrant*")
	}
	// A literal entry is covered through Denies, wildcard patterns included.
	if !deny("iam:Create*").Covers("iam:CreateAccessKey") || deny("iam:Create*").Covers("iam:DeleteAccessKey") {
		t.Error("literal entry coverage")
	}
}

func mustDoc(t *testing.T, effect string, actions []string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"Statement": []any{map[string]any{"Effect": effect, "Action": actions, "Resource": "*"}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCoversNotAction(t *testing.T) {
	doc := `{"Statement":{"Effect":"Deny","NotAction":["s3:*"],"Resource":"*"}}`
	ds, err := DenyStatements([]string{doc})
	if err != nil {
		t.Fatal(err)
	}
	if !ds.Covers("sts:Get*Token") || !ds.Covers("cloudtrail:StopLogging") {
		t.Error("NotAction [s3:*] should cover entries in other services")
	}
	if ds.Covers("s3:Put*Acl") || ds.Covers("s3:GetObject") {
		t.Error("NotAction [s3:*] must not cover s3 entries")
	}
	for _, ex := range []string{`["*"]`, `["*:Get*"]`, `["st?:Get*"]`, `["sts*:Foo"]`, `["GetThing"]`, `[]`} {
		doc := `{"Statement":{"Effect":"Deny","NotAction":` + ex + `,"Resource":"*"}}`
		ds, err := DenyStatements([]string{doc})
		if err != nil {
			t.Fatal(err)
		}
		if ds.Covers("sts:Get*Token") {
			t.Errorf("NotAction %s must not cover sts:Get*Token", ex)
		}
	}
	// Conditional NotAction denies are not in the set at all.
	doc = `{"Statement":{"Effect":"Deny","NotAction":["s3:*"],"Resource":"*","Condition":{"Bool":{"x":"y"}}}}`
	ds, _ = DenyStatements([]string{doc})
	if ds.Covers("sts:Get*Token") || ds.Covers("sts:GetSessionToken") {
		t.Error("conditional NotAction deny must not cover")
	}
}

func TestDenyStatementsKeepsErrorsButIgnoresAllows(t *testing.T) {
	if _, err := DenyStatements([]string{powerUserShaped}); err != nil {
		t.Fatalf("Allow NotAction must be ignored: %v", err)
	}
	if _, err := UnconditionalDenies([]string{powerUserShaped}); err == nil {
		t.Fatal("UnconditionalDenies must still refuse an Allow NotAction")
	}
	for _, doc := range []string{
		`not json`,
		`{"Version":"2012-10-17"}`,
		`{"Statement":{"Effect":"Maybe","Action":"s3:*","Resource":"*"}}`,
		`{"Statement":{"Effect":"Deny","Action":"s3:*","NotAction":"sts:*","Resource":"*"}}`,
		`{"Statement":{"Action":"s3:*","Resource":"*"}}`,
	} {
		if _, err := DenyStatements([]string{doc}); err == nil {
			t.Errorf("DenyStatements(%q) = nil error", doc)
		}
	}
}

func TestGuardrailCoverageBadDoc(t *testing.T) {
	for _, docs := range [][]string{
		{"not json"},
		{renderedGuardrail(t), `{"Statement":{"Effect":"Maybe"}}`},
	} {
		r := CheckGuardrailDocs(docs, awsscope.GuardrailDenies())
		if r.State != GuardrailUnverified || r.Reason != ReasonError || len(r.Missing) != 0 {
			t.Errorf("got %+v, want unverified/error", r)
		}
	}
	if r := CheckGuardrailDocs([]string{renderedGuardrail(t)}, nil); r.State != GuardrailUnverified || r.Reason != ReasonError {
		t.Errorf("empty required: got %+v, want unverified/error", r)
	}
	if r := CheckGuardrailDocs(nil, awsscope.GuardrailDenies()); r.State != GuardrailMissing {
		t.Errorf("no documents: got %+v, want missing", r)
	}
}

func TestGuardrailNotChecked(t *testing.T) {
	r := GuardrailNotChecked()
	if r.State != GuardrailUnverified || r.Reason != ReasonNotChecked || !knownReasons[r.Reason] {
		t.Fatalf("got %+v", r)
	}
}
