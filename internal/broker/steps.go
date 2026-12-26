package broker

// App step principals (apps D15, D4). An app's code step that uses AWS or GitHub
// runs in a throwaway step box with a broker principal of its own: id
// step-<16 hex> (the same id as its egress principal), honoured only from its
// box (ab-step-<same hex>), only on /v1/credentials and, for GitHub,
// /v1/github/token (stepgithub.go). On AWS it is honoured only for the
// connection(s) its sources resolved to, and only with the allow-list session
// policy of the actions those sources declare (awsscope.AllowListPolicy, D3). An
// sso_direct connection cannot carry a session policy: it mints the permission
// set's own credentials through the same read-only gate a session gets, and the step
// row says it was not narrowed. Every credential is checked against the step's
// permission request (Approvals) before the cache is read, and a new one twice
// more: when it was made, and when its audit row was written. An agent step never has a principal, so no
// token of a step id mints anything without one. The principal is removed
// when the step ends (RemoveStep); its TTL and the end of the approval are the
// backstop.

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/culiops/culibox/internal/awsprobe"
	"github.com/culiops/culibox/internal/awsscope"
	"github.com/culiops/culibox/internal/box"
	"github.com/culiops/culibox/internal/config"
	"github.com/culiops/culibox/internal/permission"
	"github.com/culiops/culibox/internal/unattended"
)

// StepGrant is what one app code step's box may mint.
type StepGrant struct {
	// ID is step-<16 hex>: the token's session id, and the session id of the
	// step's audit rows. The egress principal of the step has the same id.
	ID string
	// Box is the step box's name, ab-step-<the same 16 hex>: a token is
	// honoured only when presented from it.
	Box string
	// Instance is the app instance id (16 hex); the audit rows name the actor
	// app:<Instance>.
	Instance string
	// Conns are the connections the step's sources resolved to in its project,
	// each with the actions those sources declare. Nothing else can be minted.
	Conns []StepConn
	// GitHub are the owners whose repositories the step may read, each once.
	GitHub []StepGitHub
	// TTL is the backstop: a principal never removed stops minting after it.
	TTL time.Duration
	// Approval is the permission request the step runs under.
	Approval StepApproval
}

// StepApproval names the permission request a step runs under and what its run
// was started for.
type StepApproval struct {
	RequestID string
	NeedsHash string
	Trial     bool
	Ends      time.Time // when the approval ends; zero: until stopped
}

// Approvals is what the broker asks for an app credential. It is never called
// with a lock of the broker held. An error of any kind means refused.
type Approvals interface {
	// Narrowing is how the request says connection's credential is narrowed;
	// read at every mint.
	Narrowing(requestID, connection string) (permission.Narrowing, error)
	// Check says whether t, the credential about to leave, is allowed now. It is
	// asked before the cache is read, and again before a credential leaves. A
	// refusal wraps one of the errors of internal/permission; any other error
	// refuses too, and is audited as an approval that could not be asked. It runs
	// on a goroutine of its own, and an answer after approvalTimeout is not used.
	Check(a StepApproval, t permission.Target, now time.Time) error
	// Narrowed records that a not-narrowed connection was narrowed for the
	// first time.
	Narrowed(requestID, connection string) error
	// AppRole is the role made for the app that the request says connection signs in
	// with; nil means the person's sign-in. It is asked before a step starts. The
	// error is a refusal: that role cannot be used now (*AppRoleError), or the
	// request allows nothing. Check says the same of a premade_role target.
	AppRole(requestID, connection string) (*UnattendedRole, error)
}

// SetApprovals installs what every app credential is checked against. Call it
// once, before anything can start a step (AddStep); without it every app step is
// refused. Sessions never ask it, so the broker may serve them already.
func (b *Broker) SetApprovals(a Approvals) { b.approvals = a }

// UnattendedRole is the narrow role of one app that a certificate opens, so
// that its steps on Connection need nobody signed in.
type UnattendedRole struct {
	Setup                                                   string // the id its key is kept under
	Connection, AnchorARN, ProfileARN, RoleARN, Region, App string
}

// AppRoleError is why an app step got no credential of the role made for its
// app. The person's sign-in is never used in its place.
type AppRoleError struct {
	Connection string
	Err        error // an error of internal/unattended when it is one a person can do something about
}

func (e *AppRoleError) Error() string { return e.Err.Error() }
func (e *AppRoleError) Unwrap() error { return e.Err }

// ownRoleStays are the causes that a person has to do something about. Anything else
// may be gone the next time: no network, trouble at AWS, a Turn on that is going. A key
// that cannot be used, or has ended, is ErrBroken when the next credential is asked for.
var ownRoleStays = []error{unattended.ErrRefused, unattended.ErrClock, unattended.ErrNoKey, unattended.ErrNotCovered,
	unattended.ErrBroken, unattended.ErrLost, unattended.ErrOff, unattended.ErrStopping}

// Lasting reports whether the next try gets the same answer, until a person changes
// something.
func (e *AppRoleError) Lasting() bool {
	return slices.ContainsFunc(ownRoleStays, func(cause error) bool { return errors.Is(e.Err, cause) })
}

// StepConn is one connection a step may mint for, and its declared actions.
type StepConn struct {
	Conn    config.AWSConnection
	Actions []string
	// Ack is the app instance's own acceptance of the full access of an
	// sso_direct connection: the connection's acknowledgement the instance
	// accepted when it was enabled or reconfirmed. nil: none, and a permission
	// set that is not read-only is refused. Never set for another kind.
	Ack *awsprobe.Ack
	// Unattended is the app role this connection's steps use instead of the
	// person's sign-in; nil: none.
	Unattended *UnattendedRole
	// MayScope: AWS may be asked to narrow an sso_direct credential to Actions.
	MayScope bool
}

// stepPrincipal is one registered step. Only what stepRegistry.mu guards, and
// revoking, change after AddStep.
type stepPrincipal struct {
	id, box, nonce, actor string
	conns                 []config.AWSConnection    // as granted; a step never elevates (serveStep never reads Elevate)
	roles                 map[string]UnattendedRole // the connections it signs in to with the app's own role
	policy                map[string]string         // per connection, its allow-list policy; sso_direct: absent when it is too large
	mayScope              map[string]bool           // the sso_direct connections AWS may be asked to narrow
	acks                  map[string]*awsprobe.Ack  // per sso_direct connection, the instance's acceptance (none: absent)
	github                map[string]StepGitHub     // per owner on GitHub, in lower case, what is granted
	expires               time.Time
	approval              StepApproval        // the request every credential is checked against
	actions               map[string][]string // per connection, the declared actions
	// refused is, per connection, why the approval last refused its credential,
	// until it allows one again ("" for the end of the approval, which does not
	// come back). stepRegistry.mu guards it.
	refused map[string]refusal
	noted   int   // refusals noted so far; stepRegistry.mu guards it
	unread  error // why the approval could not be read, when that was the last answer; the same lock
	// unnarrowed is, per connection, why the last credential could not be the
	// narrowed one its request asks for, or not that of the app's own role, or why
	// GitHub gave none; the same lock.
	unnarrowed map[string]error
	notLimited bool                // a credential left that is not limited to the step's actions; the same lock
	missing    map[string][]string // per owner on GitHub, the granted repositories its App does not reach; the same lock
	revoking   chan struct{}       // closes when the last revoke of its GitHub tokens that began is over; Broker.mu guards it
}

// refusal is a no of the approval, the n-th that was noted of its step.
type refusal struct {
	err error
	n   int
}

// live reports whether the step may still mint at now: inside its lifetime, and
// before its approval ends. The two are not made one time: the lifetime is
// counted from the start, the approval ends at a date, and after a sleep or a
// change of the clock the two disagree.
func (sp *stepPrincipal) live(now time.Time) bool {
	return now.Before(sp.expires) && !sp.ended(now)
}

// ended reports whether the approval of the step is over at now.
func (sp *stepPrincipal) ended(now time.Time) bool {
	return !sp.approval.Ends.IsZero() && !now.Before(sp.approval.Ends)
}

// target is a credential of connection c as the permission request sees it: who
// it is (account, identity), how it is narrowed, and the actions it is for.
func (sp *stepPrincipal) target(c config.AWSConnection, account, identity string, n permission.Narrowing) permission.Target {
	return permission.Target{Provider: permission.ProviderAWS, Connection: c.Name, Account: account, Identity: identity,
		Region: c.Region, NarrowedBy: n, Actions: slices.Clone(sp.actions[c.Name])}
}

// allowed asks sp's permission request about t, now; any error is a refusal, which
// is kept for the run (StepRefused). Never call it with a lock held: it reads a
// store.
func (b *Broker) allowed(sp *stepPrincipal, t permission.Target) error {
	b.steps.mu.Lock()
	before := sp.noted
	b.steps.mu.Unlock()
	err := b.askApproval(sp, t)
	if err != nil {
		b.noteNo(sp, t.Connection, err)
		return err
	}
	b.steps.mu.Lock()
	defer b.steps.mu.Unlock()
	// Requests overlap: this check may have read the approval before a refusal
	// that came during it, so it takes back only what was refused before it.
	if sp.refused[t.Connection].n <= before {
		delete(sp.refused, t.Connection)
	}
	sp.unread = nil
	return nil
}

// noteNo keeps err, an answer of the approvals about connection: that the approval
// refused, which also ends the GitHub tokens of sp, or that it could not be read.
// Never call it with a lock held.
func (b *Broker) noteNo(sp *stepPrincipal, connection string, err error) {
	if approvalOutcome(err) == OutcomeDeniedApproval {
		b.noteRefused(sp, connection, err)
		b.revokeStep(sp) // not in noteRefused, which may run with b.mu held
		return
	}
	b.steps.mu.Lock()
	defer b.steps.mu.Unlock()
	sp.unread = err
}

// noteRefused keeps why the approval refused sp a credential of connection. b.mu
// may be held.
func (b *Broker) noteRefused(sp *stepPrincipal, connection string, err error) {
	b.steps.mu.Lock()
	defer b.steps.mu.Unlock()
	sp.noted++
	sp.refused[connection] = refusal{err, sp.noted}
}

// noteUnnarrowed keeps why sp got no narrowed credential of connection; nil
// forgets it.
func (b *Broker) noteUnnarrowed(sp *stepPrincipal, connection string, err error) {
	b.steps.mu.Lock()
	defer b.steps.mu.Unlock()
	if err == nil {
		delete(sp.unnarrowed, connection)
		return
	}
	sp.unnarrowed[connection] = err
}

// StepRefused is why the approval refused the live step id a credential, as the
// check of the approval said it, or permission.ErrEnded when its end came; else
// why a credential that must be narrowed was not (*NarrowingError), why
// the app's own role gave none (*AppRoleError), or why GitHub gave none
// (*GitHubGrantError); nil when it was refused nothing that it did not get since.
// An approval that could not be read is told only when that was the last answer:
// the step got over any other. It is for the run, which says it to the
// person: the box is told nothing. Read it when the box is gone and before
// RemoveStep, which forgets it.
func (b *Broker) StepRefused(id string) error {
	b.steps.mu.Lock()
	defer b.steps.mu.Unlock()
	sp := b.steps.steps[id]
	switch {
	case sp == nil:
		return nil
	case len(sp.refused) > 0: // "" is the lowest: what a check said goes before the end known here
		return sp.refused[slices.Max(slices.Collect(maps.Keys(sp.refused)))].err
	case sp.unread != nil:
		return sp.unread
	case len(sp.unnarrowed) > 0:
		return worstUnnarrowed(sp.unnarrowed)
	}
	return nil
}

// StepNotLimited reports whether the live step id got a credential that was not
// limited to its actions. Read it when StepRefused is read.
func (b *Broker) StepNotLimited(id string) bool {
	b.steps.mu.Lock()
	defer b.steps.mu.Unlock()
	sp := b.steps.steps[id]
	return sp != nil && sp.notLimited
}

// noteLeaves is called before a credential narrowed as n is handed to sp.
func (b *Broker) noteLeaves(sp *stepPrincipal, n permission.Narrowing) {
	if n != permission.NotNarrowed {
		return
	}
	b.steps.mu.Lock()
	defer b.steps.mu.Unlock()
	sp.notLimited = true
}

// askApproval is the question of allowed.
func (b *Broker) askApproval(sp *stepPrincipal, t permission.Target) error {
	now := b.now()
	_, err := askApprovals(b, sp, func(a Approvals) (struct{}, error) { return struct{}{}, a.Check(sp.approval, t, now) })
	return err
}

// askApprovals is one question to the approvals. One that panics, or does not
// answer before approvalTimeout or the shutdown, is a refusal too. Never call it
// with a lock held.
func askApprovals[T any](b *Broker, sp *stepPrincipal, ask func(Approvals) (T, error)) (T, error) {
	type answer struct {
		v   T
		err error
	}
	var none T
	if b.approvals == nil {
		return none, errNoApprovals
	}
	got := make(chan answer, 1) // buffered: a late answer ends its goroutine and is dropped
	go func() {
		a := answer{err: errCheckFailed} // what stays when ask does not return
		defer func() {
			if p := recover(); p != nil {
				log.Printf("broker: asking the approval of %s panicked: %v\n%s", sp.id, p, debug.Stack())
			}
			got <- a
		}()
		v, err := ask(b.approvals)
		a = answer{v, err}
	}()
	late := time.NewTimer(b.approvalTimeout)
	defer late.Stop()
	select {
	case a := <-got:
		return a.v, a.err
	case <-late.C:
		return none, errCheckTimeout
	case <-b.baseCtx.Done():
		return none, errCheckClosing
	}
}

// approvalOutcome is the audit outcome of a refusal by allowed: denied_approval
// only when the approval itself said no, unresolved when it could not be asked. An
// app's own role that cannot be used is a no: the approval is for it alone.
func approvalOutcome(err error) Outcome {
	if own := (*AppRoleError)(nil); errors.As(err, &own) {
		return OutcomeDeniedApproval
	}
	for _, no := range []error{permission.ErrEnded, permission.ErrNotYet, permission.ErrNotApproved, permission.ErrTrialOnly, permission.ErrOtherPower} {
		if errors.Is(err, no) {
			return OutcomeDeniedApproval
		}
	}
	return OutcomeUnresolved
}

// Why the permission request could not be asked. None of them says anything
// about the approval itself.
var (
	errNoApprovals  = errors.New("there is nothing to check the approval with")
	errCheckFailed  = errors.New("checking the approval failed")
	errCheckTimeout = errors.New("checking the approval took too long")
	errCheckClosing = errors.New("CuliBox is shutting down, so the approval was not checked")
)

// stepRegistry holds the live step principals under its own lock (never held
// while b.mu is taken; b.mu may be held while it is taken).
type stepRegistry struct {
	mu    sync.Mutex
	steps map[string]*stepPrincipal
}

var stepIDRe = regexp.MustCompile(`^step-[0-9a-f]{16}$`)
var instanceIDRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

// stepDeniedReply is the one 403 text a refused step request gets, whatever
// the reason (no oracle to the box).
const stepDeniedReply = "this app step has no live AWS access from this box"

// Audit reasons of refused step requests.
const (
	whyNoStep       = "no live app step principal"
	whyStepGoneMint = "the app step ended during the mint; the credential was not issued"
	// whyStepNoPolicy: a narrowed connection of a step has no allow-list (never
	// expected; AddStep builds one for each). Refused rather than minted without.
	whyStepNoPolicy = "the app step has no session policy for this connection; no credential was issued"
	// whyApprovalMint follows the reason when a credential was made and the
	// approval did not allow it any more, before or after its minted row.
	whyApprovalMint = " (after the credential was made; it was not issued)"
	// boxNoAppRole is what the box is told when the app's own role gave nothing.
	boxNoAppRole = "CuliBox could not get this credential from AWS; the reason is in the CuliBox audit log on the host"
)

// StepActor is the audit actor of an app instance's step credentials.
func StepActor(instanceID string) string { return "app:" + instanceID }

// AddStep registers a step principal and returns its bearer token. It refuses
// a grant that is not fully specified (an id of the step form, its own box,
// an instance id, at least one valid connection or owner on GitHub (stepGitHub),
// each at most once, a connection with valid exact actions, a TTL, the
// permission request it runs under), an approval that has ended, an app's own role
// that is not in the connection's account, an action the identity class rule
// refuses (awsscope.IdentityActionAllowed) or that is no harmless read
// (awsprobe.AppRead), an assume_role connection whose allow-list policy cannot
// be built (too large, a bad s3_read entry), and an id that is live. How an
// sso_direct connection is narrowed is not settled here: the request says it at
// every mint.
func (b *Broker) AddStep(g StepGrant) (string, error) {
	if !stepIDRe.MatchString(g.ID) {
		return "", fmt.Errorf("broker: %q is not a step principal id", g.ID)
	}
	if !box.IsStepName(g.Box) || strings.TrimPrefix(g.Box, box.StepNamePrefix) != strings.TrimPrefix(g.ID, "step-") {
		return "", fmt.Errorf("broker: step %s must run in its own step box, not %q", g.ID, g.Box)
	}
	if !instanceIDRe.MatchString(g.Instance) {
		return "", fmt.Errorf("broker: %q is not an app instance id", g.Instance)
	}
	if g.TTL <= 0 {
		return "", errors.New("broker: a step principal needs a lifetime")
	}
	if len(g.Conns) == 0 && len(g.GitHub) == 0 {
		return "", errors.New("broker: a step principal needs a connection or an owner on GitHub")
	}
	owners, err := stepGitHub(g.GitHub)
	if err != nil {
		return "", fmt.Errorf("broker: step %s: %w", g.ID, err)
	}
	now := b.now()
	ap := g.Approval
	ap.Ends = ap.Ends.Round(0) // a date, compared with the clock on the wall
	switch {
	case b.approvals == nil:
		return "", fmt.Errorf("broker: step %s: %w", g.ID, errNoApprovals)
	case ap.RequestID == "" || ap.NeedsHash == "":
		return "", fmt.Errorf("broker: step %s names no permission request: %w", g.ID, permission.ErrNotApproved)
	case !ap.Ends.IsZero() && !now.Before(ap.Ends):
		return "", fmt.Errorf("broker: step %s: %w", g.ID, permission.ErrEnded)
	}
	sp := &stepPrincipal{id: g.ID, box: g.Box, nonce: NewNonce(), actor: StepActor(g.Instance), policy: map[string]string{}, roles: map[string]UnattendedRole{},
		mayScope: map[string]bool{}, approval: ap, actions: map[string][]string{}, refused: map[string]refusal{}, unnarrowed: map[string]error{}, expires: now.Add(g.TTL),
		github: owners, missing: map[string][]string{}}
	for _, sc := range g.Conns {
		c := sc.Conn
		if err := c.Validate(); err != nil {
			return "", fmt.Errorf("broker: step connection: %w", err)
		}
		if slices.ContainsFunc(sp.conns, func(o config.AWSConnection) bool { return o.Name == c.Name }) {
			return "", fmt.Errorf("broker: step connection %q is granted twice", c.Name)
		}
		if own := sc.Unattended; own != nil {
			if acct := awsscope.AccountOf(own.RoleARN); c.SSODirect() || own.Connection != c.Name || acct == "" || acct != awsscope.AccountOf(c.RoleARN) {
				return "", fmt.Errorf("broker: step connection %q: the app's own role is not one of this connection", c.Name)
			}
			sp.roles[c.Name] = *own
		}
		if len(sc.Actions) == 0 {
			return "", fmt.Errorf("broker: step connection %q has no action", c.Name)
		}
		for _, a := range sc.Actions {
			if err := awsscope.ValidAllowAction(a); err != nil {
				return "", fmt.Errorf("broker: step connection %q: %w", c.Name, err)
			}
			// The manifest check refuses these too; the grant does not rely
			// on every manifest having passed it.
			if !awsscope.IdentityActionAllowed(a) {
				return "", fmt.Errorf("broker: step connection %q: %q is refused: %s", c.Name, a, awsscope.IdentityRule)
			}
			if err := awsprobe.AppRead(a); err != nil {
				return "", fmt.Errorf("broker: step connection %q: %w", c.Name, err)
			}
		}
		partition := awsscope.PartitionOf(c.RoleARN)
		if c.SSODirect() { // it names no role, and has no s3_read entry: the text is the same in every partition
			partition, sp.mayScope[c.Name] = "aws", sc.MayScope
		}
		p, err := awsscope.AllowListPolicy(partition, sc.Actions, c.S3Read)
		switch {
		case err == nil:
			sp.policy[c.Name] = p
		case sc.Unattended != nil: // that role allows the actions itself, and its session takes no policy
		case !c.SSODirect(): // a request that is not narrowed needs none, and one that is gets nothing without it
			return "", fmt.Errorf("broker: step connection %q: %w", c.Name, err)
		}
		if sc.Ack != nil {
			if !c.SSODirect() {
				return "", fmt.Errorf("broker: step connection %q is narrowed; a full-access acknowledgement is for sso_direct only", c.Name)
			}
			if sp.acks == nil {
				sp.acks = map[string]*awsprobe.Ack{}
			}
			sp.acks[c.Name] = cloneAck(sc.Ack)
		}
		c.S3Read = slices.Clone(c.S3Read) // the policy above is built from it; the caller's slice cannot change it
		sp.actions[c.Name] = slices.Clone(sc.Actions)
		sp.conns = append(sp.conns, c)
	}
	var gone []*stepPrincipal
	b.steps.mu.Lock()
	if b.steps.steps == nil {
		b.steps.steps = map[string]*stepPrincipal{}
	}
	for id, old := range b.steps.steps {
		if !now.Before(old.expires) { // one whose approval ended stays, refused, for StepRefused
			delete(b.steps.steps, id)
			gone = append(gone, old)
		}
	}
	_, held := b.steps.steps[g.ID]
	if !held {
		b.steps.steps[g.ID] = sp
	}
	b.steps.mu.Unlock()
	for _, old := range gone {
		b.endStep(old)
	}
	if held {
		return "", fmt.Errorf("broker: step principal %s is still registered", g.ID)
	}
	return b.Token(g.ID, sp.nonce), nil
}

// RemoveStep ends step principal id: its token mints nothing from now on and
// its cached credentials go. An id that is not registered is a no-op.
// AWS credentials already handed out stay valid until they expire (STS cannot
// revoke them); the step box that held them is gone by then. The GitHub tokens it
// was given are revoked before RemoveStep returns, or it waited for that as long as
// one call may take (endStep): never call it with a lock held.
func (b *Broker) RemoveStep(id string) {
	b.steps.mu.Lock()
	sp := b.steps.steps[id]
	delete(b.steps.steps, id)
	b.steps.mu.Unlock()
	if sp != nil {
		b.endStep(sp)
	}
}

// stepOf is the registered principal of id, or nil.
func (b *Broker) stepOf(id string) *stepPrincipal {
	b.steps.mu.Lock()
	defer b.steps.mu.Unlock()
	return b.steps.steps[id]
}

// stepRefusal judges whether r may speak for sp at now: it must be live, with this
// grant's nonce, and in its own box. "" means it may. Both routes of a step ask it.
func (b *Broker) stepRefusal(r *http.Request, sp *stepPrincipal, nonce string, now time.Time) (Outcome, string) {
	switch {
	case !sp.live(now):
		b.stepOver(sp, now)
		return OutcomeDeniedSession, whyNoStep
	case subtle.ConstantTimeCompare([]byte(nonce), []byte(sp.nonce)) != 1:
		return OutcomeDeniedSession, "nonce mismatch"
	case !b.fromBox(r, sp.box):
		return OutcomeDeniedBox, whyOtherBox
	}
	return "", ""
}

// serveStep answers /v1/credentials for a registered step principal; handled
// is false when sid is none (the session path answers, and refuses a step id
// it does not know). The step is judged first (live, this grant's nonce, its
// own box), then the connection (one of its own), then how often it asks, then
// the step's permission request (it must allow this very credential now, cached
// or not), then it mints like a session's base role, with the step's allow-list
// policy, and the request is asked again before the new credential leaves.
func (b *Broker) serveStep(w http.ResponseWriter, r *http.Request, sid, nonce string, now time.Time) (handled bool) {
	sp := b.stepOf(sid)
	if sp == nil {
		return false
	}
	// The tier is on every row itself: a row written after RemoveStep (the
	// recorder's lookup no longer knows the step) still says box.
	base := Row{Time: now, SessionID: sid, Profile: sp.actor, Tier: TierBox, Request: sp.approval.RequestID}
	deny := func(o Outcome, why string) { // base as it is filled by then
		row := base
		row.Outcome, row.Error = o, why
		b.recordDenied(row)
		replyErr(w, http.StatusForbidden, stepDeniedReply)
	}
	if o, why := b.stepRefusal(r, sp, nonce, now); o != "" {
		deny(o, why)
		return true
	}
	name, ok := readConnName(w, r)
	if !ok {
		return true
	}
	c, boxMsg, entry, why := resolveConn(sp.conns, name)
	if why != "" {
		row := base
		row.Outcome, row.Error, row.Entry, row.ScopeHash = OutcomeDeniedScope, why, entry, config.AWSConnsHash(sp.conns)
		b.recordDenied(row)
		replyErr(w, http.StatusForbidden, boxMsg)
		return true
	}
	bnd, scope, ck := c.AWSBinding, c.DefHash(), connKey{sid, c.Name}
	base.ScopeHash, base.Entry = scope, c.Name
	b.mu.Lock()
	ok = b.allowLocked(sid, bucketStep, now)
	b.mu.Unlock()
	if !ok { // before the approval and the host's files are read
		row := base
		row.Outcome = OutcomeRateLimited
		b.recordDenied(row)
		replyErr(w, http.StatusTooManyRequests, fmt.Sprintf("more than %d credential requests in a minute; slow down", stepRequestsPerMinute))
		return true
	}
	if bnd.SSODirect() {
		base.Mode = config.AWSModeSSODirect
		account, identity, err := ssoProfileIdentity(r.Context(), bnd.SourceProfile)
		if err != nil {
			deny(OutcomeUnresolved, "it cannot be read which account and permission set the connection uses: "+sanitize(err.Error()))
			return true
		}
		base.AccountID = account
		// Read for this request, never kept from AddStep: a credential that AWS
		// narrowed once in a step must be narrowed in the rest of it.
		says, err := b.narrowingOf(sp, c.Name)
		if err != nil {
			deny(approvalOutcome(err), sanitize(err.Error()))
			return true
		}
		// Any other word is refused by the check, which compares.
		base.Narrowed = permission.NotNarrowed
		if says == permission.PerTask {
			base.Narrowed = permission.PerTask
		}
		planned := sp.target(c, account, identity, base.Narrowed)
		if err := b.allowed(sp, planned); err != nil {
			deny(approvalOutcome(err), sanitize(err.Error()))
			return true
		}
		if planned.NarrowedBy == permission.PerTask {
			if err := b.cannotNarrow(sp, c.Name); err != nil { // nothing is fetched that could not be handed out
				b.noteUnnarrowed(sp, c.Name, err)
				deny(OutcomeUnresolved, err.Error())
				return true
			}
		}
		// Only the instance's own acceptance (founder 2026-12-18, F3): the
		// Credentials screen's acknowledgement covers interactive sessions, so
		// without the instance's a permission set that is not read-only is
		// refused, through the gate's own refusal and audit.
		var ack *awsprobe.Ack
		step := &ssoStep{credsAck: cloneAck(c.FullAccessAck), sp: sp, conn: c, planned: planned}
		if a := sp.acks[c.Name]; a != nil {
			ack, step.ackNote = cloneAck(a), "app acknowledgement "+a.Digest()[:12]+": "
		}
		b.serveSSODirect(w, r, sp.actor, nonce, ck, scope, bnd, ack, step, now)
		return true
	}
	// What is asked of AWS, and the same words for the permission request. The
	// principal never changes, so a cached credential is this target too.
	var in MintInput
	own, isOwn := sp.roles[c.Name]
	if isOwn {
		// Nothing of the person's sign-in is in it. Whether the request still says
		// this way, and the role may still be used, is the check's to say.
		in = MintInput{Region: own.Region, Duration: credTTL, Unattended: &own}
		base.AccountID, base.RoleARN, base.Narrowed, base.Mode = awsscope.AccountOf(own.RoleARN), own.RoleARN, permission.PremadeRole, ModeUnattended
	} else {
		// Fail closed: outside sso_direct a step never mints without its allow-list.
		policy := sp.policy[c.Name]
		base.AccountID, base.RoleARN, base.SourceIdentity = awsscope.AccountOf(bnd.RoleARN), bnd.RoleARN, awsscope.SessionName(sid)
		if policy == "" {
			deny(OutcomeDeniedScope, whyStepNoPolicy)
			return true
		}
		in = MintInput{SourceProfile: bnd.SourceProfile, Region: bnd.Region,
			RoleARN: bnd.RoleARN, SessionName: base.SourceIdentity, Policy: policy, Duration: credTTL}
		base.Narrowed = permission.PerTask
	}
	// AWS gives an own role's session 15 minutes, no less; the box is told the end
	// of the approval when that comes first.
	handed := func(c Creds) Creds {
		if ends := sp.approval.Ends; isOwn && !ends.IsZero() && c.Expiration.After(ends) {
			c.Expiration = ends
		}
		return c
	}
	leaving := sp.target(c, base.AccountID, base.RoleARN, base.Narrowed)
	if err := b.allowed(sp, leaving); err != nil {
		deny(approvalOutcome(err), sanitize(err.Error()))
		return true
	}

	b.mu.Lock()
	if hit, ok := b.cache[ck]; ok && hit.nonce == nonce && hit.scopeKey == scope && hit.creds.Expiration.Sub(now) > refreshMargin {
		b.eachStatsLocked(ck, func(st *Stats) { st.CacheHits++ })
		b.mu.Unlock()
		writeCreds(w, handed(hit.creds))
		return true
	}
	if !b.allowMintLocked(ck, now) {
		b.mu.Unlock()
		row := base
		row.Outcome = OutcomeRateLimited
		b.recordDenied(row)
		replyErr(w, http.StatusTooManyRequests, fmt.Sprintf("more than %d credential mints in a minute; slow down", mintsPerMinute))
		return true
	}
	b.mu.Unlock()

	creds, err := b.minter.Mint(r.Context(), in)
	awsEnds := creds.Expiration
	if isOwn { // before the person's sign-in is thought of: nobody can sign in for this one
		if err == nil {
			err = checkOwnRole(&creds, own, b.now())
		}
		if err != nil {
			b.noteUnnarrowed(sp, c.Name, &AppRoleError{Connection: c.Name, Err: err})
			code, detail := mintFailure(err)
			b.failSplit(w, base, OutcomeSTSError, http.StatusBadGateway, boxNoAppRole, "the app's own role: "+code+": "+sanitize(detail))
			return true
		}
		b.noteUnnarrowed(sp, c.Name, nil)
		base.SourceIdentity = creds.SessionName
		leaving = sp.target(c, awsscope.AccountOf(creds.Principal), creds.Principal, permission.PremadeRole)
	}
	if errors.Is(err, ErrSSOExpired) {
		b.failSSOExpired(w, base, ck, bnd.SourceProfile, err, now)
		return true
	}
	if err != nil {
		code, detail := mintFailure(err)
		b.failSplit(w, base, OutcomeSTSError, http.StatusBadGateway,
			fmt.Sprintf("STS AssumeRole failed: %s — %s", code, stsHint(code)),
			"AssumeRole failed: "+code+": "+sanitize(detail))
		return true
	}
	if !isOwn { // an own role says nothing about the person's sign-in
		key := b.SourceKeyOf(bnd.SourceProfile)
		b.mu.Lock()
		if _, bad := b.ssoBad[key]; bad { // STS accepted this sign-in, so every session waiting on it can retry
			b.clearSSOLocked(key)
		}
		b.mu.Unlock()
	}
	// Asked again: the approval may have ended, or been stopped, during the mint.
	withheld := func() bool {
		err := b.allowed(sp, leaving)
		if err != nil {
			b.failSplit(w, base, approvalOutcome(err), http.StatusForbidden, stepDeniedReply, sanitize(err.Error())+whyApprovalMint)
		}
		return err != nil
	}
	if withheld() {
		return true
	}
	// The minted row is written before the credential leaves, as for a
	// session: a credential with no audit row is never handed out or cached.
	row := base
	row.Outcome, row.Expires = OutcomeMinted, awsEnds // also when the box is told an earlier end
	if err := b.rec.Record(row); err != nil {
		log.Printf("broker: audit write failed (%v); credential for %s withheld", err, sid) // identifiers only
		replyErr(w, http.StatusServiceUnavailable, "CuliBox could not audit this credential, so it was not issued; retry shortly")
		return true
	}
	if withheld() { // once more: that write can wait seconds for the store
		return true
	}
	b.mu.Lock()
	// Still the live principal: a RemoveStep during the mint wins (it forgets
	// the cache after it unregisters, so nothing cached here outlives it), and so
	// does the end of its time.
	if at := b.now(); b.stepOf(sid) != sp || !sp.live(at) {
		b.mu.Unlock()
		b.stepOver(sp, at)
		bad := row
		bad.Outcome, bad.Expires, bad.Error = OutcomeSTSError, time.Time{}, whyStepGoneMint
		b.record(bad)
		replyErr(w, http.StatusForbidden, stepDeniedReply)
		return true
	}
	b.cache[ck] = cached{creds: creds, nonce: nonce, scopeKey: scope}
	b.eachStatsLocked(ck, func(st *Stats) {
		st.Mints++
		st.LastMint, st.LastError = now, ""
	})
	b.mu.Unlock()
	writeCreds(w, handed(creds))
	return true
}

// checkOwnRole judges c, the answer to a mint for own, by who AWS says it is, and
// holds its end to credTTL.
func checkOwnRole(c *Creds, own UnattendedRole, now time.Time) error {
	switch {
	case c.Principal != own.RoleARN:
		return errors.New("AWS answered for another role")
	case c.SessionName == "":
		return errors.New("the session names no certificate")
	case !c.Expiration.After(now):
		return errors.New("the session has ended already")
	}
	// Round: a time of day, as sp.approval.Ends is. The monotonic clock stops during a sleep.
	if last := now.Add(credTTL).Round(0); c.Expiration.After(last) {
		c.Expiration = last
	}
	return nil
}

// mintFailure is the code and the detail of a failed mint for its audit row; only
// the code is fit for a box.
func mintFailure(err error) (code, detail string) {
	code, detail = "MintFailed", err.Error()
	if me := (*MintError)(nil); errors.As(err, &me) {
		code, detail = me.Code, me.Detail
	}
	return safeCode(code), detail
}

// stepTier is the tier of an audit row of a registered step: a step box.
func (b *Broker) stepTier(sid string) string {
	if b.stepOf(sid) != nil {
		return TierBox
	}
	return ""
}

// StepAccess registers step g's broker principal and prepares what its box
// needs: with an AWS connection, the connections' aws-config and credential helper
// in their binding dir (mounted read-only at BoxDir); the box's own socket on Linux (at
// SockBoxDir; darwin identifies the box by its address on the egress network,
// as for a session box), and the env that points at the broker, for the AWS tools
// too when there is a connection, with the step's token. Every call that returns a
// nil error is paired with one EndStep; on error nothing is held.
func (h Hooks) StepAccess(g StepGrant) (mounts []box.Mount, env []string, err error) {
	tok, err := h.B.AddStep(g)
	if err != nil {
		return nil, nil, err
	}
	conns := make([]config.AWSConnection, len(g.Conns))
	for i, sc := range g.Conns {
		conns[i] = sc.Conn
	}
	bs := config.Bindings{AWSConns: conns} // never with GitHub: that brings the git helper of sessions
	if len(conns) > 0 {
		dir, err := ensureStepFiles(h.StateRoot, bs)
		if err != nil {
			h.B.RemoveStep(g.ID)
			return nil, nil, err
		}
		mounts = []box.Mount{{Host: dir, Box: BoxDir}}
	}
	sock, err := h.AcquireBox(g.Box)
	if err != nil {
		h.B.RemoveStep(g.ID)
		return nil, nil, err
	}
	return append(mounts, sock...), append(BoxEnv(bs, h.EP.BoxURL), TokenEnv+"="+tok), nil
}

// StepRefused is why the approval refused step id a credential (Broker.StepRefused).
func (h Hooks) StepRefused(id string) error { return h.B.StepRefused(id) }

// AppRole is the role made for the app that the approval of step id says
// connection signs in with, nil for the person's sign-in (Approvals.AppRole).
// An error, a late answer too, is a refusal.
func (h Hooks) AppRole(id, requestID, connection string) (*UnattendedRole, error) {
	return askApprovals(h.B, &stepPrincipal{id: id}, func(a Approvals) (*UnattendedRole, error) { return a.AppRole(requestID, connection) })
}

// StepNotLimited: step id got a credential that was not limited to its actions
// (Broker.StepNotLimited).
func (h Hooks) StepNotLimited(id string) bool { return h.B.StepNotLimited(id) }

// EndStep removes step id's principal and releases its box's socket. Call it
// once the box is gone, with no lock held: it waits for the revoke of the step's
// GitHub tokens (Broker.RemoveStep).
func (h Hooks) EndStep(id string) {
	h.B.RemoveStep(id)
	if hex, ok := strings.CutPrefix(id, "step-"); ok && stepIDRe.MatchString(id) {
		h.ReleaseBox(box.StepNamePrefix + hex)
	}
}

// ensureStepFiles writes the files a step box's AWS tools need into the
// connections' binding dir, <stateRoot>/broker/binding-<hash> (the dir a
// session with the same connections mounts, under the broker folder the macOS
// VM shares read-only): the credential helper and the aws-config, whose
// content is a function of the connections alone. The listing files
// (aws.json, the env script) are left as they are: they carry a session's own
// base-role checks, which a step must not overwrite. Through os.Root, like
// every binding dir write.
func ensureStepFiles(stateRoot string, bs config.Bindings) (string, error) {
	root, rel, err := openBindingDir(stateRoot, bs)
	if err != nil {
		return "", err
	}
	defer root.Close()
	for _, f := range bindingFiles(bs, nil, "node "+BoxDir+"/agentbox-cred.js") {
		if f.name != "agentbox-cred.js" && f.name != "aws-config" {
			continue
		}
		if err := replaceFile(root, rel, f.name, f.data); err != nil {
			return "", fmt.Errorf("broker: writing %s: %w", f.name, err)
		}
	}
	return filepath.Join(stateRoot, rel), nil
}

// cloneAck is a copy of a that shares nothing with it (nil for nil).
func cloneAck(a *awsprobe.Ack) *awsprobe.Ack {
	if a == nil {
		return nil
	}
	cp := *a
	cp.Refused, cp.MissingPerms = slices.Clone(a.Refused), slices.Clone(a.MissingPerms)
	return &cp
}
