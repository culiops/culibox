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

// oldSpec is the #331 check over required with a one-entry class: the first
// required entry, which every document these tests call attached denies.
func oldSpec(required []string) GuardrailSpec {
	if len(required) == 0 {
		return GuardrailSpec{Class: []string{"rds:DeleteDBInstance"}}
	}
	return GuardrailSpec{Required: required, Class: required[:1]}
}

// spec is the real check: the #331 denies, the class and the marker Sid.
func spec() GuardrailSpec {
	return GuardrailSpec{Required: awsscope.GuardrailDenies(), Class: awsscope.IrreversibleDenies(), OptOutSid: awsscope.DeletesAllowedSid}
}

const roleDir = "../../docs/aws/agent-role"

func curDoc(t *testing.T) string { t.Helper(); return renderAgentRole(t, roleDir, "guardrail", false) }
func optDoc(t *testing.T) string { t.Helper(); return renderAgentRole(t, roleDir, "guardrail", true) }
func oldDoc(t *testing.T) string {
	t.Helper()
	return renderAgentRole(t, "testdata/agent-role-pre392", "guardrail", false)
}

// markerDoc holds only the opt-out marker statement.
func markerDoc() string {
	return `{"Statement":[{"Sid":"` + awsscope.DeletesAllowedSid + `","Effect":"Deny","Action":"iam:DeletePolicy","Resource":"arn:aws:iam::123456789012:policy/agentbox-write-guardrail"}]}`
}

func TestGuardrailCoverageAttached(t *testing.T) {
	r := CheckGuardrailDocs([]string{renderedGuardrail(t)}, oldSpec(awsscope.GuardrailDenies()))
	if r.State != GuardrailAttached || len(r.Missing) != 0 || r.Reason != "" || !r.CheckedAt.IsZero() {
		t.Fatalf("got %+v, want attached", r)
	}
}

func TestGuardrailCoverageMissingNamesEntry(t *testing.T) {
	doc := withoutAction(t, renderedGuardrail(t), "cloudtrail:StopLogging")
	r := CheckGuardrailDocs([]string{doc}, oldSpec(awsscope.GuardrailDenies()))
	if r.State != GuardrailMissing || !slices.Equal(r.Missing, []string{"cloudtrail:StopLogging"}) {
		t.Fatalf("got %+v, want missing [cloudtrail:StopLogging]", r)
	}
	// A pattern entry is named too, and in list order.
	doc = withoutAction(t, withoutAction(t, renderedGuardrail(t), "sts:AssumeRo*"), "s3:*eAccessGrant*")
	r = CheckGuardrailDocs([]string{doc}, oldSpec(awsscope.GuardrailDenies()))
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
	if r := CheckGuardrailDocs(docs, oldSpec(req)); r.State != GuardrailAttached {
		t.Fatalf("got %+v", r)
	}
	if r := CheckGuardrailDocs(docs[:1], oldSpec(req)); r.State != GuardrailMissing || !slices.Equal(r.Missing, req[1:]) {
		t.Fatalf("got %+v", r)
	}
}

func TestGuardrailCoverageIgnoresNotActionAllow(t *testing.T) {
	docs := []string{powerUserShaped, renderedGuardrail(t)}
	if r := CheckGuardrailDocs(docs, oldSpec(awsscope.GuardrailDenies())); r.State != GuardrailAttached {
		t.Fatalf("got %+v, want attached", r)
	}
	// The Allow alone proves nothing.
	if r := CheckGuardrailDocs(docs[:1], oldSpec(awsscope.GuardrailDenies())); r.State != GuardrailMissing {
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
		r := CheckGuardrailDocs([]string{doc}, oldSpec(req))
		if r.State != GuardrailMissing || len(r.Missing) == 0 {
			t.Errorf("%s: got %+v, want missing", name, r)
		}
	}
}

func TestGuardrailCoverageAllowIsNotADeny(t *testing.T) {
	doc := `{"Statement":{"Effect":"Allow","Action":"cloudtrail:StopLogging","Resource":"*"}}`
	if r := CheckGuardrailDocs([]string{doc}, oldSpec([]string{"cloudtrail:StopLogging"})); r.State != GuardrailMissing {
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
		r := CheckGuardrailDocs(docs, oldSpec(awsscope.GuardrailDenies()))
		if r.State != GuardrailUnverified || r.Reason != ReasonError || len(r.Missing) != 0 {
			t.Errorf("got %+v, want unverified/error", r)
		}
	}
	if r := CheckGuardrailDocs([]string{renderedGuardrail(t)}, oldSpec(nil)); r.State != GuardrailUnverified || r.Reason != ReasonError {
		t.Errorf("empty required: got %+v, want unverified/error", r)
	}
	if r := CheckGuardrailDocs([]string{renderedGuardrail(t)}, GuardrailSpec{Required: awsscope.GuardrailDenies()}); r.State != GuardrailUnverified || r.Reason != ReasonError {
		t.Errorf("empty class: got %+v, want unverified/error", r)
	}
	if r := CheckGuardrailDocs(nil, oldSpec(awsscope.GuardrailDenies())); r.State != GuardrailMissing {
		t.Errorf("no documents: got %+v, want missing", r)
	}
}

func TestGuardrailNotChecked(t *testing.T) {
	r := GuardrailNotChecked()
	if r.State != GuardrailUnverified || r.Reason != ReasonNotChecked || !knownReasons[r.Reason] {
		t.Fatalf("got %+v", r)
	}
}

func TestGuardrailStateCurrent(t *testing.T) {
	if r := CheckGuardrailDocs([]string{curDoc(t)}, spec()); r.State != GuardrailAttached || r.Missing != nil || r.Reason != "" || r.Boundary {
		t.Fatalf("got %+v, want attached", r)
	}
}

func TestGuardrailStateOptedOut(t *testing.T) {
	if r := CheckGuardrailDocs([]string{optDoc(t)}, spec()); r.State != GuardrailDeletesAllowed || r.Missing != nil {
		t.Fatalf("got %+v, want deletes_allowed", r)
	}
}

func TestGuardrailStatePre392IsOutdated(t *testing.T) {
	r := CheckGuardrailDocs([]string{oldDoc(t)}, spec())
	if r.State != GuardrailOutdated || !slices.Equal(r.Missing, awsscope.IrreversibleDenies()) {
		t.Fatalf("got %+v, want outdated naming the whole class", r)
	}
}

// A write role set up before the denies for apps without a sign-in existed
// keeps its windows: the check does not ask for them.
func TestGuardrailWithoutTheAppTrustDeniesIsCurrent(t *testing.T) {
	for doc, want := range map[string]GuardrailState{curDoc(t): GuardrailAttached, optDoc(t): GuardrailDeletesAllowed} {
		dropped := 0
		old := editStatements(t, doc, func(s map[string]any) {
			if s["Sid"] == "CuliBoxAppTrustKept" || s["Sid"] == "CuliBoxAppRolesKept" {
				s["Action"] = []any{"s3:GetObject"}
				dropped++
			}
		})
		if dropped != 2 {
			t.Fatalf("the guardrail holds %d of the two statements", dropped)
		}
		if res := CheckGuardrailDocs([]string{old}, spec()); res.State != want {
			t.Errorf("without them: %+v, want %s", res, want)
		}
	}
}

func TestGuardrailStateClassAndMarkerIsCurrent(t *testing.T) {
	// A marker next to a fully denied class is ignored: the denies win.
	r := CheckGuardrailDocs([]string{curDoc(t), markerDoc()}, spec())
	if r.State != GuardrailAttached {
		t.Fatalf("got %+v, want attached", r)
	}
}

func TestGuardrailStatePartialClassWithMarkerIsDeletesAllowed(t *testing.T) {
	doc := withoutAction(t, curDoc(t), "ec2:DeleteVolume")
	r := CheckGuardrailDocs([]string{doc, markerDoc()}, spec())
	if r.State != GuardrailDeletesAllowed || r.Missing != nil {
		t.Fatalf("got %+v, want deletes_allowed", r)
	}
}

func TestGuardrailStatePartialClassNoMarkerIsOutdated(t *testing.T) {
	doc := withoutAction(t, curDoc(t), "ec2:DeleteVolume")
	r := CheckGuardrailDocs([]string{doc}, spec())
	if r.State != GuardrailOutdated || !slices.Equal(r.Missing, []string{"ec2:DeleteVolume"}) {
		t.Fatalf("got %+v, want outdated [ec2:DeleteVolume]", r)
	}
}

func TestGuardrailStateMissingWinsOverMarker(t *testing.T) {
	doc := withoutAction(t, optDoc(t), "sts:AssumeRo*")
	r := CheckGuardrailDocs([]string{doc}, spec())
	if r.State != GuardrailMissing || !slices.Equal(r.Missing, []string{"sts:AssumeRo*"}) {
		t.Fatalf("got %+v, want missing [sts:AssumeRo*]", r)
	}
}

func TestGuardrailClassSplitAcrossPolicies(t *testing.T) {
	// The class may be denied by a policy of the company's own, whatever its Sid.
	company, err := json.Marshal(map[string]any{"Statement": []any{map[string]any{
		"Sid": "CompanyNoDeletes", "Effect": "Deny", "Resource": "*", "Action": awsscope.IrreversibleDenies()}}})
	if err != nil {
		t.Fatal(err)
	}
	r := CheckGuardrailDocs([]string{oldDoc(t), string(company)}, spec())
	if r.State != GuardrailAttached {
		t.Fatalf("got %+v, want attached", r)
	}
}

func TestGuardrailMarkerOnAnAllowDoesNotCount(t *testing.T) {
	doc := withoutAction(t, curDoc(t), "ec2:DeleteVolume")
	allow := `{"Statement":[{"Sid":"` + awsscope.DeletesAllowedSid + `","Effect":"Allow","Action":"iam:DeletePolicy","Resource":"*"}]}`
	if r := CheckGuardrailDocs([]string{doc, allow}, spec()); r.State != GuardrailOutdated {
		t.Fatalf("got %+v, want outdated", r)
	}
	// Sids are case-sensitive.
	lower := strings.Replace(markerDoc(), awsscope.DeletesAllowedSid, strings.ToLower(awsscope.DeletesAllowedSid), 1)
	if r := CheckGuardrailDocs([]string{doc, lower}, spec()); r.State != GuardrailOutdated {
		t.Fatalf("lower-case Sid: got %+v, want outdated", r)
	}
}

func TestCheckBoundaryDoc(t *testing.T) {
	cur := renderAgentRole(t, roleDir, "boundary", false)
	opt := renderAgentRole(t, roleDir, "boundary", true)
	old := renderAgentRole(t, "testdata/agent-role-pre392", "boundary", false)
	if r := CheckBoundaryDoc(cur, spec()); r.State != GuardrailAttached || r.Boundary {
		t.Errorf("current: got %+v, want attached", r)
	}
	if r := CheckBoundaryDoc(opt, spec()); r.State != GuardrailDeletesAllowed || !r.Boundary {
		t.Errorf("opted out: got %+v, want deletes_allowed from the boundary", r)
	}
	if r := CheckBoundaryDoc(old, spec()); r.State != GuardrailOutdated || !r.Boundary {
		t.Errorf("pre-392: got %+v, want outdated from the boundary", r)
	}
	if r := CheckBoundaryDoc("not json", spec()); r.State != GuardrailUnverified || r.Reason != ReasonError || !r.Boundary {
		t.Errorf("bad doc: got %+v, want unverified/error from the boundary", r)
	}
	if r := CheckBoundaryDoc(cur, GuardrailSpec{}); r.State != GuardrailUnverified {
		t.Errorf("empty class: got %+v, want unverified", r)
	}
}

func TestCombineBoundary(t *testing.T) {
	att := GuardrailResult{State: GuardrailAttached}
	del := GuardrailResult{State: GuardrailDeletesAllowed}
	miss := GuardrailResult{State: GuardrailMissing, Missing: []string{"sts:AssumeRo*"}}
	out := GuardrailResult{State: GuardrailOutdated, Missing: []string{"ec2:DeleteVolume"}, Boundary: true}
	unv := GuardrailResult{State: GuardrailUnverified, Reason: ReasonTimeout, Boundary: true}
	for name, c := range map[string]struct{ write, boundary, want GuardrailResult }{
		"write missing stands":              {miss, att, miss},
		"write outdated stands":             {GuardrailResult{State: GuardrailOutdated}, out, GuardrailResult{State: GuardrailOutdated}},
		"boundary outdated":                 {att, out, out},
		"boundary unverified":               {att, unv, unv},
		"boundary outdated, opt-out":        {del, out, out},
		"boundary opted out":                {att, GuardrailResult{State: GuardrailDeletesAllowed, Boundary: true}, GuardrailResult{State: GuardrailDeletesAllowed, Boundary: true}},
		"write opted out":                   {del, att, del},
		"both current":                      {att, att, att},
		"boundary missing":                  {att, miss, GuardrailResult{State: GuardrailUnverified, Reason: ReasonError, Boundary: true}},
		"boundary state empty":              {att, GuardrailResult{}, GuardrailResult{State: GuardrailUnverified, Reason: ReasonError, Boundary: true}},
		"write opted out, boundary missing": {del, miss, GuardrailResult{State: GuardrailUnverified, Reason: ReasonError, Boundary: true}},
	} {
		got := CombineBoundary(c.write, c.boundary)
		if got.State != c.want.State || got.Boundary != c.want.Boundary || got.Reason != c.want.Reason || !slices.Equal(got.Missing, c.want.Missing) {
			t.Errorf("%s: got %+v, want %+v", name, got, c.want)
		}
	}
	// An unverified boundary is flagged even when the caller did not flag it.
	if got := CombineBoundary(att, GuardrailResult{State: GuardrailUnverified, Reason: ReasonTimeout}); !got.Boundary {
		t.Errorf("unflagged unverified boundary: got %+v, want Boundary", got)
	}
}

func TestBoundaryRequiredARN(t *testing.T) {
	const want = "arn:aws:iam::123456789012:policy/agentbox-workload-boundary"
	if arn, ok := BoundaryRequiredARN([]string{curDoc(t)}); !ok || arn != want {
		t.Errorf("current guardrail: got %q, %v", arn, ok)
	}
	if arn, ok := BoundaryRequiredARN([]string{optDoc(t)}); !ok || arn != want {
		t.Errorf("opted-out guardrail: got %q, %v", arn, ok)
	}
	cn := strings.NewReplacer("arn:aws:", "arn:aws-cn:").Replace(curDoc(t))
	if arn, ok := BoundaryRequiredARN([]string{cn}); !ok || arn != "arn:aws-cn:iam::123456789012:policy/agentbox-workload-boundary" {
		t.Errorf("aws-cn: got %q, %v", arn, ok)
	}
	stmt := func(arns ...any) string {
		var v any = arns
		if len(arns) == 1 {
			v = arns[0]
		}
		b, _ := json.Marshal(map[string]any{"Statement": []any{map[string]any{"Effect": "Deny", "Action": []string{"iam:CreateRole"},
			"Resource": "*", "Condition": map[string]any{"StringNotEquals": map[string]any{"iam:PermissionsBoundary": v}}}}})
		return string(b)
	}
	for name, docs := range map[string][]string{
		"no statement":              {markerDoc()},
		"no documents":              nil,
		"two different documents":   {stmt(want), stmt("arn:aws:iam::123456789012:policy/other")},
		"not a policy ARN":          {stmt("arn:aws:iam::123456789012:role/x")},
		"a list of two":             {stmt(want, "arn:aws:iam::123456789012:policy/other")},
		"a list of two, same value": {stmt(want, want)},
		"not a string":              {strings.Replace(stmt(want), `"`+want+`"`, "7", 1)},
		"bad document":              {"not json", curDoc(t)},
		"bad partition":             {stmt("arn:azure:iam::123456789012:policy/x")},
	} {
		if arn, ok := BoundaryRequiredARN(docs); ok || arn != "" {
			t.Errorf("%s: got %q, %v, want none", name, arn, ok)
		}
	}
	// The same value twice, in two statements, is one value.
	if arn, ok := BoundaryRequiredARN([]string{stmt(want), stmt(want)}); !ok || arn != want {
		t.Errorf("same value twice: got %q, %v", arn, ok)
	}
	// An Allow is not the requirement.
	allow := strings.Replace(stmt(want), `"Deny"`, `"Allow"`, 1)
	if arn, ok := BoundaryRequiredARN([]string{allow}); ok {
		t.Errorf("an Allow: got %q, want none", arn)
	}
	// Key names and the condition key are matched ignoring case.
	odd := `{"statement":{"effect":"Deny","action":"IAM:createrole","resource":"*","condition":{"stringnotequals":{"IAM:PERMISSIONSBOUNDARY":"` + want + `"}}}}`
	if arn, ok := BoundaryRequiredARN([]string{odd}); !ok || arn != want {
		t.Errorf("odd case: got %q, %v", arn, ok)
	}
}

func TestGuardrailStateCurrentHelper(t *testing.T) {
	for st, want := range map[GuardrailState]bool{
		GuardrailAttached: true, GuardrailDeletesAllowed: true,
		GuardrailOutdated: false, GuardrailMissing: false, GuardrailUnverified: false, "": false,
	} {
		if got := st.Current(); got != want {
			t.Errorf("%q.Current() = %v, want %v", st, got, want)
		}
	}
}

func TestDenySetHasSid(t *testing.T) {
	ds, err := DenyStatements([]string{markerDoc(), `{"Statement":{"Sid":"Cond","Effect":"Deny","Action":"s3:*","Resource":"*","Condition":{"Bool":{"x":"y"}}}}`,
		`{"Statement":{"Sid":"AllowOnly","Effect":"Allow","Action":"s3:*","Resource":"*"}}`})
	if err != nil {
		t.Fatal(err)
	}
	if !ds.HasSid(awsscope.DeletesAllowedSid) || !ds.HasSid("Cond") {
		t.Error("a resource-scoped or conditional Deny's Sid must be collected")
	}
	if ds.HasSid("AllowOnly") || ds.HasSid("") || ds.HasSid("cond") {
		t.Error("an Allow's Sid, an empty Sid and a differently cased Sid must not match")
	}
}
