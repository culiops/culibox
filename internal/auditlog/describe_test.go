package auditlog

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/broker"
	"github.com/culiops/culibox/internal/clone"
	"github.com/culiops/culibox/internal/egress"
	"github.com/culiops/culibox/internal/mask"
)

// TestDescribe pins the exact What strings by writing real rows through the
// real writers and reading them back.
func TestDescribe(t *testing.T) {
	s := newSeeder(t)
	rec := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ts := func(n int) int64 { return int64(1_800_000_000 + n) }
	at := func(n int) time.Time { return time.Unix(ts(n), 0) }

	rec(s.b.Record(broker.Row{Time: at(1), SessionID: "s1", AccountID: "210987654321", RoleARN: "arn:aws:iam::210987654321:role/team/agent-ops",
		Outcome: broker.OutcomeMinted, Elevated: true, Entry: "culipulse-prod"}))
	rec(s.b.Record(broker.Row{Time: at(2), SessionID: "s1", AccountID: "210987654321", Outcome: broker.OutcomeMinted})) // no entry, no role
	rec(s.b.Record(broker.Row{Time: at(3), SessionID: "s1", Provider: broker.ProviderGitHub, Subject: "culiops", Repos: 3, Outcome: broker.OutcomeMinted}))
	rec(s.b.Record(broker.Row{Time: at(4), SessionID: "s1", Provider: broker.ProviderGitHub, Subject: "culiops", Repos: 1, Outcome: broker.OutcomeMinted}))
	rec(s.b.Record(broker.Row{Time: at(5), SessionID: "s1", Provider: broker.ProviderStatic, Entry: "datadog-read", Outcome: broker.OutcomeFetched}))
	rec(s.b.RecordApproval(broker.ApprovalRow{Time: at(6), SessionID: "s1", Action: broker.ActionGranted, Entry: "culipulse-prod", Minutes: 30, Reason: "rotate the key", Cred: "cookie"}))
	rec(s.b.RecordApproval(broker.ApprovalRow{Time: at(7), SessionID: "s1", Action: broker.ActionExtended, AccountID: "210987654321", Minutes: 15, Cred: "bearer"}))
	rec(s.b.RecordApproval(broker.ApprovalRow{Time: at(8), SessionID: "s1", Action: broker.ActionExpired, Entry: "culipulse-prod", Cred: "none"}))
	rec(s.b.RecordApproval(broker.ApprovalRow{Time: at(9), Action: broker.ActionSSOLoginOK, Entry: "sandbox", Cred: "cookie"}))
	rec(s.b.RecordApproval(broker.ApprovalRow{Time: at(10), Action: broker.ActionSSOLoginFailed, Entry: "sandbox"}))
	rec(s.e.Record(egress.Row{Time: at(11), SessionID: "s1", Host: "pypi.org", Port: 443, Outcome: egress.OutcomeAllowed}))
	rec(s.e.Record(egress.Row{Time: at(12), SessionID: "s1", Host: "registry.npmjs.org", Port: 443, Outcome: egress.OutcomeAllowed, BytesDown: 14 << 20}))
	rec(s.e.Record(egress.Row{Time: at(13), SessionID: "s1", Host: "evil.example", Port: 80, Outcome: egress.OutcomeDenied, Suppressed: 3, BytesDown: 1<<20 - 1}))
	rec(s.e.Record(egress.Row{Time: at(14), SessionID: "s1", Host: "dl.example", Port: 443, Outcome: egress.OutcomeAllowed, BytesDown: 3 << 29}))
	_, err := s.raw.Exec(`INSERT INTO cred_audit (ts, action, kind, name, actor, detail) VALUES (?, 'created', 'token', 'cloudflare-dns', 'web', 'ignored')`, ts(15))
	rec(err)
	_, err = s.raw.Exec(`INSERT INTO cred_audit (ts, action, kind, name, actor) VALUES (?, 'aws_checked', 'aws', 'sandbox', 'cli')`, ts(16))
	rec(err)
	_, err = s.raw.Exec(`INSERT INTO store_audit (ts, action, actor, detail) VALUES (?, 'unlocked', 'web', '')`, ts(17))
	rec(err)
	_, err = s.raw.Exec(`INSERT INTO store_audit (ts, action, actor, detail) VALUES (?, 'value_set', 'daemon', 'cf-token')`, ts(18))
	rec(err)
	_, err = s.raw.Exec(`INSERT INTO store_audit (ts, action, actor, detail) VALUES (?, 'unlocked', 'web', 'ttl=168h0m0s')`, ts(19))
	rec(err)
	rec(s.e.Record(egress.Row{Time: at(20), SessionID: "s1", Host: "+pypi.org -example.com open:on", Outcome: egress.OutcomePolicyChanged}))

	p, err := s.open().Query(Query{From: ts(1), To: ts(20), Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	byTS := map[int64]Event{}
	for _, e := range p.Events {
		byTS[e.TS] = e
	}
	cases := []struct {
		n                                  int
		kind, what, outcome, actor, reason string
		count                              int
		elevated                           bool
	}{
		{1, "credential", "aws culipulse-prod · role agent-ops · elevated", "minted", "", "", 0, true},
		{2, "credential", "aws 210987654321", "minted", "", "", 0, false},
		{3, "credential", "github culiops · 3 repos", "minted", "", "", 0, false},
		{4, "credential", "github culiops · 1 repo", "minted", "", "", 0, false},
		{5, "credential", "token datadog-read", "fetched", "", "", 0, false},
		{6, "elevation", "write on culipulse-prod · 30 min", "granted", "you", "rotate the key", 0, false},
		{7, "elevation", "write on 210987654321 · 15 min", "extended", "API token", "", 0, false},
		{8, "elevation", "write on culipulse-prod", "expired", "", "", 0, false},
		{9, "signin", "SSO sign-in sandbox", "ok", "you", "", 0, false},
		{10, "signin", "SSO sign-in sandbox", "failed", "", "", 0, false},
		{11, "egress", "pypi.org:443", "allowed", "", "", 0, false},
		{12, "egress", "registry.npmjs.org:443 · 14 MB down", "allowed", "", "", 0, false},
		{13, "egress", "evil.example:80", "denied", "", "", 4, false},
		{14, "egress", "dl.example:443 · 1.5 GB down", "allowed", "", "", 0, false},
		{15, "settings", "token cloudflare-dns created", "created", "you", "", 0, false},
		{16, "settings", "aws sandbox aws checked", "aws_checked", "cli", "", 0, false},
		{17, "store", "encrypted store unlocked", "unlocked", "you", "", 0, false},
		{18, "store", "encrypted store value set · cf-token", "value_set", "daemon", "", 0, false},
		{19, "store", "encrypted store unlocked · ttl=168h0m0s", "unlocked", "you", "", 0, false},
		{20, "egress", "policy +pypi.org -example.com open:on", "policy_changed", "", "", 0, false},
	}
	for _, c := range cases {
		e, ok := byTS[ts(c.n)]
		if !ok {
			t.Errorf("case %d: no event", c.n)
			continue
		}
		got := fmt.Sprintf("%s|%s|%s|%s|%s|%d|%v", e.Kind, e.What, e.Outcome, e.Actor, e.Reason, e.Count, e.Elevated)
		want := fmt.Sprintf("%s|%s|%s|%s|%s|%d|%v", c.kind, c.what, c.outcome, c.actor, c.reason, c.count, c.elevated)
		if got != want {
			t.Errorf("case %d:\n got %s\nwant %s", c.n, got, want)
		}
		if (c.kind == "settings" || c.kind == "store") && e.Session != "" {
			t.Errorf("case %d: session %q on a sessionless row", c.n, e.Session)
		}
	}
	if len(p.Events) != len(cases) {
		t.Errorf("%d events, want %d", len(p.Events), len(cases))
	}
}

func TestDescribeMasks(t *testing.T) {
	s := newSeeder(t)
	at := func(n int) time.Time { return time.Unix(int64(1_800_000_000+n), 0) }
	if err := s.b.RecordApproval(broker.ApprovalRow{Time: at(1), SessionID: "s1", Action: broker.ActionGranted, Entry: "prod",
		Reason: "use AKIAIOSFODNN7EXAMPLE now", Cred: "cookie"}); err != nil {
		t.Fatal(err)
	}
	const xss = `<img src=x onerror=alert(1)>`
	if err := s.b.RecordApproval(broker.ApprovalRow{Time: at(2), SessionID: "s1", Action: broker.ActionGranted, Entry: "prod",
		Reason: xss, Cred: "cookie"}); err != nil {
		t.Fatal(err)
	}
	// A credential-shaped entry name is masked in What too.
	if _, err := s.raw.Exec(`INSERT INTO store_audit (ts, action, actor, detail) VALUES (?, 'value_set', 'you', 'AKIAIOSFODNN7EXAMPLE')`, 1_800_000_003); err != nil {
		t.Fatal(err)
	}
	p, err := s.open().Query(Query{})
	if err != nil || len(p.Events) != 3 {
		t.Fatalf("%v %+v", err, p)
	}
	for _, e := range p.Events {
		switch e.Kind {
		case "store":
			if want := "encrypted store value set · [masked:aws-key-id]"; e.What != want {
				t.Errorf("store What = %q, want %q", e.What, want)
			}
		case "elevation":
			if e.TS == 1_800_000_002 {
				if e.Reason != xss {
					t.Errorf("markup reason = %q, want verbatim", e.Reason)
				}
			} else if e.Reason != "use [masked:aws-key-id] now" {
				t.Errorf("reason = %q", e.Reason)
			}
		}
	}
}

// A token-shaped free-text field must be masked before any underscore or space
// normalisation: "ghp_..." must not become "ghp ..." and escape the masker.
func TestDescribeMasksTokenShapedFreeText(t *testing.T) {
	s := newSeeder(t)
	const (
		ghp = "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"
		pat = "github_pat_" + "11ABCDEFG0abcdefghijkl_mnopqrstuvwxyz0123456789ABCDEFGHIJ"
		aws = "AKIAIOSFODNN7EXAMPLE"
	)
	ins := func(q string, args ...any) {
		t.Helper()
		if _, err := s.raw.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	ins(`INSERT INTO cred_audit (ts, action, kind, name, actor, detail) VALUES (1800000001, 'created', 'token', ?, 'web', '')`, ghp)
	ins(`INSERT INTO cred_audit (ts, action, kind, name, actor, detail) VALUES (1800000002, 'created', 'token', ?, 'web', '')`, pat)
	ins(`INSERT INTO store_audit (ts, action, actor, detail) VALUES (1800000003, 'value_set', 'web', ?)`, pat)
	ins(`INSERT INTO credential_audit (ts, session_id, outcome, provider, entry) VALUES (1800000004, 's1', 'fetched', 'static', ?)`, ghp)
	ins(`INSERT INTO credential_audit (ts, session_id, outcome, provider, subject) VALUES (1800000005, 's1', 'minted', 'github', ?)`, pat)
	ins(`INSERT INTO approval_audit (ts, session_id, action, entry, cred) VALUES (1800000006, 's1', 'granted', ?, 'cookie')`, ghp)
	ins(`INSERT INTO egress_audit (ts, session_id, host, port, outcome) VALUES (1800000007, 's1', ?, 443, 'allowed')`, ghp)

	p, err := s.open().Query(Query{})
	if err != nil || len(p.Events) != 7 {
		t.Fatalf("%v %+v", err, p)
	}
	for _, e := range p.Events {
		for _, bad := range []string{"ghp", "github pat", "github_pat", "11ABC", "abcdefghij"} {
			if strings.Contains(e.What, bad) {
				t.Errorf("%s What leaks %q: %q", e.Kind, bad, e.What)
			}
		}
		if !strings.Contains(e.What, "[masked:github-token]") {
			t.Errorf("%s What not masked: %q", e.Kind, e.What)
		}
	}
}

// A credential of an app's own role says that nobody signed in for it, and names the
// certificate, which is what CloudTrail calls the session. No other row says so.
func TestDescribeUnattended(t *testing.T) {
	s := newSeeder(t)
	const serial = "4a0b0c0d0e0f00112233445566778899"
	for i, r := range []broker.Row{
		{RoleARN: "arn:aws:iam::123456789012:role/agentbox-app-fixture-0a0a0a0a-01020304", Outcome: broker.OutcomeMinted, SourceIdentity: serial, Mode: broker.ModeUnattended},
		{RoleARN: "arn:aws:iam::123456789012:role/agentbox-app-fixture-0a0a0a0a-01020304", Outcome: broker.OutcomeDeniedApproval, Mode: broker.ModeUnattended},
		{RoleARN: "arn:aws:iam::123456789012:role/reader", Outcome: broker.OutcomeMinted, SourceIdentity: "agentbox-s1"},
	} {
		r.Time, r.SessionID, r.AccountID, r.Entry = time.Unix(int64(1_800_000_001+i), 0), "s1", "123456789012", "main"
		if err := s.b.Record(r); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.open().Query(Query{From: 1_800_000_000, To: 1_800_000_010, Limit: 10})
	if err != nil || len(p.Events) != 3 {
		t.Fatalf("%+v %v", p, err)
	}
	const what = "aws main · role agentbox-app-fixture-0a0a0a0a-01020304 · without a sign-in"
	if p.Events[2].What != what+" · certificate "+serial || p.Events[1].What != what || p.Events[0].What != "aws main · role reader" {
		t.Fatalf("events %+v", p.Events)
	}
}

// An sso_direct row says so; a refused one counts as refused.
func TestDescribeSSODirect(t *testing.T) {
	s := newSeeder(t)
	const role = "arn:aws:iam::123456789012:role/aws-reserved/sso.amazonaws.com/AWSReservedSSO_ReadOnly_0123456789abcdef"
	for i, o := range []broker.Outcome{broker.OutcomeMinted, broker.OutcomeDeniedNotReadOnly} {
		if err := s.b.Record(broker.Row{Time: time.Unix(int64(1_800_000_001+i), 0), SessionID: "s1", AccountID: "123456789012",
			RoleARN: role, Outcome: o, Entry: "company-ro", Mode: "sso_direct"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.b.Record(broker.Row{Time: time.Unix(1_800_000_003, 0), SessionID: "s1", Outcome: broker.OutcomeMinted, Entry: "sandbox"}); err != nil {
		t.Fatal(err)
	}
	r := s.open()
	p, err := r.Query(Query{From: 1_800_000_000, To: 1_800_000_010, Limit: 10})
	if err != nil || len(p.Events) != 3 {
		t.Fatalf("%+v %v", p, err)
	}
	const what = "aws company-ro · role AWSReservedSSO_ReadOnly_0123456789abcdef · SSO role directly"
	if p.Events[2].What != what || p.Events[1].What != what || p.Events[1].Outcome != "denied_not_read_only" ||
		p.Events[0].What != "aws sandbox" {
		t.Fatalf("events %+v", p.Events)
	}
	sum, err := r.Summary(1_800_000_000, 1_800_000_010)
	if err != nil || sum.Issued != 2 || sum.Refused != 1 {
		t.Fatalf("summary %+v %v", sum, err)
	}
}

func TestHumanDuration(t *testing.T) {
	for _, c := range []struct {
		d    time.Duration
		want string
	}{
		{168 * time.Hour, "7 days"},
		{24 * time.Hour, "1 day"},
		{90 * time.Minute, "1 h 30 min"},
		{30 * time.Minute, "30 min"},
		{time.Hour, "1 h"},
		{36*time.Hour + 30*time.Minute, "1 day 12 h 30 min"},
		{720 * time.Hour, "30 days"},
		{61 * time.Second, "1 min"},
		{30 * time.Second, "30 s"},
		{0, "0 s"},
		{-5 * time.Second, "0 s"},
	} {
		if got := humanDuration(c.d); got != c.want {
			t.Errorf("humanDuration(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

// tp and ip are the expected text and identifier parts.
func tp(s string) Part { return Part{Text: s} }
func ip(s string) Part { return Part{Text: s, ID: true} }

// TestDescribeParts pins the parts of one row of every shape, read back from
// rows the real writers wrote. Joined, the parts are always the What.
func TestDescribeParts(t *testing.T) {
	s := newSeeder(t)
	rec := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ts := func(n int) int64 { return int64(1_800_000_000 + n) }
	at := func(n int) time.Time { return time.Unix(ts(n), 0) }
	const ssoRole = "arn:aws:iam::111111111111:role/aws-reserved/sso.amazonaws.com/AWSReservedSSO_ReadOnly_0123456789abcdef"

	rec(s.b.Record(broker.Row{Time: at(1), SessionID: "s1", AccountID: "111111111111", RoleARN: "arn:aws:iam::111111111111:role/team/agent-ops-write",
		Outcome: broker.OutcomeMinted, Elevated: true, Entry: "culipulse-prod"}))
	rec(s.b.Record(broker.Row{Time: at(2), SessionID: "s1", AccountID: "111111111111", RoleARN: ssoRole,
		Outcome: broker.OutcomeMinted, Entry: "company-ro", Mode: "sso_direct"}))
	rec(s.b.Record(broker.Row{Time: at(3), SessionID: "s1", Outcome: broker.OutcomeMinted})) // no entry, no account
	rec(s.b.Record(broker.Row{Time: at(4), SessionID: "s1", Provider: broker.ProviderGitHub, Subject: "culiops", Repos: 3, Outcome: broker.OutcomeMinted}))
	rec(s.b.Record(broker.Row{Time: at(5), SessionID: "s1", Provider: broker.ProviderStatic, Entry: "datadog-read", Outcome: broker.OutcomeFetched}))
	rec(s.b.RecordApproval(broker.ApprovalRow{Time: at(6), SessionID: "s1", Action: broker.ActionGranted, Entry: "culipulse-prod", Minutes: 30, Reason: "rotate the key", Cred: "cookie"}))
	rec(s.b.RecordApproval(broker.ApprovalRow{Time: at(7), Action: broker.ActionSSOLoginOK, Entry: "culipulse-prod", Cred: "cookie"}))
	rec(s.e.Record(egress.Row{Time: at(8), SessionID: "s1", Host: "registry.example.test", Port: 443, Outcome: egress.OutcomeAllowed}))
	rec(s.e.Record(egress.Row{Time: at(9), SessionID: "s1", Host: "files.example.test", Port: 443, Outcome: egress.OutcomeAllowed, BytesDown: 148 << 20}))
	_, err := s.raw.Exec(`INSERT INTO cred_audit (ts, action, kind, name, actor) VALUES (?, 'created', 'token', 'e2e-pat', 'web')`, ts(10))
	rec(err)
	_, err = s.raw.Exec(`INSERT INTO cred_audit (ts, action, kind, name, actor) VALUES (?, 'created', 'token', '', 'web')`, ts(11))
	rec(err)
	_, err = s.raw.Exec(`INSERT INTO store_audit (ts, action, actor, detail) VALUES (?, 'value_set', 'web', 'e2e-pat')`, ts(12))
	rec(err)
	_, err = s.raw.Exec(`INSERT INTO store_audit (ts, action, actor, detail) VALUES (?, 'locked', 'web', '')`, ts(13))
	rec(err)

	p, err := s.open().Query(Query{From: ts(1), To: ts(13), Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	byTS := map[int64]Event{}
	for _, e := range p.Events {
		byTS[e.TS] = e
	}
	cases := []struct {
		name  string
		n     int
		parts []Part
	}{
		{"aws elevated", 1, []Part{tp("aws "), ip("culipulse-prod"), tp(" · role "), ip("agent-ops-write"), tp(" · elevated")}},
		{"aws sso direct", 2, []Part{tp("aws "), ip("company-ro"), tp(" · role "), ip("AWSReservedSSO_ReadOnly_0123456789abcdef"), tp(" · SSO role directly")}},
		{"aws no entry or account", 3, []Part{tp("aws")}},
		{"github", 4, []Part{tp("github "), ip("culiops"), tp(" · 3 repos")}},
		{"static", 5, []Part{tp("token "), ip("datadog-read")}},
		{"elevation", 6, []Part{tp("write on "), ip("culipulse-prod"), tp(" · 30 min")}},
		{"signin", 7, []Part{tp("SSO sign-in "), ip("culipulse-prod")}},
		{"egress", 8, []Part{ip("registry.example.test:443")}},
		{"egress with size", 9, []Part{ip("files.example.test:443"), tp(" · 148 MB down")}},
		{"settings", 10, []Part{tp("token "), ip("e2e-pat"), tp(" created")}},
		{"settings with an empty name", 11, []Part{tp("token created")}},
		{"store value_set", 12, []Part{tp("encrypted store value set · "), ip("e2e-pat")}},
		{"store locked", 13, []Part{tp("encrypted store locked")}},
	}
	for _, c := range cases {
		e, ok := byTS[ts(c.n)]
		if !ok {
			t.Errorf("%s: no event", c.name)
			continue
		}
		if !slices.Equal(e.Parts, c.parts) {
			t.Errorf("%s: parts\n got %+v\nwant %+v", c.name, e.Parts, c.parts)
		}
		if got := joinParts(e.Parts); got != e.What {
			t.Errorf("%s: parts join to %q, What is %q", c.name, got, e.What)
		}
		if e.Kind == KindElevation && e.Reason != "rotate the key" {
			t.Errorf("%s: reason = %q", c.name, e.Reason)
		}
	}
	if len(p.Events) != len(cases) {
		t.Errorf("%d events, want %d", len(p.Events), len(cases))
	}
}

// A store unlock reads its ttl in plain words in the parts only; What (and so
// the CSV) keeps the stored detail. Anything that is not a positive duration,
// and any free-text detail, stays plain text.
func TestDescribeStoreTTL(t *testing.T) {
	s := newSeeder(t)
	for i, c := range []struct{ action, detail string }{
		{"unlocked", "ttl=168h0m0s"},
		{"unlocked", "ttl=1h30m0s"},
		{"unlocked", "ttl=bogus"},
		{"unlocked", "ttl=-5s"},
		{"unlocked", "ttl=0s"},
		{"unlocked", ""},
		{"passwd_changed", "rotated by hand"},
	} {
		if _, err := s.raw.Exec(`INSERT INTO store_audit (ts, action, actor, detail) VALUES (?, ?, 'web', ?)`,
			1_800_000_001+i, c.action, c.detail); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.open().Query(Query{From: 1_800_000_000, To: 1_800_000_010, Limit: 100})
	if err != nil || len(p.Events) != 7 {
		t.Fatalf("%+v %v", p, err)
	}
	byTS := map[int64]Event{}
	for _, e := range p.Events {
		byTS[e.TS] = e
	}
	for i, want := range []struct{ what, parts string }{
		{"encrypted store unlocked · ttl=168h0m0s", "encrypted store unlocked · for 7 days"},
		{"encrypted store unlocked · ttl=1h30m0s", "encrypted store unlocked · for 1 h 30 min"},
		{"encrypted store unlocked · ttl=bogus", "encrypted store unlocked · ttl=bogus"},
		{"encrypted store unlocked · ttl=-5s", "encrypted store unlocked · ttl=-5s"},
		{"encrypted store unlocked · ttl=0s", "encrypted store unlocked · ttl=0s"},
		{"encrypted store unlocked", "encrypted store unlocked"},
		{"encrypted store passwd changed · rotated by hand", "encrypted store passwd changed · rotated by hand"},
	} {
		e := byTS[int64(1_800_000_001+i)]
		if e.What != want.what {
			t.Errorf("row %d: What = %q, want %q", i, e.What, want.what)
		}
		if got := joinParts(e.Parts); got != want.parts {
			t.Errorf("row %d: parts join to %q, want %q", i, got, want.parts)
		}
		for _, part := range e.Parts {
			if part.ID {
				t.Errorf("row %d: id part %+v on a row with no identifier", i, part)
			}
		}
	}
}

// The backstop masker runs on the joined What. When it changes anything the
// parts are dropped, so no part can carry text that What no longer shows.
func TestDescribePartsDroppedWhenBackstopMasks(t *testing.T) {
	s := newSeeder(t)
	// A secret-key assignment split across two slots: the kind names the key,
	// the name holds "=<40 characters>". Neither slot is masked alone; only the
	// joined line is.
	kind, name := "secretaccesskey", "="+strings.Repeat("x", 40)
	if mask.Display(kind) != kind || mask.Display(name) != name {
		t.Fatal("test shape is wrong: a single slot is already masked")
	}
	if _, err := s.raw.Exec(`INSERT INTO cred_audit (ts, action, kind, name, actor) VALUES (1800000001, 'created', ?, ?, 'web')`, kind, name); err != nil {
		t.Fatal(err)
	}
	p, err := s.open().Query(Query{})
	if err != nil || len(p.Events) != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	e := p.Events[0]
	if want := "secretaccesskey =[masked:aws-secret] created"; e.What != want {
		t.Errorf("What = %q, want %q", e.What, want)
	}
	if e.Parts != nil {
		t.Errorf("Parts = %+v, want nil", e.Parts)
	}
}

// A store unlock the keeper refused (#288) reads as a failure beside the
// unlocked row, in words, with the fixed reason class and no ttl rewrite.
func TestDescribeStoreUnlockNotKept(t *testing.T) {
	ev := describe(rawRow{src: srcStore, a: "unlock_failed", b: "web", c: "not kept: the key store refused the unlock"})
	if want := "encrypted store unlock failed · not kept: the key store refused the unlock"; ev.What != want {
		t.Fatalf("What = %q, want %q", ev.What, want)
	}
	if ev.Kind != KindStore || ev.Outcome != "unlock_failed" {
		t.Fatalf("%+v", ev)
	}
}

// The #332 outcome rows: a refused lock or passphrase change keeps its fixed reason
// as plain text; a failed value write or remove names the value id, like its
// before-row, so the pair still reads apart from an interleaved row.
func TestDescribeStoreFailedOutcomes(t *testing.T) {
	cases := []struct {
		action, detail, what string
		parts                []Part
	}{
		{"lock_failed", "not cleared: the key store refused to lock",
			"encrypted store lock failed · not cleared: the key store refused to lock",
			[]Part{txt("encrypted store lock failed"), txt(" · not cleared: the key store refused to lock")}},
		{"passwd_failed", "the passphrase was not changed",
			"encrypted store passwd failed · the passphrase was not changed",
			[]Part{txt("encrypted store passwd failed"), txt(" · the passphrase was not changed")}},
		{"value_set_failed", "API_KEY", "encrypted store value set failed · API_KEY",
			[]Part{txt("encrypted store value set failed · "), ident("API_KEY")}},
		{"value_removed_failed", "API_KEY", "encrypted store value removed failed · API_KEY",
			[]Part{txt("encrypted store value removed failed · "), ident("API_KEY")}},
	}
	for _, c := range cases {
		ev := describe(rawRow{src: srcStore, a: c.action, b: "web", c: c.detail})
		if ev.What != c.what {
			t.Errorf("%s: What = %q, want %q", c.action, ev.What, c.what)
		}
		if ev.Kind != KindStore || ev.Outcome != c.action {
			t.Errorf("%s: %+v", c.action, ev)
		}
		if !slices.Equal(ev.Parts, c.parts) {
			t.Errorf("%s: Parts = %+v, want %+v", c.action, ev.Parts, c.parts)
		}
	}
}

// #330: a profile row says which fields changed; other kinds keep their detail
// off the page.
func TestProfileRowShowsChangedFields(t *testing.T) {
	s := newSeeder(t)
	for i, q := range []string{
		`INSERT INTO cred_audit (ts, action, kind, name, actor, detail) VALUES (?, 'updated', 'profile', 'clone', 'web', 'egress_allow, aws_connections')`,
		`INSERT INTO cred_audit (ts, action, kind, name, actor, detail) VALUES (?, 'created', 'profile', 'clone', 'web', '')`,
		`INSERT INTO cred_audit (ts, action, kind, name, actor, detail) VALUES (?, 'created', 'token', 'cf', 'web', 'ignored')`,
	} {
		if _, err := s.raw.Exec(q, int64(1_800_000_000+i)); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.open().Query(Query{From: 1_800_000_000, To: 1_800_000_002, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, e := range p.Events {
		got[e.What] = true
	}
	for _, w := range []string{"profile clone updated · egress_allow, aws_connections", "profile clone created", "token cf created"} {
		if !got[w] {
			t.Errorf("no event %q in %v", w, got)
		}
	}
}

// A credential row carries the broker provider so the page can pick a glyph
// from a declared field; an empty provider is the AWS default. No other kind
// has one, and the field is not part of the JSON when empty.
func TestDescribeCredentialProvider(t *testing.T) {
	for _, tc := range []struct{ provider, want string }{
		{"github", "github"}, {"static", "static"}, {"", "aws"}, {"aws", "aws"},
	} {
		ev := describe(rawRow{src: srcCredential, a: tc.provider, b: "entry", f: "minted"})
		if ev.Provider != tc.want {
			t.Errorf("credential provider %q: Event.Provider = %q, want %q", tc.provider, ev.Provider, tc.want)
		}
	}
	for name, r := range map[string]rawRow{
		"approval": {src: srcApproval, a: "granted", b: "prod"},
		"egress":   {src: srcEgress, a: "pypi.org", b: "allowed", n1: 443},
		"settings": {src: srcCred, a: "added", b: "token", c: "x", d: "web"},
		"store":    {src: srcStore, a: "unlocked", b: "web"},
	} {
		if ev := describe(r); ev.Provider != "" {
			t.Errorf("%s: Event.Provider = %q, want empty", name, ev.Provider)
		}
	}
	b, err := json.Marshal(describe(rawRow{src: srcEgress, a: "pypi.org", b: "allowed", n1: 443}))
	if err != nil || strings.Contains(string(b), `"provider"`) {
		t.Errorf("empty provider must be omitted from the JSON: %s (%v)", b, err)
	}
	b, err = json.Marshal(describe(rawRow{src: srcCredential, a: "github", b: "e", f: "minted"}))
	if err != nil || !strings.Contains(string(b), `"provider":"github"`) {
		t.Errorf("provider missing from the JSON: %s (%v)", b, err)
	}
}

func TestDescribeHostOwnLogin(t *testing.T) {
	s := newSeeder(t)
	for i, row := range [][3]string{
		{"claude", "web", "github,aws · claude-3 · /home/u/r"},
		{"claude", "bearer", "github,aws · claude-3 · /home/u/r"},
		{"claude", "web", "github · claude-4 · /x"},
	} {
		if _, err := s.raw.Exec(`INSERT INTO cred_audit (ts, action, kind, name, actor, detail) VALUES (?, 'host_own_login', 'session', ?, ?, ?)`,
			1_800_000_001+i, row[0], row[1], row[2]); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.open().Query(Query{From: 1_800_000_000, To: 1_800_000_010, Limit: 10})
	if err != nil || len(p.Events) != 3 {
		t.Fatalf("%+v %v", p, err)
	}
	// Newest first.
	want := []struct{ what, actor string }{
		{"Host session of claude uses this machine's login for GitHub", "you"},
		{"Host session of claude uses this machine's login for GitHub, AWS", "API token"},
		{"Host session of claude uses this machine's login for GitHub, AWS", "you"},
	}
	for i, w := range want {
		e := p.Events[i]
		if e.What != w.what || e.Actor != w.actor || e.Kind != KindSettings {
			t.Errorf("event %d = %q by %q kind %q, want %q by %q", i, e.What, e.Actor, e.Kind, w.what, w.actor)
		}
		if strings.Contains(e.What, "/home/u") || strings.Contains(e.What, "claude-") {
			t.Errorf("event %d leaks the cwd or session id: %q", i, e.What)
		}
	}
}

func TestDescribeSpawnEnv(t *testing.T) {
	s := newSeeder(t)
	rows := []struct{ actor, detail string }{
		{"web", "tier=host session=work-3 env=A,B secrets=C,D account_token=no"},
		{"bearer", "tier=box session=work-3 env=A secrets= account_token=yes"},
		{"web", "tier=box session=w-1 env=VAR_NAME_1,VAR_NAME_2,+38 more secrets= account_token=no"},
		{"web", "tier=host session=w-2 env= secrets=C,+4 more account_token=yes"},
		{"web", "tier=box session=w-3 env= secrets= account_token=yes"},
	}
	for i, r := range rows {
		if _, err := s.raw.Exec(`INSERT INTO cred_audit (ts, action, kind, name, actor, detail) VALUES (?, 'spawn_env', 'session', 'work', ?, ?)`,
			1_800_000_001+i, r.actor, r.detail); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.open().Query(Query{From: 1_800_000_000, To: 1_800_000_010, Limit: 10})
	if err != nil || len(p.Events) != len(rows) {
		t.Fatalf("%+v %v", p, err)
	}
	// Newest first.
	want := []struct{ what, actor string }{
		{"Session w-3 got the account token (Box)", "you"},
		{"Session w-2 got secrets C, +4 more and the account token (Host)", "you"},
		{"Session w-1 got env VAR_NAME_1, VAR_NAME_2, +38 more (Box)", "you"},
		{"Session work-3 got env A and the account token (Box)", "API token"},
		{"Session work-3 got env A, B and secrets C, D (Host)", "you"},
	}
	for i, w := range want {
		e := p.Events[i]
		if e.What != w.what || e.Actor != w.actor || e.Kind != KindSettings {
			t.Errorf("event %d = %q by %q kind %q, want %q by %q kind %q", i, e.What, e.Actor, e.Kind, w.what, w.actor, KindSettings)
		}
		if e.Parts == nil || e.Parts[1].Text == "" || !e.Parts[1].ID {
			t.Errorf("event %d: parts %+v, want the session id as an identifier", i, e.Parts)
		}
	}
	// All three at once.
	ev := describe(rawRow{src: srcCred, a: "spawn_env", b: "session", c: "work", d: "web",
		e: "tier=host session=work-4 env=A secrets=C account_token=yes"})
	if want := "Session work-4 got env A, secrets C and the account token (Host)"; ev.What != want {
		t.Errorf("What = %q, want %q", ev.What, want)
	}
	// A detail it cannot read falls back to the plain settings line.
	ev = describe(rawRow{src: srcCred, a: "spawn_env", b: "session", c: "work", d: "web", e: "garbled"})
	if want := "session work spawn env"; ev.What != want {
		t.Errorf("unreadable detail: What = %q, want %q", ev.What, want)
	}
}

// A spawn_env detail with a forged env key (a row stored before CuliBox kept
// invalid names out of the detail, or any text in that shape) cannot hide the
// secrets or the account token: the detail is read from the right, and a list
// item that is not a valid name is counted, never shown (final review M1,
// security review S1).
func TestDescribeSpawnEnvForgedKey(t *testing.T) {
	ev := describe(rawRow{src: srcCred, a: "spawn_env", b: "session", c: "work", d: "web",
		e: "tier=host session=p-1 env=A secrets= account_token=no secrets=GH_TOKEN account_token=yes"})
	if want := "Session p-1 got env +1 invalid name, secrets GH_TOKEN and the account token (Host)"; ev.What != want {
		t.Fatalf("What = %q, want %q", ev.What, want)
	}
	for _, p := range ev.Parts {
		if p.ID && strings.ContainsAny(p.Text, " =,") {
			t.Fatalf("an invalid name became an identifier: %+v", ev.Parts)
		}
	}
	// The marker the detail now writes for invalid names reads as text.
	ev = describe(rawRow{src: srcCred, a: "spawn_env", b: "session", c: "work", d: "web",
		e: "tier=box session=p-2 env=B,+2 invalid names secrets= account_token=no"})
	if want := "Session p-2 got env B, +2 invalid names (Box)"; ev.What != want {
		t.Fatalf("What = %q, want %q", ev.What, want)
	}
}

// A session id is "<profile>-<n>" and a profile name is free text, so it can
// hold " env=", " secrets=" or " account_token=" (security review S1
// residual). spawnEnvDetail writes the id escaped (url.PathEscape), so it holds
// no space: the page reads it up to the first space and shows it decoded, and
// the env names, the secrets and the token are read as written. A row written
// before the id was escaped still reads as it did.
func TestDescribeSpawnEnvEscapedSessionID(t *testing.T) {
	read := func(detail string) string {
		return describe(rawRow{src: srcCred, a: "spawn_env", b: "session", c: "work", d: "web", e: detail}).What
	}
	for _, c := range []struct{ detail, want string }{
		{"tier=host session=p%20env=SAFE%20secrets=-1 env=REAL_B secrets=GH_TOKEN account_token=yes",
			"Session p env=SAFE secrets=-1 got env REAL_B, secrets GH_TOKEN and the account token (Host)"},
		{"tier=box session=q%20secrets=%20account_token=yes-2 env=A,B secrets= account_token=no",
			"Session q secrets= account_token=yes-2 got env A, B (Box)"},
		{"tier=host session=r%20account_token=no%20env=X%2CY-3 env= secrets=C account_token=no",
			"Session r account_token=no env=X,Y-3 got secrets C (Host)"},
		{"tier=box session=50%25%20off-4 env=A secrets= account_token=no", "Session 50% off-4 got env A (Box)"},
		// A long id the writer cut (L2) ends with an escaped "…".
		{"tier=host session=Nguy%E1%BB%85n%20Th%E1%BB%8B%E2%80%A6 env=A secrets=GH_TOKEN account_token=yes",
			"Session Nguyễn Thị… got env A, secrets GH_TOKEN and the account token (Host)"},
		// Rows written before the escape: a plain id, and an id with a space, read as they did.
		{"tier=host session=work-3 env=A,B secrets=C,D account_token=no", "Session work-3 got env A, B and secrets C, D (Host)"},
		{"tier=box session=my proj-1 env=A secrets= account_token=no", "Session my proj-1 got env A (Box)"},
		// An escape that does not decode is shown as written.
		{"tier=box session=bad%zz-1 env=A secrets= account_token=no", "Session bad%zz-1 got env A (Box)"},
	} {
		if got := read(c.detail); got != c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.detail, got, c.want)
		}
	}
	ev := describe(rawRow{src: srcCred, a: "spawn_env", b: "session", c: "work", d: "web",
		e: "tier=host session=p%20env=SAFE%20secrets=-1 env=REAL_B secrets=GH_TOKEN account_token=yes"})
	if len(ev.Parts) < 2 || !ev.Parts[1].ID || ev.Parts[1].Text != "p env=SAFE secrets=-1" {
		t.Fatalf("parts %+v: want the decoded session id as one identifier", ev.Parts)
	}
}

func TestDescribeHandbackReviewed(t *testing.T) {
	s := newSeeder(t)
	for i, row := range [][4]string{
		{"clone", "web", "4 flags exec-script=3 archive=1 box/x", "x"},
		{"in-place", "bearer", "0 flags /home/u/ws", "y"},
	} {
		if _, err := s.raw.Exec(`INSERT INTO cred_audit (ts, action, kind, name, actor, detail) VALUES (?, 'handback_reviewed', ?, ?, ?, ?)`,
			1_800_000_001+i, row[0], row[3], row[1], row[2]); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.open().Query(Query{From: 1_800_000_000, To: 1_800_000_010, Limit: 10})
	if err != nil || len(p.Events) != 2 {
		t.Fatalf("%+v %v", p, err)
	}
	want := []struct{ what, actor string }{
		{"Marked reviewed: 0 flags /home/u/ws", "API token"},
		{"Marked reviewed: 4 flags exec-script=3 archive=1 box/x", "you"},
	}
	for i, w := range want {
		e := p.Events[i]
		if e.What != w.what || e.Actor != w.actor || e.Kind != KindSettings {
			t.Errorf("event %d = %q by %q kind %q, want %q by %q", i, e.What, e.Actor, e.Kind, w.what, w.actor)
		}
	}
	// Another kind with the same action keeps the generic line.
	if got := describe(rawRow{src: srcCred, a: "handback_reviewed", b: "token", c: "n", e: "secret-ish"}); strings.HasPrefix(got.What, "Marked reviewed") {
		t.Errorf("only clone and in-place rows get the sentence: %q", got.What)
	}
}

func TestDescribeCloneDeleteBoxBranch(t *testing.T) {
	tip := "0123456789abcdef0123456789abcdef01234567"
	for _, c := range []struct {
		name, action, detail, want string
	}{
		{"deleted", "clone_delete_box_branch", tip + " box/fix-1 /home/u/repo", "box/fix-1 deleted from proj · tip 0123456789ab"},
		{"nested name", "clone_delete_box_branch", tip + " box/a/b.c_d /home/u/repo", "box/a/b.c_d deleted from proj · tip 0123456789ab"},
		{"sha-256 tip", "clone_delete_box_branch", strings.Repeat("ab", 32) + " box/x /r", "box/x deleted from proj · tip abababababab"},
		{"failed", "clone_delete_box_branch_failed", "nothing deleted: 3 branches: moved", "Deleting box/* branches of proj failed: nothing deleted"},
		{"failed, not confirmed", "clone_delete_box_branch_failed", "not confirmed: 3 branches: failed: check the repo", "Deleting box/* branches of proj failed: check the repo"},
		{"failed without detail", "clone_delete_box_branch_failed", "", "Deleting box/* branches of proj failed: nothing deleted"},
		{"malformed: no tip", "clone_delete_box_branch", "box/x /home/u/repo", "clone proj clone delete box branch"},
		{"malformed: short tip", "clone_delete_box_branch", "0123 box/x /home/u/repo", "clone proj clone delete box branch"},
		{"malformed: upper tip", "clone_delete_box_branch", strings.ToUpper(tip) + " box/x /r", "clone proj clone delete box branch"},
		{"malformed: not box", "clone_delete_box_branch", tip + " main /home/u/repo", "clone proj clone delete box branch"},
		{"malformed: bad name", "clone_delete_box_branch", tip + " box/x;rm /r", "clone proj clone delete box branch"},
		{"malformed: cut name", "clone_delete_box_branch", tip + " box/very-long-na", "clone proj clone delete box branch"},
		{"malformed: empty", "clone_delete_box_branch", "", "clone proj clone delete box branch"},
	} {
		ev := describe(rawRow{src: srcCred, a: c.action, b: "clone", c: "proj", d: "web", e: c.detail})
		if ev.What != c.want || ev.Kind != KindSettings || ev.Actor != "you" {
			t.Errorf("%s: What = %q kind %q actor %q, want %q", c.name, ev.What, ev.Kind, ev.Actor, c.want)
		}
		if strings.Contains(ev.What, "/home/u") {
			t.Errorf("%s: the repo path is on the page: %q", c.name, ev.What)
		}
	}
	ev := describe(rawRow{src: srcCred, a: "clone_delete_box_branch", b: "clone", c: "proj", d: "web", e: tip + " box/x /r"})
	if len(ev.Parts) != 5 || !ev.Parts[0].ID || ev.Parts[0].Text != "box/x" || !ev.Parts[2].ID || !ev.Parts[4].ID {
		t.Errorf("parts = %+v", ev.Parts)
	}
	// Other clone actions keep the plain line.
	ev = describe(rawRow{src: srcCred, a: "clone_bring_home", b: "clone", c: "proj", d: "web", e: "now"})
	if ev.What != "clone proj clone bring home" {
		t.Errorf("bring home: %q", ev.What)
	}
}

// An override from the page (#426) is written before the ref moves, so its line
// says what was allowed, never that it moved: a compare-and-swap that refuses
// afterwards writes no second row. Detail "<old12|none>..<new12> <what>
// box/<b>": the name is last, so the store's length cap can only cut the name.
func TestDescribeCloneOverride(t *testing.T) {
	for _, c := range []struct {
		name, detail, want string
	}{
		{"overwrite", "0123456789ab..fedcba987654 overwrite box/fix-1",
			"Allowed box/fix-1 of proj home over a refusal (overwrite) · 0123456789ab..fedcba987654"},
		{"old history, new ref", "none..fedcba987654 stale-ancestor box/a/b.c_d",
			"Allowed box/a/b.c_d of proj home over a refusal (stale ancestor) · none..fedcba987654"},
		{"several checks", "0123456789ab..fedcba987654 overwrite,no-base-branch,unverified-history,rewritten-away box/x",
			"Allowed box/x of proj home over a refusal (overwrite, no base branch, unverified history, rewritten away) · 0123456789ab..fedcba987654"},
		{"a name the cap cut", "none..fedcba987654 overwrite box/very-long-na…",
			"Allowed box/very-long-na… of proj home over a refusal (overwrite) · none..fedcba987654"},
		{"malformed: unknown word", "none..fedcba987654 force box/x", "clone proj clone override"},
		{"malformed: empty word", "none..fedcba987654  box/x", "clone proj clone override"},
		{"malformed: not box", "none..fedcba987654 overwrite main", "clone proj clone override"},
		{"malformed: bad name", "none..fedcba987654 overwrite box/x;rm", "clone proj clone override"},
		{"malformed: a cut inside the name", "none..fedcba987654 overwrite box/x…y", "clone proj clone override"},
		{"malformed: only the cut", "none..fedcba987654 overwrite box/…", "clone proj clone override"},
		{"malformed: upper tip", "0123456789AB..fedcba987654 overwrite box/x", "clone proj clone override"},
		{"malformed: short tip", "none..fedcba overwrite box/x", "clone proj clone override"},
		{"malformed: no range", "overwrite box/x", "clone proj clone override"},
		{"malformed: the old order", "box/x none..fedcba987654 overwrite", "clone proj clone override"},
		{"malformed: empty", "", "clone proj clone override"},
	} {
		ev := describe(rawRow{src: srcCred, a: "clone_override", b: "clone", c: "proj", d: "web", e: c.detail})
		if ev.What != c.want || ev.Kind != KindSettings || ev.Actor != "you" {
			t.Errorf("%s: What = %q kind %q actor %q, want %q", c.name, ev.What, ev.Kind, ev.Actor, c.want)
		}
	}
	ev := describe(rawRow{src: srcCred, a: "clone_override", b: "clone", c: "proj", d: "web", e: "none..fedcba987654 overwrite box/x"})
	if len(ev.Parts) != 8 || !ev.Parts[1].ID || ev.Parts[1].Text != "box/x" || !ev.Parts[3].ID || ev.Parts[3].Text != "proj" ||
		ev.Parts[5].ID || ev.Parts[5].Text != "none" || !ev.Parts[7].ID || ev.Parts[7].Text != "fedcba987654" {
		t.Errorf("parts = %+v", ev.Parts)
	}
	// Another kind with the same action keeps the generic line.
	if got := describe(rawRow{src: srcCred, a: "clone_override", b: "token", c: "n", e: "none..fedcba987654 overwrite box/x"}); strings.HasPrefix(got.What, "Allowed") {
		t.Errorf("only clone rows get the sentence: %q", got.What)
	}
}

// The override words the Audit page reads are the clone package's
// Override.What words: one renamed there no longer compiles here, and one
// missing from the map fails. A word added to the clone package must be added
// to this list by hand; nothing catches it here.
func TestCloneOverrideWordsMatchTheClonePackage(t *testing.T) {
	want := []string{clone.OverrideOverwrite, clone.OverrideNoBase, clone.OverrideUnverified, clone.OverrideStaleAncestor, clone.OverrideRewrittenAway}
	if len(cloneOverrideWords) != len(want) {
		t.Fatalf("describe knows %d words, the clone package has %d", len(cloneOverrideWords), len(want))
	}
	for _, w := range want {
		if cloneOverrideWords[w] == "" {
			t.Errorf("no plain words for %q", w)
		}
	}
}

// TestDescribeRecordedAnswers pins the words of each answer #427 records, from
// the detail its writer gives (cmd/culibox, internal/web), and that a shape the
// writer does not write falls back to the plain "<kind> <name> <action>" line.
func TestDescribeRecordedAnswers(t *testing.T) {
	const tip = "fedcba987654"
	for _, c := range []struct {
		name                         string
		action, kind, rowName, actor string
		detail, want                 string
	}{
		{"fetch", "clone_fetch", "clone", "proj", "cli", "0123456789ab.." + tip + " box/x",
			"Fetched box/x of proj from the terminal (0123456789ab.." + tip + ")"},
		{"fetch, new ref", "clone_fetch", "clone", "proj", "cli", "none.." + tip + " box/a/b",
			"Fetched box/a/b of proj from the terminal (none.." + tip + ")"},
		{"fetch, cut name", "clone_fetch", "clone", "proj", "cli", "none.." + tip + " box/long-na…",
			"Fetched box/long-na… of proj from the terminal (none.." + tip + ")"},
		{"fetch, bad tip", "clone_fetch", "clone", "proj", "cli", "none..zz box/x", "clone proj clone fetch"},
		{"fetch, not box", "clone_fetch", "clone", "proj", "cli", "none.." + tip + " main", "clone proj clone fetch"},
		{"override from the CLI", "clone_override", "clone", "proj", "cli", "0123456789ab.." + tip + " overwrite box/x",
			"Allowed box/x of proj home over a refusal (overwrite) · 0123456789ab.." + tip},

		{"vm add rw", "vm_folder_added", "vm", "~/notes", "web", "rw", "Added ~/notes to the box VM folders (read and write)"},
		{"vm add ro", "vm_folder_added", "vm", "~/notes", "cli", "ro", "Added ~/notes to the box VM folders (read only)"},
		{"vm mode", "vm_folder_mode", "vm", "~/notes", "web", "ro", "Changed ~/notes in the box VM folders to read only"},
		{"vm remove", "vm_folder_removed", "vm", "~/notes", "web", "rw", "Removed ~/notes from the box VM folders (it was read and write)"},
		{"vm add, unknown mode", "vm_folder_added", "vm", "~/notes", "web", "xx", "vm ~/notes vm folder added"},
		{"vm apply, none", "vm_folders_applied", "vm", "box-vm", "web", "ended 0 sessions",
			"Restarted the box VM to apply its folders; ended no sessions"},
		{"vm apply, one", "vm_folders_applied", "vm", "box-vm", "web", "ended 1 session: ops",
			"Restarted the box VM to apply its folders; ended 1 session: ops"},
		{"vm apply, old plural", "vm_folders_applied", "vm", "box-vm", "web", "ended 1 sessions: ops",
			"Restarted the box VM to apply its folders; ended 1 session: ops"},
		{"vm apply, two", "vm_folders_applied", "vm", "box-vm", "cli", "ended 2 sessions: a, b",
			"Restarted the box VM to apply its folders; ended 2 sessions: a, b"},
		{"vm start added a data folder", "vm_folders_applied", "vm", "box-vm", "start", "added library-sessions to the stopped box VM at its start; no sessions ended",
			"CuliBox added its own folder library-sessions to the box VM at its start; no sessions ended"},
		{"vm start added two data folders", "vm_folders_applied", "vm", "box-vm", "start", "added library-sessions, tools/store to the stopped box VM at its start; no sessions ended",
			"CuliBox added its own folders library-sessions, tools/store to the box VM at its start; no sessions ended"},
		{"vm start, malformed", "vm_folders_applied", "vm", "box-vm", "start", "added to the stopped box VM at its start; no sessions ended", "vm box-vm vm folders applied"},
		{"vm apply, malformed", "vm_folders_applied", "vm", "box-vm", "web", "ended many", "vm box-vm vm folders applied"},

		{"host ack, keeps and drops", "host_bindings_ack", "session", "work", "web", "work-3 · keeps: AWS,GitHub · drops: context paths",
			"Started work-3 on Host with its AWS and GitHub bindings as defaults; dropped context paths"},
		{"host ack, one keep", "host_bindings_ack", "session", "work", "web", "work-5 · keeps: token",
			"Started work-5 on Host with its token binding as defaults"},
		{"host ack, three keeps", "host_bindings_ack", "session", "work", "web", "w-1 · keeps: AWS,GitHub,token",
			"Started w-1 on Host with its AWS, GitHub and token bindings as defaults"},
		{"host ack, drops only", "host_bindings_ack", "session", "work", "bearer", `work-4 · drops: context paths,"x" option`,
			`Started work-4 on Host; dropped context paths, "x" option`},
		{"host ack, escaped id", "host_bindings_ack", "session", "a b", "web", "a%20b-2 · keeps: AWS",
			"Started a b-2 on Host with its AWS binding as defaults"},
		{"host ack, no lists", "host_bindings_ack", "session", "work", "web", "work-3", "session work host bindings ack"},
		{"host ack, saved as Host", "host_bindings_ack", "session", "work", "web", "s1 · saved as Host · keeps: token",
			"Started s1 on Host with its token binding as defaults (saved as Host)"},
		{"host ack, picked at start", "host_bindings_ack", "session", "work", "web", "s1 · picked at start · keeps: token",
			"Started s1 on Host with its token binding as defaults (picked at start)"},
		{"host ack, picked at start with drops", "host_bindings_ack", "session", "work", "web", "s1 · picked at start · keeps: AWS,GitHub · drops: context paths",
			"Started s1 on Host with its AWS and GitHub bindings as defaults; dropped context paths (picked at start)"},
		{"host ack, saved, drops only", "host_bindings_ack", "session", "work", "web", "s1 · saved as Host · drops: context paths",
			"Started s1 on Host; dropped context paths (saved as Host)"},
		{"host ack, a source and no lists", "host_bindings_ack", "session", "work", "web", "s1 · saved as Host", "session work host bindings ack"},

		{"host login", "host_login", "session", "claude", "web", "claude-2 · account work",
			"Logged in on this machine for account work (session claude-2)"},
		{"host login, malformed", "host_login", "session", "claude", "web", "claude-2", "session claude host login"},

		{"login set aside", "login_set_aside", "session", "claude", "web", "claude-2 · account default",
			"Set this machine's own login aside for the saved token (session claude-2)"},
		{"login set aside, malformed", "login_set_aside", "session", "claude", "web", "claude-2", "session claude login set aside"},
		{"login taken back", "login_taken_back", "account", "default", "web", "", "Went back to this machine's own login for Host sessions"},
		{"login taken back, a new one", "login_taken_back", "account", "default", "culibox", "new login", "Went back to this machine's own login for Host sessions: a new login was found"},
		{"login taken back, no token", "login_taken_back", "account", "default", "web", "token removed", "Went back to this machine's own login for Host sessions: the saved token was removed"},

		{"end, both", "session_end_not_home", "session", "w", "web", "w-9 · 2 branches not home, 3 files not committed",
			"Ended w-9 with 2 branches not home, 3 files not committed"},
		{"end, singular", "session_end_not_home", "session", "w", "web", "w-9 · 1 branch not home, 1 file not committed",
			"Ended w-9 with 1 branch not home, 1 file not committed"},
		{"end, old plural", "session_end_not_home", "session", "w", "web", "w-9 · 1 branches not home, 1 files not committed",
			"Ended w-9 with 1 branch not home, 1 file not committed"},
		{"end, files only", "session_end_not_home", "session", "w", "web", "w-9 · 0 branches not home, 1 file not committed",
			"Ended w-9 with 1 file not committed"},
		{"end, a floor", "session_end_not_home", "session", "w", "cli", "w-9 · 1 branch not home, 40+ files not committed",
			"Ended w-9 with 1 branch not home, 40+ files not committed"},
		{"end, a floor of one", "session_end_not_home", "session", "w", "cli", "w-9 · 0 branches not home, 1+ files not committed",
			"Ended w-9 with 1+ files not committed"},
		{"end, malformed", "session_end_not_home", "session", "w", "web", "w-9 · lots not home", "session w session end not home"},

		{"resume", "session_resume", "session", "w", "web", "w-9 · aaaa-1 · box:0123456789ab", "Resumed a past conversation (aaaa-1) in w"},
		{"resume, malformed", "session_resume", "session", "w", "web", "w-9 · aaaa-1", "session w session resume"},

		{"link open", "link_answer", "link", "github.com", "web", "open", "Opened a link to github.com"},
		{"link warned", "link_answer", "link", "github.com", "web", "open-warned", "Opened a link to github.com (warned)"},
		{"link cancel", "link_answer", "link", "github.com", "web", "cancel", "Cancelled a link to github.com"},
		{"link, unknown answer", "link_answer", "link", "github.com", "web", "maybe", "link github.com link answer"},
		{"link cut", "link_answer_cut", "link", "", "culibox", "9880 answers not recorded",
			"Dropped 9880 link answers in that hour (the hourly limit)"},
		{"link cut, one", "link_answer_cut", "link", "", "culibox", "1 answer not recorded",
			"Dropped 1 link answer in that hour (the hourly limit)"},
		{"link cut, old plural", "link_answer_cut", "link", "", "culibox", "1 answers not recorded",
			"Dropped 1 link answer in that hour (the hourly limit)"},
		{"link cut, malformed", "link_answer_cut", "link", "", "culibox", "some", "link link answer cut"},

		// The same action under another kind keeps the generic line.
		{"fetch, other kind", "clone_fetch", "token", "n", "web", "none.." + tip + " box/x", "token n clone fetch"},
		{"login, other kind", "host_login", "token", "n", "web", "a · account b", "token n host login"},
	} {
		ev := describe(rawRow{src: srcCred, a: c.action, b: c.kind, c: c.rowName, d: c.actor, e: c.detail})
		if ev.What != c.want || ev.Kind != KindSettings {
			t.Errorf("%s: What = %q kind %q, want %q", c.name, ev.What, ev.Kind, c.want)
		}
		if joined := joinParts(ev.Parts); ev.Parts != nil && joined != ev.What {
			t.Errorf("%s: parts spell %q, not %q", c.name, joined, ev.What)
		}
	}
	// The terminal's rows show who wrote them as recorded; the page's, as "you".
	if ev := describe(rawRow{src: srcCred, a: "vm_folder_added", b: "vm", c: "~/n", d: "web", e: "ro"}); ev.Actor != "you" {
		t.Errorf("web actor = %q", ev.Actor)
	}
	if ev := describe(rawRow{src: srcCred, a: "clone_fetch", b: "clone", c: "p", d: "cli", e: "none..fedcba987654 box/x"}); ev.Actor != "cli" {
		t.Errorf("cli actor = %q", ev.Actor)
	}
	// An id and a folder are identifiers; the words around them are not.
	ev := describe(rawRow{src: srcCred, a: "session_end_not_home", b: "session", c: "w", d: "web", e: "w-9 · 1 branch not home"})
	if len(ev.Parts) != 3 || ev.Parts[1].Text != "w-9" || !ev.Parts[1].ID {
		t.Errorf("parts = %+v", ev.Parts)
	}
}

// TestDescribeLibraryRows pins the lines of the Library's rows: an entry added
// or removed (kind library) and a project's Library list changing (action
// library on kind profile). Rows are written as the web layer writes them.
func TestDescribeLibraryRows(t *testing.T) {
	s := newSeeder(t)
	for i, row := range [][5]string{
		{"created", "library", "skill/pre-flight", "web", "github.com/o/r skills/pre-flight @ a1b2c3d (v1.2.0)"},
		{"created", "library", "mcp/docs-kb", "web", "docs.example.com @ live service"},
		{"deleted", "library", "skill/pre-flight", "bearer", "github.com/o/r skills/pre-flight @ a1b2c3d"},
		{"library", "profile", "infra-prod", "web", "on: mcp/grafana, skill/pre-flight"},
		{"library", "profile", "infra-dev", "web", "on: nothing"},
		{"library", "token", "other", "web", "on: kept off the page"},
	} {
		if _, err := s.raw.Exec(`INSERT INTO cred_audit (ts, action, kind, name, actor, detail) VALUES (?, ?, ?, ?, ?, ?)`,
			1_800_000_001+i, row[0], row[1], row[2], row[3], row[4]); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.open().Query(Query{From: 1_800_000_000, To: 1_800_000_010, Limit: 10})
	if err != nil || len(p.Events) != 6 {
		t.Fatalf("%+v %v", p, err)
	}
	// Newest first.
	want := []struct{ what, actor string }{
		{"token other library", "you"},
		{"Library of infra-dev changed · on: nothing", "you"},
		{"Library of infra-prod changed · on: mcp/grafana, skill/pre-flight", "you"},
		{"Removed from the library: skill/pre-flight · github.com/o/r skills/pre-flight @ a1b2c3d", "API token"},
		{"Added to the library: mcp/docs-kb · docs.example.com @ live service", "you"},
		{"Added to the library: skill/pre-flight · github.com/o/r skills/pre-flight @ a1b2c3d (v1.2.0)", "you"},
	}
	for i, w := range want {
		e := p.Events[i]
		if e.What != w.what || e.Actor != w.actor || e.Kind != KindSettings {
			t.Errorf("event %d = %q by %q kind %q, want %q by %q", i, e.What, e.Actor, e.Kind, w.what, w.actor)
		}
	}
	if parts := p.Events[2].Parts; len(parts) != 4 || !parts[1].ID || parts[1].Text != "infra-prod" {
		t.Errorf("parts = %+v", parts)
	}
	if parts := p.Events[5].Parts; len(parts) != 3 || !parts[1].ID || parts[1].Text != "skill/pre-flight" {
		t.Errorf("parts = %+v", parts)
	}
	// A row without a detail has no trailing dot.
	if got := describe(rawRow{src: srcCred, a: "created", b: "library", c: "mcp/x", d: "web"}); got.What != "Added to the library: mcp/x" {
		t.Errorf("no detail: %q", got.What)
	}
	// A kind is printed as it is stored.
	if got := describe(rawRow{src: srcCred, a: "created", b: "library", c: "tool/opentofu", d: "web", e: "github.com @ 1.2.3"}); got.What != "Added to the library: tool/opentofu · github.com @ 1.2.3" {
		t.Errorf("a tool: %q", got.What)
	}
}

// A folder of programs has no version: its row is its path.
func TestDescribeLibraryFolder(t *testing.T) {
	for action, want := range map[string]string{
		"created": "Added to the library: folder/my-tools · /srv/my tools",
		"deleted": "Removed from the library: folder/my-tools · /srv/my tools",
	} {
		if got := describe(rawRow{src: srcCred, a: action, b: "library", c: "folder/my-tools", d: "web", e: "/srv/my tools"}); got.What != want {
			t.Errorf("%s: %q, want %q", action, got.What, want)
		}
	}
}

// An exchange row reads "MCP <entry> · <host> · <bytes> · <ms> ms · <word>". The
// slots are a=entry b=host c=outcome n1=bytes up + down n2=ms n3=status.
func TestDescribeMCPRow(t *testing.T) {
	row := func(outcome string, bytes, ms, status int64) rawRow {
		return rawRow{src: srcMCP, session: "s1", a: "linear", b: "mcp.linear.app", c: outcome, n1: bytes, n2: ms, n3: status}
	}
	for _, c := range []struct {
		outcome       string
		bytes, ms, st int64
		want          string
	}{
		{"mcp_ok", 2100, 40, 0, "MCP linear · mcp.linear.app · 2.1 KB · 40 ms · ok"},
		{"mcp_ok", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · ok"},
		{"mcp_ok", 3 << 20, 1534, 0, "MCP linear · mcp.linear.app · 3 MB · 1534 ms · ok"},
		{"mcp_token_refused", 90, 12, 401, "MCP linear · mcp.linear.app · 90 B · 12 ms · refused by the server"},
		{"mcp_upstream_status", 90, 12, 502, "MCP linear · mcp.linear.app · 90 B · 12 ms · the server answered 502"},
		{"mcp_upstream_status", 90, 12, 0, "MCP linear · mcp.linear.app · 90 B · 12 ms · the server answered with an error"},
		{"mcp_removed", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · removed from the library"},
		{"mcp_changed", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · changed in the library"},
		{"mcp_token_missing", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · token missing"},
		{"mcp_token_host", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · token no longer lists the host"},
		{"mcp_store_locked", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · store locked"},
		{"mcp_store_unavailable", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · store unavailable"},
		{"mcp_private_address", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · private address"},
		{"mcp_redirect", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · redirect"},
		{"mcp_too_large", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · too large"},
		{"mcp_timeout", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · timed out"},
		{"mcp_reflected", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · reply held back"},
		{"mcp_busy", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · too many at once"},
		{"mcp_cancelled", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · cancelled"},
		{"mcp_bad_line", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · bad line"},
		{"mcp_session_end", 0, 0, 204, "MCP linear · mcp.linear.app · 0 B · 0 ms · session ended"},
		{"mcp_some_new_word", 0, 0, 0, "MCP linear · mcp.linear.app · 0 B · 0 ms · some new word"},
	} {
		ev := describe(row(c.outcome, c.bytes, c.ms, c.st))
		if ev.What != c.want {
			t.Errorf("%s: What = %q, want %q", c.outcome, ev.What, c.want)
		}
		if ev.Kind != KindCredential || ev.Provider != "mcp" || ev.Outcome != c.outcome || ev.Session != "s1" {
			t.Errorf("%s: event = %+v", c.outcome, ev)
		}
		if strings.Join(partTexts(ev.Parts), "") != ev.What {
			t.Errorf("%s: parts %+v do not spell What", c.outcome, ev.Parts)
		}
		// The outcome words carry no capitalised word (the size unit is not one).
		word := strings.SplitN(ev.What, " ms · ", 2)[1]
		for _, w := range strings.Fields(word) {
			if w != "" && w[0] >= 'A' && w[0] <= 'Z' {
				t.Errorf("%s: capitalised word %q in %q", c.outcome, w, ev.What)
			}
		}
	}
	ev := describe(row("mcp_ok", 1, 1, 0))
	if len(ev.Parts) < 4 || ev.Parts[0].ID || !ev.Parts[2].ID || ev.Parts[2].Text != "linear" || !ev.Parts[4].ID || ev.Parts[4].Text != "mcp.linear.app" {
		t.Errorf("entry and host are not set apart as identifiers: %+v", ev.Parts)
	}
	// A token-shaped entry name is masked like every other free-text slot.
	r := row("mcp_ok", 1, 1, 0)
	r.a = "ghp_" + strings.Repeat("a", 36)
	if ev := describe(r); strings.Contains(ev.What, r.a) {
		t.Errorf("unmasked: %q", ev.What)
	}
}

func partTexts(ps []Part) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Text)
	}
	return out
}

// A row with no outcome word has no trailing separator.
func TestDescribeMCPRowWithoutOutcome(t *testing.T) {
	ev := describe(rawRow{src: srcMCP, a: "linear", b: "mcp.linear.app", n1: 5, n2: 7})
	if want := "MCP linear · mcp.linear.app · 5 B · 7 ms"; ev.What != want {
		t.Errorf("What = %q, want %q", ev.What, want)
	}
}

// A refused MCP stream is a credential row of provider mcp: it reads "MCP
// <entry>", never as an AWS row.
func TestDescribeRefusedMCPStream(t *testing.T) {
	s := newSeeder(t)
	at := time.Unix(1_800_000_001, 0)
	if err := s.b.Record(broker.Row{Time: at, SessionID: "s1", Provider: broker.ProviderMCP, Entry: "linear",
		Outcome: broker.OutcomeDeniedScope, Error: "library entry not loaded"}); err != nil {
		t.Fatal(err)
	}
	p, err := s.open().Query(Query{From: at.Unix(), To: at.Unix(), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Events) != 1 {
		t.Fatalf("events %+v", p.Events)
	}
	if e := p.Events[0]; e.Kind != "credential" || e.What != "MCP linear" || e.Provider != broker.ProviderMCP || e.Outcome != "denied_scope" {
		t.Fatalf("event %+v", e)
	}
}

// TestDescribeLibrarySwitch pins the lines of an update, a go back and a closed
// "What is new" (#446) (Words
// W39), written as the web layer writes them (libraryUpdateDetail).
func TestDescribeLibrarySwitch(t *testing.T) {
	for _, c := range []struct{ action, detail, want string }{
		{"updated", "github.com/o/r skills/x @ aaaaaaa (v1.0.0) to bbbbbbb (v1.1.0)",
			"Updated in the library: skill/x · github.com/o/r skills/x @ aaaaaaa (v1.0.0) to bbbbbbb (v1.1.0)"},
		{"went_back", "github.com/o/r skills/x @ bbbbbbb (v1.1.0) to aaaaaaa (v1.0.0)",
			"Went back in the library: skill/x · github.com/o/r skills/x @ bbbbbbb (v1.1.0) to aaaaaaa (v1.0.0)"},
		{"went_back", "", "Went back in the library: skill/x"},
		{"declined", "github.com/o/r skills/x @ aaaaaaa (v1.0.0) to bbbbbbb (v1.1.0)",
			"Not updated in the library: skill/x · github.com/o/r skills/x @ aaaaaaa (v1.0.0) to bbbbbbb (v1.1.0)"},
		{"declined", "", "Not updated in the library: skill/x"},
	} {
		ev := describe(rawRow{src: srcCred, a: c.action, b: "library", c: "skill/x", d: "web", e: c.detail})
		if ev.What != c.want || ev.Kind != KindSettings {
			t.Errorf("%s: %q kind %q, want %q", c.action, ev.What, ev.Kind, c.want)
		}
		if len(ev.Parts) < 2 || !ev.Parts[1].ID || ev.Parts[1].Text != "skill/x" {
			t.Errorf("%s: parts = %+v", c.action, ev.Parts)
		}
	}
}

// TestDescribeAppRows pins the lines of the apps lifecycle rows (kind app, name
// "<project>/<app>"), written as apps.Service writes them.
func TestDescribeAppRows(t *testing.T) {
	for _, c := range []struct {
		action, name, detail, want string
	}{
		{"app_enable", "infra-prod/cost-watch", "v1.0.0 · needs 0123456789ab · conn prod (1234…)", "Turned on app cost-watch in project infra-prod · v1.0.0 · needs 0123456789ab · conn prod (1234…)"},
		{"app_reconfirm", "infra-prod/cost-watch", "v1.0.0 to v1.1.0", "Confirmed the new needs of app cost-watch in project infra-prod · v1.0.0 to v1.1.0"},
		{"app_upgrade", "infra-prod/cost-watch", "v1.0.0 to v1.0.1", "Upgraded app cost-watch in project infra-prod · v1.0.0 to v1.0.1"},
		{"app_disable", "infra-prod/cost-watch", "", "Turned off app cost-watch in project infra-prod"},
		{"app_delete", "infra-prod/cost-watch", "3 runs, 2 reports", "Deleted app cost-watch in project infra-prod with its data · 3 runs, 2 reports"},
		{"app_ceiling_raise", "infra-prod/cost-watch", "2026-12 to $10.00", "Raised the paid-API ceiling of app cost-watch in project infra-prod · 2026-12 to $10.00"},
		{"app_paused", "infra-prod/cost-watch", "needs to be confirmed again: v1.1.0 asks for more", "Paused app cost-watch in project infra-prod · needs to be confirmed again: v1.1.0 asks for more"},
		{"app_resumed", "infra-prod/cost-watch", "a new month started", "Resumed app cost-watch in project infra-prod · a new month started"},
		{"app_run_now", "infra-prod/cost-watch", "refused: Run now is limited to 3 runs a day, and today's are used; the schedule still runs", "Run now of app cost-watch in project infra-prod · refused: Run now is limited to 3 runs a day, and today's are used; the schedule still runs"},
		{"app_sign_in_needed", "infra-prod/cost-watch", "Sign in before Monday 07:00 (AWS connection sbx)", "Sign-in needed for app cost-watch in project infra-prod · Sign in before Monday 07:00 (AWS connection sbx)"},
		{"app_approved", "infra-prod/cost-watch", "trial run 0123456789abcdef · needs 9eb26ab97851", "Approved the trial of app cost-watch in project infra-prod · trial run 0123456789abcdef · needs 9eb26ab97851"},
		{"app_permission_asked", "infra-prod/cost-watch", "request 0123456789abcdef · 90 days from the approval", "Asked for the approval of app cost-watch in project infra-prod · request 0123456789abcdef · 90 days from the approval"},
		{"app_permission_renewed", "infra-prod/cost-watch", "request 0123456789abcdef · until 24 Mar 2027", "Renewed the approval of app cost-watch in project infra-prod · request 0123456789abcdef · until 24 Mar 2027"},
		{"app_permission_ended", "infra-prod/cost-watch", "request 0123456789abcdef · until 24 Mar 2027", "The approval ended for app cost-watch in project infra-prod · request 0123456789abcdef · until 24 Mar 2027"},
		{"app_permission_void", "infra-prod/cost-watch", "request 0123456789abcdef", "The approval no longer holds for app cost-watch in project infra-prod · request 0123456789abcdef"},
		{"app_permission_narrowed", "infra-prod/cost-watch", "request 0123456789abcdef", "AWS limits the sign-in to the reads of app cost-watch in project infra-prod · request 0123456789abcdef"},
		{"app_write_asked", "infra-prod/cost-watch", "request 0123456789abcdef · commit c1", "Asked to make a change with app cost-watch in project infra-prod · request 0123456789abcdef · commit c1"},
		{"app_write_approved", "infra-prod/cost-watch", "request 0123456789abcdef · commit c1", "Approved a change of app cost-watch in project infra-prod · request 0123456789abcdef · commit c1"},
		{"app_write_refused", "infra-prod/cost-watch", "request 0123456789abcdef · a no in culibox", "Said no to a change of app cost-watch in project infra-prod · request 0123456789abcdef · a no in culibox"},
		{"app_write_used", "infra-prod/cost-watch", "request 0123456789abcdef · commit c1", "Started an approved change of app cost-watch in project infra-prod · request 0123456789abcdef · commit c1"},
		{"app_write_void", "infra-prod/cost-watch", "request 0123456789abcdef · the app was turned off", "Took back an open change of app cost-watch in project infra-prod · request 0123456789abcdef · the app was turned off"},
		{"app_write_ended", "infra-prod/cost-watch", "request 0123456789abcdef", "The approval ended for a change of app cost-watch in project infra-prod · request 0123456789abcdef"},
		{"app_permission_not_narrowed", "infra-prod/cost-watch", "request 0123456789abcdef", "Accepted that AWS does not limit the sign-in to the reads of app cost-watch in project infra-prod · request 0123456789abcdef"},
		{"app_run_trial", "infra-prod/cost-watch", "started · 1 of 3 today", "Run trial of app cost-watch in project infra-prod · started · 1 of 3 today"},
		{"app_paid_uncounted", "infra-prod/cost-watch", "paused already (budget_ceiling)", "Paid requests not counted for app cost-watch in project infra-prod · paused already (budget_ceiling)"},
		{"app_schedule", "infra-prod/cost-watch", "07:00 to 08:30", "Changed the run time of app cost-watch in project infra-prod · 07:00 to 08:30"},
		{"app_open_session", "infra-prod/cost-watch", "step think of run 0123456789abcdef", "Open session from a run of app cost-watch in project infra-prod · step think of run 0123456789abcdef"},
		{"app_feedback", "infra-prod/cost-watch", "finding untagged-ec2 on run 0123456789abcdef: planned", "Marked a finding of app cost-watch in project infra-prod · finding untagged-ec2 on run 0123456789abcdef: planned"},
		{"app_skill_write", "infra-prod/cost-watch", "finding f1: skill release-notes, 0123456 to 89abcde", "Wrote a suggestion into a skill with app cost-watch in project infra-prod · finding f1: skill release-notes, 0123456 to 89abcde"},
		{"app_skill_undo", "infra-prod/cost-watch", "finding f1: skill release-notes, 89abcde to 0123456", "Undid a change of a skill made with app cost-watch in project infra-prod · finding f1: skill release-notes, 89abcde to 0123456"},
		{"app_skill_failed", "infra-prod/cost-watch", "finding f1: skill release-notes, 0123456 to 89abcde: not written", "Could not change a skill with app cost-watch in project infra-prod · finding f1: skill release-notes, 0123456 to 89abcde: not written"},
		{"app_refused", "infra-prod/cost-watch", "turn on: needs this page's signed-in browser session", "Refused a change to app cost-watch in project infra-prod · turn on: needs this page's signed-in browser session"},
	} {
		got := describe(rawRow{src: srcCred, a: c.action, b: "app", c: c.name, d: "web", e: c.detail})
		if got.What != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.action, got.What, c.want)
		}
		if got.Kind != KindSettings || got.Actor != "you" {
			t.Errorf("%s: kind %q actor %q", c.action, got.Kind, got.Actor)
		}
		if len(got.Parts) < 3 || !got.Parts[1].ID || got.Parts[1].Text != "cost-watch" {
			t.Errorf("%s: parts %+v", c.action, got.Parts)
		}
	}
	// A name without a project reads as the app alone, and an unknown action
	// falls back to the generic line.
	if got := describe(rawRow{src: srcCred, a: "app_disable", b: "app", c: "solo", d: "web"}); got.What != "Turned off app solo" {
		t.Errorf("no project: %q", got.What)
	}
	if got := describe(rawRow{src: srcCred, a: "app_not_known_yet", b: "app", c: "p/a", d: "web"}); !strings.Contains(got.What, "p/a") {
		t.Errorf("unknown action: %q", got.What)
	}
}

// The rows of the tool store. A check has no entry yet, so its row names none.
func TestDescribeLibraryTools(t *testing.T) {
	for _, c := range []struct{ action, name, detail, want string }{
		{"uninstalled", "tool/tofu", "github.com @ 1.2.3", "Uninstalled: tool/tofu · github.com @ 1.2.3"},
		{"install_started", "tool/tofu", "1.2.3 · amd64", "Install started: tool/tofu · 1.2.3 · amd64"},
		{"installed", "tool/tofu", "1.2.3 · amd64", "Installed: tool/tofu · 1.2.3 · amd64"},
		{"install_failed", "tool/tofu", "1.2.3 · amd64 · checksum", "Install failed: tool/tofu · 1.2.3 · amd64 · checksum"},
		{"install_cancelled", "tool/tofu", "1.2.3 · amd64 · cancelled", "Install cancelled: tool/tofu · 1.2.3 · amd64 · cancelled"},
		{"uninstall_failed", "tool/tofu", "github.com @ 1.2.3", "Could not finish the uninstall: tool/tofu · github.com @ 1.2.3"},
		{"create_failed", "tool/tofu", "github.com @ 1.2.3", "Could not add to the library: tool/tofu · github.com @ 1.2.3"},
		{"delete_failed", "tool/tofu", "github.com @ 1.2.3", "Could not remove from the library: tool/tofu · github.com @ 1.2.3"},
		{"check_started", "tool", "amd64", "Check of a download started · amd64"},
		{"checked", "tool", "amd64", "Check of a download finished · amd64"},
		{"check_failed", "tool", "amd64 · checksum", "Check of a download failed · amd64 · checksum"},
		{"check_cancelled", "tool", "amd64 · cancelled", "Check of a download cancelled · amd64 · cancelled"},
	} {
		ev := describe(rawRow{src: srcCred, a: c.action, b: "library", c: c.name, d: "web", e: c.detail})
		if ev.What != c.want || ev.Kind != KindSettings {
			t.Errorf("%s: %q kind %q, want %q", c.action, ev.What, ev.Kind, c.want)
		}
	}
}

// The rows of combining claude-box into default say it in plain words; the
// outcome stays the stored action.
func TestDescribeAccountCombine(t *testing.T) {
	const counts = "chats=2 waiting=1 taken=0 kept_aside=0 notes_left=0 done="
	for _, tc := range []struct{ action, detail, want string }{
		{"account_combine", "", "account claude-box combined with default"},
		{"account_keep_separate", "", "account claude-box kept separate from default"},
		{"account_combine_result", counts + "true", "account claude-box combine finished"},
		{"account_combine_result", counts + "false", "account claude-box combine not finished yet"},
		{"updated", "", "account claude-box updated"},
	} {
		ev := describe(rawRow{src: srcCred, a: tc.action, b: "account", c: "claude-box", d: "web", e: tc.detail})
		if ev.What != tc.want || ev.Outcome != tc.action || ev.Kind != KindSettings {
			t.Errorf("%s %q: %q, outcome %q, kind %q; want %q", tc.action, tc.detail, ev.What, ev.Outcome, ev.Kind, tc.want)
		}
		if len(ev.Parts) != 3 || !ev.Parts[1].ID || ev.Parts[1].Text != "claude-box" {
			t.Errorf("%s: parts %+v, want the name as an identifier", tc.action, ev.Parts)
		}
	}
	// Another kind with such an action keeps the plain line.
	if ev := describe(rawRow{src: srcCred, a: "account_combine", b: "token", c: "x", d: "web"}); ev.What != "token x account combine" {
		t.Errorf("another kind: %q", ev.What)
	}
}

// Deleting a branch whose work is nowhere else is its own action, and its line
// is not the merged delete's.
func TestDescribeCloneDiscardBoxBranch(t *testing.T) {
	tip := "0123456789abcdef0123456789abcdef01234567"
	for _, c := range []struct {
		name, action, detail, want string
	}{
		{"discarded", "clone_discard_box_branch", tip + " box/fix-1 /home/u/repo", "box/fix-1 deleted from proj with work not on main · tip 0123456789ab"},
		{"failed", "clone_discard_box_branch_failed", "nothing deleted: box/fix-1: moved", "Deleting a box/* branch of proj failed: nothing deleted"},
		{"not confirmed", "clone_discard_box_branch_failed", "not confirmed: box/fix-1: check the repo", "Deleting a box/* branch of proj failed: check the repo"},
		{"malformed", "clone_discard_box_branch", "box/x /home/u/repo", "clone proj clone discard box branch"},
	} {
		ev := describe(rawRow{src: srcCred, a: c.action, b: "clone", c: "proj", d: "web", e: c.detail})
		if ev.What != c.want || ev.Kind != KindSettings || ev.Actor != "you" {
			t.Errorf("%s: What = %q kind %q actor %q, want %q", c.name, ev.What, ev.Kind, ev.Actor, c.want)
		}
	}
}

func TestDescribeUnattendedRows(t *testing.T) {
	for action, want := range map[string]string{
		"unattended_start":     "Set up running apps without a sign-in on connection sandbox · setup 0a1b2c3d",
		"unattended_test":      "Tried an app's role without a sign-in on connection sandbox · setup 0a1b2c3d",
		"unattended_on":        "Turned on running apps without a sign-in on connection sandbox · setup 0a1b2c3d",
		"unattended_on_undone": "Did not turn on running apps without a sign-in on connection sandbox · setup 0a1b2c3d",
		"unattended_off":       "Turned off running apps without a sign-in on connection sandbox · setup 0a1b2c3d",
		"unattended_broken":    "Stopped running apps without a sign-in on connection sandbox · setup 0a1b2c3d",
		"unattended_mended":    "Started again running apps without a sign-in on connection sandbox · setup 0a1b2c3d",
		"unattended_recovered": "Cleared up after a stop while turning on running apps without a sign-in on connection sandbox · setup 0a1b2c3d",
	} {
		got := describe(rawRow{src: srcCred, a: action, b: "unattended", c: "sandbox", d: "web", e: "setup 0a1b2c3d"})
		if got.What != want || got.Kind != KindSettings {
			t.Errorf("%s:\n got %q (%s)\nwant %q", action, got.What, got.Kind, want)
		}
	}
}
