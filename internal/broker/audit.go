package broker

import (
	"database/sql"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/secretstore"
	_ "modernc.org/sqlite" // pure-Go driver, registered as "sqlite"
)

// Outcome classifies one credential request in the audit log.
type Outcome string

const (
	OutcomeMinted        Outcome = "minted"
	OutcomeDeniedToken   Outcome = "denied_token"
	OutcomeDeniedSession Outcome = "denied_session"
	OutcomeSSOExpired    Outcome = "sso_expired"
	OutcomeSTSError      Outcome = "sts_error"
	OutcomeRateLimited   Outcome = "rate_limited"

	// An sso_direct mint the read-only gate did not pass (not read-only, or
	// unverified): the credential was fetched on the host and never left it.
	OutcomeDeniedNotReadOnly Outcome = "denied_not_read_only"

	// An app step's credential its permission request does not allow now, said by
	// the request itself; Error has the reason. Nothing was made, or what was made
	// never left the host.
	OutcomeDeniedApproval Outcome = "denied_approval"

	// A valid token presented from a box other than its session's (or from a
	// box the broker could not identify, or over the shared socket that boxes
	// from before the per-box sockets still mount). Provider says which path.
	OutcomeDeniedBox Outcome = "denied_box"

	// Base-role write probe: a mint made only to simulate the role's own write
	// access. The credential never leaves the host.
	OutcomeProbeMinted Outcome = "probe_minted"
	OutcomeProbeFailed Outcome = "probe_failed"

	// GitHub-provider outcomes.
	OutcomeDeniedScope  Outcome = "denied_scope"
	OutcomeNotInstalled Outcome = "not_installed"
	OutcomeScopeError   Outcome = "scope_error"
	OutcomeGitHubError  Outcome = "github_error"
	OutcomeRevoked      Outcome = "revoked"
	OutcomeRevokeFailed Outcome = "revoke_failed"

	// Static-token outcomes: a value handed out, or an entry whose file or env
	// reference could not be read. An app step's request is unresolved too when
	// its approval could not be asked, or who its credential is could not be read.
	OutcomeFetched    Outcome = "fetched"
	OutcomeUnresolved Outcome = "unresolved"

	// The encrypted store is locked: a token or key read from it was refused.
	OutcomeStoreLocked Outcome = "store_locked"

	// The store key could not be read from the macOS Keychain: not a lock, so
	// nothing to unlock; the reply carries the fix.
	OutcomeStoreUnavailable Outcome = "store_unavailable"
)

// Credential providers, as stored in Row.Provider.
const (
	ProviderAWS    = "aws"
	ProviderGitHub = "github"
	ProviderStatic = "static"
	// ProviderMCP is a refused request for a Library MCP stream; the
	// exchanges themselves are in mcp_audit.
	ProviderMCP = "mcp"
)

// NormalizeProvider is the provider a reader shows for a stored or in-flight
// value: empty is AWS (what Record stores for it), any other value is kept.
func NormalizeProvider(p string) string {
	if p == "" {
		return ProviderAWS
	}
	return p
}

// Row is one audited credential request. It never carries credential values or
// broker tokens — only identifiers and the outcome.
type Row struct {
	Time           time.Time `json:"time"`
	SessionID      string    `json:"session_id"`
	Profile        string    `json:"profile"`
	AccountID      string    `json:"account_id"`
	RoleARN        string    `json:"role_arn"`
	SourceIdentity string    `json:"source_identity"` // ModeUnattended: the serial number of the certificate
	ScopeHash      string    `json:"scope_hash"`
	Expires        time.Time `json:"expires"`
	Outcome        Outcome   `json:"outcome"`
	Error          string    `json:"error,omitempty"`
	Elevated       bool      `json:"elevated,omitempty"`
	// Provider names the credential kind; empty is stored (and read back) as "aws".
	Provider string `json:"provider,omitempty"`
	// Subject is the GitHub owner the token was minted for.
	Subject      string `json:"subject,omitempty"`
	Installation int64  `json:"installation,omitempty"`
	Repos        int    `json:"repos,omitempty"`
	// Entry names the tokens entry a fetch used (a static token, or the PAT entry
	// behind a GitHub owner); empty for rows that used none.
	Entry string `json:"entry,omitempty"`
	// Mode is the AWS binding's mode: "" for AssumeRole (and every non-AWS
	// row), config.AWSModeSSODirect for the permission set's own credentials,
	// ModeUnattended for an app's own role.
	Mode string `json:"mode,omitempty"`
	// Tier is the kind of session the row belongs to: TierBox or TierHost, or
	// TierCommand for a command outside any session; "" when unknown (a row
	// written before the column existed, or a token that named no session).
	Tier string `json:"tier,omitempty"`
	// FullAccess is set on a minted row whose credential left under a full-access
	// acknowledgement (#374): the bounded verdict the gate gave. Empty otherwise,
	// and for one that was narrowed to an app's reads, which has not that access.
	FullAccess string `json:"full_access,omitempty"`
	// Request is the permission request an app step ran under; empty for every
	// row that is not an app step's.
	Request string `json:"request,omitempty"`
	// Narrowed is how the credential of an app step's row is limited to what its
	// request names; empty when the row is about no credential.
	Narrowed permission.Narrowing `json:"narrowed,omitempty"`
}

// ModeUnattended is the Row.Mode of a credential of an app's own role, made with
// CuliBox's certificate and nobody signed in.
const ModeUnattended = "unattended"

// Row.Tier values.
const (
	TierBox  = "box"
	TierHost = "host"
	// TierCommand is a command started outside a session (command.go): the row has
	// no SessionID, and Profile is the project the tokens are of.
	TierCommand = "command"
)

// Action classifies one row of the approval log: a human decision about write
// elevation, or a sign-in outcome.
type Action string

const (
	ActionGranted        Action = "granted"
	ActionExtended       Action = "extended"
	ActionDropped        Action = "dropped"
	ActionExpired        Action = "expired"
	ActionEnded          Action = "ended" // a write window cut short because the daemon restarted
	ActionRefused        Action = "refused"
	ActionSSOLoginOK     Action = "sso_login_ok"
	ActionSSOLoginFailed Action = "sso_login_failed"
)

// ApprovalRow is one audited approval decision. Like Row it holds identifiers
// and the human's reason only, never a credential, token or nonce.
type ApprovalRow struct {
	Time                                   time.Time
	SessionID, Profile, AccountID, RoleARN string
	Action                                 Action
	Until                                  time.Time
	Minutes                                int
	Reason, Cred, Error                    string
	// Entry names the AWS connection a grant was for; empty for a session with
	// the inline binding, and for every row written before connections existed.
	Entry string `json:"entry,omitempty"`
	// Guardrail is the write-role guardrail check result a grant, an extend or
	// a guardrail refusal acted on: "attached", "deletes_allowed", "outdated",
	// "missing" or "unverified"; an extend that fell back to its window's last
	// current result adds "_last_verified" ("attached_last_verified",
	// "deletes_allowed_last_verified"). Empty on drop, expiry and every other
	// refused row, and on rows written before the check existed.
	Guardrail string `json:"guardrail,omitempty"`
}

// ApprovalRecorder is what the elevation code writes approvals through. The
// error matters: a grant whose row cannot be written must not take effect.
type ApprovalRecorder interface{ RecordApproval(ApprovalRow) error }

const auditSchema = `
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
CREATE INDEX IF NOT EXISTS idx_credential_ts ON credential_audit(ts);
CREATE INDEX IF NOT EXISTS idx_approval_ts ON approval_audit(ts);
CREATE TABLE IF NOT EXISTS store_audit (
  id INTEGER PRIMARY KEY,
  ts INTEGER NOT NULL,
  action TEXT NOT NULL,
  actor TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_store_ts ON store_audit(ts);
CREATE TABLE IF NOT EXISTS cred_audit (
  id INTEGER PRIMARY KEY,
  ts INTEGER NOT NULL,
  action TEXT NOT NULL,
  kind TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  actor TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_cred_ts ON cred_audit(ts);
CREATE TABLE IF NOT EXISTS mcp_audit (
  id INTEGER PRIMARY KEY,
  ts INTEGER NOT NULL,
  session_id TEXT NOT NULL DEFAULT '',
  profile TEXT NOT NULL DEFAULT '',
  entry TEXT NOT NULL DEFAULT '',
  host TEXT NOT NULL DEFAULT '',
  bytes_up INTEGER NOT NULL DEFAULT 0,
  bytes_down INTEGER NOT NULL DEFAULT 0,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  status INTEGER NOT NULL DEFAULT 0,
  outcome TEXT NOT NULL,
  token TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_mcp_ts ON mcp_audit(ts);
CREATE INDEX IF NOT EXISTS idx_mcp_session ON mcp_audit(session_id, ts);
`

// Audit is the SQLite-backed credential audit log (<data_dir>/audit.db).
type Audit struct {
	db   *sql.DB
	path string
}

// OpenAudit opens (creating if needed) the audit store at path. Pragmas go in the
// DSN, not a post-open Exec, so every pooled connection gets them (same as the
// analytics store).
func OpenAudit(path string) (*Audit, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(auditSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("audit schema: %w", err)
	}
	if err := addColumnIfMissing(db, "credential_audit", "elevated", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, fmt.Errorf("audit migrate: %w", err)
	}
	for _, c := range [][2]string{
		{"provider", "TEXT NOT NULL DEFAULT 'aws'"},
		{"subject", "TEXT NOT NULL DEFAULT ''"},
		{"installation", "INTEGER NOT NULL DEFAULT 0"},
		{"repos", "INTEGER NOT NULL DEFAULT 0"},
		{"entry", "TEXT NOT NULL DEFAULT ''"},
		{"mode", "TEXT NOT NULL DEFAULT ''"},
		{"tier", "TEXT NOT NULL DEFAULT ''"},
		{"full_access", "TEXT NOT NULL DEFAULT ''"},
		{"request", "TEXT NOT NULL DEFAULT ''"},
		{"narrowed", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := addColumnIfMissing(db, "credential_audit", c[0], c[1]); err != nil {
			db.Close()
			return nil, fmt.Errorf("audit migrate: %w", err)
		}
	}
	for _, c := range [][2]string{
		{"entry", "TEXT NOT NULL DEFAULT ''"},
		{"guardrail", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := addColumnIfMissing(db, "approval_audit", c[0], c[1]); err != nil {
			db.Close()
			return nil, fmt.Errorf("audit migrate: %w", err)
		}
	}
	// mcp_audit names the token each exchange sent (#448), after outcome as in a
	// new store.
	if err := addColumnIfMissing(db, "mcp_audit", "token", "TEXT NOT NULL DEFAULT ''"); err != nil {
		db.Close()
		return nil, fmt.Errorf("audit migrate: %w", err)
	}
	if _, err := db.Exec(startMarkSchema); err != nil { // after the columns it names
		db.Close()
		return nil, fmt.Errorf("audit schema: %w", err)
	}
	// SQLite creates the file 0644; it records who was granted write access and
	// why, so only the owner may read it. The -wal/-shm siblings exist while the
	// store is open and are tightened the same way.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Chmod(path+suffix, 0o600); err != nil && !os.IsNotExist(err) {
			log.Printf("broker: audit store permissions (%s): %v", path+suffix, err)
		}
	}
	return &Audit{db: db, path: path}, nil
}

// addColumnIfMissing adds a column to an existing store (CREATE TABLE IF NOT
// EXISTS leaves an older table as it was). table, column and decl are
// compile-time constants at the call site, never input.
func addColumnIfMissing(db *sql.DB, table, column, decl string) error {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err := db.Exec("ALTER TABLE " + table + " ADD COLUMN " + column + " " + decl)
	return err
}

func (a *Audit) Close() error { return a.db.Close() }

// Record appends one row. Times are stored as unix seconds. The row of a write
// credential is on the disk when this returns: the next start asks it (RestartClear).
func (a *Audit) Record(r Row) error {
	var exp int64
	if !r.Expires.IsZero() {
		exp = r.Expires.Unix()
	}
	provider := r.Provider
	if provider == "" {
		provider = ProviderAWS
	}
	return a.exec(r.Elevated && r.Outcome == OutcomeMinted, `INSERT INTO credential_audit
		(ts, session_id, profile, account_id, role_arn, source_identity, scope_hash, expires, outcome, error, elevated,
		 provider, subject, installation, repos, entry, mode, tier, full_access, request, narrowed)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.Time.Unix(), r.SessionID, r.Profile, r.AccountID, r.RoleARN, r.SourceIdentity, r.ScopeHash, exp, string(r.Outcome), r.Error, b2i(r.Elevated),
		provider, r.Subject, r.Installation, r.Repos, r.Entry, r.Mode, r.Tier, sanitizeN(r.FullAccess, maxGateErrLen+64), sanitize(r.Request), string(r.Narrowed))
}

// RecordApproval appends one approval row. Times are unix seconds (until 0 when
// zero); Reason and Error are one line and bounded. Reason has its own, larger
// bound (maxReasonBytes) so a valid 200-character reason in any script is kept
// whole. The error is returned so a
// caller can fail closed when the decision could not be recorded.
func (a *Audit) RecordApproval(r ApprovalRow) error {
	var until int64
	if !r.Until.IsZero() {
		until = r.Until.Unix()
	}
	return a.exec(r.Action == ActionGranted || r.Action == ActionExtended, `INSERT INTO approval_audit
		(ts, session_id, profile, account_id, role_arn, action, until, minutes, reason, cred, error, entry, guardrail)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.Time.Unix(), r.SessionID, r.Profile, r.AccountID, r.RoleARN, string(r.Action), until, r.Minutes,
		sanitizeN(r.Reason, maxReasonBytes), r.Cred, sanitize(r.Error), r.Entry, sanitize(r.Guardrail))
}

// maxStoreDetail bounds a store event's detail (an id or a TTL) in bytes.
const maxStoreDetail = 200

// RecordStore appends one encrypted-store event (set, delete, unlock, lock).
// It satisfies secretstore.Recorder; the error is returned so the store can
// fail closed when the event could not be recorded. An Event carries an id or a
// TTL, never a value; the fields are still one line and bounded.
func (a *Audit) RecordStore(e secretstore.Event) error {
	_, err := a.db.Exec(`INSERT INTO store_audit (ts, action, actor, detail) VALUES (?,?,?,?)`,
		time.Now().Unix(), sanitize(e.Action), sanitize(e.Actor), sanitizeN(e.Detail, maxStoreDetail))
	return err
}

// Actions of a CredEvent: a credential definition created, updated or deleted,
// a write acknowledgement, and the AWS setup calls.
const (
	CredCreated  = "created"
	CredUpdated  = "updated"
	CredDeleted  = "deleted"
	CredWriteAck = "write_ack"
	// CredFullAccessAck records the full-access acknowledgement of an
	// sso_direct connection, or its removal (Detail "cleared: ...").
	CredFullAccessAck = "full_access_ack"
	CredRolesListed   = "aws_roles_listed"
	CredChecked       = "aws_checked"
	CredSSOStarted    = "aws_sso_started"
	CredSSOResult     = "aws_sso_result"
	// CredGitHubReposListed records a listing of the repositories a GitHub
	// App's installation reaches (Detail "<app> <owner>").
	CredGitHubReposListed = "github_repos_listed"
	// CredHostOwnLogin records a Host session started on this machine's own
	// GitHub and/or AWS login instead of the credential binding (#375).
	CredHostOwnLogin = "host_own_login"
	// CredSpawnEnv records the names a session started with from its profile's
	// env and secrets, and whether it got an account token (#414 D6), on Box
	// and on Host. Names only, never a value.
	CredSpawnEnv = "spawn_env"
	// CredHostBindingsAck records the confirmation of a Host start that keeps
	// its profile's bindings as default credentials and/or drops box setup (#427).
	CredHostBindingsAck = "host_bindings_ack"
	// CredHostLogin records a login session on this machine, on Host (#427).
	CredHostLogin = "host_login"
	// CredLoginSetAside records that the person set this machine's own sign-in,
	// which its service refused, aside for the token saved on the default account
	// (kind "session"); CredLoginTakenBack that it is used again (kind "account"):
	// they said so (no Detail), or one of the two Details below.
	CredLoginSetAside  = "login_set_aside"
	CredLoginTakenBack = "login_taken_back"
	LoginBackNewLogin  = "new login"     // the person signed in again, found by a check
	LoginBackNoToken   = "token removed" // nothing is left to stand in for it
	// CredSessionEndNotHome records the end of a clone session while work was
	// not home (#427). Best-effort: it never blocks the end.
	CredSessionEndNotHome = "session_end_not_home"
	// CredSessionResume records a start that goes on with a conversation a person
	// picked in the list of past ones. Ids only, never a word of it.
	CredSessionResume = "session_resume"
	// CredDetected records one request made to find a token's kind: a lookup
	// of a public value or a probe (Detail "<step> kind=<k> host=<h>
	// <status|class>"), or one wrong-kind warning shown on a saved token
	// (Detail "warning prefix=<recipe prefix>", no request behind it). Never
	// the token or a response body (#460).
	CredDetected = "detected"
)

// MCPRow is one forwarded MCP exchange (a request line from a box to a Library
// server and its reply). It holds who, which entry and host, how much moved,
// how long it took and how it ended: never a token value, a header, a method,
// a tool name, an argument or a result (design §17.3). Outcome is one of the
// mcpfwd.Outcome* words; Status is the upstream HTTP status when the server
// answered (0 when it did not).
type MCPRow struct {
	Time                                     time.Time
	SessionID, Profile, Entry, Host, Outcome string
	BytesUp, BytesDown                       int64
	Duration                                 time.Duration
	Status                                   int
	// Token is the name of the token entry whose value was sent (a grant's
	// token), "" on a row that sent nothing and had none to name.
	Token string
}

// MCPRecorder is what the MCP route writes its exchange rows through. The
// broker takes it from the caller's recorder before the tier wrap, like the
// ApprovalRecorder; a recorder that cannot store them leaves the route off.
type MCPRecorder interface{ RecordMCP(MCPRow) error }

// RecordMCP appends one exchange row. Times are unix seconds, the duration is
// whole milliseconds; the text fields are one line and bounded. The error is
// returned so the caller can end its stream when a row cannot be written.
func (a *Audit) RecordMCP(r MCPRow) error {
	_, err := a.db.Exec(`INSERT INTO mcp_audit
		(ts, session_id, profile, entry, host, bytes_up, bytes_down, duration_ms, status, outcome, token)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		r.Time.Unix(), sanitize(r.SessionID), sanitize(r.Profile), sanitize(r.Entry), sanitize(r.Host),
		max(r.BytesUp, 0), max(r.BytesDown, 0), max(r.Duration.Milliseconds(), 0), max(r.Status, 0), sanitize(r.Outcome), sanitize(r.Token))
	return err
}

// maxCredDetail bounds a credential event's detail in bytes.
const maxCredDetail = 200

// CredEvent is one row of the credential-definition audit trail. Detail is a
// short description (a template name, a setup outcome); the caller must never
// put a secret value in it. Every field is stored one line and bounded.
type CredEvent struct {
	Action, Kind, Name, Actor, Detail string
}

// RecordCred appends one credential-definition event to cred_audit. The error
// is returned so a caller can fail closed when the event could not be recorded.
func (a *Audit) RecordCred(e CredEvent) error {
	_, err := a.db.Exec(`INSERT INTO cred_audit (ts, action, kind, name, actor, detail) VALUES (?,?,?,?,?,?)`,
		time.Now().Unix(), sanitize(e.Action), sanitize(e.Kind), sanitize(e.Name), sanitize(e.Actor), sanitizeN(e.Detail, maxCredDetail))
	return err
}

// ApprovalsForSession returns up to limit approval rows for a session, newest
// first.
func (a *Audit) ApprovalsForSession(sessionID string, limit int) ([]ApprovalRow, error) {
	rows, err := a.db.Query(`SELECT ts, session_id, profile, account_id, role_arn, action, until, minutes, reason, cred, error, entry, guardrail
		FROM approval_audit WHERE session_id = ? ORDER BY ts DESC, id DESC LIMIT ?`, sessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ApprovalRow
	for rows.Next() {
		var r ApprovalRow
		var ts, until int64
		var action string
		if err := rows.Scan(&ts, &r.SessionID, &r.Profile, &r.AccountID, &r.RoleARN, &action, &until, &r.Minutes,
			&r.Reason, &r.Cred, &r.Error, &r.Entry, &r.Guardrail); err != nil {
			return nil, err
		}
		r.Time, r.Action = time.Unix(ts, 0), Action(action)
		if until != 0 {
			r.Until = time.Unix(until, 0)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ActivityApprovals returns up to limit approval rows of a session for the
// activity timeline, newest first: ts >= sinceTS, and ts < beforeTS when
// beforeTS > 0 (unix seconds), only the actions that are part of a write
// window's life (sign-in rows are left out).
func (a *Audit) ActivityApprovals(sessionID string, sinceTS, beforeTS int64, limit int) ([]ApprovalRow, error) {
	rows, err := a.db.Query(`SELECT ts, session_id, profile, account_id, role_arn, action, until, minutes, reason, cred, error, entry, guardrail
		FROM approval_audit WHERE session_id = ? AND ts >= ? AND (? = 0 OR ts < ?)
		AND action IN ('granted','extended','dropped','expired','ended','refused')
		ORDER BY ts DESC, id DESC LIMIT ?`, sessionID, sinceTS, beforeTS, beforeTS, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ApprovalRow
	for rows.Next() {
		var r ApprovalRow
		var ts, until int64
		var action string
		if err := rows.Scan(&ts, &r.SessionID, &r.Profile, &r.AccountID, &r.RoleARN, &action, &until, &r.Minutes,
			&r.Reason, &r.Cred, &r.Error, &r.Entry, &r.Guardrail); err != nil {
			return nil, err
		}
		r.Time, r.Action = time.Unix(ts, 0), Action(action)
		if until != 0 {
			r.Until = time.Unix(until, 0)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// windowActionsSQL lists the rows that decide whether a write window is in
// force: the two that open or lengthen one and the three that end one. Refused
// and sign-in rows are not part of a window's life and are ignored.
const windowActionsSQL = `('granted','extended','dropped','expired','ended')`

// EndOpenWindows closes the audit trail of write windows a restart cut short.
// The elevation overlay lives in memory only (by design), so after a restart no
// window is in force, but a window whose latest window row is still granted or
// extended has no terminal row. For each such session it writes one:
//
//   - until > now: `ended`, reason "daemon restart", cred "none": the window was
//     still open when the daemon went down.
//   - until <= now: `expired`, stamped at until: the window ran out while the
//     daemon was down, so its expiry timer never wrote the row.
//
// Idempotent: the written row becomes the session's latest window row, so the
// next start finds nothing to do. One pass over the granted/extended rows, each
// checked with an indexed lookup on idx_approval_session. A failed write is
// logged and skipped (the gap is retried at the next start); the first error is
// returned for the caller to log. It returns the number of rows written.
func (a *Audit) EndOpenWindows(now time.Time) (int, error) {
	rows, err := a.db.Query(`SELECT session_id, profile, account_id, role_arn, until, reason, entry
		FROM approval_audit a
		WHERE action IN ('granted','extended')
		  AND id = (SELECT id FROM approval_audit
		            WHERE session_id = a.session_id AND action IN ` + windowActionsSQL + `
		            ORDER BY ts DESC, id DESC LIMIT 1)`)
	if err != nil {
		return 0, err
	}
	var open []ApprovalRow
	for rows.Next() {
		var r ApprovalRow
		var until int64
		if err := rows.Scan(&r.SessionID, &r.Profile, &r.AccountID, &r.RoleARN, &until, &r.Reason, &r.Entry); err != nil {
			rows.Close()
			return 0, err
		}
		r.Until = time.Unix(until, 0)
		open = append(open, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	written := 0
	var firstErr error
	for _, r := range open {
		if r.Until.After(now) {
			r.Time, r.Action, r.Cred, r.Reason = now, ActionEnded, credNone, "daemon restart"
		} else {
			r.Time, r.Action, r.Cred = r.Until, ActionExpired, ""
		}
		if err := a.RecordApproval(r); err != nil {
			log.Printf("broker: audit: closing the window of %s after restart: %v", r.SessionID, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		written++
	}
	return written, firstErr
}

// WriteCredentialValid reports whether a write credential of an AWS account that
// was handed out may still be good, clock-skew margin included. The row of each is
// written before it leaves, so this also knows of those from before a restart, and
// of sessions that are gone. The account is that of the role, whatever the row's
// binding says.
func (a *Audit) WriteCredentialValid(account string, now time.Time) (bool, error) {
	var yes bool
	err := a.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM credential_audit
		WHERE ts > ? AND elevated = 1 AND outcome = ? AND expires > ? AND role_arn LIKE 'arn:%:iam::' || ? || ':%')`,
		now.Add(-24*time.Hour).Unix(), string(OutcomeMinted), now.Add(-dropHoldSkew).Unix(), account).Scan(&yes)
	return yes, err
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// auditCols is the credential_audit column list every row query selects, in
// the order queryRows reads it.
const auditCols = `ts, session_id, profile, account_id, role_arn, source_identity, scope_hash, expires, outcome, error, elevated,
	provider, subject, installation, repos, entry, mode, tier, full_access, request, narrowed`

// ForSession returns up to limit rows for a session, newest first.
func (a *Audit) ForSession(sessionID string, limit int) ([]Row, error) {
	return a.queryRows(`SELECT `+auditCols+`
		FROM credential_audit WHERE session_id = ? ORDER BY ts DESC, id DESC LIMIT ?`, sessionID, limit)
}

// ForSessionProvider returns up to limit rows of one provider for a session,
// newest first.
func (a *Audit) ForSessionProvider(sessionID, provider string, limit int) ([]Row, error) {
	return a.queryRows(`SELECT `+auditCols+`
		FROM credential_audit WHERE session_id = ? AND provider = ? ORDER BY ts DESC, id DESC LIMIT ?`, sessionID, provider, limit)
}

// ForSessionExcept returns up to limit rows for a session whose provider is not
// the given one, newest first, so a chatty provider cannot crowd out the rest.
func (a *Audit) ForSessionExcept(sessionID, provider string, limit int) ([]Row, error) {
	return a.queryRows(`SELECT `+auditCols+`
		FROM credential_audit WHERE session_id = ? AND provider != ? ORDER BY ts DESC, id DESC LIMIT ?`, sessionID, provider, limit)
}

// activityHiddenOutcomesSQL lists the outcomes the activity timeline never shows:
// base-role probes and GitHub revokes are the daemon's own housekeeping.
const activityHiddenOutcomesSQL = `('probe_minted','probe_failed','revoked','revoke_failed')`

// ActivityRows returns up to limit credential rows of a session for the
// activity timeline, newest first: ts >= sinceTS, and ts < beforeTS when
// beforeTS > 0 (both unix seconds), without the daemon's own probe and revoke
// rows. Filtering happens in SQL so hidden rows never take a place in a page.
func (a *Audit) ActivityRows(sessionID string, sinceTS, beforeTS int64, limit int) ([]Row, error) {
	return a.queryRows(`SELECT `+auditCols+`
		FROM credential_audit WHERE session_id = ? AND ts >= ? AND (? = 0 OR ts < ?)
		AND outcome NOT IN `+activityHiddenOutcomesSQL+` ORDER BY ts DESC, id DESC LIMIT ?`,
		sessionID, sinceTS, beforeTS, beforeTS, limit)
}

// CountMinted counts the credentials a session was handed (minted, or a static
// value fetched) since sinceTS (unix seconds), on the (session_id, ts) index.
func (a *Audit) CountMinted(sessionID string, sinceTS int64) (int, error) {
	var n int
	err := a.db.QueryRow(`SELECT COUNT(*) FROM credential_audit WHERE session_id = ? AND ts >= ?
		AND outcome IN ('minted','fetched')`, sessionID, sinceTS).Scan(&n)
	return n, err
}

// StepRows returns up to limit credential rows of the named step principals
// of an app instance (sessions: the session ids a run's step rows recorded,
// step-<16 hex>; profile actor, StepActor), oldest first: the credentials a
// run's steps were minted or refused. No session reads nothing.
func (a *Audit) StepRows(actor string, sessions []string, limit int) ([]Row, error) {
	if len(sessions) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(sessions)+2)
	for _, s := range sessions {
		args = append(args, s)
	}
	args = append(args, actor, limit)
	return a.queryRows(`SELECT `+auditCols+`
		FROM credential_audit WHERE session_id IN (?`+strings.Repeat(",?", len(sessions)-1)+`) AND profile = ?
		ORDER BY ts, id LIMIT ?`, args...)
}

func (a *Audit) queryRows(query string, args ...any) ([]Row, error) {
	rows, err := a.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		var r Row
		var ts, exp int64
		var o string
		var elevated int
		if err := rows.Scan(&ts, &r.SessionID, &r.Profile, &r.AccountID, &r.RoleARN, &r.SourceIdentity, &r.ScopeHash, &exp, &o, &r.Error, &elevated,
			&r.Provider, &r.Subject, &r.Installation, &r.Repos, &r.Entry, &r.Mode, &r.Tier, &r.FullAccess, &r.Request, &r.Narrowed); err != nil {
			return nil, err
		}
		r.Time, r.Outcome, r.Elevated = time.Unix(ts, 0), Outcome(o), elevated != 0
		if exp > 0 {
			r.Expires = time.Unix(exp, 0)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SessionIDs returns every distinct session id that has a credential, approval
// or MCP exchange row, sorted. The manager uses it to learn which ids were ever
// issued, so a new session never takes over an old one's history. All three
// queries are index scans (idx_audit_session, idx_approval_session,
// idx_mcp_session).
func (a *Audit) SessionIDs() ([]string, error) {
	rows, err := a.db.Query(`SELECT session_id FROM credential_audit GROUP BY session_id
		UNION SELECT session_id FROM approval_audit GROUP BY session_id
		UNION SELECT session_id FROM mcp_audit GROUP BY session_id ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// tierRecorder stamps Row.Tier, in one place, from the session's view when the
// call site left it empty: a Host session is "host", a boxed one "box", an
// unknown session or a token that named none stays "". The wrapped Recorder is
// the caller's own (Broker.appr is taken from it, not from the wrapper).
type tierRecorder struct {
	Recorder
	lookup Lookup
	step   func(sid string) string // an app step principal's tier ("" when sid is none)
}

func (t tierRecorder) Record(r Row) error {
	if r.Tier == "" && r.SessionID != "" && t.step != nil {
		r.Tier = t.step(r.SessionID)
	}
	if r.Tier == "" && r.SessionID != "" && t.lookup != nil {
		if sv, ok := t.lookup(r.SessionID); ok {
			switch {
			case sv.Host:
				r.Tier = TierHost
			case sv.Boxed:
				r.Tier = TierBox
			}
		}
	}
	return t.Recorder.Record(r)
}
