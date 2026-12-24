package broker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
)

// GateFunc runs the sso_direct read-only gate on freshly fetched permission-set
// credentials c, for the profile's region and sso_account_id. Only a
// GateReadOnly result lets c leave the host. ctx carries the time budget.
type GateFunc func(ctx context.Context, c Creds, region, account, sourceProfile string) awsprobe.GateResult

const (
	// ssoGateTimeout bounds one gate run (the gate sets no budget of its own).
	ssoGateTimeout = 15 * time.Second
	// maxGateErrLen bounds a gate refusal in an audit row and Stats.LastError:
	// every refused item fits until then, the rest is counted.
	maxGateErrLen = 1500
)

// SetGate installs the sso_direct read-only gate. Call it before the broker
// serves; without one every sso_direct mint and check is refused.
func (b *Broker) SetGate(g GateFunc) { b.gate = g }

// ssoMintTimeout bounds the mint of one sso_direct flight. STSMinter applies
// the same bound itself; this one holds for any Minter.
const ssoMintTimeout = mintTimeout

// ssoFlightKey names one in-flight sso_direct mint and gate: the cache key
// (session and connection) of one spawn (nonce) of one definition (scope, which
// for an app step also says who the credential is), so a new spawn or an edited
// binding never joins an older flight.
type ssoFlightKey struct {
	ck           connKey
	nonce, scope string
}

// ssoFlight is one detached mint and gate. res is written before done closes.
type ssoFlight struct {
	done    chan struct{}
	res     ssoOutcome
	waiters int // requests that started or joined it; guarded by mu
}

// ssoOutcome is what a flight answers every request that waited on it: the
// credential (status 200) or a refusal's status and box message.
type ssoOutcome struct {
	creds  Creds
	status int
	msg    string
	row    Row // the minted row, when status is 200
	// target is what an app step's credential was checked as (status 200).
	target permission.Target
}

// boxPending answers a request that ended before its flight did.
const boxPending = "CuliBox is still checking that this connection's SSO permission set is read-only; retry shortly"

// serveSSODirect serves /v1/credentials for an sso_direct binding: the source
// profile's own SSO permission-set credentials, with no AssumeRole, session
// policy or SourceIdentity. The gate runs on every mint, a cache refresh
// included; there is no verdict cache. A cached credential is served while it
// has more than refreshMargin left, as in AssumeRole mode.
//
// The mint and gate run detached from the request (the box's helper gives up
// after 10 s, and a slow but read-only permission set must still get through):
// one flight per flight key, which concurrent and retried requests join
// instead of starting another, and which only the first request counts against
// the mint rate. A flight is bounded by its own deadlines (ssoMintTimeout,
// ssoGateTimeout and, for an app step, ssoMintTimeout again for the narrowing and
// approvalTimeout for noting it and for each of two checks) plus the writes to
// the audit store, and leaves the flight table when it ends; a passing
// credential is cached first, so a retry after a dropped request is served
// from the cache.
//
// step is nil for a session; for an app step it says what its rows and
// refusals need (see ssoStep).
func (b *Broker) serveSSODirect(w http.ResponseWriter, r *http.Request, agent, nonce string, ck connKey, scope string,
	bnd config.AWSBinding, ack *awsprobe.Ack, step *ssoStep, now time.Time) {
	key := scope
	if step != nil {
		key = stepSSOKey(scope, step.planned)
	}
	fk := ssoFlightKey{ck, nonce, key}
	b.mu.Lock()
	if c, ok := b.cache[ck]; ok && c.nonce == nonce && c.scopeKey == key && c.creds.Expiration.Sub(now) > refreshMargin {
		b.eachStatsLocked(ck, func(st *Stats) { st.CacheHits++ })
		b.mu.Unlock()
		if step != nil {
			b.noteLeaves(step.sp, step.planned.NarrowedBy) // what the key says
		}
		writeCreds(w, c.creds)
		return
	}
	f, joined := b.ssoFlights[fk]
	if !joined {
		if b.probeClosing { // the daemon is stopping: no detached work starts
			b.mu.Unlock()
			replyErr(w, http.StatusServiceUnavailable, "CuliBox is shutting down; no credential was issued")
			return
		}
		if !b.allowMintLocked(ck, now) {
			b.mu.Unlock()
			row := ssoRow(ck, agent, scope, step, now)
			row.Outcome = OutcomeRateLimited
			b.recordDenied(row)
			replyErr(w, http.StatusTooManyRequests, fmt.Sprintf("more than %d credential mints in a minute; slow down", mintsPerMinute))
			return
		}
		f = &ssoFlight{done: make(chan struct{})}
		b.ssoFlights[fk] = f
		b.ssoWG.Add(1) // under mu while !probeClosing: StopProbes' Wait sees it
		go b.runSSOFlight(fk, f, agent, scope, bnd, ack, step, now)
	}
	f.waiters++
	b.mu.Unlock()

	select {
	case <-f.done:
		if f.res.status == http.StatusOK {
			if step != nil {
				b.noteLeaves(step.sp, f.res.target.NarrowedBy)
			}
			writeCreds(w, f.res.creds)
		} else {
			replyErr(w, f.res.status, f.res.msg)
		}
	case <-r.Context().Done():
		// Not a timeout of the check: the requester left (the box helper's own
		// deadline, or a dropped connection). The flight goes on and writes
		// its own audit row; a passing credential waits in the cache.
		log.Printf("broker: sso_direct credential request of %s (connection %q) ended by the client before the mint and read-only gate finished; the check continues and a passing credential is cached for the retry",
			ck.sid, ck.conn)
		replyErr(w, http.StatusServiceUnavailable, boxPending)
	}
}

// runSSOFlight runs one flight to the end. A passing credential is cached, and
// counted, only while the flight is still registered (a Forget of the session
// removes it); either way every waiting request gets the outcome. The cache
// write and the removal from the table are one critical section, so a request
// either joins the flight or finds the cached credential. A step's credential
// whose principal was removed, or is over, during the flight is neither cached
// nor handed out, and is audited as such, like the assume_role path (serveStep).
func (b *Broker) runSSOFlight(fk ssoFlightKey, f *ssoFlight, agent, scope string, bnd config.AWSBinding, ack *awsprobe.Ack, step *ssoStep, now time.Time) {
	defer b.ssoWG.Done()
	out := b.mintAndGate(fk.ck, agent, scope, bnd, ack, step, now)
	b.mu.Lock()
	var gone *Row
	if step != nil && out.status == http.StatusOK && (b.stepOf(fk.ck.sid) != step.sp || !step.sp.live(b.now())) {
		// RemoveStep won (it unregisters, then forgets), or the step's time is over: nothing leaves.
		if step.sp.ended(b.now()) {
			b.noteRefused(step.sp, "", permission.ErrEnded)
		}
		if b.ssoFlights[fk] == f {
			delete(b.ssoFlights, fk)
		}
		bad := out.row
		bad.Outcome, bad.Expires, bad.Error = OutcomeSTSError, time.Time{}, whyStepGoneMint
		gone = &bad
		out = ssoOutcome{status: http.StatusForbidden, msg: stepDeniedReply}
	} else if b.ssoFlights[fk] == f {
		delete(b.ssoFlights, fk)
		if out.status == http.StatusOK {
			key := fk.scope
			if step != nil { // who the credential is, not who it was asked for
				key = stepSSOKey(scope, out.target)
			}
			b.cache[fk.ck] = cached{creds: out.creds, nonce: fk.nonce, scopeKey: key}
			b.eachStatsLocked(fk.ck, func(st *Stats) {
				st.Mints++
				st.LastMint, st.LastError = now, ""
			})
		}
	}
	f.res = out
	b.mu.Unlock()
	if gone != nil {
		b.record(*gone)
	}
	close(f.done)
}

// mintAndGate fetches the permission-set credentials and gates them, on
// contexts of its own (never the request's). Every refusal is audited here;
// the minted row is written only after the gate passed, and a credential
// whose row cannot be written is withheld. An app step's credential is narrowed
// after the gate, when its permission request says so or AWS may be tried. It is
// then checked against that request again, as the role the gate read and with the
// narrowing it has, and once more after its row was written.
func (b *Broker) mintAndGate(ck connKey, agent, scope string, bnd config.AWSBinding, ack *awsprobe.Ack, step *ssoStep, now time.Time) ssoOutcome {
	row := ssoRow(ck, agent, scope, step, now)
	// Read from the host file, so every row of a mint names the account; a
	// failure refuses below, once the mint has said what is wrong with the profile.
	account, accErr := SSOAccountOf(context.Background(), bnd.SourceProfile)
	row.AccountID = account
	gate := b.gate
	if gate == nil { // nothing is fetched that could not be handed out
		return b.refuse(row, OutcomeDeniedNotReadOnly, http.StatusServiceUnavailable, boxUnverified,
			"unverified ("+string(awsprobe.ReasonProbeDisabled)+"): the read-only gate is not configured")
	}

	mctx, cancel := context.WithTimeout(context.Background(), ssoMintTimeout)
	c, err := b.minter.Mint(mctx, MintInput{SourceProfile: bnd.SourceProfile, Region: bnd.Region, Mode: config.AWSModeSSODirect})
	cancel()
	if errors.Is(err, ErrSSOExpired) {
		return ssoOutcome{status: http.StatusServiceUnavailable, msg: b.noteSSOExpired(row, ck, bnd.SourceProfile, err, now)}
	}
	if err != nil {
		code, detail := mintCode(err)
		return b.refuse(row, OutcomeSTSError, http.StatusBadGateway,
			fmt.Sprintf("SSO credentials could not be fetched: %s — %s", code, stsHint(code)),
			"SSO credentials failed: "+code+": "+sanitize(detail))
	}
	key := b.SourceKeyOf(bnd.SourceProfile)
	b.mu.Lock()
	if _, bad := b.ssoBad[key]; bad { // the SSO login worked, so every session waiting on it can retry
		b.clearSSOLocked(key)
	}
	b.mu.Unlock()
	if c.Expiration.IsZero() { // the cache and the box need a real expiry
		return b.refuse(row, OutcomeSTSError, http.StatusBadGateway,
			"SSO credentials could not be fetched: MintFailed — "+stsHint("MintFailed"),
			"SSO credentials failed: the credentials have no expiration")
	}
	if accErr != nil {
		status, boxMsg := http.StatusServiceUnavailable, boxUnverified // a host file that could not be read: retry
		if errors.Is(accErr, ErrNoSSOAccount) {
			status, boxMsg = http.StatusForbidden, boxNotSSO
		}
		return b.refuse(row, OutcomeDeniedNotReadOnly, status, boxMsg, "unverified (error): "+sanitize(accErr.Error()))
	}

	gctx, cancel := context.WithTimeout(context.Background(), ssoGateTimeout)
	res := gate(gctx, c, bnd.Region, account, bnd.SourceProfile)
	cancel()
	row.RoleARN = res.RoleARN
	adm := awsprobe.AdmitSSO(res, ack)
	if !adm.OK {
		status, boxMsg := http.StatusServiceUnavailable, boxUnverified
		// A run cut short by a transient failure is retried, even when step 5
		// had already refused patterns.
		transient := res.Incomplete != "" && res.Incomplete != awsprobe.ReasonSimulateDenied
		if res.State == awsprobe.GateNotReadOnly && !transient {
			status, boxMsg = http.StatusForbidden, boxNotReadOnly
		}
		hostMsg := gateRefusal(res)
		// Only a named connection can carry an acknowledgement; the legacy
		// inline binding never can, so it gets no acknowledge hint.
		switch {
		case ck.conn == "" || !(adm.Stale || adm.Eligible):
		case step != nil:
			// An app step: what fixes it is the app's own acceptance, given
			// by reconfirming the app; re-acknowledging on the Credentials
			// screen alone would lapse every app's acceptance of the
			// connection and fix none.
			status = http.StatusForbidden
			if step.credsAck != nil && awsprobe.AdmitSSO(res, step.credsAck).OK {
				boxMsg, hostMsg = boxStepNeedsAppAck, stepAppAckPrefix+hostMsg
			} else {
				boxMsg, hostMsg = boxStepNeedsCredsAck, stepCredsAckPrefix+hostMsg
			}
		default:
			status, boxMsg = http.StatusForbidden, boxNeedsAck
			if adm.Stale {
				hostMsg = ackStalePrefix + hostMsg
			} else {
				hostMsg = ackEligiblePrefix + hostMsg
			}
		}
		return b.refuse(row, OutcomeDeniedNotReadOnly, status, boxMsg, hostMsg)
	}
	var target permission.Target
	unapproved := func() (ssoOutcome, bool) { return ssoOutcome{}, false } // a session has no approval
	if step != nil {
		acct, identity, ok := gateIdentity(res)
		if !ok {
			return b.refuse(row, OutcomeUnresolved, http.StatusForbidden, stepDeniedReply,
				"the gate did not say which account and permission set the credential is for"+whyApprovalMint)
		}
		var err error
		if c, row.Narrowed, err = b.narrowed(step, c, res); err != nil {
			var ne *NarrowingError
			switch {
			case !errors.As(err, &ne): // it was narrowed, and the request could not take that in
				return b.refuse(row, approvalOutcome(err), http.StatusForbidden, stepDeniedReply, sanitize(err.Error())+whyApprovalMint)
			case ne.Lost:
				return b.refuse(row, OutcomeSTSError, http.StatusForbidden, stepDeniedReply, ne.Error())
			}
			return b.refuse(row, OutcomeSTSError, http.StatusServiceUnavailable, boxNotNarrowed, ne.Error())
		}
		target = step.sp.target(step.conn, acct, identity, row.Narrowed)
		bad := row
		unapproved = func() (ssoOutcome, bool) {
			err := b.allowed(step.sp, target)
			if err == nil {
				return ssoOutcome{}, false
			}
			return b.refuse(bad, approvalOutcome(err), http.StatusForbidden, stepDeniedReply, sanitize(err.Error())+whyApprovalMint), true
		}
	}
	if out, no := unapproved(); no {
		return out
	}
	if adm.UnderAck && row.Narrowed != permission.PerTask { // a narrowed one has not the set's access
		row.FullAccess = step.note() + gateRefusal(res) // bounded by maxGateErrLen (the note fits the row's slack); the outcome stays minted
	}

	row.Outcome, row.Expires = OutcomeMinted, c.Expiration
	if err := b.rec.Record(row); err != nil {
		log.Printf("broker: audit write failed (%v); credential for %s withheld", err, ck.sid) // the row holds identifiers only
		b.mu.Lock()
		b.eachStatsLocked(ck, func(st *Stats) { st.LastError = "the credential could not be audited, so it was not issued" })
		b.mu.Unlock()
		return ssoOutcome{status: http.StatusServiceUnavailable,
			msg: "CuliBox could not audit this credential, so it was not issued; retry shortly"}
	}
	if out, no := unapproved(); no { // once more: that write can wait seconds for the store
		return out
	}
	return ssoOutcome{status: http.StatusOK, creds: c, row: row, target: target} // no base-role re-probe: there is no agent role to probe
}

// ssoRow starts a row of an sso_direct request.
func ssoRow(ck connKey, agent, scope string, step *ssoStep, now time.Time) Row {
	row := Row{Time: now, SessionID: ck.sid, Profile: agent, Tier: step.tier(), ScopeHash: scope, Entry: ck.conn, Mode: config.AWSModeSSODirect}
	if step != nil {
		row.Request, row.Narrowed = step.sp.approval.RequestID, step.planned.NarrowedBy
	}
	return row
}

// stepSSOKey is scope plus who an app step's credential is and how it is
// narrowed: a credential of the whole set is never served, or waited for, once
// the request says it is narrowed. An sso_direct
// connection names only a host profile, and the account and permission set
// behind it can be edited while a step runs: a credential of the old ones is
// not served to a request that was checked for the new ones.
func stepSSOKey(scope string, t permission.Target) string {
	return scope + "/" + t.Account + "/" + t.Identity + "/" + string(t.NarrowedBy)
}

// ssoRoleOfSet starts the name of the role IAM Identity Center makes for a
// permission set; the set's name and _<16 hex> follow.
const ssoRoleOfSet = "AWSReservedSSO_"

// ssoProfileIdentity is the account and the identity ("AWSReservedSSO_<permission
// set>") a source profile signs in as: one local read of the host's AWS files.
func ssoProfileIdentity(ctx context.Context, profile string) (account, identity string, err error) {
	sc, err := loadProfile(ctx, profile)
	switch {
	case err != nil:
		return "", "", err
	case sc.SSOAccountID == "":
		return "", "", fmt.Errorf("profile %q has %w", profile, ErrNoSSOAccount)
	case sc.SSORoleName == "":
		return "", "", fmt.Errorf("profile %q has no sso_role_name", profile)
	}
	return sc.SSOAccountID, ssoRoleOfSet + sc.SSORoleName, nil
}

var gateIdentityRe = regexp.MustCompile(`^arn:[a-z0-9-]+:(?:iam::([0-9]{12}):role/(?:[^:]*/)?|sts::([0-9]{12}):assumed-role/)(` +
	ssoRoleOfSet + `[A-Za-z0-9_+=,.@-]+)_([0-9a-f]{16})$`)

// gateIdentity is ssoProfileIdentity of the credential itself: the account and
// permission set of the role the gate read, or of its caller when the
// permission set may not read its own role.
func gateIdentity(res awsprobe.GateResult) (account, identity string, ok bool) {
	m := gateIdentityRe.FindStringSubmatch(gateARN(res))
	if m == nil {
		return "", "", false
	}
	return m[1] + m[2], m[3], true // one of the two accounts matched
}

func gateARN(res awsprobe.GateResult) string {
	if res.RoleARN != "" {
		return res.RoleARN
	}
	return res.Caller
}

// refuse audits a refused flight (Stats.LastError and the row carry hostMsg)
// and returns what its requests are told.
func (b *Broker) refuse(row Row, o Outcome, status int, boxMsg, hostMsg string) ssoOutcome {
	b.noteFail(row, o, hostMsg)
	return ssoOutcome{status: status, msg: boxMsg}
}

// Box-facing refusals. They are static: the refusing actions and reasons are
// for the host (audit row, Stats.LastError), never an oracle to the box.
const (
	boxNotReadOnly = "CuliBox refused: this connection's SSO permission set is not read-only, so its credentials are not handed out; the refusing actions are in the CuliBox audit log on the host"
	boxUnverified  = "CuliBox could not verify that this connection's SSO permission set is read-only, so no credential was issued; retry shortly (the reason is in the CuliBox audit log on the host)"
	// boxNeedsAck is static: it never says which patterns the acknowledgement lacks.
	boxNeedsAck = "CuliBox refused: this connection's SSO permission set needs a full-access acknowledgement on the host's Credentials screen, or its acknowledgement no longer covers it (" +
		awsprobe.AckSeedHint + "); see the CuliBox audit log on the host"
	boxNotSSO = "CuliBox refused: this connection's source profile is not usable for the SSO role directly (it needs an sso_account_id); see the CuliBox audit log on the host"
)

// An app step's refusals for a permission set an acknowledgement could
// cover. Static, like the session ones.
const (
	// The connection's acknowledgement covers the set; this app has not
	// accepted it (or accepted an earlier one).
	boxStepNeedsAppAck = "CuliBox refused: this connection's SSO permission set is not read-only and this app has not accepted its full access; reconfirm the app on the project page to accept it; see the CuliBox audit log on the host"
	stepAppAckPrefix   = "not accepted by this app, reconfirm the app on the project page to accept its full access: "
	// No acknowledgement covers the set: none yet, or the set is wider than
	// the one acknowledged.
	boxStepNeedsCredsAck = "CuliBox refused: this connection's SSO permission set is not read-only and no full-access acknowledgement covers it; acknowledge it on the host's Credentials screen (" +
		awsprobe.AckSeedHint + "), then reconfirm the app on the project page; see the CuliBox audit log on the host"
	stepCredsAckPrefix = "no full-access acknowledgement covers it, acknowledge it on the Credentials screen (" + awsprobe.AckSeedHint + "), then reconfirm the app on the project page: "
)

// ssoStep is what an sso_direct flight of an app step carries; nil for a
// session.
type ssoStep struct {
	// ackNote starts the minted row's FullAccess when the credential leaves
	// under the instance's own acceptance ("app acknowledgement <digest>: ");
	// "" when there is none.
	ackNote string
	// credsAck is the connection's Credentials-screen acknowledgement as
	// granted (nil: none). Never used to admit: only to tell the person
	// which fix applies.
	credsAck *awsprobe.Ack
	// sp is the principal the flight mints for: a flight that ends after it
	// is no longer the registered one hands nothing out.
	sp *stepPrincipal
	// conn is the step's connection; planned is what its permission request was
	// asked about before the flight, from the host's profile.
	conn    config.AWSConnection
	planned permission.Target
}

// tier is the tier a step's rows carry themselves ("" for a session: the
// recorder's lookup fills it).
func (s *ssoStep) tier() string {
	if s == nil {
		return ""
	}
	return TierBox
}

// note starts a minted row's FullAccess under the instance's acceptance.
func (s *ssoStep) note() string {
	if s == nil {
		return ""
	}
	return s.ackNote
}

// Host-side prefixes of a refusal an acknowledgement could (not) cover.
const (
	ackStalePrefix    = "not covered by the full-access acknowledgement, acknowledge again on the Credentials screen (" + awsprobe.AckSeedHint + "): "
	ackEligiblePrefix = "eligible for a full-access acknowledgement on the Credentials screen (" + awsprobe.AckSeedHint + "): "
)

// gatePassed is a read-only verdict that names its role, with no acknowledgement
// in play. The decision itself is awsprobe.AdmitSSO.
func gatePassed(res awsprobe.GateResult) bool { return awsprobe.AdmitSSO(res, nil).OK }

// mintCode is a mint failure's safe code and its host-side detail.
func mintCode(err error) (code, detail string) {
	code, detail = "MintFailed", err.Error()
	var me *MintError
	if errors.As(err, &me) {
		code, detail = me.Code, me.Detail
	}
	return safeCode(code), detail
}

// gateRefusal is a non-passing gate result as one bounded line: the state
// (with the reason when unverified, or why a not-read-only run stopped
// early), the IAM reads to grant, then every refused item as "pattern: why".
// Past maxGateErrLen the rest is counted.
func gateRefusal(res awsprobe.GateResult) string {
	head := "not read-only"
	if res.Incomplete != "" {
		head += " (the check stopped early: " + string(res.Incomplete) + ")"
	}
	if res.State != awsprobe.GateNotReadOnly {
		reason := string(res.Reason)
		if reason == "" {
			reason = "no verdict"
		}
		head = "unverified (" + reason + ")"
		if res.State == awsprobe.GateReadOnly { // only reached without a role ARN
			head = "unverified (read-only verdict without a role ARN)"
		}
	}
	var items []string
	if len(res.MissingPerms) > 0 {
		items = append(items, "grant "+strings.Join(res.MissingPerms, ", "))
	}
	for _, v := range res.Refused {
		items = append(items, v.Pattern+": "+v.Why)
	}
	s := head
	for i, it := range items {
		sep := ": "
		if i > 0 {
			sep = "; "
		}
		it = sanitize(it)
		if len(s)+len(sep)+len(it) > maxGateErrLen {
			return s + fmt.Sprintf("; … and %d more", len(items)-i)
		}
		s += sep + it
	}
	return s
}

// CheckSSODirect fetches bnd's SSO permission-set credentials and runs the
// read-only gate on them, the check spawn, save and doctor make. No credential
// leaves this function. The time is the credentials' expiration, zero when
// none were fetched. It writes one probe_minted or probe_failed audit row with
// Mode set (no session: SessionID is empty). It never fails the caller: every
// failure is an Unverified or NotReadOnly result.
func (b *Broker) CheckSSODirect(ctx context.Context, bnd config.AWSBinding) (awsprobe.GateResult, time.Time) {
	return b.checkSSODirect(ctx, bnd, bnd.Hash(), "")
}

// CheckSSODirectConn is CheckSSODirect for a named connection: its row carries
// the connection's name and DefHash, as the rows of its mints do.
func (b *Broker) CheckSSODirectConn(ctx context.Context, c config.AWSConnection) (awsprobe.GateResult, time.Time) {
	return b.checkSSODirect(ctx, c.AWSBinding, c.DefHash(), c.Name)
}

// checkSSODirect is CheckSSODirect with the row's scope hash and entry.
func (b *Broker) checkSSODirect(ctx context.Context, bnd config.AWSBinding, scope, entry string) (awsprobe.GateResult, time.Time) {
	now := b.now()
	gate := b.gate
	if gate == nil {
		return awsprobe.GateResult{State: awsprobe.GateUnverified, Reason: awsprobe.ReasonProbeDisabled, CheckedAt: now}, time.Time{}
	}
	account, accErr := SSOAccountOf(ctx, bnd.SourceProfile)
	row := Row{Time: now, AccountID: account, ScopeHash: scope, Entry: entry, Mode: config.AWSModeSSODirect}
	c, err := b.minter.Mint(ctx, MintInput{SourceProfile: bnd.SourceProfile, Region: bnd.Region, Mode: config.AWSModeSSODirect})
	if err != nil {
		row.Outcome, row.Error = OutcomeProbeFailed, probeErrText(err)
		b.record(row)
		if code, detail := mintCode(err); code == codeNotSSOProfile || code == codeNotSSOCredentials {
			return awsprobe.GateResult{State: awsprobe.GateNotReadOnly, CheckedAt: now,
				Refused: []awsprobe.Verdict{{Pattern: awsprobe.PatternSourceProfile, Why: sanitize(detail)}}}, time.Time{}
		}
		return awsprobe.GateResult{State: awsprobe.GateUnverified, Reason: mintReason(ctx, err), CheckedAt: now}, time.Time{}
	}
	row.Outcome, row.Expires = OutcomeProbeMinted, c.Expiration
	var res awsprobe.GateResult
	switch {
	case errors.Is(accErr, ErrNoSSOAccount): // the profile can never pass
		res = awsprobe.GateResult{State: awsprobe.GateNotReadOnly, CheckedAt: now,
			Refused: []awsprobe.Verdict{{Pattern: awsprobe.PatternSourceProfile, Why: sanitize(accErr.Error())}}}
		row.Error = "not read-only: " + sanitize(accErr.Error())
	case accErr != nil: // the host file could not be read: retry
		res = awsprobe.GateResult{State: awsprobe.GateUnverified, Reason: awsprobe.ReasonError, CheckedAt: now}
		row.Error = "unverified (error): " + sanitize(accErr.Error())
	default:
		gctx, cancel := context.WithTimeout(ctx, ssoGateTimeout)
		res = gate(gctx, c, bnd.Region, account, bnd.SourceProfile)
		cancel()
		row.RoleARN = res.RoleARN
		if !gatePassed(res) {
			row.Error = gateRefusal(res)
			if res.State == awsprobe.GateReadOnly { // no role ARN: not a proof
				res.State, res.Reason = awsprobe.GateUnverified, awsprobe.ReasonError
			}
		}
	}
	b.record(row)
	return res, c.Expiration
}
