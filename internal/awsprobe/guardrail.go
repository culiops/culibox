package awsprobe

import "time"

// GuardrailState is the outcome of checking that a write role carries the
// agent-role guardrail. Only GuardrailAttached selects the slim session
// policy; the check never refuses a grant.
type GuardrailState string

const (
	GuardrailAttached   GuardrailState = "attached"
	GuardrailMissing    GuardrailState = "missing"
	GuardrailUnverified GuardrailState = "unverified"
)

// GuardrailResult is the outcome of one guardrail check.
type GuardrailResult struct {
	State     GuardrailState `json:"state"`
	Missing   []string       `json:"missing,omitempty"` // uncovered required entries, in list order
	Reason    Reason         `json:"reason,omitempty"`  // unverified only; the base probe's enum
	CheckedAt time.Time      `json:"checked_at,omitzero"`
}

// GuardrailNotChecked is the result before any check has run.
func GuardrailNotChecked() GuardrailResult {
	return GuardrailResult{State: GuardrailUnverified, Reason: ReasonNotChecked}
}

// CheckGuardrailDocs reports whether the write role's policy documents carry
// an unconditional Resource "*" Deny covering every entry of required
// (callers pass awsscope.GuardrailDenies()). It is pure: CheckedAt stays zero.
// A document that cannot be read, or an empty required list (nothing to
// verify), is unverified with ReasonError. When unsure an entry is not
// covered, so it is missing.
func CheckGuardrailDocs(docs, required []string) GuardrailResult {
	if len(required) == 0 {
		return GuardrailResult{State: GuardrailUnverified, Reason: ReasonError}
	}
	ds, err := DenyStatements(docs)
	if err != nil {
		return GuardrailResult{State: GuardrailUnverified, Reason: ReasonError}
	}
	var missing []string
	for _, e := range required {
		if !ds.Covers(e) {
			missing = append(missing, e)
		}
	}
	if len(missing) > 0 {
		return GuardrailResult{State: GuardrailMissing, Missing: missing}
	}
	return GuardrailResult{State: GuardrailAttached}
}
