package awsprobe

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
)

func TestMatchResource(t *testing.T) {
	anyR := string(anyPart)
	for _, c := range []struct {
		p, arn string
		want   bool
	}{
		{"*", "arn:aws:apigateway:us-east-1::/apikeys", true},
		{"arn:aws:apigateway:*::/apikeys*", "arn:aws:apigateway:us-east-1::/apikeys", true},
		{"arn:aws:apigateway:*::/apikeys*", "arn:aws:apigateway:us-east-1::/apikeys/abc", true},
		{"arn:aws:*", "arn:aws:apigateway:us-east-1::/usageplans/u/keys/k", true}, // * crosses ":" and "/"
		{"arn:aws:apigateway:us-east-?::/apikeys", "arn:aws:apigateway:us-east-1::/apikeys", true},
		{"a?c", "ac", false},
		{"abc", "abcd", false},
		{"abc*", "ab", false},
		{"arn:aws:apigateway:*::/APIKEYS*", "arn:aws:apigateway:us-east-1::/apikeys", false}, // case-sensitive
		{"ARN:AWS:apigateway:*::/apikeys", "arn:aws:apigateway:us-east-1::/apikeys", false},
		// A variable part matches only inside a "*": a literal or a "?" never
		// stands for every value.
		{"arn:aws:apigateway:*::/apikeys", "arn:aws:apigateway:" + anyR + "::/apikeys", true},
		{"arn:aws:apigateway:us-east-1::/apikeys", "arn:aws:apigateway:" + anyR + "::/apikeys", false},
		{"arn:aws:apigateway:?::/apikeys", "arn:aws:apigateway:" + anyR + "::/apikeys", false},
		{"arn:aws:apigateway:*::/apikeys/k*", "arn:aws:apigateway:" + anyR + "::/apikeys/" + anyR, false},
		{"arn:aws:apigateway:*::/usageplans/*/keys*", "arn:aws:apigateway:" + anyR + "::/usageplans/" + anyR + "/keys/" + anyR, true},
	} {
		if got := matchResource(c.p, c.arn); got != c.want {
			t.Errorf("matchResource(%q, %q) = %v, want %v", c.p, strings.ReplaceAll(c.arn, anyR, "<any>"), got, c.want)
		}
	}
}

// scopedDoc is one Deny statement: Action actions on Resource resources, plus
// any extra keys.
func scopedDoc(actions any, resources any, extra map[string]any) string {
	s := map[string]any{"Effect": "Deny", "Action": actions, "Resource": resources}
	for k, v := range extra {
		s[k] = v
	}
	b, _ := json.Marshal(map[string]any{"Statement": s})
	return string(b)
}

const (
	apikeysAll    = "arn:aws:apigateway:*::/apikeys*"
	planKeysAll   = "arn:aws:apigateway:*::/usageplans/*/keys*"
	apigatewayGET = "apigateway:GET"
)

func TestDeniesResourcesAPIGateway(t *testing.T) {
	row := SecretResources["apigateway:get"]
	both := []string{apikeysAll, planKeysAll}
	for _, c := range []struct {
		name      string
		partition string
		docs      []string
		want      bool
	}{
		{"both patterns, one statement", "aws", []string{scopedDoc(apigatewayGET, both, nil)}, true},
		{"one statement each", "aws", []string{scopedDoc(apigatewayGET, apikeysAll, nil), scopedDoc([]string{apigatewayGET}, planKeysAll, nil)}, true},
		{"full Resource * deny", "aws", []string{scopedDoc(apigatewayGET, "*", nil)}, true},
		{"action apigateway:G*", "aws", []string{scopedDoc("apigateway:G*", both, nil)}, true},
		{"action apigateway:*", "aws", []string{scopedDoc("apigateway:*", both, nil)}, true},
		{"action *", "aws", []string{scopedDoc("*", both, nil)}, true},
		{"action case ignored", "aws", []string{scopedDoc("APIGateway:get", both, nil)}, true},
		{"any partition pattern", "aws-cn", []string{scopedDoc(apigatewayGET, []string{"arn:*:apigateway:*::/apikeys*", "arn:*:apigateway:*::/usageplans/*/keys*"}, nil)}, true},
		{"own partition", "aws-cn", []string{scopedDoc(apigatewayGET, []string{"arn:aws-cn:apigateway:*::/apikeys*", "arn:aws-cn:apigateway:*::/usageplans/*/keys*"}, nil)}, true},
		{"mixed: one path broad, the other spelled out", "aws", []string{scopedDoc(apigatewayGET,
			[]string{apikeysAll, "arn:aws:apigateway:*::/usageplans/*/keys", "arn:aws:apigateway:*::/usageplans/*/keys/*"}, nil)}, true},
		{"mixed: GetUsagePlanKeys not covered", "aws", []string{scopedDoc(apigatewayGET,
			[]string{apikeysAll, "arn:aws:apigateway:*::/usageplans/*/keys/*"}, nil)}, false},

		{"no deny", "aws", nil, false},
		{"/apikeys/* misses the list call", "aws", []string{scopedDoc(apigatewayGET, []string{"arn:aws:apigateway:*::/apikeys/*", planKeysAll}, nil)}, false},
		{"only the api key paths", "aws", []string{scopedDoc(apigatewayGET, apikeysAll, nil)}, false},
		{"one region", "aws", []string{scopedDoc(apigatewayGET, []string{"arn:aws:apigateway:us-east-1::/apikeys*", "arn:aws:apigateway:us-east-1::/usageplans/*/keys*"}, nil)}, false},
		{"region by ?", "aws", []string{scopedDoc(apigatewayGET, []string{"arn:aws:apigateway:?????????::/apikeys*", "arn:aws:apigateway:?????????::/usageplans/*/keys*"}, nil)}, false},
		{"one key id named", "aws", []string{scopedDoc(apigatewayGET, []string{"arn:aws:apigateway:*::/apikeys", "arn:aws:apigateway:*::/apikeys/" + probeID, planKeysAll}, nil)}, false},
		{"conditional", "aws", []string{scopedDoc(apigatewayGET, both, map[string]any{"Condition": map[string]any{"Bool": map[string]any{"aws:SecureTransport": "true"}}})}, false},
		{"empty Condition", "aws", []string{scopedDoc(apigatewayGET, both, map[string]any{"Condition": map[string]any{}})}, false},
		{"NotResource", "aws", []string{`{"Statement":{"Effect":"Deny","Action":"apigateway:GET","NotResource":"arn:aws:apigateway:*::/restapis*"}}`}, false},
		{"NotAction", "aws", []string{`{"Statement":{"Effect":"Deny","NotAction":"s3:*","Resource":["` + apikeysAll + `","` + planKeysAll + `"]}}`}, false},
		{"action does not cover GET", "aws", []string{scopedDoc([]string{"apigateway:POST", "apigateway:DELETE"}, both, nil)}, false},
		{"Allow, not Deny", "aws", []string{`{"Statement":{"Effect":"Allow","Action":"apigateway:GET","Resource":["` + apikeysAll + `","` + planKeysAll + `"]}}`}, false},
		{"partition mismatch", "aws-cn", []string{scopedDoc(apigatewayGET, both, nil)}, false},
		{"case-sensitive path", "aws", []string{scopedDoc(apigatewayGET, []string{"arn:aws:apigateway:*::/ApiKeys*", "arn:aws:apigateway:*::/UsagePlans/*/keys*"}, nil)}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			ds, err := UnconditionalDenies(c.docs)
			if err != nil {
				t.Fatal(err)
			}
			if got := ds.DeniesResources(apigatewayGET, c.partition, row.ARNs); got != c.want {
				t.Errorf("DeniesResources = %v, want %v", got, c.want)
			}
		})
	}
}

// TestSecretResourcesRowsWellFormed: every row is a SecretReturning action,
// has a source, and its suggested Deny passes its own static proof in every
// partition.
func TestSecretResourcesRowsWellFormed(t *testing.T) {
	if len(SecretResources) != 1 {
		t.Errorf("SecretResources has %d rows; a new row needs its own evidence and review", len(SecretResources))
	}
	for k, row := range SecretResources {
		if k != strings.ToLower(k) || SecretReturning[k] == "" || row.Source == "" || len(row.ARNs) == 0 || len(row.Deny) == 0 {
			t.Errorf("row %q malformed: %+v", k, row)
		}
		for _, p := range []string{"aws", "aws-cn", "aws-us-gov"} {
			var res []string
			for _, d := range row.Deny {
				res = append(res, strings.ReplaceAll(d, "${Partition}", p))
			}
			ds, err := UnconditionalDenies([]string{scopedDoc(k, res, nil)})
			if err != nil {
				t.Fatal(err)
			}
			if !ds.DeniesResources(k, p, row.ARNs) {
				t.Errorf("row %q: its suggested Deny %v does not pass in partition %s", k, res, p)
			}
		}
	}
	if r := SecretReturning["apigateway:get"]; !strings.Contains(r, "/apikeys?includeValues=true") || !strings.Contains(r, "UsagePlanKey.value") {
		t.Errorf("apigateway:get reason = %q, want both paths named", r)
	}
}

func TestProbeARNs(t *testing.T) {
	got := SecretResources["apigateway:get"].probes("aws-us-gov")
	want := []string{
		"arn:aws-us-gov:apigateway:" + probeRegion + "::/apikeys",
		"arn:aws-us-gov:apigateway:" + probeRegion + "::/apikeys/" + probeID,
		"arn:aws-us-gov:apigateway:" + probeRegion + "::/usageplans/" + probeID + "/keys",
		"arn:aws-us-gov:apigateway:" + probeRegion + "::/usageplans/" + probeID + "/keys/" + probeID,
	}
	if !slices.Equal(got, want) {
		t.Errorf("probes = %v\nwant %v", got, want)
	}
}

// scopedGate is ReadOnlyAccess + the anonymised guardrail + an unconditional
// Resource "*" Deny of everything the gate needs denied except apigateway:GET,
// with a simulation that denies all of that and allows apigateway:GET on
// resource "*" (what AWS answers when the only Deny is scoped). extra docs are
// added on top.
func scopedGate(t *testing.T, extra ...string) *fakeGate {
	f := newFakeGate(t, "ReadOnlyAccess.json", "guardrail.json")
	var rest []string
	for _, a := range guardrailExtended() {
		if !strings.EqualFold(a, apigatewayGET) {
			rest = append(rest, a)
		}
	}
	f.docs = append(f.docs, denyDoc(rest...))
	f.docs = append(f.docs, extra...)
	f.def = gateAllowed
	f.set(SimDecision{Decision: "explicitDeny"}, rest...)
	return f
}

func apigwVerdict(r GateResult) (Verdict, bool) {
	for _, v := range r.Refused {
		if strings.EqualFold(v.Pattern, apigatewayGET) {
			return v, true
		}
	}
	return Verdict{}, false
}

func TestGateAPIGatewayScopedDenyPasses(t *testing.T) {
	f := scopedGate(t, scopedDoc(apigatewayGET, []string{apikeysAll, planKeysAll}, nil))
	r := Gate(context.Background(), f, gateAcct, time.Now())
	if r.State != GateReadOnly {
		t.Fatalf("state %s reason %s refused %v", r.State, r.Reason, r.Refused)
	}
	if len(f.resCalls) != 1 {
		t.Fatalf("resource simulations = %d, want 1", len(f.resCalls))
	}
	c := f.resCalls[0]
	if c.role != gateARN || !strings.EqualFold(c.action, apigatewayGET) || !slices.Equal(c.resources, SecretResources["apigateway:get"].probes("aws")) {
		t.Errorf("resource simulation = %+v", c)
	}
}

func TestGateAPIGatewayScopedDenyProbeAllowedRefuses(t *testing.T) {
	probes := SecretResources["apigateway:get"].probes("aws")
	for _, c := range []struct {
		name  string
		setup func(f *fakeGate)
		arn   string
	}{
		{"allowed", func(f *fakeGate) { f.resDec[probes[2]] = gateAllowed }, probes[2]},
		{"implicitDeny", func(f *fakeGate) { f.resDec[probes[0]] = gateImplicit }, probes[0]},
		{"no result", func(f *fakeGate) { f.resOmit = map[string]bool{probes[3]: true} }, probes[3]},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := scopedGate(t, scopedDoc(apigatewayGET, []string{apikeysAll, planKeysAll}, nil))
			c.setup(f)
			r := Gate(context.Background(), f, gateAcct, time.Now())
			v, ok := apigwVerdict(r)
			if r.State != GateNotReadOnly || !ok || len(r.Refused) != 1 {
				t.Fatalf("state %s refused %v", r.State, r.Refused)
			}
			if !strings.Contains(v.Why, c.arn) {
				t.Errorf("Why = %q, want it to name %s", v.Why, c.arn)
			}
			for _, p := range probes {
				if p != c.arn && strings.Contains(v.Why, p+" ") {
					t.Errorf("Why names %s, which the simulation denied: %q", p, v.Why)
				}
			}
		})
	}
}

func TestGateAPIGatewayScopedSimulationErrorIsUnverified(t *testing.T) {
	f := scopedGate(t, scopedDoc(apigatewayGET, []string{apikeysAll, planKeysAll}, nil))
	f.resErr = apiErr("AccessDenied")
	r := Gate(context.Background(), f, gateAcct, time.Now())
	if r.State != GateUnverified || r.Reason != ReasonSimulateDenied || len(r.Refused) != 0 {
		t.Fatalf("state %s reason %s refused %v", r.State, r.Reason, r.Refused)
	}
	f = scopedGate(t, scopedDoc(apigatewayGET, []string{apikeysAll, planKeysAll}, nil))
	f.resErr = errors.New("boom")
	if r := Gate(context.Background(), f, gateAcct, time.Now()); r.State != GateUnverified || r.Reason != ReasonError {
		t.Fatalf("state %s reason %s", r.State, r.Reason)
	}
}

func TestGateAPIGatewayRefusalNamesAcceptedForms(t *testing.T) {
	for _, c := range []struct {
		name  string
		extra []string
	}{
		{"no deny", nil},
		{"one region only", []string{scopedDoc(apigatewayGET, []string{"arn:aws:apigateway:us-east-1::/apikeys*", "arn:aws:apigateway:us-east-1::/usageplans/*/keys*"}, nil)}},
		{"conditional", []string{scopedDoc(apigatewayGET, []string{apikeysAll, planKeysAll}, map[string]any{"Condition": map[string]any{"Bool": map[string]any{"aws:SecureTransport": "true"}}})}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := scopedGate(t, c.extra...)
			r := Gate(context.Background(), f, gateAcct, time.Now())
			v, ok := apigwVerdict(r)
			if r.State != GateNotReadOnly || !ok || len(r.Refused) != 1 {
				t.Fatalf("state %s refused %v", r.State, r.Refused)
			}
			for _, want := range []string{"deny apigateway:GET outright", "arn:aws:apigateway:*::/apikeys*", "arn:aws:apigateway:*::/usageplans/*/keys*"} {
				if !strings.Contains(v.Why, want) {
					t.Errorf("Why = %q, want %q in it", v.Why, want)
				}
			}
			if len(f.resCalls) != 0 {
				t.Errorf("resource simulation ran without a static proof: %+v", f.resCalls)
			}
		})
	}
}

// TestGateAPIGatewayFullDenyStillPasses: an unconditional Resource "*" Deny of
// apigateway:GET passes as before, with no resource simulation.
func TestGateAPIGatewayFullDenyStillPasses(t *testing.T) {
	f := scopedGate(t, denyDoc(apigatewayGET))
	r := Gate(context.Background(), f, gateAcct, time.Now())
	if r.State != GateReadOnly || len(f.resCalls) != 0 {
		t.Fatalf("state %s refused %v resource simulations %d", r.State, r.Refused, len(f.resCalls))
	}
}

func TestIAMGateSimulateResources(t *testing.T) {
	probes := SecretResources["apigateway:get"].probes("aws")
	f := newFakeGateIAM(t)
	f.sim = func(in *iam.SimulatePrincipalPolicyInput) (*iam.SimulatePrincipalPolicyOutput, error) {
		var rs []iamtypes.ResourceSpecificResult
		for i, a := range in.ResourceArns {
			d := iamtypes.PolicyEvaluationDecisionTypeExplicitDeny
			if i == 1 {
				d = iamtypes.PolicyEvaluationDecisionTypeAllowed
			}
			rs = append(rs, iamtypes.ResourceSpecificResult{EvalResourceName: aws.String(a), EvalResourceDecision: d})
		}
		// A second entry for a resource that disagrees with the first is not
		// a deny.
		rs = append(rs, iamtypes.ResourceSpecificResult{EvalResourceName: aws.String(in.ResourceArns[2]), EvalResourceDecision: iamtypes.PolicyEvaluationDecisionTypeAllowed})
		return &iam.SimulatePrincipalPolicyOutput{EvaluationResults: []iamtypes.EvaluationResult{{
			EvalActionName: aws.String(in.ActionNames[0]), EvalDecision: iamtypes.PolicyEvaluationDecisionTypeAllowed,
			EvalResourceName: aws.String("arn:${Partition}:apigateway:${Region}::${ApiGatewayResourcePath}"), ResourceSpecificResults: rs,
		}}}, nil
	}
	got, err := iamGate{iam: f}.SimulateResources(context.Background(), gateARN, apigatewayGET, probes)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.simCalls) != 1 {
		t.Fatalf("calls = %d", len(f.simCalls))
	}
	in := f.simCalls[0]
	if aws.ToString(in.PolicySourceArn) != gateARN || !slices.Equal(in.ActionNames, []string{apigatewayGET}) || !slices.Equal(in.ResourceArns, probes) {
		t.Errorf("input = %s %v %v", aws.ToString(in.PolicySourceArn), in.ActionNames, in.ResourceArns)
	}
	if got[probes[0]].Decision != "explicitDeny" || got[probes[3]].Decision != "explicitDeny" {
		t.Errorf("denied probes = %+v", got)
	}
	if got[probes[1]].Decision != "allowed" {
		t.Errorf("allowed probe = %+v", got[probes[1]])
	}
	if got[probes[2]].Decision == "explicitDeny" {
		t.Errorf("disagreeing results read as a deny: %+v", got[probes[2]])
	}
	if _, ok := got["arn:${Partition}:apigateway:${Region}::${ApiGatewayResourcePath}"]; ok {
		t.Error("the top-level EvalResourceName (a template) was read as a probe result")
	}

	f.sim = func(*iam.SimulatePrincipalPolicyInput) (*iam.SimulatePrincipalPolicyOutput, error) {
		return nil, apiErr("AccessDenied")
	}
	if _, err := (iamGate{iam: f}).SimulateResources(context.Background(), gateARN, apigatewayGET, probes); err == nil ||
		gateReason(context.Background(), err, ReasonSimulateDenied) != ReasonSimulateDenied {
		t.Errorf("AccessDenied lost: %v", err)
	}
}
