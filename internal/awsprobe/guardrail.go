package awsprobe

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"
)

// GuardrailState is the outcome of checking that a write role carries the
// agent-role guardrail (#331) and its irreversible-delete class (#392). The
// check is semantic: it reads what the attached policies deny, not a version
// number. GuardrailAttached and GuardrailDeletesAllowed are the two current
// states (Current); a broker grant refuses on every other one, and only a
// current one with allow_iam off selects the slim session policy.
type GuardrailState string

const (
	GuardrailAttached       GuardrailState = "attached"        // every #331 deny and the whole class are denied
	GuardrailDeletesAllowed GuardrailState = "deletes_allowed" // #331 denies covered, class opted out with the marker
	GuardrailOutdated       GuardrailState = "outdated"        // #331 denies covered, class not covered, no marker
	GuardrailMissing        GuardrailState = "missing"         // a #331 deny is not covered
	GuardrailUnverified     GuardrailState = "unverified"      // the check could not read or answer
)

// Current reports whether the state is one a grant may proceed on: the
// guardrail is attached and up to date, with the class denied or opted out.
func (s GuardrailState) Current() bool {
	return s == GuardrailAttached || s == GuardrailDeletesAllowed
}

// GuardrailResult is the outcome of one guardrail check.
type GuardrailResult struct {
	State     GuardrailState `json:"state"`
	Missing   []string       `json:"missing,omitempty"`  // uncovered entries, in list order (required for missing, class for outdated)
	Reason    Reason         `json:"reason,omitempty"`   // unverified only; the base probe's enum
	Boundary  bool           `json:"boundary,omitempty"` // a non-attached state that came from the workload boundary
	CheckedAt time.Time      `json:"checked_at,omitzero"`
}

// GuardrailNotChecked is the result before any check has run.
func GuardrailNotChecked() GuardrailResult {
	return GuardrailResult{State: GuardrailUnverified, Reason: ReasonNotChecked}
}

// GuardrailSpec is what the check looks for. Required is the #331 deny list
// (awsscope.GuardrailDenies()), Class the irreversible-delete class
// (awsscope.IrreversibleDenies()), OptOutSid the Sid of the marker statement
// the opted-out templates carry (awsscope.DeletesAllowedSid).
type GuardrailSpec struct {
	Required, Class []string
	OptOutSid       string
}

// CheckGuardrailDocs reports what the write role's policy documents deny. The
// first rule that matches decides:
//
//  1. Required or Class is empty, or a document will not parse: unverified,
//     ReasonError (nothing to verify, or nothing could be read).
//  2. A Required entry is not covered by an unconditional Resource "*" Deny:
//     missing, Missing naming the uncovered entries in list order. The opt-out
//     marker does not excuse a #331 deny.
//  3. Every Class entry is covered: attached. A marker alongside is ignored.
//  4. The marker Sid is on a Deny statement: deletes_allowed.
//  5. Otherwise outdated, Missing naming the uncovered Class entries.
//
// It is pure: CheckedAt stays zero. When unsure an entry is not covered.
func CheckGuardrailDocs(docs []string, spec GuardrailSpec) GuardrailResult {
	if len(spec.Required) == 0 || len(spec.Class) == 0 {
		return GuardrailResult{State: GuardrailUnverified, Reason: ReasonError}
	}
	ds, err := DenyStatements(docs)
	if err != nil {
		return GuardrailResult{State: GuardrailUnverified, Reason: ReasonError}
	}
	if missing := uncovered(ds, spec.Required); len(missing) > 0 {
		return GuardrailResult{State: GuardrailMissing, Missing: missing}
	}
	return classResult(ds, spec)
}

// CheckBoundaryDoc applies the class rule (rules 1, 3, 4 and 5 of
// CheckGuardrailDocs) to the one document of the workload boundary. Boundary is
// true on every result that is not attached.
func CheckBoundaryDoc(doc string, spec GuardrailSpec) GuardrailResult {
	res := GuardrailResult{State: GuardrailUnverified, Reason: ReasonError}
	if len(spec.Class) > 0 {
		if ds, err := DenyStatements([]string{doc}); err == nil {
			res = classResult(ds, spec)
		}
	}
	res.Boundary = res.State != GuardrailAttached
	return res
}

// classResult is rules 3 to 5: the class against one DenySet.
func classResult(ds DenySet, spec GuardrailSpec) GuardrailResult {
	missing := uncovered(ds, spec.Class)
	switch {
	case len(missing) == 0:
		return GuardrailResult{State: GuardrailAttached}
	case ds.HasSid(spec.OptOutSid):
		return GuardrailResult{State: GuardrailDeletesAllowed}
	}
	return GuardrailResult{State: GuardrailOutdated, Missing: missing}
}

// uncovered is the entries ds does not provably deny, in list order.
func uncovered(ds DenySet, entries []string) []string {
	var out []string
	for _, e := range entries {
		if !ds.Covers(e) {
			out = append(out, e)
		}
	}
	return out
}

// CombineBoundary folds the workload boundary's result into the write role's.
// A write role that is not current stands as it is. Otherwise an unverified or
// outdated boundary stands (Boundary true), any other boundary state that is
// not current (missing, or one this code does not know) is unverified with
// ReasonError, either side opted out gives deletes_allowed, and the rest is
// attached. It fails closed: only a current boundary lets the write result stand.
func CombineBoundary(write, boundary GuardrailResult) GuardrailResult {
	switch {
	case !write.State.Current():
		return write
	case boundary.State == GuardrailUnverified || boundary.State == GuardrailOutdated:
		boundary.Boundary = true
		return boundary
	case !boundary.State.Current():
		return GuardrailResult{State: GuardrailUnverified, Reason: ReasonError, Boundary: true}
	case write.State == GuardrailDeletesAllowed:
		return write
	case boundary.State == GuardrailDeletesAllowed:
		return boundary
	}
	return write
}

var boundaryARNRe = regexp.MustCompile(`^arn:(aws|aws-cn|aws-us-gov):iam::\d{12}:policy/.+$`)

// BoundaryRequiredARN is the workload boundary the guardrail makes a created
// role carry: the one value a Deny of iam:CreateRole compares
// iam:PermissionsBoundary against with StringNotEquals (the guardrail's
// CuliBoxBoundaryRequired statement). Every statement of every document is
// read. It returns false when no statement matches, the matches name more than
// one value or a list of values, a document will not parse, or the value is not
// a managed policy ARN.
func BoundaryRequiredARN(docs []string) (string, bool) {
	found := map[string]bool{}
	for _, d := range docs {
		stmts, err := parseDoc(d)
		if err != nil {
			return "", false
		}
		for _, s := range stmts {
			if s.effect != "Deny" || !slices.ContainsFunc(s.action, func(a string) bool { return strings.EqualFold(a, "iam:CreateRole") }) {
				continue
			}
			vals, named := boundaryValues(s.condition)
			if !named {
				continue
			}
			if len(vals) != 1 {
				return "", false
			}
			found[vals[0]] = true
		}
	}
	if len(found) != 1 {
		return "", false
	}
	for arn := range found {
		if boundaryARNRe.MatchString(arn) {
			return arn, true
		}
	}
	return "", false
}

// boundaryValues reads the iam:PermissionsBoundary values of a condition's
// StringNotEquals block; found is false when the condition has no such key. A
// condition that names the key but cannot be read is found with no values, so
// the caller refuses it rather than skipping it.
func boundaryValues(cond json.RawMessage) (vals []string, found bool) {
	if cond == nil {
		return nil, false
	}
	top, err := lowerObject(cond)
	if err != nil {
		return nil, true
	}
	raw, has := top["stringnotequals"]
	if !has {
		return nil, false
	}
	block, err := lowerObject(raw)
	if err != nil {
		return nil, true
	}
	vals, present, err := stringOrList(block, "iam:permissionsboundary")
	if err != nil {
		return nil, true
	}
	return vals, present
}
