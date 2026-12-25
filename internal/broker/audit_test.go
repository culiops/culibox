package broker

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/culiops/culibox/internal/secretstore"
)

// m3aSchema is the audit schema as M3a/M3c shipped it (before the elevated
// column and approval_audit), so tests keep describing an old store.
const m3aSchema = `
CREATE TABLE IF NOT EXISTS credential_audit (
  id INTEGER PRIMARY KEY,
  ts INTEGER NOT NULL,
  session_id TEXT NOT NULL,
  profile TEXT NOT NULL DEFAULT '',
  account_id TEXT NOT NULL DEFAULT '',
  role_arn TEXT NOT NULL DEFAULT '',
  source_identity TEXT NOT NULL DEFAULT '',
  scope_hash TEXT NOT NULL DEFAULT '',
  expires INTEGER NOT NULL DEFAULT 0,
  outcome TEXT NOT NULL,
  error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_audit_session ON credential_audit(session_id, ts);
`

func TestAuditRecordAndReadBack(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	t0 := time.Unix(1_800_000_000, 0)
	for i, o := range []Outcome{OutcomeMinted, OutcomeSSOExpired, OutcomeMinted} {
		if err := a.Record(Row{Time: t0.Add(time.Duration(i) * time.Minute), SessionID: "claude-3", Profile: "c",
			AccountID: "210987654321", RoleARN: "arn:aws:iam::210987654321:role/agentbox-agent",
			SourceIdentity: "agentbox-claude-3", ScopeHash: "abc", Expires: t0.Add(15 * time.Minute), Outcome: o}); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Record(Row{Time: t0, SessionID: "other", Outcome: OutcomeMinted}); err != nil {
		t.Fatal(err)
	}
	rows, err := a.ForSession("claude-3", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Outcome != OutcomeMinted || rows[1].Outcome != OutcomeSSOExpired || !rows[0].Time.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("rows: %+v", rows)
	}
}

// An audit.db written by M3a/M3c has no elevated column; opening it must add
// one without touching existing rows, and opening twice must not fail.
func TestOpenAddsTheElevatedColumnToAnOldStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(m3aSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO credential_audit (ts, session_id, outcome) VALUES (1, 'old-1', 'minted')`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	for i := 0; i < 2; i++ {
		a, err := OpenAudit(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		a.Close()
	}
	a, err := OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	rows, err := a.ForSession("old-1", 10)
	if err != nil || len(rows) != 1 || rows[0].Elevated {
		t.Fatalf("old row: %+v %v", rows, err)
	}
	if err := a.Record(Row{Time: time.Unix(2, 0), SessionID: "new-1", Outcome: OutcomeMinted, Elevated: true}); err != nil {
		t.Fatal(err)
	}
	rows, _ = a.ForSession("new-1", 10)
	if len(rows) != 1 || !rows[0].Elevated {
		t.Fatalf("elevated did not round-trip: %+v", rows)
	}
}

// An older binary opening a migrated store keeps working: its INSERT names its
// columns and the new one has a default.
func TestOldBinaryInsertStillWorksOnAMigratedStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	a, err := OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err := a.db.Exec(`INSERT INTO credential_audit
		(ts, session_id, profile, account_id, role_arn, source_identity, scope_hash, expires, outcome, error)
		VALUES (1,'old-2','','','','','',0,'minted','')`); err != nil {
		t.Fatal(err)
	}
	rows, err := a.ForSession("old-2", 10)
	if err != nil || len(rows) != 1 || rows[0].Elevated {
		t.Fatalf("rows: %+v %v", rows, err)
	}
}

func TestApprovalRowsAreStored(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	until := time.Unix(1_800_003_600, 0)
	in := ApprovalRow{Time: time.Unix(1_800_000_000, 0), SessionID: "aws-1", Profile: "aws", AccountID: "210987654321",
		RoleARN: "arn:aws:iam::210987654321:role/agentbox-agent-write", Action: ActionGranted, Until: until,
		Minutes: 60, Reason: "apply vpc", Cred: "cookie"}
	if err := a.RecordApproval(in); err != nil {
		t.Fatal(err)
	}
	var ts, u int64
	var sid, act, cred, reason string
	var min int
	err = a.db.QueryRow(`SELECT ts, session_id, action, until, minutes, reason, cred FROM approval_audit`).Scan(&ts, &sid, &act, &u, &min, &reason, &cred)
	if err != nil || ts != 1_800_000_000 || sid != "aws-1" || act != "granted" || u != until.Unix() || min != 60 || reason != "apply vpc" || cred != "cookie" {
		t.Fatalf("row: %d %s %s %d %d %q %s %v", ts, sid, act, u, min, reason, cred, err)
	}
}

// A zero Until is stored as 0, and Reason/Error are one line and bounded.
func TestApprovalRowSanitizesAndStoresZeroUntilAsZero(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	long := make([]byte, 5000)
	for i := range long {
		long[i] = 'x'
	}
	if err := a.RecordApproval(ApprovalRow{Time: time.Unix(5, 0), SessionID: "s", Action: ActionRefused,
		Reason: "line one\nline two\t end", Error: string(long)}); err != nil {
		t.Fatal(err)
	}
	var u int64
	var reason, errStr string
	if err := a.db.QueryRow(`SELECT until, reason, error FROM approval_audit`).Scan(&u, &reason, &errStr); err != nil {
		t.Fatal(err)
	}
	if u != 0 || reason != "line one line two end" || len(errStr) > maxErrLen+len("…") {
		t.Fatalf("until=%d reason=%q len(error)=%d", u, reason, len(errStr))
	}
}

// Plan correction 17: a failed approval write must be visible to the caller.
func TestRecordApprovalReturnsTheWriteError(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	if err := a.RecordApproval(ApprovalRow{Time: time.Unix(1, 0), SessionID: "s", Action: ActionGranted}); err == nil {
		t.Fatal("RecordApproval on a closed store returned nil; a caller could not fail closed")
	}
}

// Prove: an approval row holds identifiers and the human's reason, never a
// credential, token or nonce (Entry is a connection name). Pinned on the type, so a new field is a decision.
func TestApprovalRowCarriesNoSecrets(t *testing.T) {
	want := []string{"Time", "SessionID", "Profile", "AccountID", "RoleARN", "Action", "Until", "Minutes", "Reason", "Cred", "Error", "Entry", "Guardrail"}
	ty := reflect.TypeOf(ApprovalRow{})
	var got []string
	for i := 0; i < ty.NumField(); i++ {
		got = append(got, ty.Field(i).Name)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ApprovalRow fields %v, want %v", got, want)
	}
}

// approvalActions returns a session's approval rows' actions in write order.
func approvalActions(t *testing.T, a *Audit, sid string) []string {
	t.Helper()
	rows, err := a.db.Query(`SELECT action FROM approval_audit WHERE session_id = ? ORDER BY id`, sid)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func grantRow(sid string, action Action, at time.Time, until time.Time) ApprovalRow {
	return ApprovalRow{Time: at, SessionID: sid, Profile: "aws", AccountID: "123456789012",
		RoleARN: "arn:aws:iam::123456789012:role/agentbox-agent-write", Action: action, Until: until, Minutes: 30,
		Reason: "apply vpc", Cred: "cookie"}
}

func TestEndOpenWindowsWritesOneEndedRowAndIsIdempotent(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	now := time.Unix(1_800_000_000, 0)
	// Granted, then extended (the extended row is the live one), then a refused
	// row after it, which must not hide the open window.
	for _, r := range []ApprovalRow{
		grantRow("s1", ActionGranted, now.Add(-20*time.Minute), now.Add(10*time.Minute)),
		grantRow("s1", ActionExtended, now.Add(-5*time.Minute), now.Add(25*time.Minute)),
		grantRow("s1", ActionRefused, now.Add(-time.Minute), time.Time{}),
	} {
		if err := a.RecordApproval(r); err != nil {
			t.Fatal(err)
		}
	}
	n, err := a.EndOpenWindows(now)
	if err != nil || n != 1 {
		t.Fatalf("first restart: n=%d err=%v", n, err)
	}
	if got := approvalActions(t, a, "s1"); !slices.Equal(got, []string{"granted", "extended", "refused", "ended"}) {
		t.Fatalf("actions: %v", got)
	}
	var profile, account, role, reason, cred string
	var until, ts int64
	if err := a.db.QueryRow(`SELECT ts, profile, account_id, role_arn, until, reason, cred FROM approval_audit WHERE action = 'ended'`).
		Scan(&ts, &profile, &account, &role, &until, &reason, &cred); err != nil {
		t.Fatal(err)
	}
	if ts != now.Unix() || profile != "aws" || account != "123456789012" || role != "arn:aws:iam::123456789012:role/agentbox-agent-write" ||
		until != now.Add(25*time.Minute).Unix() || reason != "daemon restart" || cred != "none" {
		t.Fatalf("ended row: ts=%d %s %s %s until=%d %q %q", ts, profile, account, role, until, reason, cred)
	}
	// A second start finds the terminal row and writes nothing.
	if n, err := a.EndOpenWindows(now.Add(time.Minute)); err != nil || n != 0 {
		t.Fatalf("second restart: n=%d err=%v", n, err)
	}
	if got := approvalActions(t, a, "s1"); len(got) != 4 {
		t.Fatalf("second restart wrote rows: %v", got)
	}
}

func TestEndOpenWindowsLeavesFinishedWindowsAlone(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	now := time.Unix(1_800_000_000, 0)
	until := now.Add(10 * time.Minute)
	for _, r := range []ApprovalRow{
		grantRow("dropped", ActionGranted, now.Add(-10*time.Minute), until),
		grantRow("dropped", ActionDropped, now.Add(-5*time.Minute), until),
		grantRow("expired", ActionGranted, now.Add(-40*time.Minute), now.Add(-10*time.Minute)),
		grantRow("expired", ActionExpired, now.Add(-10*time.Minute), now.Add(-10*time.Minute)),
		// regranted after a drop, then ended: the old grant row is not "latest".
		grantRow("again", ActionGranted, now.Add(-30*time.Minute), now.Add(-20*time.Minute)),
		grantRow("again", ActionDropped, now.Add(-25*time.Minute), now.Add(-20*time.Minute)),
		{Time: now.Add(-time.Minute), SessionID: "signin", Action: ActionSSOLoginOK},
	} {
		if err := a.RecordApproval(r); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := a.EndOpenWindows(now); err != nil || n != 0 {
		t.Fatalf("n=%d err=%v, want no rows for finished windows", n, err)
	}
}

// A window whose time ran out while the daemon was down never had its expiry
// timer fire: it gets an `expired` row stamped at its end, not `ended`.
func TestEndOpenWindowsWritesExpiredForALapsedWindow(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	now := time.Unix(1_800_000_000, 0)
	until := now.Add(-10 * time.Minute)
	if err := a.RecordApproval(grantRow("s2", ActionGranted, now.Add(-40*time.Minute), until)); err != nil {
		t.Fatal(err)
	}
	if n, err := a.EndOpenWindows(now); err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	var ts int64
	var cred string
	if err := a.db.QueryRow(`SELECT ts, cred FROM approval_audit WHERE action = 'expired'`).Scan(&ts, &cred); err != nil || ts != until.Unix() || cred != "" {
		t.Fatalf("expired row: ts=%d cred=%q err=%v", ts, cred, err)
	}
	if n, _ := a.EndOpenWindows(now); n != 0 {
		t.Fatalf("second restart wrote %d rows", n)
	}
}

// A failing write is logged and skipped; the call returns the error and the
// other sessions' rows are still written.
func TestEndOpenWindowsFailsSoft(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	now := time.Unix(1_800_000_000, 0)
	if err := a.RecordApproval(grantRow("s3", ActionGranted, now.Add(-time.Minute), now.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	// Make every further insert fail.
	if _, err := a.db.Exec(`CREATE TRIGGER no_more BEFORE INSERT ON approval_audit BEGIN SELECT RAISE(ABORT, 'full'); END`); err != nil {
		t.Fatal(err)
	}
	n, err := a.EndOpenWindows(now)
	if err == nil || n != 0 {
		t.Fatalf("n=%d err=%v, want the write error and no rows", n, err)
	}
	// The gap is retried once the store works again.
	if _, err := a.db.Exec(`DROP TRIGGER no_more`); err != nil {
		t.Fatal(err)
	}
	if n, err := a.EndOpenWindows(now); err != nil || n != 1 {
		t.Fatalf("retry: n=%d err=%v", n, err)
	}
}

func TestOpenAuditRestrictsFilePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	// An older run left the files world-readable, with WAL siblings.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.WriteFile(path+suffix, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a, err := OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if fi, err := os.Stat(path + suffix); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v, want 0600", path+suffix, fi, err)
		}
	}
}

func TestAuditProviderRowRoundTrip(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Record(Row{Time: time.Unix(10, 0), SessionID: "gh-1", Profile: "p", Provider: "github",
		Subject: "culiops", Installation: 4242, Repos: 3, Outcome: OutcomeMinted}); err != nil {
		t.Fatal(err)
	}
	rows, err := a.ForSession("gh-1", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows: %+v %v", rows, err)
	}
	r := rows[0]
	if r.Provider != "github" || r.Subject != "culiops" || r.Installation != 4242 || r.Repos != 3 {
		t.Fatalf("round trip: %+v", r)
	}
}

// A store written before N1 has no provider columns; opening it adds them and
// its rows read back as AWS.
func TestAuditOldDBMigrates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(m3aSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`ALTER TABLE credential_audit ADD COLUMN elevated INTEGER NOT NULL DEFAULT 0`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO credential_audit (ts, session_id, outcome) VALUES (1, 'pre-n1', 'minted')`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	first, err := OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	first.Close()
	a, err := OpenAudit(path) // reopening must be idempotent
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	rows, err := a.ForSession("pre-n1", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows: %+v %v", rows, err)
	}
	if rows[0].Provider != "aws" || rows[0].Subject != "" || rows[0].Installation != 0 || rows[0].Repos != 0 {
		t.Fatalf("old row: %+v", rows[0])
	}
}

func TestAuditEmptyProviderStoredAsAWS(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Record(Row{Time: time.Unix(5, 0), SessionID: "aws-1", Outcome: OutcomeMinted}); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := a.db.QueryRow(`SELECT provider FROM credential_audit WHERE session_id = 'aws-1'`).Scan(&stored); err != nil || stored != "aws" {
		t.Fatalf("stored provider %q, %v", stored, err)
	}
	rows, _ := a.ForSession("aws-1", 10)
	if len(rows) != 1 || rows[0].Provider != "aws" {
		t.Fatalf("rows: %+v", rows)
	}
}

func TestAuditProviderOutcomeValues(t *testing.T) {
	want := map[Outcome]string{
		OutcomeDeniedScope: "denied_scope", OutcomeNotInstalled: "not_installed", OutcomeScopeError: "scope_error",
		OutcomeGitHubError: "github_error", OutcomeRevoked: "revoked", OutcomeRevokeFailed: "revoke_failed",
	}
	for o, s := range want {
		if string(o) != s {
			t.Errorf("outcome %q != %q", o, s)
		}
	}
}

func TestAuditStaticRowRoundTrip(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Record(Row{Time: time.Unix(20, 0), SessionID: "st-1", Profile: "p", Provider: ProviderStatic,
		Subject: "grafana-cloud", Outcome: OutcomeFetched}); err != nil {
		t.Fatal(err)
	}
	if err := a.Record(Row{Time: time.Unix(21, 0), SessionID: "st-1", Profile: "p", Provider: ProviderStatic,
		Subject: "grafana-cloud", Outcome: OutcomeUnresolved, Error: "file missing"}); err != nil {
		t.Fatal(err)
	}
	rows, err := a.ForSession("st-1", 10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows: %+v %v", rows, err)
	}
	if rows[1].Provider != "static" || rows[1].Subject != "grafana-cloud" || rows[1].Outcome != "fetched" {
		t.Fatalf("fetched row: %+v", rows[1])
	}
	if rows[0].Outcome != "unresolved" || rows[0].Error != "file missing" {
		t.Fatalf("unresolved row: %+v", rows[0])
	}
}

func TestAuditPATRowCarriesEntry(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Record(Row{Time: time.Unix(30, 0), SessionID: "pat-1", Provider: ProviderGitHub,
		Subject: "culiops", Entry: "gh-pat", Outcome: OutcomeFetched}); err != nil {
		t.Fatal(err)
	}
	rows, err := a.ForSession("pat-1", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows: %+v %v", rows, err)
	}
	if rows[0].Entry != "gh-pat" || rows[0].Provider != "github" || rows[0].Subject != "culiops" {
		t.Fatalf("round trip: %+v", rows[0])
	}
}

// A store written before N3 has no entry column; opening it adds the column and
// its rows read back with an empty Entry.
func TestAuditOldDBGetsEntryColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(m3aSchema); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`ALTER TABLE credential_audit ADD COLUMN elevated INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE credential_audit ADD COLUMN provider TEXT NOT NULL DEFAULT 'aws'`,
		`ALTER TABLE credential_audit ADD COLUMN subject TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE credential_audit ADD COLUMN installation INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE credential_audit ADD COLUMN repos INTEGER NOT NULL DEFAULT 0`,
		`INSERT INTO credential_audit (ts, session_id, outcome, provider, subject) VALUES (1, 'pre-n3', 'minted', 'github', 'culiops')`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()
	first, err := OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	first.Close()
	a, err := OpenAudit(path) // reopening must be idempotent
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	rows, err := a.ForSession("pre-n3", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows: %+v %v", rows, err)
	}
	if rows[0].Entry != "" || rows[0].Provider != "github" || rows[0].Subject != "culiops" {
		t.Fatalf("old row: %+v", rows[0])
	}
}

func TestForSessionProviderAndExcept(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	const sid = "mix-1"
	for i := 0; i < 30; i++ {
		if err := a.Record(Row{Time: time.Unix(int64(100+i), 0), SessionID: sid, Provider: ProviderStatic,
			Subject: fmt.Sprintf("tok-%d", i), Outcome: OutcomeFetched}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 3; i++ {
		if err := a.Record(Row{Time: time.Unix(int64(10+i), 0), SessionID: sid, Outcome: OutcomeMinted}); err != nil {
			t.Fatal(err)
		}
	}
	// Another session's static row must not leak in.
	if err := a.Record(Row{Time: time.Unix(500, 0), SessionID: "other", Provider: ProviderStatic, Outcome: OutcomeFetched}); err != nil {
		t.Fatal(err)
	}
	other, err := a.ForSessionExcept(sid, ProviderStatic, 20)
	if err != nil || len(other) != 3 {
		t.Fatalf("except static: %+v %v", other, err)
	}
	for _, r := range other {
		if r.Provider != ProviderAWS {
			t.Fatalf("except static returned %+v", r)
		}
	}
	if !other[0].Time.After(other[2].Time) {
		t.Fatalf("not newest first: %+v", other)
	}
	st, err := a.ForSessionProvider(sid, ProviderStatic, 5)
	if err != nil || len(st) != 5 {
		t.Fatalf("static: %+v %v", st, err)
	}
	for i, r := range st {
		if want := fmt.Sprintf("tok-%d", 29-i); r.Subject != want {
			t.Fatalf("static[%d] = %q, want %q", i, r.Subject, want)
		}
	}
}

func TestAuditStaticOutcomeValues(t *testing.T) {
	if OutcomeFetched != "fetched" || OutcomeUnresolved != "unresolved" || ProviderStatic != "static" {
		t.Fatalf("%q %q %q", OutcomeFetched, OutcomeUnresolved, ProviderStatic)
	}
}

// approvalSchemaBeforeEntry is approval_audit exactly as HEAD (before the entry
// column) created it, so the migration test describes a real old store.
const approvalSchemaBeforeEntry = `
CREATE TABLE IF NOT EXISTS approval_audit (
  id INTEGER PRIMARY KEY,
  ts INTEGER NOT NULL,
  session_id TEXT NOT NULL,
  profile TEXT NOT NULL DEFAULT '',
  account_id TEXT NOT NULL DEFAULT '',
  role_arn TEXT NOT NULL DEFAULT '',
  action TEXT NOT NULL,
  until INTEGER NOT NULL DEFAULT 0,
  minutes INTEGER NOT NULL DEFAULT 0,
  reason TEXT NOT NULL DEFAULT '',
  cred TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_approval_session ON approval_audit(session_id, ts);
`

func TestApprovalAuditEntryColumnMigrates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		approvalSchemaBeforeEntry,
		`INSERT INTO approval_audit (ts, session_id, action, minutes, reason, cred) VALUES (1, 'pre-entry', 'granted', 30, 'old grant', 'cookie')`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()
	var a *Audit
	for i := 0; i < 2; i++ { // the second open proves the migration is idempotent
		if a != nil {
			a.Close()
		}
		if a, err = OpenAudit(path); err != nil {
			t.Fatal(err)
		}
	}
	defer a.Close()
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('approval_audit') WHERE name = 'entry'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("entry column: n=%d err=%v", n, err)
	}
	rows, err := a.ApprovalsForSession("pre-entry", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows: %+v %v", rows, err)
	}
	if rows[0].Entry != "" || rows[0].Action != ActionGranted || rows[0].Minutes != 30 || rows[0].Reason != "old grant" {
		t.Fatalf("old row: %+v", rows[0])
	}
}

func TestApprovalRowEntryRoundTrip(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	base := ApprovalRow{Time: time.Unix(1_800_000_000, 0), SessionID: "aws-1", Action: ActionGranted, Minutes: 15, Cred: "cookie"}
	named := base
	named.Entry = "sbx-a"
	if err := a.RecordApproval(named); err != nil {
		t.Fatal(err)
	}
	legacy := base
	legacy.Time = legacy.Time.Add(time.Minute)
	if err := a.RecordApproval(legacy); err != nil {
		t.Fatal(err)
	}
	rows, err := a.ApprovalsForSession("aws-1", 10) // newest first
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows: %+v %v", rows, err)
	}
	if rows[0].Entry != "" || rows[1].Entry != "sbx-a" {
		t.Fatalf("entries: %q %q", rows[0].Entry, rows[1].Entry)
	}
	// Legacy payloads are unchanged: an empty entry is omitted from JSON.
	if b, _ := json.Marshal(legacy); strings.Contains(string(b), `"entry"`) {
		t.Fatalf("empty entry leaked into JSON: %s", b)
	}
	if b, _ := json.Marshal(named); !strings.Contains(string(b), `"entry":"sbx-a"`) {
		t.Fatalf("entry missing from JSON: %s", b)
	}
}

// A window closed after a restart keeps naming the connection it was granted on.
func TestEndOpenWindowsCarriesTheEntry(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	now := time.Unix(1_800_000_000, 0)
	if err := a.RecordApproval(ApprovalRow{Time: now, SessionID: "aws-1", Action: ActionGranted, Until: now.Add(time.Hour), Entry: "sbx-a"}); err != nil {
		t.Fatal(err)
	}
	if n, err := a.EndOpenWindows(now.Add(time.Minute)); err != nil || n != 1 {
		t.Fatalf("EndOpenWindows: %d %v", n, err)
	}
	rows, err := a.ApprovalsForSession("aws-1", 10)
	if err != nil || len(rows) != 2 || rows[0].Action != ActionEnded || rows[0].Entry != "sbx-a" {
		t.Fatalf("rows: %+v %v", rows, err)
	}
}

func TestRecordStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	a, err := OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	var _ secretstore.Recorder = a
	long := strings.Repeat("d", 500)
	if err := a.RecordStore(secretstore.Event{Action: "set", Actor: "operator", Detail: "grafana-prod"}); err != nil {
		t.Fatal(err)
	}
	if err := a.RecordStore(secretstore.Event{Action: "unlock", Detail: "line one\nline two " + long}); err != nil {
		t.Fatal(err)
	}
	rows, err := a.db.Query(`SELECT ts, action, actor, detail FROM store_audit ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type got struct {
		ts            int64
		action, actor string
		detail        string
	}
	var all []got
	for rows.Next() {
		var g got
		if err := rows.Scan(&g.ts, &g.action, &g.actor, &g.detail); err != nil {
			t.Fatal(err)
		}
		all = append(all, g)
	}
	if len(all) != 2 || all[0].action != "set" || all[0].actor != "operator" || all[0].detail != "grafana-prod" || all[0].ts == 0 {
		t.Fatalf("rows: %+v", all)
	}
	if all[1].actor != "" || strings.Contains(all[1].detail, "\n") || len(all[1].detail) > maxStoreDetail+len("…") ||
		!strings.HasPrefix(all[1].detail, "line one line two ddd") || !strings.HasSuffix(all[1].detail, "…") {
		t.Fatalf("detail not bounded to one line: %q (%d)", all[1].detail, len(all[1].detail))
	}
}

// An audit.db written before the store existed gets the table on open, and its
// old rows stay.
func TestOpenAddsStoreAuditToAnOldStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(m3aSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO credential_audit (ts, session_id, outcome) VALUES (1, 'old-1', 'minted')`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	for i := 0; i < 2; i++ {
		a, err := OpenAudit(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		if err := a.RecordStore(secretstore.Event{Action: "lock"}); err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		a.Close()
	}
	a, err := OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	var n int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM store_audit`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("store_audit rows %d %v", n, err)
	}
	if rows, err := a.ForSession("old-1", 10); err != nil || len(rows) != 1 {
		t.Fatalf("old row: %+v %v", rows, err)
	}
}

// A credential-definition event is one row in cred_audit: the action, kind,
// name and actor, with the detail bounded to one line.
func TestRecordCredRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	a, err := OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.RecordCred(CredEvent{Action: "created", Kind: "token", Name: "sentry", Actor: "web", Detail: "template=sentry"}); err != nil {
		t.Fatal(err)
	}
	if err := a.RecordCred(CredEvent{Action: "updated", Kind: "token", Name: "sentry", Actor: "web",
		Detail: "line one\nline two " + strings.Repeat("d", 300)}); err != nil {
		t.Fatal(err)
	}
	rows, err := a.db.Query(`SELECT ts, action, kind, name, actor, detail FROM cred_audit ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type got struct {
		ts                                int64
		action, kind, name, actor, detail string
	}
	var all []got
	for rows.Next() {
		var g got
		if err := rows.Scan(&g.ts, &g.action, &g.kind, &g.name, &g.actor, &g.detail); err != nil {
			t.Fatal(err)
		}
		all = append(all, g)
	}
	if len(all) != 2 || all[0].action != "created" || all[0].kind != "token" || all[0].name != "sentry" ||
		all[0].actor != "web" || all[0].detail != "template=sentry" || all[0].ts == 0 {
		t.Fatalf("rows: %+v", all)
	}
	if strings.Contains(all[1].detail, "\n") || len(all[1].detail) > maxCredDetail+len("…") ||
		!strings.HasPrefix(all[1].detail, "line one line two ddd") || !strings.HasSuffix(all[1].detail, "…") {
		t.Fatalf("detail not bounded to one line: %q (%d)", all[1].detail, len(all[1].detail))
	}
}

// The action constants are the strings the audit log and the UI rely on.
func TestCredActionValues(t *testing.T) {
	want := map[string]string{
		CredCreated: "created", CredUpdated: "updated", CredDeleted: "deleted", CredWriteAck: "write_ack",
		CredRolesListed: "aws_roles_listed", CredChecked: "aws_checked", CredSSOStarted: "aws_sso_started", CredSSOResult: "aws_sso_result",
	}
	for got, w := range want {
		if got != w {
			t.Errorf("action constant %q, want %q", got, w)
		}
	}
}

func TestSessionIDsDistinct(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if ids, err := a.SessionIDs(); err != nil || len(ids) != 0 {
		t.Fatalf("empty store: %v, %v", ids, err)
	}
	for _, sid := range []string{"a-1", "a-1"} {
		if err := a.Record(Row{Time: time.Unix(100, 0), SessionID: sid, Outcome: OutcomeMinted}); err != nil {
			t.Fatal(err)
		}
	}
	// An id that only ever asked for a write window is still an issued id.
	if err := a.RecordApproval(ApprovalRow{Time: time.Unix(100, 0), SessionID: "b-2", Action: ActionRefused}); err != nil {
		t.Fatal(err)
	}
	if err := a.RecordApproval(ApprovalRow{Time: time.Unix(101, 0), SessionID: "a-1", Action: ActionRefused}); err != nil {
		t.Fatal(err)
	}
	got, err := a.SessionIDs()
	if err != nil || !slices.Equal(got, []string{"a-1", "b-2"}) {
		t.Fatalf("SessionIDs = %v, %v", got, err)
	}
}

func TestAuditActivityQueries(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	t0 := time.Unix(1_800_000_000, 0)
	rec := func(sec int, sid string, o Outcome) {
		t.Helper()
		if err := a.Record(Row{Time: t0.Add(time.Duration(sec) * time.Second), SessionID: sid, Outcome: o}); err != nil {
			t.Fatal(err)
		}
	}
	rec(0, "s", OutcomeMinted) // before since
	rec(10, "s", OutcomeMinted)
	rec(20, "s", OutcomeProbeMinted) // hidden
	rec(30, "s", OutcomeRevoked)     // hidden
	rec(40, "s", OutcomeDeniedToken)
	rec(50, "s", OutcomeFetched)
	rec(50, "other", OutcomeMinted)
	since := t0.Add(5 * time.Second).Unix()

	rows, err := a.ActivityRows("s", since, 0, 10)
	if err != nil || len(rows) != 3 || rows[0].Outcome != OutcomeFetched || rows[2].Outcome != OutcomeMinted {
		t.Fatalf("rows = %+v, err %v", rows, err)
	}
	// before is exclusive; limit applies after the hidden outcomes are filtered.
	rows, err = a.ActivityRows("s", since, t0.Add(50*time.Second).Unix(), 1)
	if err != nil || len(rows) != 1 || rows[0].Outcome != OutcomeDeniedToken {
		t.Fatalf("rows = %+v, err %v", rows, err)
	}
	if n, err := a.CountMinted("s", since); err != nil || n != 2 { // minted@10 + fetched@50
		t.Fatalf("CountMinted = %d, %v", n, err)
	}
	if n, _ := a.CountMinted("s", 0); n != 3 {
		t.Fatalf("CountMinted from 0 = %d, want 3", n)
	}

	ap := func(sec int, act Action) {
		t.Helper()
		if err := a.RecordApproval(ApprovalRow{Time: t0.Add(time.Duration(sec) * time.Second), SessionID: "s", Action: act}); err != nil {
			t.Fatal(err)
		}
	}
	ap(0, ActionGranted)
	ap(10, ActionGranted)
	ap(20, ActionSSOLoginOK)
	ap(30, ActionDropped)
	got, err := a.ActivityApprovals("s", since, 0, 10)
	if err != nil || len(got) != 2 || got[0].Action != ActionDropped || got[1].Action != ActionGranted {
		t.Fatalf("approvals = %+v, err %v", got, err)
	}
	got, _ = a.ActivityApprovals("s", since, t0.Add(30*time.Second).Unix(), 10)
	if len(got) != 1 || got[0].Action != ActionGranted {
		t.Fatalf("approvals before = %+v", got)
	}
}

// A store written before sso_direct has no mode column; opening it adds the
// column, old rows read back with an empty Mode, and new rows keep theirs.
func TestAuditModeColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(m3aSchema); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`ALTER TABLE credential_audit ADD COLUMN elevated INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE credential_audit ADD COLUMN provider TEXT NOT NULL DEFAULT 'aws'`,
		`ALTER TABLE credential_audit ADD COLUMN subject TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE credential_audit ADD COLUMN installation INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE credential_audit ADD COLUMN repos INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE credential_audit ADD COLUMN entry TEXT NOT NULL DEFAULT ''`,
		`INSERT INTO credential_audit (ts, session_id, outcome, role_arn) VALUES (1, 'm-1', 'minted', 'arn:aws:iam::123456789012:role/agentbox-agent')`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()
	first, err := OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	first.Close()
	a, err := OpenAudit(path) // idempotent
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Record(Row{Time: time.Unix(2, 0), SessionID: "m-1", Outcome: OutcomeDeniedNotReadOnly, Mode: "sso_direct",
		Error: "not read-only: s3:*: not a read verb"}); err != nil {
		t.Fatal(err)
	}
	rows, err := a.ForSession("m-1", 10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows %+v %v", rows, err)
	}
	if rows[0].Mode != "sso_direct" || rows[0].Outcome != OutcomeDeniedNotReadOnly || rows[1].Mode != "" {
		t.Fatalf("rows %+v", rows)
	}
	if OutcomeDeniedNotReadOnly != "denied_not_read_only" {
		t.Fatal(OutcomeDeniedNotReadOnly)
	}
}

// Row.Tier says which kind of session a credential row belongs to (#360).
func TestAuditRowCarriesTier(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	for _, r := range []Row{
		{Time: time.Unix(1, 0), SessionID: "h", Outcome: OutcomeMinted, Tier: "host"},
		{Time: time.Unix(1, 0), SessionID: "b", Outcome: OutcomeMinted, Tier: "box"},
		{Time: time.Unix(1, 0), SessionID: "u", Outcome: OutcomeDeniedToken},
	} {
		if err := a.Record(r); err != nil {
			t.Fatal(err)
		}
	}
	for sid, want := range map[string]string{"h": "host", "b": "box", "u": ""} {
		rows, err := a.ForSession(sid, 10)
		if err != nil || len(rows) != 1 || rows[0].Tier != want {
			t.Fatalf("session %s: rows %+v err %v, want tier %q", sid, rows, err, want)
		}
	}
}

func TestAuditOldDBGetsTheTierColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(m3aSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO credential_audit (ts, session_id, outcome) VALUES (1, 'pre-tier', 'minted')`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	for i := 0; i < 2; i++ { // reopening must be idempotent
		a, err := OpenAudit(path)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := a.ForSession("pre-tier", 10)
		if err != nil || len(rows) != 1 || rows[0].Tier != "" {
			t.Fatalf("old row: %+v %v", rows, err)
		}
		a.Close()
	}
}

// The broker fills Row.Tier in one place: from the session's view, when the
// call site left it empty.
func TestBrokerRecordsTheSessionTier(t *testing.T) {
	host := hostSession()
	e := boxSetup(t, map[string]SessionView{"h": host, "b": boxedSession()})
	if w := present(e.b, credPaths[0], tokA("h"), onHostSocket("h")); w.Code != http.StatusOK {
		t.Fatalf("host: %d %s", w.Code, w.Body)
	}
	if w := present(e.b, credPaths[0], tokA("b"), fromBox(ownBox)); w.Code != http.StatusOK {
		t.Fatalf("box: %d %s", w.Code, w.Body)
	}
	present(e.b, credPaths[0], tokA("h"), onHostSocket("other")) // a refusal row is tiered too
	tiers := map[string][]string{}
	for _, r := range e.rec.rows {
		tiers[r.SessionID] = append(tiers[r.SessionID], r.Tier)
	}
	if len(tiers["h"]) != 2 || tiers["h"][0] != "host" || tiers["h"][1] != "host" || len(tiers["b"]) != 1 || tiers["b"][0] != "box" {
		t.Fatalf("tiers by session: %v", tiers)
	}
}

// A tierRecorder with no lookup records the row as it came, without a tier.
func TestTierRecorderWithoutLookup(t *testing.T) {
	rec := &memRec{}
	if err := (tierRecorder{Recorder: rec}).Record(Row{SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if len(rec.rows) != 1 || rec.rows[0].Tier != "" || rec.rows[0].SessionID != "s1" {
		t.Fatalf("rows = %+v", rec.rows)
	}
}

// The stored provider column is "aws" for an AWS row, but a reader may meet an
// empty one (a Row not yet written); both mean AWS. Any other value is kept.
func TestNormalizeProvider(t *testing.T) {
	for in, want := range map[string]string{
		"": ProviderAWS, ProviderAWS: ProviderAWS, ProviderGitHub: ProviderGitHub, ProviderStatic: ProviderStatic, "other": "other",
	} {
		if got := NormalizeProvider(in); got != want {
			t.Errorf("NormalizeProvider(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRecordMCP(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	var _ MCPRecorder = a
	t0 := time.Unix(1_800_000_000, 0)
	if err := a.RecordMCP(MCPRow{Time: t0, SessionID: "claude-3", Profile: "work", Entry: "linear", Host: "mcp.linear.app", Token: "linear-prod",
		Outcome: "mcp_upstream_status", BytesUp: 120, BytesDown: 4096, Duration: 1534 * time.Millisecond, Status: 502}); err != nil {
		t.Fatal(err)
	}
	// Negative counts (a caller's arithmetic slip) never reach the table, and a
	// multi-line or oversized text field is one bounded line.
	if err := a.RecordMCP(MCPRow{Time: t0, Entry: "e\nf", Host: strings.Repeat("h", 2000), Token: "t\nk" + strings.Repeat("k", 2000), Outcome: "mcp_ok",
		BytesUp: -1, BytesDown: -2, Duration: -time.Second, Status: -3}); err != nil {
		t.Fatal(err)
	}
	rows, err := a.db.Query(`SELECT ts, session_id, profile, entry, host, bytes_up, bytes_down, duration_ms, status, outcome, token
		FROM mcp_audit ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type got struct {
		ts                                            int64
		session, profile, entry, host, outcome, token string
		up, down, ms, status                          int64
	}
	var all []got
	for rows.Next() {
		var g got
		if err := rows.Scan(&g.ts, &g.session, &g.profile, &g.entry, &g.host, &g.up, &g.down, &g.ms, &g.status, &g.outcome, &g.token); err != nil {
			t.Fatal(err)
		}
		all = append(all, g)
	}
	if len(all) != 2 {
		t.Fatalf("rows: %+v", all)
	}
	want := got{ts: t0.Unix(), session: "claude-3", profile: "work", entry: "linear", host: "mcp.linear.app", token: "linear-prod",
		outcome: "mcp_upstream_status", up: 120, down: 4096, ms: 1534, status: 502}
	if all[0] != want {
		t.Fatalf("row 0 = %+v, want %+v", all[0], want)
	}
	if g := all[1]; g.entry != "e f" || len(g.host) > maxErrLen+len("…") || strings.Contains(g.token, "\n") || len(g.token) > maxErrLen+len("…") || g.up != 0 || g.down != 0 || g.ms != 0 || g.status != 0 {
		t.Fatalf("row 1 not bounded: %+v", g)
	}
}

// design §17.3: the record of an exchange holds no tool name, method, argument,
// header, token value or result. The columns are pinned by name, so adding one needs
// this test to change in review.
func TestRecordMCPHasNoPayloadColumns(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	rows, err := a.db.Query(`SELECT name FROM pragma_table_info('mcp_audit') ORDER BY cid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
	}
	want := []string{"id", "ts", "session_id", "profile", "entry", "host", "bytes_up", "bytes_down", "duration_ms", "status", "outcome", "token"}
	if !slices.Equal(cols, want) {
		t.Fatalf("mcp_audit columns = %v, want %v", cols, want)
	}
	// The Go row is pinned the same way: nothing in it can carry a payload.
	var fields []string
	rt := reflect.TypeOf(MCPRow{})
	for i := 0; i < rt.NumField(); i++ {
		fields = append(fields, rt.Field(i).Name)
	}
	wantFields := []string{"Time", "SessionID", "Profile", "Entry", "Host", "Outcome", "BytesUp", "BytesDown", "Duration", "Status", "Token"}
	if !slices.Equal(fields, wantFields) {
		t.Fatalf("MCPRow fields = %v, want %v", fields, wantFields)
	}
}

// This build opens an audit.db written before mcp_audit existed: the table is
// added by CREATE TABLE IF NOT EXISTS, the old rows stay, and opening again
// changes nothing.
func TestOpenAddsMCPAuditToAnOldStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(m3aSchema + `INSERT INTO credential_audit (ts, session_id, outcome) VALUES (1, 'old-1', 'minted')`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	for range 2 { // the second open is a no-op
		a, err := OpenAudit(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.RecordMCP(MCPRow{Time: time.Unix(2, 0), Outcome: "mcp_ok"}); err != nil {
			t.Fatal(err)
		}
		rows, err := a.ForSession("old-1", 10)
		if err != nil || len(rows) != 1 {
			t.Fatalf("old row lost: %+v %v", rows, err)
		}
		a.Close()
	}
}

// The broker takes the MCP recorder from the caller's recorder, before the tier
// wrap hides it; a recorder without RecordMCP leaves it nil (the route answers
// 404).
func TestNewTakesTheMCPRecorderBeforeTheTierWrap(t *testing.T) {
	rec := &memRec{}
	b := New([]byte("k"), nil, nil, rec)
	if b.mcpRec == nil {
		t.Fatal("memRec implements RecordMCP: the broker should hold it")
	}
	if err := b.mcpRec.RecordMCP(MCPRow{Outcome: "mcp_ok"}); err != nil || len(rec.mcp) != 1 {
		t.Fatalf("not the caller's recorder: %v %+v", err, rec.mcp)
	}
	if b := New([]byte("k"), nil, nil, plainRec{}); b.mcpRec != nil {
		t.Fatal("a recorder without RecordMCP must leave the MCP recorder nil")
	}
}

// plainRec is a Recorder that stores nothing else.
type plainRec struct{}

func (plainRec) Record(Row) error { return nil }

// A session whose only history is MCP rows still counts as an issued id, so a
// new session never takes it over.
func TestSessionIDsIncludeMCPRows(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Record(Row{Time: time.Unix(100, 0), SessionID: "a-1", Outcome: OutcomeMinted}); err != nil {
		t.Fatal(err)
	}
	for _, sid := range []string{"m-7", "m-7", "a-1"} {
		if err := a.RecordMCP(MCPRow{Time: time.Unix(101, 0), SessionID: sid, Outcome: "mcp_ok"}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := a.SessionIDs()
	if err != nil || !slices.Equal(got, []string{"a-1", "m-7"}) {
		t.Fatalf("SessionIDs = %v, %v", got, err)
	}
}

// An audit.db whose mcp_audit was written before rows named the token gets the
// column on open: the old rows stay (with no token) and new rows record one.
func TestOpenAddsTokenToAnOldMCPAudit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.db")
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE mcp_audit (
  id INTEGER PRIMARY KEY, ts INTEGER NOT NULL, session_id TEXT NOT NULL DEFAULT '', profile TEXT NOT NULL DEFAULT '',
  entry TEXT NOT NULL DEFAULT '', host TEXT NOT NULL DEFAULT '', bytes_up INTEGER NOT NULL DEFAULT 0,
  bytes_down INTEGER NOT NULL DEFAULT 0, duration_ms INTEGER NOT NULL DEFAULT 0, status INTEGER NOT NULL DEFAULT 0,
  outcome TEXT NOT NULL);
  INSERT INTO mcp_audit (ts, entry, outcome) VALUES (1, 'old', 'mcp_ok')`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	for range 2 { // the second open is a no-op
		a, err := OpenAudit(path)
		if err != nil {
			t.Fatal(err)
		}
		a.Close()
	}
	a, err := OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.RecordMCP(MCPRow{Time: time.Unix(2, 0), Entry: "new", Token: "t1", Outcome: "mcp_ok"}); err != nil {
		t.Fatal(err)
	}
	rows, err := a.db.Query(`SELECT entry, token FROM mcp_audit ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got [][2]string
	for rows.Next() {
		var e, tk string
		if err := rows.Scan(&e, &tk); err != nil {
			t.Fatal(err)
		}
		got = append(got, [2]string{e, tk})
	}
	if want := [][2]string{{"old", ""}, {"new", "t1"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("rows = %v, want %v", got, want)
	}
}

// Which account a write credential that may still be good is of, from its row.
func TestWriteCredentialValid(t *testing.T) {
	a, err := OpenAudit(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	now := time.Unix(1_800_000_000, 0)
	for _, r := range []Row{
		{AccountID: "111122223333", RoleARN: "arn:aws:iam::123456789012:role/w", Elevated: true, Outcome: OutcomeMinted, Expires: now.Add(9 * time.Minute)},
		{RoleARN: "arn:aws:iam::111122223333:role/r", Outcome: OutcomeMinted, Expires: now.Add(9 * time.Minute)},
		{RoleARN: "arn:aws:iam::111122223333:role/w", Elevated: true, Outcome: OutcomeSTSError, Expires: now.Add(9 * time.Minute)},
		{RoleARN: "arn:aws:iam::111122223333:role/w", Elevated: true, Outcome: OutcomeMinted, Expires: now.Add(-2 * dropHoldSkew)},
	} {
		r.Time, r.SessionID = now.Add(-6*time.Minute), "gone"
		if err := a.Record(r); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		account string
		at      time.Time
		want    bool
	}{
		{"123456789012", now, true},
		{"123456789012", now.Add(9*time.Minute + dropHoldSkew/2), true},
		{"123456789012", now.Add(9*time.Minute + dropHoldSkew), false},
		{"111122223333", now, false},
	} {
		if got, err := a.WriteCredentialValid(c.account, c.at); err != nil || got != c.want {
			t.Errorf("%s at %s: %v, %v", c.account, c.at, got, err)
		}
	}
	a.Close()
	if _, err := a.WriteCredentialValid("123456789012", now); err == nil {
		t.Error("a log that cannot be read says no")
	}
}
