// Package runner runs an app's steps and judges each step's result. This file
// and success.go are provider-neutral: they know the failure classes and the
// strict success rule over a neutral AgentResult. Reading one provider's
// stream format lives in a provider-named file (result_claude.go), per the
// one-agent rule.
package runner

// Class names why a step or run ended the way it did. The value is persisted
// (steps.class, runs.class), so the strings never change once shipped.
type Class string

const (
	// ClassOK: the step met every part of the success rule.
	ClassOK Class = "ok"
	// ClassAuth: the agent account is not signed in or its token was refused, or
	// the host sign-in of an AWS connection a step needs has lapsed (E4).
	// Never retried; the card asks the person to sign in.
	ClassAuth Class = "auth"
	// ClassDeniedTool: the agent asked for a tool it may not use (a non-empty
	// permission_denials list), even if it then reported success. Never retried.
	ClassDeniedTool Class = "denied_tool"
	// ClassBudgetHit: the agent reached its own per-step spending cap, or a paid
	// API reached its request cap. Never retried.
	ClassBudgetHit Class = "budget_hit"
	// ClassQuota: the agent account's usage limit is used up. Never retried.
	ClassQuota Class = "quota"
	// ClassSchemaInvalid: the agent's structured output is missing or does not
	// match the step's output schema. Retried once (D9).
	ClassSchemaInvalid Class = "schema_invalid"
	// ClassMissingFile: a file the step declared was not in out/. Retried once for
	// an agent step (D9).
	ClassMissingFile Class = "missing_file"
	// ClassCrash: the step did not finish its job and none of the more specific
	// classes applies: non-zero exit, no result line, a broken stream, an
	// unreadable or oversized output.json, a state file too large.
	ClassCrash Class = "crash"
	// ClassTimeout: the step ran past its time limit and was stopped.
	ClassTimeout Class = "timeout"
	// ClassNeedUnmet: a need the person confirmed is not available right now
	// (sign-in lapsed, no token for unattended runs, no box layer). Set by the
	// runner before a step starts (C5), not by the success rule.
	ClassNeedUnmet Class = "need_unmet"
	// ClassCheckFailed: the checker step said the agent's answer is wrong after
	// its one retry (D9). Set by the retry logic (C5/D9), not by the success rule.
	ClassCheckFailed Class = "check_failed"
)

// AllClasses lists every class, for pins and for UI word tables.
func AllClasses() []Class {
	return []Class{
		ClassOK, ClassAuth, ClassDeniedTool, ClassBudgetHit, ClassQuota,
		ClassSchemaInvalid, ClassMissingFile, ClassCrash, ClassTimeout,
		ClassNeedUnmet, ClassCheckFailed,
	}
}

// Outcome is the verdict on one step: its class and a short plain reason.
// Reason is built from fixed words, never from text the step or the agent
// wrote, except a bounded schema-mismatch message. Err is the underlying cause
// when there is one (an OS error with paths): for the log, never for the UI,
// never stored in the run row.
type Outcome struct {
	Class  Class
	Reason string
	Err    error
}

// OK reports whether the step succeeded.
func (o Outcome) OK() bool { return o.Class == ClassOK }
