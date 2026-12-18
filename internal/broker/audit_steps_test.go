package broker

import (
	"path/filepath"
	"testing"
	"time"
)

// StepRows reads the credential rows of the named step principals of an app
// instance (the session ids a run's step rows recorded, profile
// app:<instance>), oldest first: what the trial measurements show as "AWS
// credentials minted" (slice F1, review m4: by session, not by time). Other
// sessions, other instances and a step session under another profile are left
// out, and the limit holds; no session reads nothing.
func TestStepRowsOfAnInstance(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	t0 := time.Unix(1_800_000_000, 0)
	const inst, other = "0123456789abcdef", "fedcba9876543210"
	rec := func(at time.Duration, sid, profile string, o Outcome, entry string) {
		t.Helper()
		if err := a.Record(Row{Time: t0.Add(at), SessionID: sid, Profile: profile, AccountID: "123456789012",
			RoleARN: "arn:aws:iam::123456789012:role/reader", Outcome: o, Entry: entry, Tier: TierBox}); err != nil {
			t.Fatal(err)
		}
	}
	rec(-time.Minute, "step-4444444444444444", StepActor(inst), OutcomeMinted, "prod")     // another run's step
	rec(0, "step-1111111111111111", StepActor(inst), OutcomeMinted, "prod")                // first
	rec(time.Second, "step-2222222222222222", StepActor(inst), OutcomeDeniedScope, "prod") // second
	rec(2*time.Second, "step-3333333333333333", StepActor(other), OutcomeMinted, "prod")   // another instance
	rec(2*time.Second, "step-2222222222222222", StepActor(other), OutcomeMinted, "prod")   // its id, another profile
	rec(3*time.Second, "claude-1", StepActor(inst), OutcomeMinted, "prod")                 // not a step session
	rec(4*time.Second, "step-1111111111111111", StepActor(inst), OutcomeMinted, "sbx")     // third
	rec(time.Hour, "step-5555555555555555", StepActor(inst), OutcomeMinted, "prod")        // a later run's step
	run := []string{"step-1111111111111111", "step-2222222222222222", "step-3333333333333333"}
	rows, err := a.StepRows(StepActor(inst), run, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].SessionID != "step-1111111111111111" || rows[0].Entry != "prod" ||
		rows[1].Outcome != OutcomeDeniedScope || rows[2].Entry != "sbx" || !rows[0].Time.Equal(t0) {
		t.Fatalf("rows %+v", rows)
	}
	if rows, err := a.StepRows(StepActor(inst), run, 2); err != nil || len(rows) != 2 {
		t.Fatalf("limit 2: %d rows, %v", len(rows), err)
	}
	if rows, err := a.StepRows(StepActor(inst), nil, 10); err != nil || len(rows) != 0 {
		t.Fatalf("no session: %+v, %v", rows, err)
	}
}
